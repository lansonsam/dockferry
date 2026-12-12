package config

import "encoding/json"

// 资源快照模型：生成配置和导出/恢复共用同一份内存表示。
// 字段以数据表行为单位（snake_case 列名），由 repo.go 从 SQL 行填充；
// 资源导出（config_revisions.source）是这些行的 JSON 化，格式见 source.go。

// Input 是一次配置生成需要的全部输入。
type Input struct {
	Nodes      []Row
	Groups     []Row
	Rules      []Row
	Rulesets   []Row
	DNSServers []Row
	DNSRules   []Row
	DNSRecords []Row
	Containers []Row // container_policies：已加入代理网络、指定了出站的容器按来源 IP 生成路由规则
	General    map[string]any // settings.key='general'
	DNSConfig  map[string]any // settings.key='dns'
	Override   overrideState  // settings.key='override'
	ClashAPI   string         // 写进 experimental.clash_api.external_controller
	Fetch      FetchInbound   // 面板经指定出站下载的回环入站；Addr 或 Password 为空时不生成
	DNSInbound string         // sing-box dns-in 监听地址（DNS 前端转发目标）；空串用 dnsfront.DefaultUpstream
}

// FetchInbound 是 fetch-in 入站的参数（platform/singbox.Local.FetchProxy 提供）。
type FetchInbound struct {
	Addr     string // host:port
	Password string
}

// Row 是一行资源表数据：列名 → 值（JSON 列已是解析后的结构）。
type Row map[string]any

type overrideState struct {
	Enabled bool
	JSON    string
}

// override 在 settings 表里的默认值：未启用、空覆盖片段。
const defaultOverride = `{"enabled":false,"json":""}`

// —— 常用设置（对齐 web/schemas/system.ts settingsSchema；settings 模块未实现前的内置默认） ——

type generalSettings struct {
	DefaultMode              string
	Mode                     string // rule / global / direct
	MixedPort                int
	TProxyPort               int
	AllowLan                 bool
	LogLevel                 string
	Sniff                    bool
	SniffOverrideDestination bool
	IPv6                     bool
	DelayTestURL             string
	DelayTimeoutMs           int
	SubscriptionDetour       string
}

func defaultGeneral() generalSettings {
	return generalSettings{
		DefaultMode: "rule", Mode: "rule",
		MixedPort: 17890, TProxyPort: 17893,
		AllowLan: true, LogLevel: "info", Sniff: true,
		DelayTestURL: "https://www.gstatic.com/generate_204", DelayTimeoutMs: 5000,
		SubscriptionDetour: "节点选择",
	}
}

func generalFrom(m map[string]any) generalSettings {
	g := defaultGeneral()
	if m == nil {
		return g
	}
	g.Mode = strOr(m, "mode", g.Mode)
	g.MixedPort = intOr(m, "mixedPort", g.MixedPort)
	g.TProxyPort = intOr(m, "tproxyPort", g.TProxyPort)
	g.AllowLan = boolOr(m, "allowLan", g.AllowLan)
	g.LogLevel = strOr(m, "logLevel", g.LogLevel)
	g.Sniff = boolOr(m, "sniff", g.Sniff)
	g.SniffOverrideDestination = boolOr(m, "sniffOverrideDestination", g.SniffOverrideDestination)
	g.IPv6 = boolOr(m, "ipv6", g.IPv6)
	g.DelayTestURL = strOr(m, "delayTestUrl", g.DelayTestURL)
	g.DelayTimeoutMs = intOr(m, "delayTimeoutMs", g.DelayTimeoutMs)
	g.SubscriptionDetour = strOr(m, "subscriptionDetour", g.SubscriptionDetour)
	return g
}

// —— DNS 全局设置（对齐 web/schemas/dns.ts dnsConfigSchema） ——

type dnsGlobal struct {
	Strategy      string
	FinalServer   string
	FakeIPEnabled bool
	Inet4Range    string
	Inet6Range    string
	ECS           bool
	Subnet        string
	CacheEnabled  bool
	CacheSize     int
	Exclude       []string // FakeIP 排除写法（Clash 风格）
}

func defaultDNSGlobal() dnsGlobal {
	return dnsGlobal{
		Strategy: "prefer_ipv4", FinalServer: "",
		Inet4Range: "198.18.0.0/15", Inet6Range: "fc00::/18",
		CacheEnabled: true, CacheSize: 4096,
	}
}

func dnsGlobalFrom(m map[string]any) dnsGlobal {
	d := defaultDNSGlobal()
	if m == nil {
		return d
	}
	d.Strategy = strOr(m, "strategy", d.Strategy)
	d.FinalServer = strOr(m, "finalServer", d.FinalServer)
	if f, ok := m["fakeip"].(map[string]any); ok {
		d.FakeIPEnabled = boolOr(f, "enabled", false)
		d.Inet4Range = strOr(f, "inet4Range", d.Inet4Range)
		d.Inet6Range = strOr(f, "inet6Range", d.Inet6Range)
		d.Exclude = strSlice(f["exclude"])
	}
	if e, ok := m["ecs"].(map[string]any); ok {
		d.ECS = boolOr(e, "enabled", false)
		d.Subnet = strOr(e, "subnet", d.Subnet)
	}
	d.CacheEnabled = boolOr(m, "cacheEnabled", d.CacheEnabled)
	d.CacheSize = intOr(m, "cacheSize", d.CacheSize)
	return d
}

// —— JSON 行取值的宽容辅助（历史数据和测试插入数据不保证类型完美） ——

func strOr(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return def
}

func boolOr(m map[string]any, key string, def bool) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	}
	return def
}

func intOr(m map[string]any, key string, def int) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int64:
		return int(v)
	case int:
		return v
	}
	return def
}

func strSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// optMap 解析 nodes.options（可能为空/null/损坏，损坏时按空处理——CRUD 已校验过输入）。
func optMap(r Row) map[string]any {
	raw, ok := r["options"]
	if !ok {
		return map[string]any{}
	}
	switch v := raw.(type) {
	case map[string]any:
		return v
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(v, &m) == nil && m != nil {
			return m
		}
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(v), &m) == nil && m != nil {
			return m
		}
	}
	return map[string]any{}
}

// jmap 把行里的 JSON 列（members / match_values / conditions）解析为 Go 结构。
func jmap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func jarr(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case string:
		var arr []any
		if json.Unmarshal([]byte(t), &arr) == nil {
			return arr
		}
	case json.RawMessage:
		var arr []any
		if json.Unmarshal(t, &arr) == nil {
			return arr
		}
	}
	return nil
}
