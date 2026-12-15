package gateway

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/store"
)

// —— 容器 ——

type ContainerNetwork struct {
	Name  string `json:"name"`
	IP    string `json:"ip"`
	Proxy bool   `json:"proxy"`
}

// ContainerView 对应前端 containerSchema（不含实时速度，由调用方补）。
type ContainerView struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Image          string             `json:"image"`
	State          string             `json:"state"`
	Status         string             `json:"status"`
	ComposeProject *string            `json:"composeProject"`
	Networks       []ContainerNetwork `json:"networks"`
	Ports          []string           `json:"ports"`
	Labels         map[string]string  `json:"labels"`
	CreatedAt      string             `json:"createdAt"`
	Proxied        bool               `json:"proxied"`
	Outbound       string             `json:"outbound"`
	IP             string             `json:"-"` // 在代理网络里的地址
}

func normState(s string) string {
	switch s {
	case "running", "exited", "restarting", "paused", "created":
		return s
	default: // dead / removing
		return "exited"
	}
}

func (s *Service) view(c docker.Container, cfg NetworkConfig, pol map[string]store.ContainerPolicy) ContainerView {
	v := ContainerView{
		ID: c.ID, Name: c.Name(), Image: c.Image, State: normState(c.State), Status: c.Status,
		Networks: []ContainerNetwork{}, Ports: []string{}, Labels: map[string]string{},
		CreatedAt: time.Unix(c.Created, 0).UTC().Format(time.RFC3339), Outbound: "rule",
	}
	for k, val := range c.Labels {
		v.Labels[k] = val
	}
	if p := c.Labels["com.docker.compose.project"]; p != "" {
		v.ComposeProject = &p
	}
	names := make([]string, 0, len(c.NetworkSettings.Networks))
	for n := range c.NetworkSettings.Networks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		ep := c.NetworkSettings.Networks[n]
		proxy := n == cfg.Name
		v.Networks = append(v.Networks, ContainerNetwork{Name: n, IP: ep.IPAddress, Proxy: proxy})
		if proxy {
			v.Proxied = true
			v.IP = ep.StaticIP()
		}
	}
	seen := map[string]bool{}
	for _, p := range c.Ports {
		s := fmt.Sprintf("%d/%s", p.PrivatePort, p.Type)
		if p.PublicPort > 0 {
			s = fmt.Sprintf("%d:%d/%s", p.PublicPort, p.PrivatePort, p.Type)
		}
		if !seen[s] { // IPv4 / IPv6 各一条映射，合并展示
			seen[s] = true
			v.Ports = append(v.Ports, s)
		}
	}
	if p, ok := pol[v.Name]; ok && p.Outbound != "" {
		v.Outbound = p.Outbound
	}
	return v
}

func (s *Service) policies(ctx context.Context) map[string]store.ContainerPolicy {
	out := map[string]store.ContainerPolicy{}
	st, err := s.db()
	if err != nil {
		return out
	}
	list, _ := st.ListContainerPolicies(ctx)
	for _, p := range list {
		out[p.Name] = p
	}
	return out
}

// Containers 列出全部容器（实时读 Docker）。
func (s *Service) Containers(ctx context.Context) ([]ContainerView, error) {
	if err := s.Supported(); err != nil {
		return nil, err
	}
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.docker.Containers(ctx)
	if err != nil {
		return nil, err
	}
	pol := s.policies(ctx)
	out := make([]ContainerView, 0, len(list))
	for _, c := range list {
		out = append(out, s.view(c, cfg, pol))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	s.rememberIPs(out)
	return out, nil
}

// ContainerDetail 只在详情页读取 Inspect，避免列表轮询时逐个请求 Docker。
type ContainerDetail struct {
	ContainerView
	Env           []string
	ConfiguredDNS []string // Docker 显式配置的上游，空数组表示沿用默认设置
}

func (s *Service) Container(ctx context.Context, id string) (ContainerDetail, error) {
	list, err := s.Containers(ctx)
	if err != nil {
		return ContainerDetail{}, err
	}
	for _, c := range list {
		if c.ID == id || c.Name == id || (len(id) >= 12 && strings.HasPrefix(c.ID, id)) {
			d, err := s.docker.Inspect(ctx, c.ID)
			if err != nil {
				return ContainerDetail{}, err
			}
			return ContainerDetail{
				ContainerView: c, Env: maskEnv(d.Config.Env),
				ConfiguredDNS: append([]string{}, d.HostConfig.DNS...),
			}, nil
		}
	}
	return ContainerDetail{}, fail(ErrNotFound, "容器不存在")
}

var secretEnv = regexp.MustCompile(`(?i)(pass|secret|token|key|pwd|auth|credential|dsn|private|cookie|session)`)

// maskEnv 只露出变量名和不敏感的值：容器环境变量常含数据库密码、API 密钥，面板不应显示。
func maskEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if ok && secretEnv.MatchString(k) && v != "" {
			v = "******"
		}
		if ok {
			out = append(out, k+"="+v)
		} else {
			out = append(out, k)
		}
	}
	return out
}

// Restart 重启容器（用户显式请求）。与 DNS 注入重建按容器互斥：重建期间容器改名 / 停机，
// 并发重启可能按旧引用把已停的旧容器重新拉起，与域名新容器争用端口和静态地址。
func (s *Service) Restart(ctx context.Context, id string) error {
	if err := s.Supported(); err != nil {
		return err
	}
	d, unlock, err := s.resolveLocked(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	id = d.ID
	if err := s.docker.Restart(ctx, id); err != nil {
		if errors.Is(err, docker.ErrNotFound) {
			return fail(ErrNotFound, "容器不存在")
		}
		return fail(ErrDocker, "重启容器失败（%s）：%s", "docker-restart", s.dockerReason(err))
	}
	s.logf("已重启容器 %s", id)
	s.publish(map[string]any{"container": id, "restarted": true})
	return nil
}

// Routes 返回生成配置需要的“容器 → 出站”路由（只含已加入、指定了出站的容器）。
func (s *Service) Routes(ctx context.Context) ([]Route, error) {
	st, err := s.db()
	if err != nil {
		return nil, err
	}
	list, err := st.ListContainerPolicies(ctx)
	if err != nil {
		return nil, err
	}
	out := []Route{}
	for _, p := range list {
		if p.Proxied && p.IP != "" && p.Outbound != "" && p.Outbound != "rule" {
			out = append(out, Route{Name: p.Name, IP: p.IP, Outbound: p.Outbound})
		}
	}
	return out, nil
}

type Route struct {
	Name     string
	IP       string
	Outbound string
}
