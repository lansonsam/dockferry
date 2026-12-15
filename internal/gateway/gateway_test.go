package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/platform/netfilter"
	"dockferry.local/core/internal/store"
)

// fakeDocker 是内存里的 Docker Engine：容器、网络、接入关系。
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer // id → 容器
	networks   map[string]*docker.Network
	connects   int
}

type fakeContainer struct {
	id, name, mode string
	labels         map[string]string
	env            []string
	dns            []string
	nets           map[string]docker.Endpoint
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{containers: map[string]*fakeContainer{}, networks: map[string]*docker.Network{}}
}

func (f *fakeDocker) add(id, name string) *fakeContainer {
	c := &fakeContainer{id: id, name: name, mode: "bridge", labels: map[string]string{}, nets: map[string]docker.Endpoint{"bridge": {IPAddress: "172.17.0.9"}}}
	f.containers[id] = c
	return c
}

func (f *fakeDocker) find(ref string) *fakeContainer {
	for _, c := range f.containers {
		if c.id == ref || c.name == ref {
			return c
		}
	}
	return nil
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/"+docker.APIVersion)
	notFound := func() { w.WriteHeader(404); _, _ = w.Write([]byte(`{"message":"not found"}`)) }
	switch {
	case p == "/version":
		_ = json.NewEncoder(w).Encode(map[string]string{"Version": "29.1.0", "ApiVersion": "1.52"})
	case p == "/containers/json":
		out := []map[string]any{}
		for _, c := range f.containers {
			out = append(out, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "Image": "img", "State": "running", "Status": "Up",
				"Labels": c.labels, "NetworkSettings": map[string]any{"Networks": c.nets}})
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
		c := f.find(strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json"))
		if c == nil {
			notFound()
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": c.id, "Name": "/" + c.name,
			"Config": map[string]any{"Env": c.env, "Labels": c.labels}, "HostConfig": map[string]any{"NetworkMode": c.mode, "Dns": c.dns},
			"NetworkSettings": map[string]any{"Networks": c.nets}})
	case strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/restart"):
		if f.find(strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/restart")) == nil {
			notFound()
		}
	case p == "/networks" && r.Method == http.MethodGet:
		out := []*docker.Network{}
		for _, n := range f.networks {
			out = append(out, n)
		}
		_ = json.NewEncoder(w).Encode(out)
	case p == "/networks/create":
		var body struct {
			Name    string
			Options map[string]string
			Labels  map[string]string
			IPAM    struct{ Config []docker.IPAMConfig }
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := &docker.Network{ID: "net-" + body.Name, Name: body.Name, Driver: "bridge", Options: body.Options, Labels: body.Labels}
		n.IPAM.Config = body.IPAM.Config
		f.networks[body.Name] = n
		_, _ = w.Write([]byte(`{"Id":"net-` + body.Name + `"}`))
	case strings.HasPrefix(p, "/networks/") && strings.HasSuffix(p, "/connect"):
		name := strings.TrimSuffix(strings.TrimPrefix(p, "/networks/"), "/connect")
		var body struct {
			Container      string
			EndpointConfig struct {
				GwPriority int
				IPAMConfig struct{ IPv4Address string }
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c := f.find(body.Container)
		if c == nil || f.networks[name] == nil {
			notFound()
			return
		}
		f.connects++
		ip := body.EndpointConfig.IPAMConfig.IPv4Address
		c.nets[name] = docker.Endpoint{NetworkID: f.networks[name].ID, IPAddress: ip, GwPriority: body.EndpointConfig.GwPriority, IPAMConfig: &docker.EndpointIPAM{IPv4Address: ip}}
	case strings.HasPrefix(p, "/networks/") && strings.HasSuffix(p, "/disconnect"):
		name := strings.TrimSuffix(strings.TrimPrefix(p, "/networks/"), "/disconnect")
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if c := f.find(body.Container); c != nil {
			delete(c.nets, name)
		}
	case strings.HasPrefix(p, "/networks/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(p, "/networks/")
		for k, n := range f.networks {
			if n.ID == id {
				delete(f.networks, k)
			}
		}
	case strings.HasPrefix(p, "/networks/"):
		n := f.networks[strings.TrimPrefix(p, "/networks/")]
		if n == nil {
			notFound()
			return
		}
		cp := *n
		cp.Containers = map[string]struct {
			Name        string `json:"Name"`
			IPv4Address string `json:"IPv4Address"`
		}{}
		for _, c := range f.containers {
			if ep, ok := c.nets[n.Name]; ok {
				cp.Containers[c.id] = struct {
					Name        string `json:"Name"`
					IPv4Address string `json:"IPv4Address"`
				}{c.name, ep.IPAddress + "/24"}
			}
		}
		_ = json.NewEncoder(w).Encode(cp)
	default:
		w.WriteHeader(500)
	}
}

type fakeStore struct {
	mu       sync.Mutex
	settings map[string][]byte
	pols     map[string]store.ContainerPolicy
	groups   []store.Group
	drafts   int64
}

func newFakeStore() *fakeStore {
	return &fakeStore{settings: map[string][]byte{}, pols: map[string]store.ContainerPolicy{}, groups: []store.Group{{Tag: "节点选择"}, {Tag: "香港"}}}
}
func (s *fakeStore) GetSettings(_ context.Context, k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.settings[k]; ok {
		return v, nil
	}
	return nil, store.ErrSettingsMissing
}
func (s *fakeStore) PutSetting(_ context.Context, k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[k] = v
	return nil
}
func (s *fakeStore) ListContainerPolicies(context.Context) ([]store.ContainerPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []store.ContainerPolicy{}
	for _, p := range s.pols {
		out = append(out, p)
	}
	return out, nil
}
func (s *fakeStore) GetContainerPolicy(_ context.Context, n string) (store.ContainerPolicy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pols[n]; ok {
		return p, nil
	}
	return store.ContainerPolicy{}, store.ErrNotFound
}
func (s *fakeStore) SaveContainerPolicy(_ context.Context, p store.ContainerPolicy, _ string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.pols[p.Name]
	s.pols[p.Name] = p
	if old.Outbound != p.Outbound && p.Outbound != "rule" {
		s.drafts++
		return s.drafts, nil
	}
	return 0, nil
}
func (s *fakeStore) ListGroups(context.Context) ([]store.Group, error) { return s.groups, nil }

type fakeKernel struct{ port int }

func (k fakeKernel) TProxyPort() int { return k.port }

type nftRunner struct {
	mu      sync.Mutex
	scripts []string
}

func (r *nftRunner) Run(_ context.Context, stdin []byte, name string, args ...string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "nft" && len(args) > 0 && args[0] == "-f" {
		r.scripts = append(r.scripts, string(stdin))
	}
	if name == "sysctl" {
		return "1\n", nil
	}
	return "", nil
}

func newTestService(t *testing.T) (*Service, *fakeDocker, *fakeStore, *nftRunner) {
	t.Helper()
	fd := newFakeDocker()
	srv := httptest.NewServer(fd)
	t.Cleanup(srv.Close)
	st := newFakeStore()
	nr := &nftRunner{}
	s := New(docker.NewHTTP(srv.URL), netfilter.NewWithRunner(nr), func() (Store, error) { return st, nil },
		fakeKernel{17893}, eventbus.New(), nil, Options{DNSPort: 1053, Linux: true})
	return s, fd, st, nr
}

func kind(err error) error {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return nil
}

func TestNetworkLifecycle(t *testing.T) {
	s, fd, _, nr := newTestService(t)
	ctx := context.Background()
	v, err := s.Network(ctx)
	if err != nil || v.Status != "missing" {
		t.Fatalf("初始状态 %+v %v", v, err)
	}
	def := DefaultNetwork()
	in := NetworkInput{Driver: "bridge", Subnet: def.Subnet, Gateway: def.Gateway, GwPriority: 100}
	if v, err = s.UpdateNetwork(ctx, in); err != nil || v.Members != 0 || len(v.Drift) != 0 {
		t.Fatalf("创建 %+v %v", v, err)
	}
	if fd.networks["dockferry-net"] == nil || fd.networks["dockferry-net"].Options["com.docker.network.bridge.name"] != "df0" {
		t.Fatal("网络没有按固定网桥名创建")
	}
	if len(nr.scripts) == 0 || !strings.Contains(nr.scripts[len(nr.scripts)-1], "tproxy ip to :17893") {
		t.Fatal("创建网络后没有下发透明代理规则")
	}
	// 非法参数
	for _, bad := range []NetworkInput{
		{Driver: "macvlan", Subnet: def.Subnet, Gateway: def.Gateway, GwPriority: 100},
		{Driver: "bridge", Subnet: def.Subnet, Gateway: def.Gateway, GwPriority: 100, IPv6: true},
		{Driver: "bridge", Subnet: def.Subnet, Gateway: "10.0.0.1", GwPriority: 100},
		{Driver: "bridge", Subnet: "8.8.8.0/24", Gateway: "8.8.8.1", GwPriority: 100},
	} {
		if _, err := s.UpdateNetwork(ctx, bad); kind(err) != ErrInvalid {
			t.Fatalf("%+v 应被拒绝: %v", bad, err)
		}
	}
	// 与其他网络子网重叠
	fd.networks["other"] = &docker.Network{ID: "o", Name: "other", IPAM: struct {
		Config []docker.IPAMConfig `json:"Config"`
	}{Config: []docker.IPAMConfig{{Subnet: "172.31.0.0/16"}}}}
	if _, err := s.UpdateNetwork(ctx, NetworkInput{Driver: "bridge", Subnet: "172.31.5.0/24", Gateway: "172.31.5.1", GwPriority: 100}); kind(err) != ErrConflict {
		t.Fatalf("重叠子网应冲突: %v", err)
	}
	// 有成员时改子网：拒绝
	fd.add("c1", "web")
	if _, _, err := s.SetProxy(ctx, "web", true, "rule"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateNetwork(ctx, NetworkInput{Driver: "bridge", Subnet: "172.30.9.0/24", Gateway: "172.30.9.1", GwPriority: 100}); kind(err) != ErrConflict {
		t.Fatalf("有成员时改子网应拒绝: %v", err)
	}
	// 同名但非受管网络：报漂移，不修改
	fd.networks["dockferry-net"].Labels = map[string]string{}
	if v, _ := s.Network(ctx); v.Status != "drift" || !strings.Contains(strings.Join(v.Drift, ""), "不是 DockFerry 创建的") {
		t.Fatalf("drift %+v", v)
	}
}

// 加入网络不会改变 Docker 的 DNS 配置，详情页不能根据是否已代理推断 DNS 路径。
func TestContainerConfiguredDNS(t *testing.T) {
	s, fd, _, _ := newTestService(t)
	c := fd.add("c1", "web")
	c.nets[DefaultNetwork().Name] = docker.Endpoint{IPAddress: "172.30.0.7"}
	c.env = []string{"PASSWORD=secret"}
	d, err := s.Container(t.Context(), "web")
	if err != nil || !d.Proxied || d.ConfiguredDNS == nil || len(d.ConfiguredDNS) != 0 {
		t.Fatalf("未指定 DNS 的代理容器应返回空数组，错误 %v", err)
	}
	if len(d.Env) != 1 || d.Env[0] != "PASSWORD=******" {
		t.Fatal("容器详情必须保留环境变量脱敏")
	}
	fd.mu.Lock()
	c.dns = []string{"172.30.0.1", "192.168.1.2"}
	fd.mu.Unlock()
	d, err = s.Container(t.Context(), "c1")
	if err != nil || strings.Join(d.ConfiguredDNS, ",") != "172.30.0.1,192.168.1.2" {
		t.Fatalf("未按 Docker 配置顺序返回 DNS，错误 %v", err)
	}
}

func TestSetProxyAndAddresses(t *testing.T) {
	s, fd, st, _ := newTestService(t)
	ctx := context.Background()
	def := DefaultNetwork()
	if _, err := s.UpdateNetwork(ctx, NetworkInput{Driver: "bridge", Subnet: def.Subnet, Gateway: def.Gateway, GwPriority: 100}); err != nil {
		t.Fatal(err)
	}
	fd.add("a1", "alpha")
	fd.add("b1", "beta")
	host := fd.add("h1", "hostnet")
	host.mode = "host"

	v, rev, err := s.SetProxy(ctx, "alpha", true, "rule")
	if err != nil || !v.Proxied || rev != 0 || v.IP != "172.30.0.2" {
		t.Fatalf("alpha %+v rev=%d %v", v, rev, err)
	}
	if fd.containers["a1"].nets["dockferry-net"].GwPriority != 100 {
		t.Fatal("没有带 gw-priority 接入")
	}
	// 指定出站：记草稿
	v, rev, err = s.SetProxy(ctx, "beta", true, "香港")
	if err != nil || v.IP != "172.30.0.3" || rev == 0 || v.Outbound != "香港" {
		t.Fatalf("beta %+v rev=%d %v", v, rev, err)
	}
	routes, _ := s.Routes(ctx)
	if len(routes) != 1 || routes[0].IP != "172.30.0.3" || routes[0].Outbound != "香港" {
		t.Fatalf("routes %+v", routes)
	}
	// 不存在的出站、host 模式容器
	if _, _, err := s.SetProxy(ctx, "alpha", true, "不存在"); kind(err) != ErrInvalid {
		t.Fatalf("非法出站: %v", err)
	}
	if _, _, err := s.SetProxy(ctx, "hostnet", true, "rule"); kind(err) != ErrInvalid {
		t.Fatalf("host 模式: %v", err)
	}
	if _, _, err := s.SetProxy(ctx, "nope", true, "rule"); kind(err) != ErrNotFound {
		t.Fatalf("不存在的容器: %v", err)
	}
	// 移出再加入：地址保持不变
	if v, _, err := s.SetProxy(ctx, "alpha", false, "rule"); err != nil || v.Proxied {
		t.Fatalf("移出 %+v %v", v, err)
	}
	fd.add("g1", "gamma")
	if v, _, _ := s.SetProxy(ctx, "gamma", true, "rule"); v.IP == "172.30.0.2" {
		t.Fatal("新容器占用了 alpha 保留的地址")
	}
	if v, _, _ := s.SetProxy(ctx, "alpha", true, "rule"); v.IP != "172.30.0.2" {
		t.Fatalf("重新加入地址变了: %s", v.IP)
	}
	// 容器被重建（新 ID、同名、不在网络里）：Repair 按固定地址接回
	delete(fd.containers, "b1")
	fd.add("b2", "beta")
	if _, err := s.Repair(ctx); err != nil {
		t.Fatal(err)
	}
	if ep, ok := fd.containers["b2"].nets["dockferry-net"]; !ok || ep.StaticIP() != "172.30.0.3" {
		t.Fatalf("重建后没有按固定地址接回: %+v", fd.containers["b2"].nets)
	}
	if name, ok := s.NameByIP("172.30.0.3"); !ok || name != "beta" {
		t.Fatalf("NameByIP = %q %v", name, ok)
	}
	_ = st
}

func TestNoTProxyPortReportsHonestly(t *testing.T) {
	s, _, _, nr := newTestService(t)
	s.kernel = fakeKernel{0}
	ctx := context.Background()
	def := DefaultNetwork()
	if _, err := s.UpdateNetwork(ctx, NetworkInput{Driver: "bridge", Subnet: def.Subnet, Gateway: def.Gateway, GwPriority: 100}); err != nil {
		t.Fatal(err)
	}
	if len(nr.scripts) != 0 {
		t.Fatal("没有 tproxy 端口时不应下发规则")
	}
	v, _ := s.Network(ctx)
	if v.Status != "drift" || v.Nftables[0].OK {
		t.Fatalf("应如实报告规则未下发: %+v", v)
	}
	if _, err := s.Repair(ctx); kind(err) != ErrConflict {
		t.Fatalf("修复应如实失败: %v", err)
	}
}

func TestAutoJoin(t *testing.T) {
	s, fd, st, _ := newTestService(t)
	ctx := context.Background()
	def := DefaultNetwork()
	if _, err := s.UpdateNetwork(ctx, NetworkInput{Driver: "bridge", Subnet: def.Subnet, Gateway: def.Gateway, GwPriority: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAutoJoin(ctx, AutoJoin{Enabled: true}); kind(err) != ErrInvalid {
		t.Fatal("没有条件的自动加入应被拒绝")
	}
	if _, err := s.SetAutoJoin(ctx, AutoJoin{Enabled: true, NameRegex: "("}); kind(err) != ErrInvalid {
		t.Fatal("非法正则应被拒绝")
	}
	a, err := s.SetAutoJoin(ctx, AutoJoin{Enabled: true, LabelSelector: "dockferry.proxy=true", NameRegex: "^app-"})
	if err != nil || a.DefaultOutbound != "rule" {
		t.Fatalf("%+v %v", a, err)
	}
	if !a.Matches("app-1", map[string]string{"dockferry.proxy": "true"}) || a.Matches("app-1", map[string]string{"dockferry.proxy": "false"}) || a.Matches("db", map[string]string{"dockferry.proxy": "true"}) {
		t.Fatal("匹配规则不对")
	}
	c := fd.add("x1", "app-1")
	c.labels["dockferry.proxy"] = "true"
	s.onStart(ctx, "x1", "app-1", map[string]string{"name": "app-1", "dockferry.proxy": "true"})
	if _, ok := fd.containers["x1"].nets["dockferry-net"]; !ok {
		t.Fatal("命中自动加入的容器没有加入")
	}
	// 用户显式移出后，再次启动不会被自动加回
	if _, _, err := s.SetProxy(ctx, "app-1", false, "rule"); err != nil {
		t.Fatal(err)
	}
	s.onStart(ctx, "x1", "app-1", map[string]string{"name": "app-1", "dockferry.proxy": "true"})
	if _, ok := fd.containers["x1"].nets["dockferry-net"]; ok {
		t.Fatal("显式移出的容器被自动加回")
	}
	_ = st
}

func TestMaskEnvAndCheck(t *testing.T) {
	got := maskEnv([]string{"PATH=/bin", "DB_PASSWORD=hunter2", "API_KEY=abc", "EMPTY_TOKEN=", "TZ=Asia/Shanghai", "FLAG"})
	want := []string{"PATH=/bin", "DB_PASSWORD=******", "API_KEY=******", "EMPTY_TOKEN=", "TZ=Asia/Shanghai", "FLAG"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("maskEnv = %v", got)
	}
	s, _, _, _ := newTestService(t)
	checks := s.Check(context.Background(), true, "1.14.8")
	byID := map[string]EnvCheck{}
	for _, c := range checks {
		byID[c.ID] = c
	}
	for _, id := range []string{"os", "docker", "nftables", "singbox", "forward", "tailscale", "subnet"} {
		if byID[id].Status != "pass" {
			t.Fatalf("check %s = %+v", id, byID[id])
		}
	}
	s.opts.Linux = false
	if c := s.Check(context.Background(), true, ""); len(c) != 1 || c[0].Status != "fail" {
		t.Fatalf("非 Linux: %+v", c)
	}
	if err := s.Supported(); kind(err) != ErrUnsupported {
		t.Fatal("非 Linux 应不支持")
	}
}

func TestConcurrentAddressReservation(t *testing.T) {
	s, d, _, _ := newTestService(t)
	cfg := DefaultNetwork()
	if _, err := s.UpdateNetwork(t.Context(), NetworkInput{Driver: "bridge", Subnet: cfg.Subnet, Gateway: cfg.Gateway, GwPriority: 100}); err != nil {
		t.Fatal(err)
	}
	d.add("a", "alpha")
	d.add("b", "beta")
	out := make(chan string, 2)
	for _, id := range []string{"a", "b"} {
		go func() {
			v, _, err := s.SetProxy(t.Context(), id, true, "rule")
			if err != nil {
				t.Error(err)
			}
			out <- v.IP
		}()
	}
	a, b := <-out, <-out
	if a == b || a == "" || b == "" || len(s.reserved) > 0 {
		t.Fatal("地址预留失效", a, b)
	}
}
