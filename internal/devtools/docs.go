package devtools

import "encoding/json"

// 调试台的接口文档：每条路由的标题、说明、路径参数、查询参数、请求体字段和示例。
//
// 接口合同以 web/lib/api/*.ts、web/schemas/*.ts 为准，这里是给人看的摘要；已实现的接口按 Go 的实际行为写。
// TestDocsCoverAllRoutes 要求每条已注册路由都有文档、路径参数一一对应、示例是合法 JSON，
// 所以新增或改动路由时要同步改这里。

// Field 是一个参数或请求体字段。
type Field struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
	Desc     string `json:"desc"`
}

// Doc 是一条路由的文档。
type Doc struct {
	Title    string          `json:"title"`
	Desc     string          `json:"desc,omitempty"`
	Params   []Field         `json:"params,omitempty"`   // 路径参数，对应 {name}
	Query    []Field         `json:"query,omitempty"`    // 查询参数
	Body     []Field         `json:"body,omitempty"`     // 请求体字段（JSON）
	Example  json.RawMessage `json:"example,omitempty"`  // 请求体示例
	Response json.RawMessage `json:"response,omitempty"` // 成功响应示例
}

// Group 是左侧导航里的一组接口（一个模块）。
type Group struct {
	Module  string `json:"module"`
	Label   string `json:"label"`
	Section string `json:"section"`
}

// groups 决定左侧导航的分区、顺序和中文名。
var groups = []Group{
	{"health", "健康检查", "面板"},
	{"version", "版本", "面板"},
	{"setup", "初始化", "面板"},
	{"auth", "登录与会话", "面板"},
	{"overview", "概览", "面板"},
	{"logs", "日志", "面板"},
	{"settings", "常规设置", "代理配置"},
	{"egress", "出口 IP", "代理配置"},
	{"nodes", "节点", "代理配置"},
	{"subscriptions", "订阅", "代理配置"},
	{"groups", "策略组", "代理配置"},
	{"rules", "分流规则", "代理配置"},
	{"rulesets", "规则集", "代理配置"},
	{"config", "配置草稿与应用", "代理配置"},
	{"snapshots", "快照", "代理配置"},
	{"core", "内核", "代理配置"},
	{"containers", "容器", "容器"},
	{"network", "代理网络", "容器"},
	{"dns.servers", "DNS 上游", "DNS"},
	{"dns.rules", "DNS 分流", "DNS"},
	{"dns.records", "本地记录", "DNS"},
	{"dns.filters", "过滤列表", "DNS"},
	{"dns.settings", "DNS 设置与缓存", "DNS"},
	{"dns.querylog", "查询日志", "DNS"},
	{"connections", "连接", "监控"},
	{"traffic", "流量", "监控"},
	{"events", "事件", "监控"},
	{"tokens", "API Token", "运维"},
	{"access", "访问控制", "运维"},
	{"backup", "备份与恢复", "运维"},
}

func req(name, typ, desc string) Field { return Field{name, typ, true, desc} }
func opt(name, typ, desc string) Field { return Field{name, typ, false, desc} }
func raw(s string) json.RawMessage     { return json.RawMessage(s) }

const (
	okResp    = `{"ok": true}`
	draftNote = "改动写入配置草稿，调用 POST /api/v1/config/apply 校验并应用后才生效。"
	wsNote    = "WebSocket：需要登录，Origin 必须是面板地址。"
)

var docs = map[string]Doc{}

func add(pattern string, d Doc) { docs[pattern] = d }

// crud 生成标准资源的 5 条路由：列表、新建、详情、修改、删除（web/lib/api/resource.ts）。
func crud(base, noun, note string, fields []Field, input, item string) {
	id := []Field{req("id", "string", noun+" ID")}
	partial := make([]Field, len(fields))
	for i, f := range fields {
		f.Required = false
		partial[i] = f
	}
	add("GET "+base, Doc{Title: "列出" + noun, Response: raw("[" + item + "]")})
	add("POST "+base, Doc{Title: "新建" + noun, Desc: note, Body: fields, Example: raw(input), Response: raw(item)})
	add("GET "+base+"/{id}", Doc{Title: "获取" + noun, Params: id, Response: raw(item)})
	add("PATCH "+base+"/{id}", Doc{Title: "修改" + noun, Desc: joinDesc("只传要改的字段。", note), Params: id, Body: partial, Example: raw(input), Response: raw(item)})
	add("DELETE "+base+"/{id}", Doc{Title: "删除" + noun, Desc: note, Params: id, Response: raw(okResp)})
}

func joinDesc(a, b string) string {
	if b == "" {
		return a
	}
	return a + b
}

func idParam(noun string) []Field { return []Field{req("id", "string", noun+" ID")} }

func init() {
	// ---- 面板（M1） ----
	add("GET /healthz", Doc{Title: "健康检查",
		Desc:     "只表示 Go 进程就绪，不代表 sing-box 或 Docker 健康。不在 /api/v1 下，调试台通过 Go 内部转发调用。",
		Response: raw(`{"ok": true}`)})
	ver := `{"dockferry": {"version": "0.1.0", "commit": "164ee815…", "commitShort": "164ee815", "dirty": false, "commitTime": "2026-12-01T10:00:00Z", "buildTime": "", "goVersion": "go1.27.4", "platform": "darwin/amd64"}, "singbox": null}`
	add("GET /version", Doc{Title: "版本信息（直连）", Desc: "直接访问后端时用，无需登录。不在 /api/v1 下，调试台通过 Go 内部转发调用。", Response: raw(ver)})
	add("GET /api/v1/version", Doc{Title: "版本信息", Desc: "经 Next 转发给前端用，无需登录。singbox 在 M2 接入内核后才有值。", Response: raw(ver)})

	add("GET /api/v1/setup/status", Doc{Title: "初始化状态", Desc: "公开接口，前端据此决定进入初始化向导还是登录页。",
		Response: raw(`{"initialized": false, "hasPassword": false, "version": "0.1.0", "panelOnly": true, "database": {"driver": "", "locked": false, "ready": false}}`)})
	add("POST /api/v1/setup/claim", Doc{Title: "领取初始化凭证", Desc: "打开向导时调用，返回初始化状态。首次初始化仅允许一个浏览器持有 15 分钟有效的 HttpOnly Cookie。"})
	add("POST /api/v1/setup/subscription", Doc{Title: "导入向导订阅", Desc: "仅限向导租约，重试时复用本次来源。", Body: []Field{req("name", "string", "订阅名称"), req("url", "string", "订阅地址")}, Response: raw(`{"id":"wizard-example","ok":true,"nodeCount":1}`)})
	add("POST /api/v1/setup/complete", Doc{Title: "完成网关初始化", Desc: "配置应用成功后，携带向导凭证及 snapshotId 换取正式会话。", Body: []Field{req("snapshotId", "string", "成功应用的配置修订 ID")}, Response: raw(`{"ok":true,"initialized":true}`)})
	add("POST /api/v1/setup/admin", Doc{Title: "设置或验证管理员",
		Desc: "先调用 setup/claim，携带凭证设置管理员密码并选择数据库，仅面板模式直接登录，网关模式继续使用受限向导凭证；数据库由环境变量固定时不能传 database。",
		Body: []Field{
			req("password", "string", "管理员密码，至少 8 位"),
			opt("database", "object", "数据库选择；不传时用环境变量指定的数据库，否则默认 SQLite"),
			opt("database.driver", `"sqlite" | "postgres"`, "数据库驱动"),
			opt("database.dsn", "string", "SQLite 为文件路径（可省略）；PostgreSQL 为连接串"),
		},
		Example:  raw(`{"password": "", "database": {"driver": "sqlite"}}`),
		Response: raw(`{"ok": true, "initialized": false}`)})
	add("POST /api/v1/setup/check", Doc{Title: "环境检查", Desc: "检查 Docker socket、nftables、TPROXY、sing-box、端口和 Tailscale。",
		Response: raw(`[{"id": "docker", "name": "Docker socket", "status": "pass", "detail": "/var/run/docker.sock 可访问", "fix": null}]`)})
	add("POST /api/v1/setup/network", Doc{Title: "创建代理网络", Desc: "一键创建 dockferry-net，立即执行。",
		Body:    []Field{req("name", "string", "网络名"), req("subnet", "string", "子网，如 172.30.0.0/24"), req("gateway", "string", "网关，如 172.30.0.1")},
		Example: raw(`{"name": "dockferry-net", "subnet": "172.30.0.0/24", "gateway": "172.30.0.1"}`)})

	add("POST /api/v1/auth/login", Doc{Title: "登录", Desc: "公开接口。成功后设置 dockferry_session Cookie；连续失败会限流。",
		Body: []Field{req("password", "string", "管理员密码")}, Example: raw(`{"password": ""}`), Response: raw(okResp)})
	add("POST /api/v1/auth/logout", Doc{Title: "退出登录", Desc: "公开接口，没有会话也返回成功。会撤销当前会话并清除 Cookie。", Response: raw(okResp)})
	add("GET /api/v1/auth/me", Doc{Title: "当前用户", Desc: "前端用它判断会话是否有效：401 表示未登录或已失效。",
		Response: raw(`{"username": "admin", "mustChangePassword": false}`)})
	add("POST /api/v1/auth/password", Doc{Title: "修改密码", Desc: "成功后撤销所有其他会话。旧密码错误返回 400 INVALID_PASSWORD（不是 401，避免前端误判为掉线）。",
		Body:    []Field{req("current", "string", "当前密码"), req("next", "string", "新密码，至少 8 位")},
		Example: raw(`{"current": "", "next": ""}`), Response: raw(okResp)})
	add("GET /api/v1/auth/sessions", Doc{Title: "会话列表", Desc: "当前管理员的所有登录会话，current 标出本次请求所用的会话。",
		Response: raw(`[{"id": "s_1", "ip": "127.0.0.1", "userAgent": "Mozilla/5.0 …", "createdAt": "2026-12-01T10:00:00Z", "lastSeen": "2026-12-01T10:05:00Z", "current": true}]`)})
	add("DELETE /api/v1/auth/sessions/{id}", Doc{Title: "撤销会话", Desc: "被撤销的会话上的长连接（如 /ws/logs）会断开。", Params: idParam("会话"), Response: raw(okResp)})

	add("GET /api/v1/overview", Doc{Title: "仪表盘概览", Desc: "面板模式只返回面板信息；接入内核、容器、流量后按能力追加字段，未接入的不伪装成 0。",
		Response: raw(`{"panel": {"version": "0.1.0", "uptimeSec": 42.5}}`)})
	add("GET /ws/logs", Doc{Title: "实时日志", Desc: wsNote + "连接后先推送缓冲区里的历史日志，之后实时推送；每条消息是日志行数组。会话失效时服务端断开。",
		Response: raw(`[{"id": "KHHQ4434PD2NP67F", "time": 1796095664946, "level": "info", "source": "core", "message": "面板服务已启动；网关尚未接入"}]`)})

	// ---- 代理配置（M2） ----
	settings := `{"defaultMode": "rule", "mode": "rule", "mixedPort": 17890, "tproxyPort": 17893, "allowLan": false, "logLevel": "info", "sniff": true, "sniffOverrideDestination": false, "delayTestUrl": "https://www.gstatic.com/generate_204", "delayTimeoutMs": 5000, "subscriptionDetour": "direct"}`
	add("GET /api/v1/settings", Doc{Title: "获取常规设置", Response: raw(settings)})
	add("PATCH /api/v1/settings", Doc{Title: "修改常规设置", Desc: "只传要改的字段。代理模式（mode）立即生效，其余写入草稿。",
		Body: []Field{
			opt("mode", `"rule" | "global" | "direct"`, "当前代理模式"), opt("defaultMode", "string", "启动时的默认模式"),
			opt("mixedPort", "number", "混合代理端口 1–65535"), opt("tproxyPort", "number", "TPROXY 端口"),
			opt("allowLan", "boolean", "允许局域网连接"), opt("logLevel", "string", "内核日志级别"),
			opt("sniff", "boolean", "开启协议嗅探"), opt("delayTestUrl", "string", "测速地址"),
			opt("delayTimeoutMs", "number", "测速超时 500–30000"), opt("subscriptionDetour", "string", "拉取订阅走的出站"),
		},
		Example: raw(`{"mode": "rule"}`), Response: raw(settings)})
	add("GET /api/v1/egress-ip", Doc{Title: "出口 IP", Desc: "分别检测直连和走代理时的出口 IP；未配置代理时 proxy 为 null。",
		Response: raw(`{"direct": {"ip": "203.0.113.10", "country": "中国", "countryCode": "CN"}, "proxy": null}`)})

	nodeItem := `{"id": "n_1", "protocol": "vless", "name": "香港 01", "server": "hk.example.com", "port": 443, "region": "HK", "uuid": "00000000-0000-0000-0000-000000000000", "flow": "xtls-rprx-vision", "transport": "tcp", "tls": true, "sni": "hk.example.com", "reality": false, "publicKey": "", "shortId": "", "fingerprint": "chrome"}`
	nodeInput := `{"protocol": "vless", "name": "香港 01", "server": "hk.example.com", "port": 443, "region": "HK", "uuid": "00000000-0000-0000-0000-000000000000", "flow": "xtls-rprx-vision", "transport": "tcp", "tls": true, "sni": "hk.example.com", "reality": false, "publicKey": "", "shortId": "", "fingerprint": "chrome"}`
	crud("/api/v1/nodes", "节点", draftNote, []Field{
		req("protocol", `"vmess" | "vless" | "trojan" | "shadowsocks" | "hysteria2" | "tuic" | "anytls" | "wireguard" | "socks" | "http"`, "协议；其余字段随协议不同，见 web/schemas/node.ts"),
		req("name", "string", "节点名称，1–64 字"), req("server", "string", "服务器地址"),
		req("port", "number", "端口 1–65535"), req("region", "string", "地区代码，最多 4 字符"),
	}, nodeInput, nodeItem)
	add("POST /api/v1/nodes/import", Doc{Title: "导入分享链接", Desc: "粘贴一行一个的分享链接（vmess:// vless:// trojan:// ss:// hy2:// …）。" + draftNote,
		Body:    []Field{req("text", "string", "分享链接文本，一行一个"), opt("subscriptionId", "string", "归属的订阅 ID")},
		Example: raw(`{"text": "vless://…"}`), Response: raw(`{"added": 1, "skipped": 0, "errors": []}`)})
	probeTimeout := opt("timeoutMs", "number", "单次超时，可选 2000、3000、5000、10000 毫秒")
	probeTarget := opt("target", "string", "可选全局测速页中的 Google、Cloudflare 或 Apple 预设地址")
	add("POST /api/v1/nodes/delay", Doc{Title: "批量测速", Query: []Field{probeTarget, probeTimeout}, Body: []Field{req("ids", "string[]", "节点 ID 列表")},
		Example: raw(`{"ids": ["n_1"]}`), Response: raw(`[{"id": "n_1", "latency": 128}]`)})
	add("POST /api/v1/nodes/export", Doc{Title: "导出分享链接", Desc: "返回的链接里含节点密钥，注意保管。", Body: []Field{req("ids", "string[]", "节点 ID 列表")},
		Example: raw(`{"ids": ["n_1"]}`), Response: raw(`["vless://…"]`)})

	subInput := `{"name": "机场 A", "url": "https://sub.example.com/xxx", "enabled": true, "autoUpdateHours": 24, "include": "", "exclude": "", "renameRules": ""}`
	subItem := `{"id": "s_1", "name": "机场 A", "url": "https://sub.example.com/xxx", "enabled": true, "autoUpdateHours": 24, "include": "", "exclude": "", "renameRules": "", "nodeCount": 12, "lastUpdated": null, "usage": null, "history": []}`
	crud("/api/v1/subscriptions", "订阅", "", []Field{
		req("name", "string", "名称，1–40 字"), req("url", "string", "订阅地址（含令牌，日志和错误信息里不显示）"),
		req("enabled", "boolean", "是否启用"), req("autoUpdateHours", "number", "自动更新间隔（小时），0 表示不自动更新"),
		req("include", "string", "只保留名称匹配的节点（正则）"), req("exclude", "string", "排除名称匹配的节点（正则）"),
		req("renameRules", "string", "重命名规则"),
	}, subInput, subItem)
	add("POST /api/v1/subscriptions/{id}/refresh", Doc{Title: "立即更新订阅", Desc: "由 Go 拉取订阅：限制协议、重定向、超时和大小，默认不访问内网地址。", Params: idParam("订阅"), Response: raw(subItem)})

	groupInput := `{"tag": "自动选择", "type": "urltest", "members": ["香港 01"], "filter": "", "testUrl": "https://www.gstatic.com/generate_204", "excludeFilter": "", "intervalSec": 600, "toleranceMs": 120}`
	groupItem := `{"id": "g_1", "tag": "自动选择", "type": "urltest", "members": ["香港 01"], "filter": "", "testUrl": "https://www.gstatic.com/generate_204", "excludeFilter": "", "intervalSec": 600, "toleranceMs": 120, "selected": null}`
	crud("/api/v1/groups", "策略组", draftNote, []Field{
		req("tag", "string", "组名，1–32 字，不能是 direct / block"), req("type", `"selector" | "urltest" | "fallback" | "loadbalance"`, "类型"),
		req("members", "string[]", "成员：节点名或其他策略组 tag，按顺序"), req("filter", "string", "按节点名自动纳入（正则），为空不启用"),
		req("testUrl", "string", "测速地址"), req("intervalSec", "number", "测速间隔 10–86400 秒"),
		req("toleranceMs", "number", "切换容差 0–2000 毫秒"),
	}, groupInput, groupItem)
	add("PUT /api/v1/groups/order", Doc{Title: "调整策略组顺序", Desc: draftNote, Body: []Field{req("ids", "string[]", "按新顺序排列的全部 ID")},
		Example: raw(`{"ids": ["g_2", "g_1"]}`), Response: raw(okResp)})
	add("PUT /api/v1/groups/{id}/selected", Doc{Title: "切换手动选择", Desc: "只对 selector 有效，立即生效、不走草稿；内核切换成功后才返回成功。",
		Params: idParam("策略组"), Body: []Field{req("member", "string", "要选中的成员（节点名或策略组 tag）")}, Example: raw(`{"member": "香港 01"}`), Response: raw(groupItem)})
	add("POST /api/v1/groups/{id}/delay", Doc{Title: "策略组测速", Query: []Field{probeTarget, probeTimeout, opt("mode", "string", "传 outbound 只测当前出站，默认测组成员")}, Params: idParam("策略组"), Response: raw(`[{"id": "n_1", "latency": 128}, {"id": "n_2", "latency": null}]`)})

	ruleInput := `{"type": "domain_suffix", "values": ["github.com"], "logicalMode": "and", "conditions": [], "invert": false, "outbound": "自动选择", "note": "", "enabled": true}`
	ruleItem := `{"id": "r_1", "type": "domain_suffix", "values": ["github.com"], "logicalMode": "and", "conditions": [], "invert": false, "outbound": "自动选择", "note": "", "enabled": true, "hits": 0}`
	crud("/api/v1/rules", "分流规则", draftNote, []Field{
		req("type", "string", "匹配类型：domain、domain_suffix、geosite、ip_cidr、rule_set、logical 等"),
		req("values", "string[]", "匹配值（logical 时为空）"), req("logicalMode", `"and" | "or"`, "logical 规则的组合方式"),
		req("conditions", "object[]", "logical 规则的子条件"), req("invert", "boolean", "取反"),
		req("outbound", "string", "出站：策略组、节点、direct 或 block"), req("note", "string", "备注，最多 80 字"),
		req("enabled", "boolean", "是否启用"),
	}, ruleInput, ruleItem)
	add("PUT /api/v1/rules/order", Doc{Title: "调整规则顺序", Desc: "规则按顺序匹配，先匹配先生效。" + draftNote,
		Body: []Field{req("ids", "string[]", "按新顺序排列的全部 ID")}, Example: raw(`{"ids": ["r_2", "r_1"]}`), Response: raw(okResp)})
	add("POST /api/v1/rules/test", Doc{Title: "测试规则匹配", Desc: "输入域名或 IP，返回命中的规则和最终出站链路。",
		Body:     []Field{req("input", "string", "域名或 IP"), opt("sourceIp", "string", "来源 IP（模拟某个容器）")},
		Example:  raw(`{"input": "github.com"}`),
		Response: raw(`{"input": "github.com", "resolvedIp": null, "matched": null, "index": 0, "outbound": "自动选择", "chain": ["自动选择", "香港 01"], "trace": []}`)})

	rsInput := `{"tag": "geosite-cn", "url": "https://example.com/geosite-cn.srs", "format": "binary", "updateIntervalHours": 24, "detour": "direct"}`
	rsItem := `{"id": "rs_1", "tag": "geosite-cn", "url": "https://example.com/geosite-cn.srs", "format": "binary", "updateIntervalHours": 24, "detour": "direct", "entries": 0, "lastUpdated": null, "builtin": false, "usedBy": 0}`
	crud("/api/v1/rulesets", "规则集", draftNote, []Field{
		req("tag", "string", "标签，规则里用它引用；字母、数字、. _ ! -，最多 48 字"),
		req("url", "string", "下载地址"), req("format", `"binary" | "source"`, "格式"),
		req("updateIntervalHours", "number", "更新间隔 1–720 小时"), req("detour", "string", "下载走的出站"),
	}, rsInput, rsItem)
	add("POST /api/v1/rulesets/{id}/refresh", Doc{Title: "下载并缓存规则集", Desc: "支持直连 JSON 源文件。二进制校验和指定代理出站接入 sing-box 后启用。", Params: idParam("规则集"),
		Response: raw(`{"id":"rs_1","tag":"test-source","url":"https://example.com/rules.json","format":"source","updateIntervalHours":24,"detour":"direct","entries":3,"lastUpdated":"2026-12-02T07:00:00Z","builtin":false,"usedBy":0,"validation":"structure_only"}`)})

	add("GET /api/v1/config/pending", Doc{Title: "待应用的改动", Desc: "草稿里的改动列表，以及应用前后的配置全文，用于对比。只读，不触发应用。",
		Response: raw(`{"changes": [{"id": "c_1", "resource": "nodes", "action": "create", "summary": "新建节点 香港 01", "at": "2026-12-01T10:00:00Z"}], "before": "{…}", "after": "{…}"}`)})
	add("DELETE /api/v1/config/pending", Doc{Title: "丢弃草稿", Response: raw(okResp)})
	add("POST /api/v1/config/apply", Doc{Title: "应用配置",
		Desc:     "串行执行：生成候选配置 → sing-box check → 原子替换 → 重载并确认 → 记录修订。校验或重载失败时保留草稿，重载失败会恢复旧配置。",
		Response: raw(`{"ok": true, "snapshotId": "snap_1", "check": {"ok": true, "output": ""}, "durationMs": 820}`)})
	add("GET /api/v1/config/current", Doc{Title: "当前生效的配置", Response: raw(`{"json": "{…}", "generatedAt": "2026-12-01T10:00:00Z", "check": {"ok": true, "output": ""}}`)})
	add("GET /api/v1/config/override", Doc{Title: "获取自定义覆盖", Desc: "合并到生成配置上的 JSON 片段。", Response: raw(`{"enabled": false, "json": "{}"}`)})
	add("PUT /api/v1/config/override", Doc{Title: "保存自定义覆盖", Desc: draftNote,
		Body:    []Field{req("enabled", "boolean", "是否启用"), req("json", "string", "覆盖片段（JSON 文本）")},
		Example: raw(`{"enabled": true, "json": "{\"log\": {\"level\": \"debug\"}}"}`), Response: raw(`{"enabled": true, "json": "{\"log\": {\"level\": \"debug\"}}"}`)})
	add("POST /api/v1/config/check", Doc{Title: "校验配置", Desc: "用 sing-box check 校验一段完整配置，不应用。",
		Body: []Field{req("json", "string", "完整的 sing-box 配置（JSON 文本）")}, Example: raw(`{"json": "{}"}`), Response: raw(`{"ok": false, "output": "…"}`)})

	snap := `{"id": "snap_1", "createdAt": "2026-12-01T10:00:00Z", "reason": "应用配置前自动快照", "sizeBytes": 2048, "changes": 3, "auto": true}`
	add("GET /api/v1/snapshots", Doc{Title: "快照列表", Response: raw("[" + snap + "]")})
	add("POST /api/v1/snapshots", Doc{Title: "手动创建快照", Body: []Field{req("reason", "string", "备注")}, Example: raw(`{"reason": "改 DNS 之前"}`), Response: raw(snap)})
	add("DELETE /api/v1/snapshots/{id}", Doc{Title: "删除快照", Params: idParam("快照"), Response: raw(okResp)})
	add("GET /api/v1/snapshots/{id}/diff", Doc{Title: "快照与当前配置对比", Params: idParam("快照"), Response: raw(`{"before": "{…}", "after": "{…}"}`)})
	add("POST /api/v1/snapshots/{id}/restore", Doc{Title: "恢复快照", Desc: "走和应用配置相同的校验与应用流程，失败不会破坏当前配置。", Params: idParam("快照"), Response: raw(okResp)})

	add("GET /api/v1/core", Doc{Title: "内核与后端状态", Desc: "backend 是 Go 后端（版本、进程、数据库）；singbox 在 M2 接入内核前为 null。",
		Response: raw(`{"backend": {"version": "0.1.0", "commitShort": "164ee815", "dirty": false, "goVersion": "go1.27.4", "platform": "darwin/amd64", "pid": 12345, "startedAt": "2026-12-01T10:00:00Z", "uptimeSec": 42, "memoryBytes": 12582912, "goroutines": 9, "database": {"driver": "sqlite", "ready": true, "healthy": true, "error": "", "description": "sqlite /…/dockferry.db", "serverVersion": "3.50.4", "schemaVersion": 2, "latestSchema": 2}, "history": []}, "singbox": null}`)})
	add("POST /api/v1/core/restart", Doc{Title: "重启内核", Response: raw(okResp)})
	add("POST /api/v1/core/upgrade", Doc{Title: "升级内核", Desc: "升级到所选通道的最新版本，返回新的内核状态。", Response: raw(`{"backend": {}, "singbox": {}}`)})
	add("POST /api/v1/core/geo-update", Doc{Title: "更新 GeoIP / GeoSite", Response: raw(`{"backend": {}, "singbox": {}}`)})

	// ---- 容器（M3） ----
	container := `{"id": "c0ffee", "name": "qbittorrent", "image": "linuxserver/qbittorrent", "state": "running", "status": "Up 3 hours", "composeProject": null, "networks": [{"name": "dockferry-net", "ip": "172.30.0.5", "proxy": true}], "ports": ["8080/tcp"], "labels": {}, "createdAt": "2026-12-01T10:00:00Z", "proxied": true, "outbound": "自动选择", "upSpeed": 0, "downSpeed": 0}`
	add("GET /api/v1/containers", Doc{Title: "容器列表", Response: raw("[" + container + "]")})
	add("GET /api/v1/containers/{id}", Doc{Title: "容器详情", Desc: "在列表字段基础上加最近的 DNS 查询、连接和环境变量。", Params: idParam("容器"), Response: raw(container)})
	add("PUT /api/v1/containers/{id}/proxy", Doc{Title: "开关容器代理", Desc: "把容器加入或移出 dockferry-net，立即生效；只操作项目自己的网络，不自动重启容器。",
		Params: idParam("容器"), Body: []Field{req("enabled", "boolean", "是否走代理"), req("outbound", "string", "出站：策略组或节点")},
		Example: raw(`{"enabled": true, "outbound": "自动选择"}`), Response: raw(container)})
	add("POST /api/v1/containers/{id}/restart", Doc{Title: "重启容器", Params: idParam("容器"), Response: raw(okResp)})
	add("POST /api/v1/containers/{id}/dns/inject", Doc{Title: "重建并注入 DNS", Desc: "按原配置重建非 Compose 容器，把 Docker DNS 指向代理网络网关；成功返回新容器 ID。失败会尝试补偿，状态未定或旧容器清理失败时需核查现场。",
		Params: idParam("容器"), Response: raw(`{"id": "c0ffee2"}`)})
	network := `{"name": "dockferry-net", "status": "ok", "driver": "bridge", "subnet": "172.30.0.0/24", "gateway": "172.30.0.1", "gwPriority": 100, "drift": [], "nftables": [], "members": 3, "checkedAt": "2026-12-01T10:00:00Z"}`
	add("GET /api/v1/network", Doc{Title: "代理网络状态", Desc: "status 为 drift 时，drift 列出和期望配置不一致的地方。", Response: raw(network)})
	add("PUT /api/v1/network", Doc{Title: "修改代理网络",
		Body:    []Field{req("driver", `"bridge" | "macvlan"`, "网络驱动"), req("subnet", "string", "子网"), req("gateway", "string", "网关"), req("gwPriority", "number", "网关优先级 1–1000")},
		Example: raw(`{"driver": "bridge", "subnet": "172.30.0.0/24", "gateway": "172.30.0.1", "gwPriority": 100}`), Response: raw(network)})
	add("POST /api/v1/network/repair", Doc{Title: "修复代理网络", Desc: "重建 dockferry-net 和项目自己的 nftables 规则；不碰 Tailscale 的规则和路由表。", Response: raw(network)})
	autoJoin := `{"enabled": false, "labelSelector": "dockferry.proxy=true", "nameRegex": "", "defaultOutbound": "自动选择", "restartOnJoin": false}`
	add("GET /api/v1/network/auto-join", Doc{Title: "自动加入规则", Response: raw(autoJoin)})
	add("PUT /api/v1/network/auto-join", Doc{Title: "修改自动加入规则", Desc: "新启动的容器满足条件时自动加入代理网络。",
		Body:    []Field{req("enabled", "boolean", "是否启用"), req("labelSelector", "string", "按标签匹配，如 dockferry.proxy=true"), req("nameRegex", "string", "按容器名匹配（正则）"), req("defaultOutbound", "string", "默认出站"), req("restartOnJoin", "boolean", "加入后重启容器")},
		Example: raw(autoJoin), Response: raw(autoJoin)})

	// ---- DNS（M4） ----
	dnsSrvInput := `{"tag": "阿里 DoH", "type": "doh", "group": "domestic", "address": "https://223.5.5.5/dns-query", "detour": "direct", "enabled": true}`
	dnsSrvItem := `{"id": "ds_1", "tag": "阿里 DoH", "type": "doh", "group": "domestic", "address": "https://223.5.5.5/dns-query", "detour": "direct", "enabled": true, "latency": null}`
	crud("/api/v1/dns/servers", "DNS 上游", draftNote, []Field{
		req("tag", "string", "名称，1–32 字"), req("type", `"udp" | "tcp" | "doh" | "dot" | "doq" | "dhcp"`, "类型"),
		req("group", `"domestic" | "foreign" | "bootstrap"`, "分组"), req("address", "string", "地址"),
		req("detour", "string", "查询走的出站"), req("enabled", "boolean", "是否启用"),
	}, dnsSrvInput, dnsSrvItem)
	add("POST /api/v1/dns/servers/{id}/test", Doc{Title: "测试上游", Query: []Field{probeTimeout}, Desc: "测一次查询延迟，结果写进 latency。", Params: idParam("DNS 上游"), Response: raw(dnsSrvItem)})

	dnsRuleInput := `{"matchType": "geosite", "values": ["cn"], "server": "ds_1", "disableCache": false, "enabled": true}`
	crud("/api/v1/dns/rules", "DNS 分流规则", draftNote, []Field{
		req("matchType", `"domain" | "domain_suffix" | "domain_keyword" | "geosite" | "rule_set" | "source_ip_cidr"`, "匹配类型"),
		req("values", "string[]", "匹配值，至少一个"), req("server", "string", "使用的上游 ID"),
		req("disableCache", "boolean", "不缓存"), req("enabled", "boolean", "是否启用"),
	}, dnsRuleInput, `{"id": "dr_1", "matchType": "geosite", "values": ["cn"], "server": "ds_1", "disableCache": false, "enabled": true}`)
	add("PUT /api/v1/dns/rules/order", Doc{Title: "调整 DNS 规则顺序", Desc: draftNote, Body: []Field{req("ids", "string[]", "按新顺序排列的全部 ID")},
		Example: raw(`{"ids": ["dr_2", "dr_1"]}`), Response: raw(okResp)})

	recInput := `{"domain": "nas.lan", "type": "A", "value": "192.168.1.10", "ttl": 600, "enabled": true}`
	crud("/api/v1/dns/records", "本地记录", draftNote, []Field{
		req("domain", "string", "域名"), req("type", `"A" | "AAAA" | "CNAME" | "TXT"`, "记录类型"),
		req("value", "string", "记录值"), req("ttl", "number", "TTL 0–86400 秒"), req("enabled", "boolean", "是否启用"),
	}, recInput, `{"id": "rec_1", "domain": "nas.lan", "type": "A", "value": "192.168.1.10", "ttl": 600, "enabled": true}`)
	add("POST /api/v1/dns/records/import", Doc{Title: "导入 hosts", Desc: "粘贴 hosts 格式文本，重复的跳过。" + draftNote,
		Body: []Field{req("text", "string", "hosts 文本")}, Example: raw(`{"text": "192.168.1.10 nas.lan"}`), Response: raw(`{"added": 1, "skipped": 0}`)})

	filterInput := `{"name": "AdGuard DNS filter", "url": "https://example.com/filter.txt", "format": "adguard", "enabled": true}`
	filterItem := `{"id": "f_1", "name": "AdGuard DNS filter", "url": "https://example.com/filter.txt", "format": "adguard", "enabled": true, "entries": 0, "lastUpdated": null}`
	crud("/api/v1/dns/filters", "过滤列表", draftNote, []Field{
		req("name", "string", "名称"), req("url", "string", "下载地址"),
		req("format", `"adguard" | "hosts"`, "格式"), req("enabled", "boolean", "是否启用"),
	}, filterInput, filterItem)
	add("POST /api/v1/dns/filters/{id}/refresh", Doc{Title: "立即更新过滤列表", Params: idParam("过滤列表"), Response: raw(filterItem)})

	dnsConfig := `{"strategy": "prefer_ipv4", "finalServer": "ds_2", "fakeip": {"enabled": false, "inet4Range": "198.18.0.0/15", "inet6Range": "fc00::/18", "exclude": []}, "antiPollution": "foreign_first", "ecs": {"enabled": false, "subnet": ""}, "blockMode": "nxdomain", "customBlock": [], "customAllow": [], "cacheEnabled": true, "cacheSize": 4096}`
	add("GET /api/v1/dns/config", Doc{Title: "DNS 设置", Response: raw(dnsConfig)})
	add("PATCH /api/v1/dns/config", Doc{Title: "修改 DNS 设置", Desc: "只传要改的字段。" + draftNote,
		Body: []Field{
			opt("strategy", `"prefer_ipv4" | "prefer_ipv6" | "ipv4_only" | "ipv6_only"`, "解析策略"), opt("finalServer", "string", "兜底上游"),
			opt("fakeip", "object", "FakeIP 设置"), opt("antiPollution", `"off" | "foreign_first" | "verify_cn_ip"`, "防污染"),
			opt("ecs", "object", "EDNS Client Subnet"), opt("blockMode", `"nxdomain" | "zero_ip"`, "拦截方式"),
			opt("customBlock", "string[]", "自定义拦截"), opt("customAllow", "string[]", "自定义放行"),
			opt("cacheEnabled", "boolean", "开启缓存"), opt("cacheSize", "number", "缓存条数"),
		},
		Example: raw(`{"cacheEnabled": true}`), Response: raw(dnsConfig)})
	add("GET /api/v1/dns/stats", Doc{Title: "DNS 统计", Response: raw(`{"queriesToday": 1200, "blockedToday": 80, "blockRate": 0.067, "cacheHitRate": 0.62, "cacheEntries": 900, "avgLatencyMs": 18}`)})
	add("GET /api/v1/dns/cache", Doc{Title: "查看缓存", Query: []Field{opt("q", "string", "按域名过滤")},
		Response: raw(`{"total": 900, "hitRate": 0.62, "memoryBytes": 524288, "entries": [{"domain": "github.com", "type": "A", "answer": "20.205.243.166", "ttl": 42, "hits": 3}]}`)})
	add("DELETE /api/v1/dns/cache", Doc{Title: "清空缓存", Query: []Field{opt("domain", "string", "只清除这个域名；不传则全部清空")}, Response: raw(okResp)})
	add("GET /ws/dns", Doc{Title: "实时查询日志", Desc: wsNote + "每条消息是一条或一批查询记录。",
		Response: raw(`{"id": "q_1", "time": 1796095664946, "clientIp": "172.30.0.5", "client": "qbittorrent", "domain": "github.com", "qtype": "A", "upstream": "ds_2", "durationMs": 21, "answer": "20.205.243.166", "status": "ok"}`)})

	// ---- 监控（M5） ----
	add("DELETE /api/v1/connections/{id}", Doc{Title: "断开连接", Desc: "连接不存在或已关闭 404；内核未运行 409。", Params: idParam("连接"), Response: raw(okResp)})
	add("DELETE /api/v1/connections", Doc{Title: "批量断开连接", Desc: "不传请求体（或省略 ids）表示断开全部；ids 为空数组时不断开任何连接。closed 只计实际存在的连接。内核未运行 409。",
		Body: []Field{opt("ids", "string[]", "要断开的连接 ID")}, Example: raw(`{"ids": ["conn_1"]}`), Response: raw(`{"closed": 1}`)})
	add("GET /ws/connections", Doc{Title: "实时连接", Desc: wsNote + "每秒推送当前全部连接（速度由相邻两次快照算出）。内核未运行时握手 409；推送中内核停止以 1013 关闭。"})
	add("GET /api/v1/traffic/live", Doc{Title: "实时速率缓冲",
		Desc:     "返回后台常驻采集器保留的最近实时上下行速率（默认 60 秒，最多 300 秒），用于页面打开或刷新时立即恢复实时曲线。",
		Query:    []Field{opt("window", "number", "返回最近秒数（1-300，默认 60）")},
		Response: raw(`{"points": [{"t": 1765700000000, "up": 1024, "down": 65536}]}`)})
	add("GET /api/v1/traffic/history", Doc{Title: "历史流量",
		Query:    []Field{req("range", `"24h" | "7d" | "30d" | "12m"`, "时间范围"), req("groupBy", `"container" | "node" | "outbound"`, "分组维度")},
		Response: raw(`{"range": "24h", "groupBy": "container", "keys": ["qbittorrent"], "buckets": [{"t": "2026-12-01T10:00:00Z", "qbittorrent": 1048576}], "totals": [{"key": "qbittorrent", "up": 1024, "down": 1048576}]}`)})
	add("GET /ws/traffic", Doc{Title: "实时流量", Desc: wsNote + "每秒推送一次上下行速率（来自内核 /traffic）。内核未运行时握手 409；流中断以 1013 关闭。",
		Response: raw(`{"up": 1024, "down": 65536}`)})
	add("GET /ws/events", Doc{Title: "事件流", Desc: wsNote + "推送连上之后真实发生的系统事件（配置草稿变化、应用成功/失败、订阅/规则集刷新、容器变化、内核状态），每条消息一个事件，不回放。",
		Response: raw(`{"topic": "config.applied", "time": 1796095664946, "payload": {"revision": 3}}`)})

	// ---- 运维（M6） ----
	add("GET /api/v1/auth/tokens", Doc{Title: "API Token 列表", Desc: "不返回 Token 明文。",
		Response: raw(`[{"id": "t_1", "name": "Home Assistant", "prefix": "dft_ab12", "createdAt": "2026-12-01T10:00:00Z", "lastUsed": null, "scope": "read"}]`)})
	add("POST /api/v1/auth/tokens", Doc{Title: "创建 API Token", Desc: "明文（secret）只在创建时返回一次。",
		Body:    []Field{req("name", "string", "名称"), req("scope", `"read" | "write"`, "权限")},
		Example: raw(`{"name": "Home Assistant", "scope": "read"}`), Response: raw(`{"id": "t_1", "name": "Home Assistant", "prefix": "dft_ab12", "createdAt": "2026-12-01T10:00:00Z", "lastUsed": null, "scope": "read", "secret": "dft_…"}`)})
	add("DELETE /api/v1/auth/tokens/{id}", Doc{Title: "吊销 API Token", Params: idParam("Token"), Response: raw(okResp)})
	access := `{"enabled": false, "cidrs": ["192.168.0.0/16", "100.64.0.0/10"], "loginRateLimit": 10}`
	add("GET /api/v1/auth/access", Doc{Title: "访问控制", Response: raw(access)})
	add("PUT /api/v1/auth/access", Doc{Title: "修改访问控制", Desc: "限制哪些来源可以访问面板；注意别把自己挡在外面。",
		Body:    []Field{req("enabled", "boolean", "是否启用来源限制"), req("cidrs", "string[]", "允许的来源网段"), req("loginRateLimit", "number", "登录限流：每分钟最多尝试次数 1–100")},
		Example: raw(access), Response: raw(access)})
	add("GET /api/v1/export", Doc{Title: "导出备份", Desc: "导出全部配置；按导出范围和脱敏规则处理密钥。", Response: raw(`{"version": 1, "exportedAt": "2026-12-01T10:00:00Z"}`)})
	add("POST /api/v1/import", Doc{Title: "导入备份", Desc: "请求体是 GET /api/v1/export 导出的内容。" + draftNote,
		Body: []Field{req("(导出的 JSON)", "object", "完整的备份内容")}, Example: raw(`{"version": 1}`), Response: raw(okResp)})
}
