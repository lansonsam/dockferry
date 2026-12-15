package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/platform/netfilter"
	"dockferry.local/core/internal/store"
)

// recreateDocker 是 DNS 注入重建流程的内存 Docker 替身：inspect / 创建 / 改名 / 停启 / 删除，
// 并记录创建参数与调用痕迹，供挂载、匿名卷、回滚、断连等回归测试核对。
type recreateDocker struct {
	mu          sync.Mutex
	containers  map[string]map[string]any // id -> raw inspect
	networks    map[string]*docker.Network
	nextSeq     int
	removedIDs  []string
	createdBody map[string]any
	createdName string
	createdSeq  []string

	// 故障注入：创建成功后的某个动作失败，随后的回滚补偿也失败
	failStartID    string
	failRenameID   string
	failRemoveID   string
	failCreate     bool
	failRenameAll  bool
	failInspectNew bool
	// failRestoreRename 让回滚时「改名回原名」这一动作失败（但不影响重建初期的改名）
	failRestoreRename bool
	// failRestoreStart 让回滚时「重启旧容器」失败
	failRestoreStart bool
	// afterFail 计数器：回滚阶段开始后打开
	rollbackPhase bool
	// 断连模拟：请求上下文取消后拒绝下一次调用
	cancelOn     string // 遇到该动作后取消请求上下文
	cancel       context.CancelFunc
	createOnCtx  context.Context
	createdAfter bool
	// 创建结果被篡改：模拟 Docker 把匿名卷换成新卷 / 丢挂载
	tamperCreate func(created map[string]any)
	// 慢调用
	slow             map[string]time.Duration
	started          chan string
	block            string
	reached, release chan struct{}
	lost             string
	lateStop         chan struct{}
	failProbe        string
	startedNew       bool
	volumes          map[string]string
	sentinel         string
	dirty            bool
	failRecheck      bool
}

func newRecreateDocker() *recreateDocker {
	d := &recreateDocker{
		containers: map[string]map[string]any{},
		networks:   map[string]*docker.Network{},
		slow:       map[string]time.Duration{},
		started:    make(chan string, 64),
	}
	net := &docker.Network{
		ID:     "net-df",
		Name:   "dockferry-net",
		Driver: "bridge",
		Labels: map[string]string{docker.ManagedLabel: "true"},
	}
	net.IPAM.Config = []docker.IPAMConfig{{Subnet: "172.30.0.0/24", Gateway: "172.30.0.1"}}
	net.Options = map[string]string{"com.docker.network.bridge.name": "df0"}
	d.networks["dockferry-net"] = net
	return d
}

func (d *recreateDocker) addContainer(id, name string, running bool, dns []string, labels map[string]any, nets map[string]any, mode string, autoRemove bool) {
	d.addContainerState(id, name, stateOf(running), dns, labels, nets, mode, autoRemove)
}

func stateOf(running bool) string {
	if running {
		return "running"
	}
	return "exited"
}

func (d *recreateDocker) addContainerState(id, name, status string, dns []string, labels map[string]any, nets map[string]any, mode string, autoRemove bool) {
	if labels == nil {
		labels = map[string]any{}
	}
	hc := map[string]any{
		"NetworkMode": mode, "ShmSize": 67108864, "IpcMode": "private",
		"Dns":        dns,
		"AutoRemove": autoRemove,
	}
	d.containers[id] = map[string]any{
		"Id":    id,
		"Name":  "/" + name,
		"Image": "sha256:deadbeef",
		"State": map[string]any{"Status": status},
		"Config": map[string]any{
			"Image":  "alpine:3.20",
			"Env":    []any{"A=1"},
			"Labels": labels,
		},
		"HostConfig":      hc,
		"NetworkSettings": map[string]any{"Networks": nets},
	}
}

// withMounts 给容器加顶层 Mounts（并把需要镜像 VOLUME 的匿名卷放进 HostConfig 之外的顶层）。
func (d *recreateDocker) withMounts(id string, mounts []map[string]any) {
	c := d.containers[id]
	list := make([]any, 0, len(mounts))
	for _, m := range mounts {
		list = append(list, m)
	}
	c["Mounts"] = list
}

func (d *recreateDocker) policy(name string, proxied bool) {
	// 由测试通过 store 注入（见 injectService 的 store 字段）
}

func (d *recreateDocker) find(ref string) (string, map[string]any) {
	for id, c := range d.containers {
		if id == ref || len(ref) >= 12 && strings.HasPrefix(id, ref) || strings.TrimPrefix(str(c, "Name"), "/") == ref {
			return id, c
		}
	}
	return "", nil
}

func (d *recreateDocker) action(name string) {
	d.mu.Lock()
	d.started <- name
	if d.cancel != nil && d.cancelOn == name && (name != "stop" || d.lateStop != nil) {
		d.cancel()
	}
	d.mu.Unlock()
	if d.block == name {
		select {
		case d.reached <- struct{}{}:
		default:
		}
		<-d.release
	}
	if d.slow[name] > 0 {
		time.Sleep(d.slow[name])
	}
}

func (d *recreateDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/"+docker.APIVersion)
	notFound := func() { w.WriteHeader(404); _, _ = w.Write([]byte(`{"message":"not found"}`)) }

	// 动作名：用于故障注入与慢调用
	switch {
	case strings.HasSuffix(p, "/changes"):
		if d.dirty {
			_, _ = w.Write([]byte("[{}]"))
			return
		}
		_, _ = w.Write([]byte("[]"))
	case strings.HasSuffix(p, "/exec"):
		if d.failProbe == strings.Split(p, "/")[2] {
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": strings.Split(p, "/")[2]})
	case strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/start"):
		w.WriteHeader(200)
	case strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/json"):
		_ = json.NewEncoder(w).Encode(map[string]any{"ExitCode": 0, "ContainerID": strings.Split(p, "/")[2]})
	case strings.HasPrefix(p, "/networks/") && r.Method == http.MethodGet:
		d.action("network")
		d.mu.Lock()
		defer d.mu.Unlock()
		name := strings.TrimPrefix(p, "/networks/")
		n, ok := d.networks[name]
		if !ok {
			notFound()
			return
		}
		_ = json.NewEncoder(w).Encode(n)
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json") && r.Method == http.MethodGet:
		ref := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
		d.action("inspect")
		d.mu.Lock()
		defer d.mu.Unlock()
		_, c := d.find(ref)
		if d.failRecheck && c == nil && strings.HasPrefix(ref, "new-") {
			w.WriteHeader(500)
			return
		}
		if c == nil || (d.failInspectNew && strings.HasPrefix(ref, "new-container")) {
			notFound()
			return
		}
		_ = json.NewEncoder(w).Encode(c)
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/rename") && r.Method == http.MethodPost:
		ref := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/rename")
		d.action("rename")
		d.mu.Lock()
		defer d.mu.Unlock()
		id, c := d.find(ref)
		if c == nil {
			notFound()
			return
		}
		// 回滚阶段的改名（改回原容器名）失败
		if d.rollbackPhase && d.failRestoreRename {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"name already in use"}`))
			return
		}
		if d.failRenameID != "" && id == d.failRenameID && !d.rollbackPhase {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"rename failed"}`))
			return
		}
		c["Name"] = "/" + r.URL.Query().Get("name")
		if d.lost == "rename" && str(c, "Name") != "/app" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(204)
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/stop") && r.Method == http.MethodPost:
		ref := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/stop")
		d.action("stop")
		if d.lateStop != nil {
			<-d.lateStop
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		_, c := d.find(ref)
		if c == nil {
			notFound()
			return
		}
		obj(c, "State")["Status"] = "exited"
		if d.cancel != nil && d.cancelOn == "stop" {
			d.cancel()
		}
		if d.lost == "stop" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(204)
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/start") && r.Method == http.MethodPost:
		ref := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/start")
		d.action("start")
		d.mu.Lock()
		defer d.mu.Unlock()
		id, c := d.find(ref)
		if c == nil {
			notFound()
			return
		}
		if d.failStartID != "" && id == d.failStartID {
			// 新容器启动失败后，重建进入回滚阶段
			d.rollbackPhase = true
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"port already allocated"}`))
			return
		}
		if d.rollbackPhase && d.failRestoreStart && strings.HasPrefix(id, "old-") {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"start failed"}`))
			return
		}
		if strings.HasPrefix(id, "new-") {
			d.startedNew = true
			list, _ := c["Mounts"].([]any)
			for _, v := range list {
				m, _ := v.(map[string]any)
				if str(m, "Destination") == "/cache" {
					d.sentinel = d.volumes[str(m, "Name")]
				}
			}
		}
		obj(c, "State")["Status"] = "running"
		w.WriteHeader(204)
	case p == "/containers/create" && r.Method == http.MethodPost:
		d.action("create")
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.failCreate {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"source=/srv/password bind \"/var/run/docker.sock\""}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["Mounts"]; ok {
			w.WriteHeader(400)
			return
		}
		d.createdBody = body
		d.createdName = r.URL.Query().Get("name")
		d.nextSeq++
		newID := "new-container-0001"
		nets := map[string]any{}
		if eps := obj(body, "NetworkingConfig", "EndpointsConfig"); eps != nil {
			for netName, ep := range eps {
				// 模拟 Docker 在受管网络里按 IPAMConfig 分配固定地址
				epm, _ := ep.(map[string]any)
				ip := str(epm, "IPAMConfig", "IPv4Address")
				if ip == "" {
					ip = "172.17.0.80"
				}
				nets[netName] = map[string]any{"IPAddress": ip, "GlobalIPv6Address": str(epm, "IPAMConfig", "IPv6Address"), "NetworkID": epm["NetworkID"], "DriverOpts": epm["DriverOpts"], "IPAMConfig": epm["IPAMConfig"]}
			}
		}
		c := map[string]any{
			"Id":              newID,
			"Name":            "/" + d.createdName,
			"Image":           body["Image"],
			"State":           map[string]any{"Status": "created"},
			"Config":          map[string]any{"Image": body["Image"], "Env": body["Env"], "Labels": body["Labels"]},
			"HostConfig":      body["HostConfig"],
			"NetworkSettings": map[string]any{"Networks": nets},
			"Mounts":          dockerMountsFromBody(body),
		}
		if d.tamperCreate != nil {
			d.tamperCreate(c)
		}
		d.containers[newID] = c
		d.createdSeq = append(d.createdSeq, newID)
		if d.lost == "create" {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": newID})
	case strings.HasPrefix(p, "/containers/") && r.Method == http.MethodDelete:
		ref := strings.TrimPrefix(p, "/containers/")
		d.action("remove")
		d.mu.Lock()
		defer d.mu.Unlock()
		id, _ := d.find(ref)
		if id == "" {
			notFound()
			return
		}
		if d.failRemoveID != "" && id == d.failRemoveID {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"device or resource busy"}`))
			return
		}
		delete(d.containers, id)
		d.removedIDs = append(d.removedIDs, id)
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

// dockerMountsFromBody 模拟 Docker 把创建参数的 Mounts 还原成 inspect 的顶层 Mounts。
func dockerMountsFromBody(body map[string]any) []any {
	list, _ := obj(body, "HostConfig")["Mounts"].([]any)
	out := make([]any, 0, len(list))
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		item := map[string]any{"Type": m["Type"], "Destination": m["Target"], "RW": m["ReadOnly"] != true}
		switch m["Type"] {
		case "volume":
			item["Name"] = m["Source"]
			if str(item, "Name") == "" {
				item["Name"] = "new-empty"
			}
			item["Source"] = m["Source"]
		default:
			item["Source"] = m["Source"]
		}
		out = append(out, item)
	}
	return out
}

type injectEnv struct {
	d  *recreateDocker
	s  *Service
	st *fakeStore
}

func newInjectEnv(t *testing.T, opts ...Options) *injectEnv {
	t.Helper()
	fd := newRecreateDocker()
	srv := httptest.NewServer(fd)
	t.Cleanup(srv.Close)
	st := newFakeStore()
	o := Options{Linux: true, DNSPort: 53, DNSReady: func() (bool, string) { return true, "" }, DNSProbe: func(context.Context, string, int) error { return nil }}
	if len(opts) > 0 {
		o = opts[0]
	}
	svc := New(docker.NewHTTP(srv.URL), netfilter.New(), func() (Store, error) { return st, nil }, nil, eventbus.New(), nil, o)
	return &injectEnv{d: fd, s: svc, st: st}
}

// takeover 给容器写入 DockFerry 明确的代理接管记录。
func (e *injectEnv) takeover(name string) {
	e.st.mu.Lock()
	defer e.st.mu.Unlock()
	id, _ := e.d.find(name)
	e.st.pols[name] = store.ContainerPolicy{ContainerID: id, NetworkID: "net-df", Name: name, Proxied: true, Outbound: "rule", IP: ""}
}

func netOf(id string) map[string]any {
	return map[string]any{"dockferry-net": map[string]any{"IPAddress": "172.30.0.5", "NetworkID": "net-df"}}
}

func TestInjectDNSSuccess(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, map[string]any{
		"dockferry-net": map[string]any{"IPAddress": "172.30.0.5", "NetworkID": "net-df", "GwPriority": 100},
		"bridge":        map[string]any{"NetworkID": "net-bridge", "IPAddress": "172.17.0.9"},
	}, "bridge", false)
	env.takeover("app")

	newID, err := env.s.InjectDNS(context.Background(), "old-1")
	if err != nil {
		t.Fatalf("InjectDNS 失败: %v", err)
	}
	if newID != "new-container-0001" {
		t.Fatalf("期望新容器 ID new-container-0001，实际 %s", newID)
	}
	if !slices.Equal(env.d.removedIDs, []string{"old-1"}) {
		t.Fatalf("旧容器未清理：%v", env.d.removedIDs)
	}
	if obj(env.d.createdBody, "HostConfig")["ShmSize"] != float64(67108864) || env.st.pols["app"].ContainerID != newID {
		t.Fatal("共享内存或新绑定丢失")
	}
	if env.d.createdName != "app" {
		t.Fatalf("新容器名称应沿用 app，实际 %s", env.d.createdName)
	}
	if got := str(env.d.createdBody, "Image"); got != "sha256:deadbeef" {
		t.Fatalf("重建应固定镜像 digest，实际 %q", got)
	}
	if dns := strSlice(obj(env.d.createdBody, "HostConfig")["Dns"]); !slices.Equal(dns, []string{"172.30.0.1"}) {
		t.Fatalf("新容器 DNS = %v，期望 [172.30.0.1]", dns)
	}
	eps := obj(env.d.createdBody, "NetworkingConfig", "EndpointsConfig")
	if ip := str(obj(eps, "dockferry-net", "IPAMConfig"), "IPv4Address"); ip != "172.30.0.5" {
		t.Fatalf("应固定代理网络静态 IP 172.30.0.5，实际 %q", ip)
	}
	// 其他网络（bridge）的动态地址不能被固化成静态 IPAM
	if ip := str(obj(eps, "bridge", "IPAMConfig"), "IPv4Address"); ip != "" {
		t.Fatalf("非受管网络不能把动态地址写成静态 IPAM，实际 %q", ip)
	}
}

func TestInjectDNSRejections(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		setup   func(*injectEnv)
		wantErr error
	}{
		{
			name: "compose 管理容器拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, map[string]any{"com.docker.compose.project": "demo"},
					netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "kubernetes 管理容器拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, map[string]any{"io.kubernetes.pod.name": "pod-1"},
					netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "swarm 管理容器拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, map[string]any{"com.docker.swarm.task.id": "t1"},
					netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "未加入代理网络拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil,
					map[string]any{"bridge": map[string]any{"IPAddress": "172.17.0.5"}}, "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrConflict,
		},
		{
			name: "没有 DockFerry 接管记录拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "bridge", false)
			},
			wantErr: ErrConflict,
		},
		{
			name: "网络 ID 不一致拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil,
					map[string]any{"dockferry-net": map[string]any{"IPAddress": "172.30.0.5", "NetworkID": "net-other"}}, "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrConflict,
		},
		{
			name: "host 网络模式拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "host", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "AutoRemove 拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "bridge", true)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "restarting 状态拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainerState("c1", "web", "restarting", nil, nil, netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "paused 状态拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainerState("c1", "web", "paused", nil, nil, netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "DNS 已指向网关时幂等拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, []string{"172.30.0.1"}, nil, netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
		{
			name: "网关 DNS 服务未启用（端口 0）拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
				e.s.opts.DNSPort = 0
			},
			wantErr: ErrConflict,
		},
		{
			name: "网关 DNS 服务未就绪拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
				e.s.opts.DNSReady = func() (bool, string) { return false, "监听未启动" }
			},
			wantErr: ErrConflict,
		},
		{
			name: "网关 DNS 解析验证失败拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "bridge", false)
				e.takeover("web")
				e.s.opts.DNSReady = func() (bool, string) { return true, "" }
				e.s.opts.DNSProbe = func(context.Context, string, int) error { return errors.New("解析超时") }
			},
			wantErr: ErrConflict,
		},
		{
			name: "无法安全迁移的特殊挂载类型拒绝",
			setup: func(e *injectEnv) {
				e.d.addContainer("c1", "web", true, nil, nil, netOf("dockferry-net"), "bridge", false)
				e.d.withMounts("c1", []map[string]any{{"Type": "cluster", "Destination": "/data", "Source": "x", "RW": true}})
				e.takeover("web")
			},
			wantErr: ErrInvalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newInjectEnv(t)
			tc.setup(env)
			if _, err := env.s.InjectDNS(ctx, "c1"); !errors.Is(err, tc.wantErr) {
				t.Fatalf("期望错误 %v，实际 %v", tc.wantErr, err)
			}
			if env.d.createdBody != nil {
				t.Fatal("被拒绝的请求不应触发容器创建")
			}
		})
	}
}

// 匿名卷必须按原卷名显式挂回同一目标，绝不能创建一个新的空匿名卷。
func TestInjectDNSPreservesMountsAndAnonymousVolume(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.d.volumes = map[string]string{"a1b2c3d4e5f6": "原始哨兵"}
	obj(env.d.containers["old-1"], "Config")["Volumes"] = map[string]any{"/cache": map[string]any{}}
	env.d.withMounts("old-1", []map[string]any{
		{"Type": "bind", "Source": "/srv/app/conf", "Destination": "/etc/app", "RW": false},
		{"Type": "volume", "Name": "pgdata", "Source": "/var/lib/docker/volumes/pgdata/_data", "Destination": "/var/lib/postgresql/data", "RW": true},
		{"Type": "volume", "Name": "a1b2c3d4e5f6", "Source": "/var/lib/docker/volumes/a1b2c3d4e5f6/_data", "Destination": "/cache", "RW": true},
		{"Type": "tmpfs", "Source": "", "Destination": "/tmp", "RW": true},
	})
	env.takeover("app")

	if _, err := env.s.InjectDNS(context.Background(), "old-1"); err != nil {
		t.Fatalf("InjectDNS 失败: %v", err)
	}
	if env.d.sentinel != "原始哨兵" {
		t.Fatal("卷内哨兵丢失")
	}
	mounts, _ := obj(env.d.createdBody, "HostConfig")["Mounts"].([]any)
	if len(mounts) != 4 {
		t.Fatalf("应保留 4 条挂载，实际 %v", obj(env.d.createdBody, "HostConfig")["Mounts"])
	}
	got := map[string]map[string]any{}
	for _, it := range mounts {
		m, _ := it.(map[string]any)
		target, _ := m["Target"].(string)
		got[target] = m
	}
	if src := got["/etc/app"]["Source"]; src != "/srv/app/conf" || got["/etc/app"]["ReadOnly"] != true {
		t.Fatalf("bind 挂载未按来源与只读模式保留: %v", got["/etc/app"])
	}
	if src := got["/var/lib/postgresql/data"]["Source"]; src != "pgdata" {
		t.Fatalf("named volume 应挂回原名: %v", got["/var/lib/postgresql/data"])
	}
	if src := got["/cache"]["Source"]; src != "a1b2c3d4e5f6" {
		t.Fatalf("匿名卷必须显式挂回原卷名 a1b2c3d4e5f6，不能新建空卷: %v", got["/cache"])
	}
	if got["/tmp"]["Type"] != "tmpfs" {
		t.Fatalf("tmpfs 未保留: %v", got["/tmp"])
	}
	// inspect 核对通过后旧容器才被删除
	old, _ := env.d.containers["new-container-0001"]
	if old == nil {
		t.Fatal("新容器不存在")
	}
	if _, ok := env.d.containers["old-1"]; ok {
		t.Fatal("旧容器应已删除")
	}
}

// 新容器的匿名卷被换成新卷（Docker 没挂回原卷）时必须回滚并保留旧容器。
func TestInjectDNSRollbackWhenAnonymousVolumeLost(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.d.withMounts("old-1", []map[string]any{
		{"Type": "volume", "Name": "a1b2c3d4e5f6", "Source": "/var/lib/docker/volumes/a1b2c3d4e5f6/_data", "Destination": "/cache", "RW": true},
	})
	env.takeover("app")
	// 模拟 Docker 创建出的新容器用了新的匿名卷名
	env.d.tamperCreate = func(c map[string]any) {
		mounts, _ := c["Mounts"].([]any)
		for _, it := range mounts {
			if m, ok := it.(map[string]any); ok {
				m["Name"] = "newrandom1234"
				m["Source"] = "newrandom1234"
			}
		}
	}

	_, err := env.s.InjectDNS(context.Background(), "old-1")
	if err == nil {
		t.Fatal("挂载核对失败时应返回错误")
	}
	if !strings.Contains(err.Error(), "挂载核对失败") {
		t.Fatalf("错误应说明挂载核对失败: %v", err)
	}
	if !strings.Contains(err.Error(), "已回滚并恢复旧容器") {
		// 回滚成功时错误应说明已恢复旧容器（不是假成功，而是恢复成功）
		t.Fatalf("回滚成功应说明已恢复旧容器: %v", err)
	}
	if env.d.startedNew {
		t.Fatal("挂载核对前已启动新容器")
	}
	// 新容器被删，旧容器恢复原名并运行
	if _, ok := env.d.containers["new-container-0001"]; ok {
		t.Fatal("回滚后新容器未删除")
	}
	old, ok := env.d.containers["old-1"]
	if !ok {
		t.Fatal("回滚后旧容器丢失")
	}
	if got := str(old, "Name"); got != "/app" {
		t.Fatalf("旧容器应恢复原名 /app，实际 %q", got)
	}
	if got := str(old, "State", "Status"); got != "running" {
		t.Fatalf("旧容器应恢复 running 状态，实际 %q", got)
	}
}

func TestInjectDNSRollbackOnStartFailure(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.takeover("app")
	env.d.failStartID = "new-container-0001"

	if _, err := env.s.InjectDNS(context.Background(), "old-1"); err == nil {
		t.Fatal("启动新容器失败时应返回错误")
	}
	// 新容器应被删除，旧容器应恢复原名并重新处于 running 状态。
	if _, ok := env.d.containers["new-container-0001"]; ok {
		t.Fatal("回滚后新容器未删除")
	}
	old, ok := env.d.containers["old-1"]
	if !ok {
		t.Fatal("回滚后旧容器丢失")
	}
	if got := str(old, "Name"); got != "/app" {
		t.Fatalf("旧容器应恢复原名 /app，实际 %q", got)
	}
	if got := str(old, "State", "Status"); got != "running" {
		t.Fatalf("旧容器应恢复 running 状态，实际 %q", got)
	}
}

// 请求上下文在旧容器停掉后被取消（客户端断开），恢复必须用独立上下文完成，不能谎称已恢复。
func TestInjectDNSRestoresAfterRequestCancel(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.takeover("app")
	ctx, cancel := context.WithCancel(context.Background())
	env.d.cancel = cancel
	env.d.cancelOn = "stop"

	_, err := env.s.InjectDNS(ctx, "old-1")
	if err == nil {
		t.Fatal("请求取消后应返回错误")
	}
	old, ok := env.d.containers["old-1"]
	if !ok {
		t.Fatal("请求取消后旧容器丢失")
	}
	if got := str(old, "Name"); got != "/app" {
		t.Fatalf("独立上下文应把旧容器改名回 /app，实际 %q", got)
	}
	if got := str(old, "State", "Status"); got != "running" {
		t.Fatalf("独立上下文应把旧容器重启为 running，实际 %q", got)
	}
}

// 补偿失败时必须如实报告未恢复的旧容器，绝不报「已恢复原状」。
func TestInjectDNSReportsUnrecoveredWhenRollbackFails(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.takeover("app")
	env.d.failStartID = "new-container-0001"  // 启动新容器失败 → 进入回滚
	env.d.failRestoreRename = true            // 回滚时改名回原名失败
	env.d.failRestoreStart = true             // 回滚时重启旧容器失败
	env.d.failRemoveID = "new-container-0001" // 删除新容器失败

	_, err := env.s.InjectDNS(context.Background(), "old-1")
	if err == nil {
		t.Fatal("应返回错误")
	}
	msg := err.Error()
	if strings.Contains(msg, "已恢复原状") {
		t.Fatalf("补偿失败时不能谎报已恢复原状: %s", msg)
	}
	if !strings.Contains(msg, "未恢复") && !strings.Contains(msg, "未能完全恢复") {
		t.Fatalf("错误应如实说明未恢复: %s", msg)
	}
	if !strings.Contains(msg, "app") && !strings.Contains(msg, "old-1") {
		t.Fatalf("错误应指出未恢复的容器: %s", msg)
	}
	// 旧容器确实没有恢复：仍是重建时改的临时名
	old := env.d.containers["old-1"]
	if old == nil {
		t.Fatal("旧容器不应被删除")
	}
	if got := str(old, "Name"); got == "/app" {
		t.Fatalf("测试前提不成立：旧容器居然已改名回原名")
	}
}

// 删除旧容器失败：报部分完成，并同步刷新缓存 / 发布事件。
func TestInjectDNSRemoveOldFailureInvalidatesCache(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.takeover("app")
	env.d.failRemoveID = "old-1"
	env.s.ipAt = time.Now()
	events, cancel := env.s.events.Subscribe()
	defer cancel()

	_, err := env.s.InjectDNS(context.Background(), "old-1")
	if err == nil {
		t.Fatal("删除旧容器失败应返回错误")
	}
	select {
	case <-events:
	default:
		t.Fatal("未收到部分完成事件")
	}
	if !strings.Contains(err.Error(), "手动删除") {
		t.Fatalf("应提示手动删除旧容器: %v", err)
	}
	env.s.ipMu.Lock()
	at := env.s.ipAt
	env.s.ipMu.Unlock()
	if !at.IsZero() {
		t.Fatal("旧容器删除失败的部分完成路径也应刷新 IP 缓存")
	}
}

// 只对受管网络固定地址；其他网络只复制原本显式配置的 IPAMConfig（含 IPv6）。
func TestInjectDNSPreservesExplicitIPAMAndIPv6(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, map[string]any{
		"dockferry-net": map[string]any{"IPAddress": "172.30.0.5", "NetworkID": "net-df"},
		"bridge": map[string]any{
			"NetworkID": "net-bridge", "IPAddress": "172.17.0.9",
			"IPAMConfig": map[string]any{
				"IPv4Address": "172.17.0.50",
				"IPv6Address": "fd00::50",
			},
		},
		"other": map[string]any{"NetworkID": "net-other", "IPAddress": "10.9.0.7"}, // 动态地址，不能固化
	}, "bridge", false)
	env.takeover("app")

	if _, err := env.s.InjectDNS(context.Background(), "old-1"); err != nil {
		t.Fatalf("InjectDNS 失败: %v", err)
	}
	eps := obj(env.d.createdBody, "NetworkingConfig", "EndpointsConfig")
	if ip := str(eps, "dockferry-net", "IPAMConfig", "IPv4Address"); ip != "172.30.0.5" {
		t.Fatalf("受管网络应固定地址: %q", ip)
	}
	if ip := str(eps, "bridge", "IPAMConfig", "IPv4Address"); ip != "172.17.0.50" {
		t.Fatalf("其他网络应复制显式 IPAM: %q", ip)
	}
	if ip6 := str(eps, "bridge", "IPAMConfig", "IPv6Address"); ip6 != "fd00::50" {
		t.Fatalf("其他网络应复制显式 IPv6: %q", ip6)
	}
	if ip := str(eps, "other", "IPAMConfig", "IPv4Address"); ip != "" {
		t.Fatalf("动态地址不能被固化成静态 IPAM: %q", ip)
	}
}

func TestMissingDynamicNetworkAddress(t *testing.T) {
	e := newInjectEnv(t)
	nets := netOf("")
	nets["other"] = map[string]any{"NetworkID": "other-id", "IPAddress": "172.17.0.10"}
	e.d.addContainer("old-1", "app", true, nil, nil, nets, "bridge", false)
	e.takeover("app")
	e.d.tamperCreate = func(c map[string]any) { delete(obj(c, "NetworkSettings", "Networks", "other"), "IPAddress") }
	if _, err := e.s.InjectDNS(t.Context(), "old-1"); err == nil {
		t.Fatal("动态网络丢失地址仍通过")
	}
}

// 慢重建期间列表可以读取，改网和同容器重启必须等待。
func TestInjectDNSDoesNotHoldGlobalLockDuringDockerCalls(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.takeover("app")
	env.d.slow["create"] = 300 * time.Millisecond

	done := make(chan error, 1)
	go func() { _, err := env.s.InjectDNS(context.Background(), "old-1"); done <- err }()
	// 等重建进入 create 阶段
	for {
		select {
		case a := <-env.d.started:
			if a == "create" {
				goto creating
			}
		default:
			time.Sleep(5 * time.Millisecond)
		}
		if len(done) > 0 {
			break
		}
	}
creating:
	// 全局锁此时应可立即获取（如果在重建里被长期持有会超时）
	locked := make(chan struct{})
	go func() { env.s.mu.Lock(); env.s.mu.Unlock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(150 * time.Millisecond):
		t.Fatal("重建期间不应长期持有全局锁")
	}
	// 同容器 Restart 应等待重建结束（按容器互斥）
	restarted := make(chan struct{})
	go func() {
		_ = env.s.Restart(context.Background(), "app")
		close(restarted)
	}()
	select {
	case <-restarted:
		t.Fatal("同容器 Restart 应与重建串行，不应在重建过程中完成")
	case <-time.After(100 * time.Millisecond):
	}
	if err := <-done; err != nil {
		t.Fatalf("InjectDNS 失败: %v", err)
	}
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("重建结束后 Restart 应可继续")
	}
}

// 错误信息不能携带 Docker 原始报错里的宿主机路径。
func TestInjectDNSErrorSanitized(t *testing.T) {
	env := newInjectEnv(t)
	env.d.addContainer("old-1", "app", true, nil, nil, netOf("dockferry-net"), "bridge", false)
	env.takeover("app")
	env.d.failCreate = true
	env.d.tamperCreate = nil

	_, err := env.s.InjectDNS(context.Background(), "old-1")
	if err == nil {
		t.Fatal("创建失败应返回错误")
	}
	var ge *Error
	if !errors.As(err, &ge) {
		t.Fatalf("应返回带分类的 gateway.Error: %v", err)
	}
	if strings.Contains(ge.Msg, "/srv/") || strings.Contains(ge.Msg, "/var/run") || strings.Contains(ge.Msg, "docker.sock") {
		t.Fatalf("错误消息不应包含宿主机路径: %s", ge.Msg)
	}
	if !errors.Is(err, ErrRebuild) {
		t.Fatalf("创建失败应归类为 ErrRebuild: %v", err)
	}
}

func readyInject(t *testing.T) *injectEnv {
	e := newInjectEnv(t)
	e.d.addContainer("old-1", "app", true, nil, nil, netOf(""), "bridge", false)
	e.takeover("app")
	return e
}

func TestInjectLostResponses(t *testing.T) {
	for _, stage := range []string{"rename", "stop", "create"} {
		t.Run(stage, func(t *testing.T) {
			e := readyInject(t)
			e.d.lost = stage
			_, err := e.s.InjectDNS(t.Context(), "app")
			if err == nil || !strings.Contains(err.Error(), "待确认") || strings.Contains(err.Error(), "已恢复") {
				t.Fatal(err)
			}
			if len(e.d.containers) != 1 || str(e.d.containers["old-1"], "Name") != "/app" || str(e.d.containers["old-1"], "State", "Status") != "running" {
				t.Fatal("未按标记补偿")
			}
		})
	}
}

func TestInjectLateStopUncertain(t *testing.T) {
	e := readyInject(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.d.cancelOn = "stop"
	e.d.cancel = cancel
	e.d.lateStop = make(chan struct{})
	defer close(e.d.lateStop)
	_, err := e.s.InjectDNS(ctx, "app")
	if err == nil || !strings.Contains(err.Error(), "待确认") || strings.Contains(err.Error(), "已恢复") {
		t.Fatal("延迟停止被误报恢复", err)
	}
}

func TestInjectSafetyBoundaries(t *testing.T) {
	for _, kind := range []string{"container", "network", "endpoint", "gateway", "dirty", "dns", "redirect", "volume", "ipc"} {
		t.Run(kind, func(t *testing.T) {
			e := readyInject(t)
			p := e.st.pols["app"]
			c := e.d.containers["old-1"]
			switch kind {
			case "container":
				p.ContainerID = "other"
			case "network":
				p.NetworkID = ""
			case "endpoint":
				obj(c, "NetworkSettings", "Networks", "dockferry-net")["NetworkID"] = ""
			case "gateway":
				e.d.networks["dockferry-net"].IPAM.Config[0].Gateway = "172.30.0.99"
			case "dirty":
				e.d.dirty = true
			case "dns":
				e.d.failProbe = "old-1"
			case "redirect":
				e.s.opts.DNSPort = 1053
				e.s.nf = netfilter.NewWithRunner(&nftRunner{})
			case "volume":
				e.d.withMounts("old-1", []map[string]any{{"Type": "volume", "Destination": "/cache", "Source": "/srv/private"}})
			case "ipc":
				obj(c, "HostConfig")["IpcMode"] = "host"
			}
			e.st.pols["app"] = p
			if _, err := e.s.InjectDNS(t.Context(), "app"); err == nil || e.d.createdBody != nil || str(c, "Name") != "/app" {
				t.Fatal("安全预检失效", err)
			}
		})
	}
}

func TestInjectTamperedNetworkAndMounts(t *testing.T) {
	for _, field := range []string{"IPAddress", "GlobalIPv6Address", "NetworkID", "DriverOpts", "IPAMConfig", "bind", "probe", "recheck"} {
		t.Run(field, func(t *testing.T) {
			e := readyInject(t)
			obj(e.d.containers["old-1"], "NetworkSettings", "Networks")["other"] = map[string]any{"NetworkID": "net-other", "DriverOpts": map[string]any{"a": "b"}, "IPAMConfig": map[string]any{"IPv6Address": "fd00::5"}}
			e.d.withMounts("old-1", []map[string]any{{"Type": "bind", "Source": "/srv/private", "Destination": "/data", "RW": true}})
			e.d.tamperCreate = func(c map[string]any) {
				switch field {
				case "bind", "recheck":
					c["Mounts"].([]any)[0].(map[string]any)["Source"] = "/srv/different"
					e.d.failRecheck = field == "recheck"
				case "probe":
					e.d.failProbe = "new-container-0001"
				case "IPAddress", "IPAMConfig":
					obj(c, "NetworkSettings", "Networks", "dockferry-net")[field] = "wrong"
				default:
					obj(c, "NetworkSettings", "Networks", "other")[field] = "wrong"
				}
			}
			_, err := e.s.InjectDNS(t.Context(), "app")
			if err == nil || strings.Contains(err.Error(), "/srv/") || e.d.containers["old-1"] == nil {
				t.Fatal("未安全回滚", err)
			}
			if field == "recheck" && !strings.Contains(err.Error(), "未恢复") {
				t.Fatal("非 404 被视为不存在", err)
			}
		})
	}
}

func TestMergeV148MountOptions(t *testing.T) {
	hc := map[string]any{"Binds": []any{"/srv/secret:/data:ro,rshared"}, "Tmpfs": map[string]any{"/tmp": "size=64m,ro"}, "Mounts": []any{map[string]any{"Type": "volume", "Target": "/cache", "VolumeOptions": map[string]any{"Subpath": "part"}}}}
	old := []mountSpec{{Type: "volume", Destination: "/cache", Name: "anonymous", RW: true}, {Type: "bind", Source: "/srv/secret", Destination: "/data"}, {Type: "tmpfs", Destination: "/tmp"}}
	if err := mergeMounts(hc, old, nil); err != nil {
		t.Fatal(err)
	}
	specs := hc["Mounts"].([]any)
	m := specs[0].(map[string]any)
	if len(specs) != 1 || str(m, "Source") != "anonymous" || str(m, "VolumeOptions", "Subpath") != "part" || str(hc, "Tmpfs", "/tmp") != "size=64m,ro" || strSlice(hc["Binds"])[0] != "/srv/secret:/data:ro,rshared" {
		t.Fatal("选项或去重异常")
	}
}

func TestLockAliasesCancellationAndNetworkGuard(t *testing.T) {
	e := readyInject(t)
	release, err := e.s.lockContainer(t.Context(), "app", "app", "old-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = e.s.lockContainer(ctx, "old-1", "app"); err == nil {
		t.Fatal("等待未取消")
	}
	release()
	if len(e.s.opLocks) != 0 {
		t.Fatal("锁表未回收")
	}
	e.d.block = "inspect"
	e.d.reached = make(chan struct{}, 1)
	e.d.release = make(chan struct{})
	done := make(chan error, 1)
	go func() { _, err := e.s.InjectDNS(t.Context(), "old-1"); done <- err }()
	<-e.d.reached
	unlocked := e.s.mu.TryLock()
	if unlocked {
		e.s.mu.Unlock()
	}
	exclusive := e.s.networkMu.TryLock()
	if exclusive {
		e.s.networkMu.Unlock()
	}
	close(e.d.release)
	if err := <-done; err != nil || !unlocked || exclusive {
		t.Fatal("慢读取阻塞或网络保护失效", err)
	}
	if len(e.s.opLocks) != 0 {
		t.Fatal("锁未回收")
	}
}

func TestShortIDAndNetworkChangeWaitForRebuild(t *testing.T) {
	e := newInjectEnv(t)
	id := "0123456789abcdef"
	e.d.addContainer(id, "app", true, nil, nil, netOf(""), "bridge", false)
	e.takeover("app")
	e.d.block = "create"
	e.d.reached = make(chan struct{}, 1)
	e.d.release = make(chan struct{})
	done := make(chan error, 1)
	go func() { _, err := e.s.InjectDNS(t.Context(), id); done <- err }()
	<-e.d.reached
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := e.s.Restart(ctx, id[:12]); !errors.Is(err, context.DeadlineExceeded) {
		close(e.d.release)
		t.Fatal("短 ID 未等待同一容器", err)
	}
	changed := make(chan struct{})
	go func() { _, _ = e.s.UpdateNetwork(t.Context(), NetworkInput{}); close(changed) }()
	select {
	case <-changed:
		close(e.d.release)
		t.Fatal("改网越过重建保护")
	case <-time.After(50 * time.Millisecond):
	}
	close(e.d.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("改网未释放")
	}
}
