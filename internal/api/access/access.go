// Package access：访问控制：只允许指定网段访问面板，以及登录失败限流次数。
//
// 阶段：M6。
// 依赖：Store（settings 表 key=access，运维设置，不进草稿）、Limiter（session 的登录限流）、
// 启动配置里的受信代理网段
// 事件：无
//
// 生效位置：app 用 httpx.ClientGate 包住整个 handler，除 /healthz 外的所有请求都先过 AllowClient。
//
// 客户端地址：默认只看 TCP 对端（r.RemoteAddr），不信任 X-Forwarded-For——任何人都能伪造它。
// 面板经 Next 同源转发时对端是 Next 服务器（通常是 127.0.0.1 或容器网段），
// 这时要在启动配置 trusted_proxies 里登记 Next 的地址：只有对端在受信网段内才读
// X-Forwarded-For，并从右往左跳过受信代理，取第一个不受信的地址作为客户端。
// 没登记时规则就按 Next 的地址判断；保存时的防自锁检查会拒绝会把当前请求挡在外面的规则，
// 并提示配置受信代理，所以不会因为转发而把管理员锁在外面。
package access

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力，由 internal/store 实现。
type Store interface {
	GetSettings(ctx context.Context, key string) ([]byte, error)
	PutSettings(ctx context.Context, key string, value []byte) error
}

// Limiter 是登录限流（session.Store 实现）。
type Limiter interface{ SetLoginRateLimit(n int) }

const (
	key         = "access"
	maxCIDRs    = 64
	defaultRate = 5
)

// Config 是 accessControlSchema 的形状。
type Config struct {
	Enabled        bool     `json:"enabled"`
	CIDRs          []string `json:"cidrs"`
	LoginRateLimit int      `json:"loginRateLimit"`
}

type Module struct {
	store   Store
	limiter Limiter
	trusted []netip.Prefix

	mu       sync.Mutex
	loaded   bool
	cfg      Config
	prefixes []netip.Prefix
}

func New(st Store, limiter Limiter, trustedProxies []netip.Prefix) *Module {
	return &Module{store: st, limiter: limiter, trusted: trustedProxies}
}

func (*Module) Name() string { return "access" }

func (m *Module) Mount(r *httpx.Router) {
	// 令牌不能改访问控制：否则泄露的令牌可以把管理员挡在外面或放开网段。
	r.SessionOnly("GET /api/v1/auth/access", m.get)
	r.SessionOnly("PUT /api/v1/auth/access", m.put)
}

// errNoDB 表示数据库还没有（未初始化），此时不可能存在访问规则。
var errNoDB = errors.New("no database")

// state 返回当前规则；首次调用时从库里读并缓存，同时把限流次数交给 session。
// 数据库未就绪时不缓存（初始化完成后可能接入一个已有规则的库）。
func (m *Module) state(ctx context.Context) (Config, []netip.Prefix, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loaded {
		return m.cfg, m.prefixes, nil
	}
	raw, err := m.store.GetSettings(ctx, key)
	cfg := Config{CIDRs: []string{}, LoginRateLimit: defaultRate}
	switch {
	case errors.Is(err, store.ErrUnavailable):
		return cfg, nil, errNoDB
	case errors.Is(err, store.ErrSettingsMissing):
	case err != nil:
		return cfg, nil, err
	default:
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, nil, errors.New("access settings corrupt")
		}
	}
	prefixes, err := parseCIDRs(cfg.CIDRs)
	if err != nil {
		// 库里的规则损坏：失败关闭，不静默当成“未启用”。
		return cfg, nil, err
	}
	m.set(cfg, prefixes)
	return cfg, prefixes, nil
}

// Caller holds m.mu.
func (m *Module) set(cfg Config, prefixes []netip.Prefix) {
	m.cfg, m.prefixes, m.loaded = cfg, prefixes, true
	if m.limiter != nil {
		m.limiter.SetLoginRateLimit(cfg.LoginRateLimit)
	}
}

// AllowClient 实现 httpx.ClientPolicy。
func (m *Module) AllowClient(r *http.Request) (bool, error) {
	cfg, prefixes, err := m.state(r.Context())
	if errors.Is(err, errNoDB) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !cfg.Enabled {
		return true, nil
	}
	ip, ok := m.ClientIP(r)
	return ok && contains(prefixes, ip), nil
}

// ClientIP 按上面包注释的规则取客户端地址。ok=false 表示转发头格式不对，无法判断。
func (m *Module) ClientIP(r *http.Request) (netip.Addr, bool) {
	peer, ok := parseAddr(hostOf(r.RemoteAddr))
	if !ok {
		return netip.Addr{}, false
	}
	if !contains(m.trusted, peer) {
		return peer, true
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		ip, ok := parseAddr(strings.TrimSpace(hops[i]))
		if !ok {
			return netip.Addr{}, false
		}
		client = ip
		if !contains(m.trusted, ip) {
			break
		}
	}
	return client, true
}

func hostOf(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

func parseAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if i := strings.IndexByte(s, '%'); i >= 0 { // 去掉 IPv6 zone
		s = s[:i]
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func contains(prefixes []netip.Prefix, ip netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseCIDR 接受 CIDR 或单个地址（视为 /32、/128），返回规范化的网段。
func ParseCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.Masked(), nil
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	ip = ip.Unmap()
	return netip.PrefixFrom(ip, ip.BitLen()), nil
}

func parseCIDRs(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, err := ParseCIDR(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	cfg, _, err := m.state(r.Context())
	if !writeStateError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (m *Module) put(w http.ResponseWriter, r *http.Request) {
	if _, _, err := m.state(r.Context()); !writeStateError(w, err) {
		return
	}
	var in Config
	if !httpx.ReadJSON(w, r, &in) {
		return
	}
	if in.LoginRateLimit < 1 || in.LoginRateLimit > 100 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "登录失败限流必须在 1–100 次之间")
		return
	}
	if len(in.CIDRs) > maxCIDRs {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "网段最多 64 条")
		return
	}
	cidrs := []string{}
	prefixes := []netip.Prefix{}
	for _, s := range in.CIDRs {
		if strings.TrimSpace(s) == "" {
			continue
		}
		p, err := ParseCIDR(s)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "网段格式不正确："+truncate(s))
			return
		}
		if !containsPrefix(prefixes, p) {
			prefixes = append(prefixes, p)
			cidrs = append(cidrs, p.String())
		}
	}
	if in.Enabled && len(prefixes) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "启用访问限制时至少填写一个网段")
		return
	}
	// 防自锁：新规则必须仍允许当前这次请求的来源。
	if in.Enabled {
		ip, ok := m.ClientIP(r)
		if !ok || !contains(prefixes, ip) {
			addr := "未知"
			if ok {
				addr = ip.String()
			}
			httpx.WriteErrorDetails(w, http.StatusBadRequest, "ACCESS_SELF_LOCK",
				"保存后当前地址 "+addr+" 将无法访问面板，已拒绝保存。如果面板经 Next 或反向代理转发，请在启动配置 trusted_proxies 中登记代理地址",
				map[string]string{"clientIp": addr})
			return
		}
	}
	cfg := Config{Enabled: in.Enabled, CIDRs: cidrs, LoginRateLimit: in.LoginRateLimit}
	raw, _ := json.Marshal(cfg)
	if err := m.store.PutSettings(r.Context(), key, raw); err != nil {
		writeStateError(w, err)
		return
	}
	m.mu.Lock()
	m.set(cfg, prefixes)
	m.mu.Unlock()
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func containsPrefix(list []netip.Prefix, p netip.Prefix) bool {
	for _, q := range list {
		if q == p {
			return true
		}
	}
	return false
}

func truncate(s string) string {
	if r := []rune(s); len(r) > 64 {
		return string(r[:64]) + "…"
	}
	return s
}

func writeStateError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, errNoDB), errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "访问控制设置读写失败")
	}
	return false
}
