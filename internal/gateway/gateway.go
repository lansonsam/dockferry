// Package gateway 编排 M3 容器分流：受管代理网络（dockferry-net）、透明代理规则、
// 容器加入 / 移出、自动加入、启动时的对账，以及来源 IP → 容器名的查询。
//
// 它不是接口模块：api/containers、api/network、api/setup 通过各自的窄接口使用它，
// 由 internal/app 注入（模块之间不互相 import）。
//
// 立即生效的操作（创建网络、加入 / 移出容器）只在 Docker 侧实际状态核对通过后才报成功；
// 容器“走指定出站”写进 sing-box 配置（按来源 IP 的路由规则），记草稿，由用户应用。
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/platform/netfilter"
	"dockferry.local/core/internal/store"
)

// 错误分类：API 模块按它们映射 HTTP 状态。
var (
	ErrUnsupported = errors.New("gateway unsupported") // 非 Linux / 没有 Docker socket
	ErrInvalid     = errors.New("invalid input")
	ErrConflict    = errors.New("conflict")
	ErrNotFound    = errors.New("not found")
)

// Error 带面向用户的中文说明。
type Error struct {
	Kind error
	Msg  string
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Kind }

func fail(kind error, format string, args ...any) error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}

// Store 是本服务需要的持久化能力（internal/store 实现）。
type Store interface {
	GetSettings(ctx context.Context, key string) ([]byte, error)
	PutSetting(ctx context.Context, key string, value []byte) error
	ListContainerPolicies(ctx context.Context) ([]store.ContainerPolicy, error)
	GetContainerPolicy(ctx context.Context, name string) (store.ContainerPolicy, error)
	SaveContainerPolicy(ctx context.Context, p store.ContainerPolicy, summary string) (int64, error)
	ListGroups(ctx context.Context) ([]store.Group, error)
}

// Kernel 提供正在运行的内核实际监听的 tproxy 端口。
type Kernel interface {
	TProxyPort() int
}

type Events interface {
	Publish(topic string, payload any)
	Subscribe(topics ...string) (<-chan eventbus.Event, func())
}

type Logger interface {
	Info(source, message string)
}

// Options 是部署相关参数。
type Options struct {
	DNSPort int  // core DNS 前端端口，用于劫持受管网络的 53 端口；0 = 不劫持
	Linux   bool // 测试可强制为 true；默认 runtime.GOOS == "linux"
}

type Service struct {
	docker *docker.Client
	nf     *netfilter.Manager
	store  func() (Store, error) // 数据库可能尚未初始化
	kernel Kernel
	events Events
	log    Logger
	opts   Options

	mu     sync.Mutex // 串行化改变网络 / 成员关系的操作
	ipMu   sync.Mutex
	ipName map[string]string
	ipAt   time.Time
}

func New(d *docker.Client, nf *netfilter.Manager, st func() (Store, error), k Kernel, ev Events, log Logger, opts Options) *Service {
	if !opts.Linux {
		opts.Linux = runtime.GOOS == "linux"
	}
	return &Service{docker: d, nf: nf, store: st, kernel: k, events: ev, log: log, opts: opts}
}

// Supported 判断当前环境能不能做容器分流；不能时返回原因。
func (s *Service) Supported() error {
	if !s.opts.Linux {
		return fail(ErrUnsupported, "容器分流只支持 Linux 部署（当前系统 %s）", runtime.GOOS)
	}
	if s.docker == nil || !s.docker.Available() {
		sock := ""
		if s.docker != nil {
			sock = s.docker.Socket()
		}
		return fail(ErrUnsupported, "找不到 Docker socket（%s），请把 /var/run/docker.sock 挂载进容器", sock)
	}
	return nil
}

func (s *Service) logf(format string, args ...any) {
	if s.log != nil {
		s.log.Info("core", fmt.Sprintf(format, args...))
	}
}

func (s *Service) publish(payload any) {
	if s.events != nil {
		s.events.Publish(eventbus.ContainerChanged, payload)
	}
}

// —— 网络设置（settings key "network"，立即生效，不进草稿）——

type NetworkConfig struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Subnet     string `json:"subnet"`
	Gateway    string `json:"gateway"`
	GwPriority int    `json:"gwPriority"`
	IPv6       bool   `json:"ipv6"`
	Bridge     string `json:"bridge"`
}

func DefaultNetwork() NetworkConfig {
	return NetworkConfig{Name: "dockferry-net", Driver: "bridge", Subnet: "172.30.0.0/24", Gateway: "172.30.0.1", GwPriority: 100, Bridge: "df0"}
}

func (s *Service) db() (Store, error) {
	st, err := s.store()
	if err != nil {
		return nil, fail(ErrUnsupported, "面板尚未完成初始化")
	}
	return st, nil
}

func (s *Service) networkConfig(ctx context.Context) (NetworkConfig, error) {
	cfg := DefaultNetwork()
	st, err := s.db()
	if err != nil {
		return cfg, err
	}
	raw, err := st.GetSettings(ctx, "network")
	if errors.Is(err, store.ErrSettingsMissing) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return DefaultNetwork(), fmt.Errorf("网络设置已损坏: %w", err)
	}
	if cfg.Bridge == "" {
		cfg.Bridge = "df0"
	}
	return cfg, nil
}

// NetworkView 对应前端 networkSchema。
type NetworkView struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"` // ok / missing / drift
	Driver     string     `json:"driver"`
	Subnet     string     `json:"subnet"`
	Gateway    string     `json:"gateway"`
	GwPriority int        `json:"gwPriority"`
	IPv6       bool       `json:"ipv6"`
	Drift      []string   `json:"drift"`
	Nftables   []NftCheck `json:"nftables"`
	Members    int        `json:"members"`
	CheckedAt  string     `json:"checkedAt"`
}

type NftCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func (s *Service) spec(cfg NetworkConfig) netfilter.Spec {
	port := 0
	if s.kernel != nil {
		port = s.kernel.TProxyPort()
	}
	return netfilter.Spec{Bridge: cfg.Bridge, TProxyPort: port, DNSPort: s.opts.DNSPort}
}

// Network 读取受管网络和透明代理规则的实际状态。
func (s *Service) Network(ctx context.Context) (NetworkView, error) {
	if err := s.Supported(); err != nil {
		return NetworkView{}, err
	}
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return NetworkView{}, err
	}
	v := NetworkView{
		Name: cfg.Name, Status: "ok", Driver: cfg.Driver, Subnet: cfg.Subnet, Gateway: cfg.Gateway,
		GwPriority: cfg.GwPriority, IPv6: cfg.IPv6, Drift: []string{}, Nftables: []NftCheck{},
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}
	n, err := s.docker.Network(ctx, cfg.Name)
	switch {
	case errors.Is(err, docker.ErrNotFound):
		v.Status = "missing"
	case err != nil:
		return NetworkView{}, err
	default:
		v.Members = len(n.Containers)
		v.Drift = networkDrift(cfg, n)
	}
	sp := s.spec(cfg)
	if sp.TProxyPort == 0 {
		v.Nftables = append(v.Nftables, NftCheck{"TPROXY 端口", false, "内核没有活跃配置或配置里没有 tproxy 入站：请先应用一次配置"})
	} else {
		for _, c := range s.nf.Status(ctx, sp) {
			v.Nftables = append(v.Nftables, NftCheck{c.Name, c.OK, c.Detail})
		}
	}
	if v.Status == "ok" {
		bad := len(v.Drift) > 0
		for _, c := range v.Nftables {
			bad = bad || !c.OK
		}
		if bad {
			v.Status = "drift"
		}
	}
	return v, nil
}

func networkDrift(cfg NetworkConfig, n docker.Network) []string {
	d := []string{}
	if !n.Managed() {
		d = append(d, "同名网络不是 DockFerry 创建的（缺少 dockferry.managed 标签），不会修改它")
	}
	if n.Driver != cfg.Driver {
		d = append(d, fmt.Sprintf("驱动是 %s，期望 %s", n.Driver, cfg.Driver))
	}
	if len(n.IPAM.Config) == 0 {
		d = append(d, "网络没有 IPv4 地址段")
	} else {
		if n.IPAM.Config[0].Subnet != cfg.Subnet {
			d = append(d, fmt.Sprintf("子网是 %s，期望 %s", n.IPAM.Config[0].Subnet, cfg.Subnet))
		}
		if n.IPAM.Config[0].Gateway != cfg.Gateway {
			d = append(d, fmt.Sprintf("网关是 %s，期望 %s", n.IPAM.Config[0].Gateway, cfg.Gateway))
		}
	}
	if br := n.Options["com.docker.network.bridge.name"]; br != cfg.Bridge {
		d = append(d, fmt.Sprintf("宿主机网桥是 %q，期望 %q（透明代理规则按网桥名匹配）", br, cfg.Bridge))
	}
	if n.EnableIPv6 {
		d = append(d, "网络启用了 IPv6；初版透明代理只接管 IPv4，IPv6 流量会绕过代理")
	}
	return d
}

// NetworkInput 对应前端 networkInputSchema（+ setup 里的 name）。
type NetworkInput struct {
	Name       string
	Driver     string
	Subnet     string
	Gateway    string
	GwPriority int
	IPv6       bool
}

func (s *Service) validateNetwork(ctx context.Context, cfg NetworkConfig) error {
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`).MatchString(cfg.Name) {
		return fail(ErrInvalid, "网络名只能包含字母、数字、. _ -")
	}
	if cfg.Driver != "bridge" {
		return fail(ErrInvalid, "目前只支持 bridge 驱动（macvlan 下宿主机收不到容器流量，透明代理无法接管）")
	}
	if cfg.IPv6 {
		return fail(ErrInvalid, "初版不为代理网络启用 IPv6（透明代理只接管 IPv4，启用后 IPv6 流量会绕过代理）")
	}
	p, err := netfilter.ValidPrefix(cfg.Subnet)
	if err != nil {
		return fail(ErrInvalid, "%s", err.Error())
	}
	gw, err := netip.ParseAddr(cfg.Gateway)
	if err != nil || !p.Contains(gw) || gw == p.Addr() || gw == lastAddr(p) {
		return fail(ErrInvalid, "网关必须是子网 %s 内的可用地址", p)
	}
	if cfg.GwPriority < 1 || cfg.GwPriority > 1000 {
		return fail(ErrInvalid, "网关优先级需在 1–1000 之间")
	}
	// 子网不能和其他 Docker 网络重叠
	nets, err := s.docker.Networks(ctx)
	if err != nil {
		return err
	}
	for _, n := range nets {
		if n.Name == cfg.Name {
			continue
		}
		for _, c := range n.IPAM.Config {
			if q, err := netip.ParsePrefix(c.Subnet); err == nil && q.Overlaps(p) {
				return fail(ErrConflict, "子网 %s 与已有网络 %s（%s）重叠", p, n.Name, c.Subnet)
			}
		}
	}
	return nil
}

func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Addr().As4()
	host := uint32(1)<<(32-p.Bits()) - 1
	v := (uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])) | host
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// UpdateNetwork 保存网络参数，并让 Docker 侧与之一致：不存在就创建；
// 子网 / 网关变了且网络里没有容器就重建，有容器则拒绝（不会把用户容器踢下线）。
func (s *Service) UpdateNetwork(ctx context.Context, in NetworkInput) (NetworkView, error) {
	if err := s.Supported(); err != nil {
		return NetworkView{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.networkConfig(ctx)
	if err != nil {
		return NetworkView{}, err
	}
	cfg := cur
	if in.Name != "" {
		cfg.Name = in.Name
	}
	cfg.Driver, cfg.Subnet, cfg.Gateway, cfg.GwPriority, cfg.IPv6 = in.Driver, in.Subnet, in.Gateway, in.GwPriority, in.IPv6
	if p, err := netip.ParsePrefix(cfg.Subnet); err == nil {
		cfg.Subnet = p.Masked().String()
	}
	if err := s.validateNetwork(ctx, cfg); err != nil {
		return NetworkView{}, err
	}
	if cfg.Name != cur.Name {
		// 改名：旧的受管网络还有容器时拒绝，避免出现两个代理网络
		if n, err := s.docker.Network(ctx, cur.Name); err == nil && n.Managed() && len(n.Containers) > 0 {
			return NetworkView{}, fail(ErrConflict, "旧网络 %s 里还有 %d 个容器，先把它们移出代理网络再改名", cur.Name, len(n.Containers))
		}
	}
	if err := s.ensureDockerNetwork(ctx, cfg); err != nil {
		return NetworkView{}, err
	}
	if cfg.Name != cur.Name {
		if n, err := s.docker.Network(ctx, cur.Name); err == nil && n.Managed() && len(n.Containers) == 0 {
			_ = s.docker.RemoveNetwork(ctx, cur.Name)
		}
	}
	st, err := s.db()
	if err != nil {
		return NetworkView{}, err
	}
	raw, _ := json.Marshal(cfg)
	if err := st.PutSetting(ctx, "network", raw); err != nil {
		return NetworkView{}, fmt.Errorf("保存网络设置失败: %w", err)
	}
	if err := s.applyRules(ctx, cfg); err != nil {
		s.logf("代理网络 %s 已就绪，但透明代理规则未下发：%s", cfg.Name, err.Error())
	}
	s.logf("代理网络 %s（%s，网关 %s）已就绪", cfg.Name, cfg.Subnet, cfg.Gateway)
	s.publish(map[string]any{"network": cfg.Name})
	return s.Network(ctx)
}

// ensureDockerNetwork 让 Docker 里存在与 cfg 一致的受管网络。
func (s *Service) ensureDockerNetwork(ctx context.Context, cfg NetworkConfig) error {
	n, err := s.docker.Network(ctx, cfg.Name)
	if errors.Is(err, docker.ErrNotFound) {
		_, err := s.docker.CreateNetwork(ctx, docker.NetworkSpec{Name: cfg.Name, Bridge: cfg.Bridge, Subnet: cfg.Subnet, Gateway: cfg.Gateway})
		if err != nil {
			return fmt.Errorf("创建网络失败: %w", err)
		}
		n, err = s.docker.Network(ctx, cfg.Name)
		if err != nil {
			return fmt.Errorf("创建后读取网络失败: %w", err)
		}
		if d := networkDrift(cfg, n); len(d) > 0 {
			return fmt.Errorf("网络已创建但与设置不一致：%s", strings.Join(d, "；"))
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !n.Managed() {
		return fail(ErrConflict, "已存在同名网络 %s，但不是 DockFerry 创建的；请换一个网络名", cfg.Name)
	}
	if len(networkDrift(cfg, n)) == 0 {
		return nil
	}
	if len(n.Containers) > 0 {
		return fail(ErrConflict, "网络 %s 里还有 %d 个容器，先把它们移出代理网络再修改子网 / 网关", cfg.Name, len(n.Containers))
	}
	if err := s.docker.RemoveNetwork(ctx, cfg.Name); err != nil {
		return fmt.Errorf("删除旧网络失败: %w", err)
	}
	return s.ensureDockerNetwork(ctx, cfg)
}

var errNoTProxy = errors.New("内核没有活跃配置或配置里没有 tproxy 入站，请先应用一次配置")

func (s *Service) applyRules(ctx context.Context, cfg NetworkConfig) error {
	sp := s.spec(cfg)
	if sp.TProxyPort == 0 {
		return errNoTProxy
	}
	return s.nf.Apply(ctx, sp)
}

// Repair 修复：网络缺失则创建、无成员的漂移网络重建、重新下发透明代理规则、
// 把应在网络里却不在的容器重新接入（容器被 compose 重建时会发生）。
func (s *Service) Repair(ctx context.Context) (NetworkView, error) {
	if err := s.Supported(); err != nil {
		return NetworkView{}, err
	}
	s.mu.Lock()
	cfg, err := s.networkConfig(ctx)
	if err == nil {
		err = s.ensureDockerNetwork(ctx, cfg)
	}
	if err == nil {
		if rerr := s.applyRules(ctx, cfg); rerr != nil {
			err = fail(ErrConflict, "网络已就绪，但透明代理规则下发失败：%s", rerr.Error())
		}
	}
	if err == nil {
		s.reconcileLocked(ctx, cfg)
	}
	s.mu.Unlock()
	if err != nil {
		return NetworkView{}, err
	}
	s.logf("代理网络 %s 已修复", cfg.Name)
	return s.Network(ctx)
}

// reconcileLocked 把策略里已加入、但当前不在网络里的容器按固定地址重新接入。
func (s *Service) reconcileLocked(ctx context.Context, cfg NetworkConfig) {
	st, err := s.db()
	if err != nil {
		return
	}
	pols, err := st.ListContainerPolicies(ctx)
	if err != nil {
		return
	}
	list, err := s.docker.Containers(ctx)
	if err != nil {
		return
	}
	byName := map[string]docker.Container{}
	for _, c := range list {
		byName[c.Name()] = c
	}
	for _, p := range pols {
		c, ok := byName[p.Name]
		if !p.Proxied || !ok {
			continue
		}
		if _, in := c.NetworkSettings.Networks[cfg.Name]; in {
			continue
		}
		if err := s.docker.Connect(ctx, cfg.Name, c.ID, p.IP, cfg.GwPriority); err != nil {
			s.logf("重新接入容器 %s 失败：%s", p.Name, err.Error())
			continue
		}
		s.logf("容器 %s 已按固定地址 %s 重新接入代理网络", p.Name, p.IP)
		s.publish(map[string]any{"container": p.Name, "proxied": true})
	}
}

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

func (s *Service) validOutbound(ctx context.Context, outbound string) error {
	if outbound == "rule" || outbound == "direct" {
		return nil
	}
	st, err := s.db()
	if err != nil {
		return err
	}
	groups, err := st.ListGroups(ctx)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.Tag == outbound {
			return nil
		}
	}
	return fail(ErrInvalid, "出站「%s」不存在（可选：跟随规则、直连或已有策略组）", outbound)
}

// SetProxy 把容器加入或移出代理网络（立即生效），并记录它的出站。
// 返回草稿修订号：出站变化会改变生成的配置，需要应用（0 表示配置不变）。
func (s *Service) SetProxy(ctx context.Context, id string, enabled bool, outbound string) (ContainerView, int64, error) {
	if err := s.Supported(); err != nil {
		return ContainerView{}, 0, err
	}
	if outbound == "" {
		outbound = "rule"
	}
	if err := s.validOutbound(ctx, outbound); err != nil {
		return ContainerView{}, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return ContainerView{}, 0, err
	}
	d, err := s.docker.Inspect(ctx, id)
	if errors.Is(err, docker.ErrNotFound) {
		return ContainerView{}, 0, fail(ErrNotFound, "容器不存在")
	}
	if err != nil {
		return ContainerView{}, 0, err
	}
	mode := d.HostConfig.NetworkMode
	if enabled && (mode == "host" || strings.HasPrefix(mode, "container:") || mode == "none") {
		return ContainerView{}, 0, fail(ErrInvalid, "容器使用 %s 网络模式，不能加入代理网络", mode)
	}
	st, err := s.db()
	if err != nil {
		return ContainerView{}, 0, err
	}
	pol, err := st.GetContainerPolicy(ctx, d.Name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return ContainerView{}, 0, err
	}
	pol.Name = d.Name
	ep, connected := d.NetworkSettings.Networks[cfg.Name]
	if enabled {
		n, err := s.docker.Network(ctx, cfg.Name)
		if errors.Is(err, docker.ErrNotFound) {
			return ContainerView{}, 0, fail(ErrConflict, "代理网络 %s 不存在，请先在网络页创建或修复", cfg.Name)
		}
		if err != nil {
			return ContainerView{}, 0, err
		}
		if !n.Managed() {
			return ContainerView{}, 0, fail(ErrConflict, "网络 %s 不是 DockFerry 创建的", cfg.Name)
		}
		ip := ep.StaticIP()
		if !connected {
			if ip, err = s.allocate(ctx, cfg, n, pol); err != nil {
				return ContainerView{}, 0, err
			}
			if err := s.docker.Connect(ctx, cfg.Name, d.ID, ip, cfg.GwPriority); err != nil {
				return ContainerView{}, 0, fmt.Errorf("加入代理网络失败: %w", err)
			}
			// 核对实际状态再报成功
			chk, err := s.docker.Inspect(ctx, d.ID)
			got, ok := chk.NetworkSettings.Networks[cfg.Name]
			if err != nil || !ok || got.StaticIP() != ip {
				return ContainerView{}, 0, fmt.Errorf("加入代理网络后核对失败（期望地址 %s）", ip)
			}
		}
		pol.Proxied, pol.IP = true, ip
	} else {
		if connected {
			if err := s.docker.Disconnect(ctx, cfg.Name, d.ID); err != nil {
				return ContainerView{}, 0, fmt.Errorf("移出代理网络失败: %w", err)
			}
			chk, err := s.docker.Inspect(ctx, d.ID)
			if _, still := chk.NetworkSettings.Networks[cfg.Name]; err != nil || still {
				return ContainerView{}, 0, errors.New("移出代理网络后核对失败：容器仍在网络里")
			}
		}
		pol.Proxied = false // 保留 IP：再次加入时用回同一个地址
	}
	pol.Outbound = outbound
	verb := "加入"
	if !enabled {
		verb = "移出"
	}
	rev, err := st.SaveContainerPolicy(ctx, pol, fmt.Sprintf("容器 %s %s代理网络，出站 %s", d.Name, verb, outboundLabel(outbound)))
	if err != nil {
		return ContainerView{}, 0, fmt.Errorf("容器已%s代理网络，但保存策略失败: %w", verb, err)
	}
	if rev > 0 && s.events != nil {
		s.events.Publish(eventbus.DraftChanged, map[string]any{"revision": rev})
	}
	s.logf("容器 %s 已%s代理网络（%s）", d.Name, verb, outboundLabel(outbound))
	s.publish(map[string]any{"container": d.Name, "proxied": enabled})
	s.invalidateIPs()
	list, err := s.Containers(ctx)
	if err != nil {
		return ContainerView{}, rev, err
	}
	for _, c := range list {
		if c.ID == d.ID {
			return c, rev, nil
		}
	}
	return ContainerView{}, rev, fail(ErrNotFound, "容器不存在")
}

func outboundLabel(o string) string {
	switch o {
	case "rule":
		return "跟随规则"
	case "direct":
		return "直连"
	}
	return o
}

// allocate 选一个固定地址：优先用策略里记过的（没被别的容器占用），否则取子网里最小的空闲地址。
// 所有策略里记过的地址都保留，保证容器重新加入时地址不变。
func (s *Service) allocate(ctx context.Context, cfg NetworkConfig, n docker.Network, pol store.ContainerPolicy) (string, error) {
	p, err := netip.ParsePrefix(cfg.Subnet)
	if err != nil {
		return "", err
	}
	used := map[netip.Addr]string{}
	if gw, err := netip.ParseAddr(cfg.Gateway); err == nil {
		used[gw] = "网关"
	}
	for _, c := range n.Containers {
		if a, err := netip.ParsePrefix(c.IPv4Address); err == nil {
			used[a.Addr()] = c.Name
		}
	}
	for name, other := range s.policies(ctx) {
		if a, err := netip.ParseAddr(other.IP); err == nil && name != pol.Name {
			if _, taken := used[a]; !taken {
				used[a] = name
			}
		}
	}
	if a, err := netip.ParseAddr(pol.IP); err == nil && p.Contains(a) {
		if owner, taken := used[a]; !taken {
			return a.String(), nil
		} else if owner == pol.Name {
			return a.String(), nil
		}
	}
	last := lastAddr(p)
	for a := p.Addr().Next(); a.IsValid() && a.Less(last); a = a.Next() {
		if _, taken := used[a]; !taken {
			return a.String(), nil
		}
	}
	return "", fail(ErrConflict, "代理网络 %s 的地址已用完", cfg.Subnet)
}

// Restart 重启容器（用户显式请求）。
func (s *Service) Restart(ctx context.Context, id string) error {
	if err := s.Supported(); err != nil {
		return err
	}
	if err := s.docker.Restart(ctx, id); err != nil {
		if errors.Is(err, docker.ErrNotFound) {
			return fail(ErrNotFound, "容器不存在")
		}
		return err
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

// —— 自动加入（settings key "autojoin"）——

type AutoJoin struct {
	Enabled         bool   `json:"enabled"`
	LabelSelector   string `json:"labelSelector"`
	NameRegex       string `json:"nameRegex"`
	DefaultOutbound string `json:"defaultOutbound"`
	RestartOnJoin   bool   `json:"restartOnJoin"`
}

func DefaultAutoJoin() AutoJoin {
	return AutoJoin{LabelSelector: "dockferry.proxy=true", DefaultOutbound: "rule"}
}

func (s *Service) AutoJoin(ctx context.Context) (AutoJoin, error) {
	a := DefaultAutoJoin()
	st, err := s.db()
	if err != nil {
		return a, err
	}
	raw, err := st.GetSettings(ctx, "autojoin")
	if errors.Is(err, store.ErrSettingsMissing) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return DefaultAutoJoin(), fmt.Errorf("自动加入设置已损坏: %w", err)
	}
	return a, nil
}

func (s *Service) SetAutoJoin(ctx context.Context, a AutoJoin) (AutoJoin, error) {
	if a.NameRegex != "" {
		if _, err := regexp.Compile(a.NameRegex); err != nil {
			return AutoJoin{}, fail(ErrInvalid, "名称正则不合法：%s", err.Error())
		}
	}
	if _, err := parseSelector(a.LabelSelector); err != nil {
		return AutoJoin{}, err
	}
	if a.Enabled && a.LabelSelector == "" && a.NameRegex == "" {
		return AutoJoin{}, fail(ErrInvalid, "开启自动加入时至少填写标签选择器或名称正则（否则所有新容器都会被加入）")
	}
	if a.DefaultOutbound == "" {
		a.DefaultOutbound = "rule"
	}
	if err := s.validOutbound(ctx, a.DefaultOutbound); err != nil {
		return AutoJoin{}, err
	}
	st, err := s.db()
	if err != nil {
		return AutoJoin{}, err
	}
	raw, _ := json.Marshal(a)
	if err := st.PutSetting(ctx, "autojoin", raw); err != nil {
		return AutoJoin{}, err
	}
	return a, nil
}

// parseSelector 解析 "k=v,k2" 形式的标签选择器（全部满足才算匹配）。
func parseSelector(sel string) (map[string]*string, error) {
	out := map[string]*string{}
	for _, part := range strings.Split(sel, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, has := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			return nil, fail(ErrInvalid, "标签选择器格式为 key=value，多个用逗号分隔")
		}
		if has {
			v = strings.TrimSpace(v)
			out[k] = &v
		} else {
			out[k] = nil
		}
	}
	return out, nil
}

// Matches 判断容器是否命中自动加入条件（标签和名称正则同时填写时两者都要满足）。
func (a AutoJoin) Matches(name string, labels map[string]string) bool {
	if !a.Enabled {
		return false
	}
	sel, err := parseSelector(a.LabelSelector)
	if err != nil || (len(sel) == 0 && a.NameRegex == "") {
		return false
	}
	for k, want := range sel {
		got, ok := labels[k]
		if !ok || (want != nil && got != *want) {
			return false
		}
	}
	if a.NameRegex != "" {
		re, err := regexp.Compile(a.NameRegex)
		if err != nil || !re.MatchString(name) {
			return false
		}
	}
	return true
}

// —— 后台：启动对账 + 事件订阅 ——

// Run 在后台运行直到 ctx 结束：启动时下发规则并对账，之后跟随 Docker 事件
// （容器启动时重新接入 / 自动加入）和配置应用事件（tproxy 端口可能变了，重新下发规则）。
func (s *Service) Run(ctx context.Context) {
	if s.Supported() != nil {
		return
	}
	s.startup(ctx)
	var applied <-chan eventbus.Event
	if s.events != nil {
		ch, cancel := s.events.Subscribe(eventbus.ConfigApplied)
		defer cancel()
		applied = ch
	}
	dockerEvents := make(chan docker.Event, 64)
	// Run 返回时 Docker 事件流也必须已关闭，避免 App 释放资源后还有重连任务。
	var stream sync.WaitGroup
	defer stream.Wait()
	stream.Go(func() {
		for ctx.Err() == nil {
			err := s.docker.Events(ctx, func(e docker.Event) {
				select {
				case dockerEvents <- e:
				default: // 处理不过来时丢弃；下一次列表 / 对账会补上
				}
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				s.logf("Docker 事件流断开（%s），5 秒后重连", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	})
	for {
		select {
		case <-ctx.Done():
			return
		case <-applied:
			s.reapply(ctx)
		case e := <-dockerEvents:
			s.invalidateIPs()
			if e.Action == "start" {
				s.onStart(ctx, e.Actor.ID, e.Actor.Attributes["name"], e.Actor.Attributes)
			}
		}
	}
}

func (s *Service) startup(ctx context.Context) {
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return
	}
	if _, err := s.docker.Network(ctx, cfg.Name); err != nil {
		return // 还没创建网络：等用户在向导 / 网络页创建
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.applyRules(ctx, cfg); err != nil {
		s.logf("启动时下发透明代理规则失败：%s", err.Error())
	} else {
		s.logf("透明代理规则已下发（网桥 %s）", cfg.Bridge)
	}
	s.reconcileLocked(ctx, cfg)
}

func (s *Service) reapply(ctx context.Context) {
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return
	}
	if _, err := s.docker.Network(ctx, cfg.Name); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.applyRules(ctx, cfg); err != nil {
		s.logf("配置应用后重新下发透明代理规则失败：%s", err.Error())
	}
}

func (s *Service) onStart(ctx context.Context, id, name string, attrs map[string]string) {
	if name == "" {
		return
	}
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return
	}
	st, err := s.db()
	if err != nil {
		return
	}
	pol, err := st.GetContainerPolicy(ctx, name)
	if err == nil {
		if pol.Proxied { // 被重建的容器：按固定地址接回
			s.mu.Lock()
			s.reconcileLocked(ctx, cfg)
			s.mu.Unlock()
		}
		return // 用户显式移出过的容器不自动加回
	}
	a, err := s.AutoJoin(ctx)
	if err != nil || !a.Matches(name, attrs) {
		return
	}
	if _, _, err := s.SetProxy(ctx, id, true, a.DefaultOutbound); err != nil {
		s.logf("自动加入容器 %s 失败：%s", name, err.Error())
		return
	}
	s.logf("容器 %s 命中自动加入规则，已加入代理网络", name)
	if a.RestartOnJoin {
		if err := s.Restart(ctx, id); err != nil {
			s.logf("自动加入后重启容器 %s 失败：%s", name, err.Error())
		}
	}
}

// —— 来源 IP → 容器名（DNS 查询日志、连接列表、流量归档用）——

func (s *Service) rememberIPs(list []ContainerView) {
	m := map[string]string{}
	for _, c := range list {
		for _, n := range c.Networks {
			if n.IP != "" {
				m[n.IP] = c.Name
			}
		}
	}
	s.ipMu.Lock()
	s.ipName, s.ipAt = m, time.Now()
	s.ipMu.Unlock()
}

func (s *Service) invalidateIPs() {
	s.ipMu.Lock()
	s.ipAt = time.Time{}
	s.ipMu.Unlock()
}

// NameByIP 把来源 IP 映射为容器名；缓存 15 秒，Docker 事件到来时失效。
func (s *Service) NameByIP(ip string) (string, bool) {
	if s.Supported() != nil {
		return "", false
	}
	s.ipMu.Lock()
	fresh := time.Since(s.ipAt) < 15*time.Second
	name, ok := s.ipName[ip]
	s.ipMu.Unlock()
	if fresh {
		return name, ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.Containers(ctx); err != nil {
		// Docker 不可用：沿用旧映射并推迟重试，避免采集器每条连接都去等 3 秒超时。
		s.ipMu.Lock()
		s.ipAt = time.Now()
		name, ok = s.ipName[ip]
		s.ipMu.Unlock()
		return name, ok
	}
	s.ipMu.Lock()
	defer s.ipMu.Unlock()
	name, ok = s.ipName[ip]
	return name, ok
}

// —— 环境检查（setup/check）——

type EnvCheck struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Status string  `json:"status"` // pass / warn / fail
	Detail string  `json:"detail"`
	Fix    *string `json:"fix"`
}

func strp(s string) *string { return &s }

// Check 逐项检查容器分流需要的环境。每项都实际探测，不凭配置猜。
func (s *Service) Check(ctx context.Context, kernelAvailable bool, kernelVersion string) []EnvCheck {
	out := []EnvCheck{}
	add := func(id, name, status, detail string, fix *string) {
		out = append(out, EnvCheck{ID: id, Name: name, Status: status, Detail: detail, Fix: fix})
	}
	if !s.opts.Linux {
		add("os", "操作系统", "fail", "容器分流只支持 Linux（当前 "+runtime.GOOS+"）", strp("在 Linux 主机上用 Docker 部署 DockFerry"))
		return out
	}
	add("os", "操作系统", "pass", "Linux", nil)
	// Docker
	if s.docker == nil || !s.docker.Available() {
		add("docker", "Docker socket", "fail", "找不到 Docker socket", strp("挂载 /var/run/docker.sock:/var/run/docker.sock"))
	} else if v, err := s.docker.Version(ctx); err != nil {
		add("docker", "Docker socket", "fail", "无法连接 Docker："+err.Error(), strp("检查 socket 权限（容器内需要 root 或 docker 组）"))
	} else {
		major, _ := strconv.Atoi(strings.SplitN(v.Version, ".", 2)[0])
		if major < 28 {
			add("docker", "Docker 版本", "fail", "Docker "+v.Version+"：需要 28 及以上（加入网络时用 gw-priority 切换默认路由）", strp("升级 Docker Engine"))
		} else {
			add("docker", "Docker 版本", "pass", "Docker "+v.Version+"（API "+v.APIVersion+"）", nil)
		}
	}
	// nftables + TPROXY：用 nft -c（只做内核校验，不改任何东西）验证 tproxy 表达式可用
	probe, _ := netfilter.Ruleset(netfilter.Spec{Bridge: "df-probe", TProxyPort: 1, DNSPort: 1})
	if out2, err := s.nf.CheckScript(ctx, probe); err != nil {
		add("nftables", "nftables / TPROXY", "fail", "内核校验失败："+firstLine(err.Error()+out2), strp("需要 nftables 和内核模块 nft_tproxy、nf_tproxy_ipv4（容器需 cap_add: NET_ADMIN）"))
	} else {
		add("nftables", "nftables / TPROXY", "pass", "nft 可用，内核支持 TPROXY", nil)
	}
	// sing-box
	if kernelAvailable {
		add("singbox", "sing-box 内核", "pass", "sing-box "+kernelVersion, nil)
	} else {
		add("singbox", "sing-box 内核", "fail", "找不到 sing-box", strp("镜像里应自带 sing-box；或设置 DOCKFERRY_SINGBOX"))
	}
	// 转发
	if fwd, err := s.nf.Sysctl(ctx, "net.ipv4.ip_forward"); err != nil || fwd != "1" {
		add("forward", "IPv4 转发", "fail", "net.ipv4.ip_forward 不是 1", strp("sysctl -w net.ipv4.ip_forward=1（Docker 通常已开启）"))
	} else {
		add("forward", "IPv4 转发", "pass", "已开启", nil)
	}
	// Tailscale：只检测并说明不冲突，不改动
	if rules, err := s.nf.Rules(ctx); err == nil && strings.Contains(rules, "lookup 52") {
		add("tailscale", "Tailscale", "pass", fmt.Sprintf("检测到 Tailscale（规则 5210–5270 / 表 52）；DockFerry 使用优先级 %d / 表 %d，不会改动 Tailscale 的规则", netfilter.RulePriority, netfilter.RouteTable), nil)
	} else {
		add("tailscale", "Tailscale", "pass", "未检测到 Tailscale", nil)
	}
	// 子网
	if cfg, err := s.networkConfig(ctx); err == nil && s.docker != nil && s.docker.Available() {
		if err := s.validateNetwork(ctx, cfg); err != nil {
			if n, nerr := s.docker.Network(ctx, cfg.Name); nerr == nil && n.Managed() {
				add("subnet", "代理网络子网", "pass", "代理网络 "+cfg.Name+" 已存在（"+cfg.Subnet+"）", nil)
			} else {
				add("subnet", "代理网络子网", "warn", err.Error(), strp("在向导里换一个不冲突的子网"))
			}
		} else {
			add("subnet", "代理网络子网", "pass", cfg.Subnet+" 可用", nil)
		}
	}
	return out
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
