// Package settings：DNS 总配置（FakeIP、缓存策略、拦截方式等）、统计、缓存查看与清除。
//
// 阶段：M4。依赖：store（settings key=dns，草稿）、Front（core 内置 DNS 前端的统计和缓存）。
// 事件：改配置发布 config.draft.changed（应用后生效）；缓存清除立即生效。
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/netip"
	"sort"
	"strings"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/store"
)

// SettingsKey 是 settings 表里 DNS 配置的键。
const SettingsKey = "dns"

// Store 是本模块需要的持久化能力（与常规设置共用 settings 表）。
type Store interface {
	GetSettings(ctx context.Context, key string) ([]byte, error)
	UpdateSettings(ctx context.Context, key string, defaults []byte, summary string, merge func([]byte) ([]byte, error)) ([]byte, int64, error)
}

// Events 是事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

// Front 是 DNS 前端的运行时能力（platform/dnsfront.Server 实现）。
type Front interface {
	Stats() dnsfront.Stats
	Cache(q string) dnsfront.CacheView
	ClearCache(domain string) int
	ListenErr() error
}

type Module struct {
	store  Store
	events Events
	front  Front
}

func New(st Store, events Events, front Front) *Module {
	return &Module{store: st, events: events, front: front}
}

func (*Module) Name() string { return "dns.settings" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/dns/config", m.getConfig)
	r.Handle("PATCH /api/v1/dns/config", m.patchConfig)
	r.Handle("GET /api/v1/dns/stats", m.stats)
	r.Handle("GET /api/v1/dns/cache", m.cache)
	r.Handle("DELETE /api/v1/dns/cache", m.clearCache)
}

// Config 对应 web/schemas/dns.ts 的 dnsConfigSchema。
type Config struct {
	Strategy      string   `json:"strategy"`
	FinalServer   string   `json:"finalServer"`
	FakeIP        FakeIP   `json:"fakeip"`
	AntiPollution string   `json:"antiPollution"`
	ECS           ECS      `json:"ecs"`
	BlockMode     string   `json:"blockMode"`
	CustomBlock   []string `json:"customBlock"`
	CustomAllow   []string `json:"customAllow"`
	CacheEnabled  bool     `json:"cacheEnabled"`
	CacheSize     float64  `json:"cacheSize"`
}

type FakeIP struct {
	Enabled    bool     `json:"enabled"`
	Inet4Range string   `json:"inet4Range"`
	Inet6Range string   `json:"inet6Range"`
	Exclude    []string `json:"exclude"`
}

type ECS struct {
	Enabled bool   `json:"enabled"`
	Subnet  string `json:"subnet"`
}

// Defaults 是从未保存过时的 DNS 配置（与 dnsfront.DefaultSettings、config 生成器的默认值一致）。
func Defaults() Config {
	return Config{
		Strategy:      "prefer_ipv4",
		FakeIP:        FakeIP{Inet4Range: "198.18.0.0/15", Inet6Range: "fc00::/18", Exclude: []string{}},
		AntiPollution: "off", BlockMode: "nxdomain",
		CustomBlock: []string{}, CustomAllow: []string{},
		CacheEnabled: true, CacheSize: 4096,
	}
}

const maxCacheSize = 1_000_000

var labels = map[string]string{
	"strategy": "解析策略", "finalServer": "默认上游", "fakeip": "FakeIP", "antiPollution": "防污染策略",
	"ecs": "ECS", "blockMode": "拦截方式", "customBlock": "自定义黑名单", "customAllow": "自定义白名单",
	"cacheEnabled": "缓存", "cacheSize": "缓存大小",
}

func (c *Config) normalize() {
	for _, p := range []*[]string{&c.CustomBlock, &c.CustomAllow, &c.FakeIP.Exclude} {
		if *p == nil {
			*p = []string{}
		}
	}
}

func (c *Config) validate() error {
	switch c.Strategy {
	case "prefer_ipv4", "prefer_ipv6", "ipv4_only", "ipv6_only":
	default:
		return invalid("不支持的解析策略")
	}
	c.FinalServer = strings.TrimSpace(c.FinalServer)
	switch c.AntiPollution {
	case "off":
	case "foreign_first", "verify_cn_ip":
		// 没有能等价映射到 sing-box 1.14 的写法；存下来却不生效就是假成功，所以明确拒绝。
		return invalid("防污染策略暂未接入 sing-box，目前只能选择「关闭」；可以用分流规则把国内域名交给国内上游、默认上游选国外上游达到类似效果")
	default:
		return invalid("不支持的防污染策略")
	}
	if c.BlockMode != "nxdomain" && c.BlockMode != "zero_ip" {
		return invalid("拦截方式只能是 nxdomain 或 zero_ip")
	}
	if c.CacheSize != math.Trunc(c.CacheSize) || c.CacheSize < 0 || c.CacheSize > maxCacheSize {
		return invalid("缓存大小必须是 0–1000000 的整数")
	}
	p4, err := netip.ParsePrefix(strings.TrimSpace(c.FakeIP.Inet4Range))
	if err != nil || !p4.Addr().Is4() || p4.Bits() > 30 {
		return invalid("FakeIP IPv4 网段不正确（例如 198.18.0.0/15）")
	}
	p6, err := netip.ParsePrefix(strings.TrimSpace(c.FakeIP.Inet6Range))
	if err != nil || !p6.Addr().Is6() || p6.Addr().Is4In6() || p6.Bits() > 126 {
		return invalid("FakeIP IPv6 网段不正确（例如 fc00::/18）")
	}
	c.FakeIP.Inet4Range, c.FakeIP.Inet6Range = p4.Masked().String(), p6.Masked().String()
	c.ECS.Subnet = strings.TrimSpace(c.ECS.Subnet)
	if c.ECS.Subnet != "" || c.ECS.Enabled {
		p, err := netip.ParsePrefix(c.ECS.Subnet)
		if err != nil {
			return invalid("ECS 子网不正确（例如 114.86.0.0/24）")
		}
		c.ECS.Subnet = p.Masked().String()
	}
	var err2 error
	if c.CustomBlock, err2 = cleanPatterns(c.CustomBlock, "黑名单"); err2 != nil {
		return err2
	}
	if c.CustomAllow, err2 = cleanPatterns(c.CustomAllow, "白名单"); err2 != nil {
		return err2
	}
	excl := []string{}
	for _, e := range c.FakeIP.Exclude {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !validWildcard(e) {
			return invalid("FakeIP 排除项「" + e + "」格式不正确（支持 *.lan、time.*.com、+.example.com）")
		}
		excl = append(excl, e)
	}
	c.FakeIP.Exclude = excl
	return nil
}

func cleanPatterns(in []string, label string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range in {
		p = dnsfront.NormalizeDomain(p)
		if p == "" || seen[p] {
			continue
		}
		if !dnsfront.ValidPattern(p) {
			return nil, invalid(label + "里的「" + p + "」不是合法的域名（支持 *. 前缀）")
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// validWildcard 校验 Clash 风格的排除写法：标签可以是 *（单层）或开头的 +（任意层，含自身）。
func validWildcard(p string) bool {
	if len(p) > 253 {
		return false
	}
	labels := strings.Split(p, ".")
	for i, l := range labels {
		if l == "*" || (l == "+" && i == 0) {
			continue
		}
		if !dnsfront.ValidPattern(l) || strings.HasPrefix(l, "*") {
			return false
		}
	}
	return true
}

func defaultsJSON() []byte {
	b, _ := json.Marshal(Defaults())
	return b
}

// decodeStored 把库里的文档叠加到默认值上（缺字段沿用默认值，兼容将来新增字段）。
func decodeStored(raw []byte) Config {
	c := Defaults()
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &c)
	}
	c.normalize()
	return c
}

func (m *Module) getConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := m.store.GetSettings(r.Context(), SettingsKey)
	if err != nil && !errors.Is(err, store.ErrSettingsMissing) {
		writeStoreError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, decodeStored(raw))
}

// patchConfig 按顶层字段合并（fakeip、ecs 这类对象整体替换，与前端提交方式一致），
// 合并后整体校验，在设置行锁内写回并记录草稿。
func (m *Module) patchConfig(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(body, &patch); err != nil || len(patch) == 0 {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	keys := make([]string, 0, len(patch))
	for k, v := range patch {
		if _, ok := labels[k]; !ok {
			writeValidationError(w, invalid("未知字段 "+k))
			return
		}
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			writeValidationError(w, invalid("该字段不能为 null"))
			return
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keyOrder(keys[i]) < keyOrder(keys[j]) })
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = labels[k]
	}
	summary := "修改 DNS 设置：" + strings.Join(names, "、")
	value, rev, err := m.store.UpdateSettings(r.Context(), SettingsKey, defaultsJSON(), summary, func(current []byte) ([]byte, error) {
		cur := decodeStored(current)
		base, _ := json.Marshal(cur)
		doc := map[string]json.RawMessage{}
		_ = json.Unmarshal(base, &doc)
		for k, v := range patch {
			doc[k] = v
		}
		merged, _ := json.Marshal(doc)
		var next Config
		if err := decodeStrict(merged, &next, nil); err != nil {
			return nil, err
		}
		if err := checkNested(patch); err != nil {
			return nil, err
		}
		next.normalize()
		if err := next.validate(); err != nil {
			return nil, err
		}
		return json.Marshal(next)
	})
	if err != nil {
		if _, ok := errors.AsType[*validationError](err); ok {
			writeValidationError(w, err)
			return
		}
		writeStoreError(w, err)
		return
	}
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": rev})
	}
	httpx.WriteJSON(w, http.StatusOK, decodeStored(value))
}

// checkNested 要求 fakeip / ecs 对象字段齐全、没有未知字段（对象整体替换，缺字段会悄悄变成零值）。
func checkNested(patch map[string]json.RawMessage) error {
	if raw, ok := patch["fakeip"]; ok {
		var f FakeIP
		if err := decodeStrict(raw, &f, []string{"enabled", "inet4Range", "inet6Range", "exclude"}); err != nil {
			return err
		}
	}
	if raw, ok := patch["ecs"]; ok {
		var e ECS
		if err := decodeStrict(raw, &e, []string{"enabled", "subnet"}); err != nil {
			return err
		}
	}
	return nil
}

func keyOrder(k string) int {
	order := []string{"strategy", "finalServer", "fakeip", "antiPollution", "ecs", "blockMode", "customBlock", "customAllow", "cacheEnabled", "cacheSize"}
	for i, o := range order {
		if o == k {
			return i
		}
	}
	return len(order)
}

// stats 返回 DNS 前端的今日统计（进程内计数，面板重启清零）。前端没有在监听时明确报错，
// 而不是返回一组 0 让人以为“今天没有查询”。
func (m *Module) stats(w http.ResponseWriter, r *http.Request) {
	if m.front == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "DNS_FRONT_UNAVAILABLE", "DNS 前端未启用")
		return
	}
	if err := m.front.ListenErr(); err != nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "DNS_FRONT_UNAVAILABLE", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.front.Stats())
}

func (m *Module) cache(w http.ResponseWriter, r *http.Request) {
	if m.front == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "DNS_FRONT_UNAVAILABLE", "DNS 前端未启用")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.front.Cache(r.URL.Query().Get("q")))
}

// clearCache 立即清除（domain 为空清空全部）。
func (m *Module) clearCache(w http.ResponseWriter, r *http.Request) {
	if m.front == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "DNS_FRONT_UNAVAILABLE", "DNS 前端未启用")
		return
	}
	domain := strings.TrimSpace(r.URL.Query().Get("domain"))
	if domain != "" && !dnsfront.ValidPattern(domain) {
		writeValidationError(w, invalid("域名格式不正确"))
		return
	}
	m.front.ClearCache(domain)
	httpx.WriteOK(w)
}
