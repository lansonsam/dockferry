package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/platform/netfilter"
	"dockferry.local/core/internal/store"
)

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
	s.networkMu.Lock()
	defer s.networkMu.Unlock()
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
	s.networkMu.Lock()
	defer s.networkMu.Unlock()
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
