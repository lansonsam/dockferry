package config

import (
	"crypto/sha256"
	"dockferry.local/core/internal/groupfilter"
	"encoding/json"
	"fmt"
	"net"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// 配置生成：草稿资源表 → sing-box config.json。结构与字段映射对齐
// web/mocks/db.ts 的 buildConfig（字段级），有意的偏离在注释里写明：
//   - 凭据用真实值（mock 里 password 是脱敏的 "******" 展示假数据）；
//   - loadbalance 不写 `_note` 调试键（sing-box 严格模式会拒绝未知字段）；
//   - wireguard 补 pre_shared_key（mock 漏了，schema 里有该字段）；
//   - 组引用校验比 mock 严格：mock 静默过滤悬空成员，这里在生成阶段报中文错误
//     （backend-design §5 的“非法/冲突不破坏旧配置”要求在应用前拦下来）。
//
// Generate 是纯函数，不需要内核——pending 的 after 和 apply 候选都走这里。

// Generate 由输入生成配置文本（紧凑 JSON，存库用）和人类可读版本。
// 返回错误是中文错误列表（引用校验），errs 非空时没有产出。
func Generate(in Input) (pretty, compact []byte, errs []string) {
	outbounds, refErrs := buildOutbounds(in)
	errs = append(errs, refErrs...)
	route := buildRoute(in, &errs)
	dnsSection := buildDNS(in, &errs)
	inbounds := buildInbounds(in)

	fetchInbound, fetchRules := buildFetch(in)
	if fetchInbound != nil {
		inbounds = append(inbounds, fetchInbound)
		// 插在协议和私网保护规则之后、模式兜底和用户规则之前：下载流量只按 auth_user 走指定出站。
		rules := route["rules"].([]any)
		head := min(4, len(rules))
		merged := append(append(append([]any{}, rules[:head]...), fetchRules...), rules[head:]...)
		route["rules"] = merged
	}

	// 1.14 缓存自动记录 selector。面板显式切换后换命名空间，避免旧选择覆盖新的 default。
	choices := map[string][]string{}
	for _, g := range in.Groups {
		if strOr(g, "type", "") == "selector" {
			choices[strOr(g, "tag", "")] = []string{strOr(g, "selected", ""), strOr(g, "selection_epoch", "")}
		}
	}
	key, _ := json.Marshal(choices)
	cfg := map[string]any{
		"log":       map[string]any{"level": generalFrom(in.General).LogLevel, "timestamp": true},
		"dns":       dnsSection,
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route":     route,
		"experimental": map[string]any{
			"cache_file": map[string]any{"enabled": true, "path": "dockferry.db", "cache_id": fmt.Sprintf("df-%x", sha256.Sum256(key))},
			"clash_api":  map[string]any{"external_controller": in.ClashAPI},
		},
	}
	// sing-box 1.12 起出站拨号必须有域名解析器（1.14 缺省直接拒绝启动）。
	// 节点地址的解析不能走代理（解析代理服务器自己会绕成环），取第一个直连上游，没有就用系统解析器。
	route["default_domain_resolver"] = bootstrapTag(in.DNSServers)

	// override 深合并（对齐 mock deepMerge：对象递归合并，其余覆盖）。
	if in.Override.Enabled && strings.TrimSpace(in.Override.JSON) != "" {
		var patch map[string]any
		if err := json.Unmarshal([]byte(in.Override.JSON), &patch); err == nil && patch != nil {
			deepMerge(cfg, patch)
		}
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}
	compact, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, []string{"序列化配置失败: " + err.Error()}
	}
	pretty, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, nil, []string{"序列化配置失败: " + err.Error()}
	}
	return pretty, compact, nil
}

func deepMerge(target, src map[string]any) {
	for k, v := range src {
		t, tok := target[k].(map[string]any)
		vm, vok := v.(map[string]any)
		if tok && vok {
			deepMerge(t, vm)
		} else {
			target[k] = v
		}
	}
}

// buildFetch 生成面板经指定出站下载用的回环 http 入站（tag fetch-in）和对应路由规则：
// 每个被规则集或启用的 DNS 上游引用的非直连出站一个用户（fetch-1、fetch-2……按首次出现顺序，输出稳定），
// 规则按 auth_user 送到该出站，其余 fetch-in 流量拒绝。没有引用或缺少参数时都返回 nil。
// 面板侧对它发 HTTP CONNECT（platform/singbox ruleset_dial.go）。
func buildFetch(in Input) (inbound map[string]any, rules []any) {
	if in.Fetch.Addr == "" || in.Fetch.Password == "" {
		return nil, nil
	}
	host, portText, err := net.SplitHostPort(in.Fetch.Addr)
	port, perr := strconv.Atoi(portText)
	if err != nil || perr != nil || port <= 0 {
		return nil, nil
	}
	detours := []string{}
	seen := map[string]bool{}
	add := func(d string) {
		if d == "" || d == "direct" || seen[d] {
			return
		}
		seen[d] = true
		detours = append(detours, d)
	}
	for _, rs := range in.Rulesets {
		add(strOr(rs, "detour", ""))
	}
	// 经代理的 DNS 上游也要一条通道：/dns/servers/{id}/test 经它走对应出站测试。
	for _, d := range in.DNSServers {
		if boolOr(d, "enabled", true) {
			add(strOr(d, "detour", ""))
		}
	}
	if len(detours) == 0 {
		return nil, nil
	}
	users := []any{}
	for i, d := range detours {
		user := "fetch-" + strconv.Itoa(i+1)
		users = append(users, map[string]any{"username": user, "password": in.Fetch.Password})
		rules = append(rules, map[string]any{
			"inbound": []string{"fetch-in"}, "auth_user": []string{user}, "action": "route", "outbound": d,
		})
	}
	rules = append(rules, map[string]any{"inbound": []string{"fetch-in"}, "action": "reject"})
	inbound = map[string]any{"type": "http", "tag": "fetch-in", "listen": host, "listen_port": port, "users": users}
	return inbound, rules
}

// buildInbounds：mixed + dns-in 常驻，tproxy 只在 Linux 生成（dns-in 见 generate_dns.go）——
// tproxy 依赖 Linux 内核的透明代理能力，Windows / macOS 上 sing-box 连监听都建不起来
// （而且容器分流只在 Linux 部署形态里走透明代理，桌面平台本来就没有 tproxy 流量来源）。
func buildInbounds(in Input) []any {
	g := generalFrom(in.General)
	listen := "127.0.0.1"
	if g.AllowLan {
		listen = "0.0.0.0"
	}
	out := []any{
		map[string]any{"type": "mixed", "tag": "mixed-in", "listen": listen, "listen_port": g.MixedPort},
	}
	if runtime.GOOS == "linux" {
		out = append(out,
			map[string]any{"type": "tproxy", "tag": "tproxy-in", "listen": "::", "listen_port": g.TProxyPort})
	}
	return append(out, dnsInbounds(in)...)
}

// groupMembers 解析一个策略组的最终成员列表：显式成员 + filter 正则命中的启用节点，
// 去重并保持顺序（对齐 mock groupMembers）。显式成员里悬空的引用交给调用方校验。
func groupMembers(in Input, gr Row, nodeNames map[string]bool) (members []string, invalid bool) {
	names := []string{}
	for _, n := range enabledNodes(in) {
		names = append(names, strOr(n, "name", ""))
	}
	return groupfilter.Members(strOr(gr, "type", ""), strOr(gr, "filter", ""), strOr(gr, "exclude_filter", ""), strSlice(jarr(gr["members"])), names), false
}

func enabledNodes(in Input) []Row {
	out := []Row{}
	for _, n := range in.Nodes {
		if boolOr(n, "enabled", true) {
			out = append(out, n)
		}
	}
	return out
}

// buildOutbounds 生成策略组出站 + 节点出站 + direct，同时做引用校验：
// 显式成员必须指向启用节点、其他组或 direct；组成员之间不能循环引用。
// 返回错误列表（中文），为空表示引用全部有效。
func buildOutbounds(in Input) ([]any, []string) {
	var errs []string
	nodeOK := map[string]bool{}
	nodeExists := map[string]bool{}
	for _, n := range in.Nodes {
		name := strOr(n, "name", "")
		nodeExists[name] = true
		if boolOr(n, "enabled", true) {
			nodeOK[name] = true
		}
	}
	groupOK := map[string]bool{}
	for _, gr := range in.Groups {
		groupOK[strOr(gr, "tag", "")] = true
	}

	// 循环引用检测：组 → 组 的有向图上做 DFS。
	graph := map[string][]string{}
	for _, gr := range in.Groups {
		tag := strOr(gr, "tag", "")
		deps := []string{}
		for _, m := range strSlice(jarr(gr["members"])) {
			if groupOK[m] {
				deps = append(deps, m)
			}
		}
		graph[tag] = deps
	}
	if cycles := findCycles(graph); len(cycles) > 0 {
		for _, c := range cycles {
			errs = append(errs, "策略组存在循环引用："+strings.Join(c, " → "))
		}
	}

	outbounds := []any{}
	for _, gr := range in.Groups {
		tag := strOr(gr, "tag", "")
		members, _ := groupMembers(in, gr, nodeOK)
		// 悬空引用校验：显式成员（不是 filter 匹配出来的）必须存在。
		for _, m := range strSlice(jarr(gr["members"])) {
			switch {
			case m == "direct" || groupOK[m]:
			case nodeOK[m]:
			case nodeExists[m]:
				errs = append(errs, fmt.Sprintf("策略组「%s」的成员「%s」是已停用的节点", tag, m))
			default:
				errs = append(errs, fmt.Sprintf("策略组「%s」的成员「%s」不存在", tag, m))
			}
		}
		// filter 匹配进来的悬空名字不可能出现（它们本来就来自现存节点），只过滤一遍保险。
		valid := []string{}
		for _, m := range members {
			if m == "direct" || groupOK[m] || nodeOK[m] {
				valid = append(valid, m)
			}
		}
		if len(valid) == 0 {
			errs = append(errs, fmt.Sprintf("策略组「%s」没有可用成员，请调整匹配或排除条件", tag))
		}
		common := map[string]any{"tag": tag, "outbounds": valid}
		switch strOr(gr, "type", "") {
		case "selector":
			if sel, ok := gr["selected"].(string); ok && sel != "" && slices.Contains(valid, sel) {
				common["default"] = sel
			}
			common["type"] = "selector"
		case "loadbalance":
			// M2 用 urltest 近似负载均衡语义（mock 同样如此；tolerance 9999 表示不淘汰）。
			common["type"] = "urltest"
			common["url"] = strOr(gr, "test_url", "")
			common["interval"] = strconv.Itoa(intOr(gr, "interval_sec", 600)) + "s"
			common["tolerance"] = 9999
		default: // urltest / fallback 在 sing-box 里都是 urltest 出站族
			common["type"] = "urltest"
			common["url"] = strOr(gr, "test_url", "")
			common["interval"] = strconv.Itoa(intOr(gr, "interval_sec", 600)) + "s"
			common["tolerance"] = intOr(gr, "tolerance_ms", 120)
		}
		if common["type"] == "urltest" && intOr(gr, "interval_sec", 600) > 1800 {
			// 测速间隔不能超过内核的空闲超时。
			common["idle_timeout"] = common["interval"]
		}
		outbounds = append(outbounds, common)
	}
	for _, n := range enabledNodes(in) {
		node := nodeOutbound(n)
		if host := strOr(n, "server", ""); host != "" && net.ParseIP(host) == nil {
			node["domain_resolver"] = bootstrapTag(in.DNSServers)
		}
		outbounds = append(outbounds, node)
	}
	outbounds = append(outbounds, map[string]any{"type": "direct", "tag": "direct"})
	return outbounds, dedupe(errs)
}

// findCycles 在组引用图上找所有循环（DFS 三色标记），返回成环的链。
func findCycles(graph map[string][]string) [][]string {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[string]int{}
	var cycles [][]string
	seenCycle := map[string]bool{}
	var stack []string
	var visit func(node string)
	visit = func(node string) {
		if color[node] == gray {
			// 找到环：截取 stack 里从 node 开始的部分。
			start := -1
			for i, s := range stack {
				if s == node {
					start = i
					break
				}
			}
			if start >= 0 {
				cycle := append(append([]string{}, stack[start:]...), node)
				key := strings.Join(cycle, "|")
				if !seenCycle[key] {
					seenCycle[key] = true
					cycles = append(cycles, cycle)
				}
			}
			return
		}
		if color[node] != white {
			return
		}
		color[node] = gray
		stack = append(stack, node)
		for _, dep := range graph[node] {
			visit(dep)
		}
		stack = stack[:len(stack)-1]
		color[node] = black
	}
	keys := sortedKeysOfGraph(graph)
	for _, k := range keys {
		visit(k)
	}
	return cycles
}

func sortedKeysOfGraph(graph map[string][]string) []string {
	keys := make([]string, 0, len(graph))
	for k := range graph {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// nodeOutbound 把一行节点映射成 sing-box 出站（对齐 mock nodeOutbound 的字段结构，
// 协议专属字段从 options 取，键名是前端 camelCase）。
func nodeOutbound(n Row) map[string]any {
	protocol := strOr(n, "protocol", "")
	opts := optMap(n)
	out := map[string]any{
		"type":        protocol,
		"tag":         strOr(n, "name", ""),
		"server":      strOr(n, "server", ""),
		"server_port": intOr(n, "port", 0),
	}

	str := func(k string) string { s, _ := opts[k].(string); return s }
	num := func(k string) int { return intOr(opts, k, 0) }
	bln := func(k string) bool { v, _ := opts[k].(bool); return v }

	// transport：mock 里 vmess 总是带 path（ws/http 用 path，grpc 用 service_name）；
	// vless/trojan 的 transport 不带 path（schema 里它们没有这个字段）。
	transport := func(withPath bool) map[string]any {
		t := str("transport")
		if t == "" || t == "tcp" {
			return nil
		}
		if t == "grpc" {
			if withPath {
				return map[string]any{"transport": map[string]any{"type": "grpc", "service_name": str("path")}}
			}
			return map[string]any{"transport": map[string]any{"type": "grpc"}}
		}
		if withPath {
			return map[string]any{"transport": map[string]any{"type": t, "path": str("path")}}
		}
		return map[string]any{"transport": map[string]any{"type": t}}
	}
	tls := func(enabled bool, extra map[string]any) map[string]any {
		if !enabled {
			return nil
		}
		t := map[string]any{"enabled": true}
		if sni := str("sni"); sni != "" {
			t["server_name"] = sni
		}
		for k, v := range extra {
			if v == nil {
				continue
			}
			t[k] = v
		}
		return map[string]any{"tls": t}
	}
	merge := func(parts ...map[string]any) {
		for _, p := range parts {
			for k, v := range p {
				out[k] = v
			}
		}
	}

	switch protocol {
	case "vmess":
		out["uuid"] = str("uuid")
		out["alter_id"] = num("alterId")
		out["security"] = str("security")
		merge(tls(bln("tls"), nil), transport(true))
	case "vless":
		out["uuid"] = str("uuid")
		if flow := str("flow"); flow != "" {
			out["flow"] = flow
		}
		extra := map[string]any{
			"utls": map[string]any{"enabled": true, "fingerprint": str("fingerprint")},
		}
		if bln("reality") {
			extra["reality"] = map[string]any{"enabled": true, "public_key": str("publicKey"), "short_id": str("shortId")}
		}
		merge(tls(bln("tls"), extra), transport(false))
	case "trojan":
		out["password"] = str("password")
		extra := map[string]any{}
		if bln("insecure") {
			extra["insecure"] = true
		}
		merge(tls(true, extra), transport(false))
	case "shadowsocks":
		out["method"] = str("method")
		out["password"] = str("password")
		// 合同里 plugin 是「名称;k=v;…」一整串；sing-box 要拆成 plugin（名字）+ plugin_opts（参数）。
		if plugin := str("plugin"); plugin != "" {
			name, opts, _ := strings.Cut(plugin, ";")
			out["plugin"] = name
			if opts != "" {
				out["plugin_opts"] = opts
			}
		}
	case "hysteria2":
		out["password"] = str("password")
		out["up_mbps"] = num("upMbps")
		out["down_mbps"] = num("downMbps")
		if obfs := str("obfsPassword"); obfs != "" {
			out["obfs"] = map[string]any{"type": "salamander", "password": obfs}
		}
		extra := map[string]any{}
		if bln("insecure") {
			extra["insecure"] = true
		}
		merge(tls(true, extra))
	case "tuic":
		out["uuid"] = str("uuid")
		out["password"] = str("password")
		out["congestion_control"] = str("congestion")
		alpn := []string{}
		for _, a := range strings.Split(str("alpn"), ",") {
			if a = strings.TrimSpace(a); a != "" {
				alpn = append(alpn, a)
			}
		}
		merge(tls(true, map[string]any{"alpn": alpn}))
	case "anytls":
		// anytls 总是跑在 TLS 上；空闲会话参数用 sing-box 默认值（30s/30s/0），
		// 主流机场订阅给的就是这组值，不进表单。
		out["password"] = str("password")
		extra := map[string]any{}
		alpn := []string{}
		for _, a := range strings.Split(str("alpn"), ",") {
			if a = strings.TrimSpace(a); a != "" {
				alpn = append(alpn, a)
			}
		}
		if len(alpn) > 0 {
			extra["alpn"] = alpn
		}
		if fp := str("fingerprint"); fp != "" {
			extra["utls"] = map[string]any{"enabled": true, "fingerprint": fp}
		}
		if bln("insecure") {
			extra["insecure"] = true
		}
		merge(tls(true, extra))
	case "wireguard":
		out["local_address"] = []string{str("localAddress")}
		out["private_key"] = str("privateKey")
		out["peer_public_key"] = str("peerPublicKey")
		if psk := str("preSharedKey"); psk != "" {
			out["pre_shared_key"] = psk
		}
		out["mtu"] = num("mtu")
	case "socks":
		out["version"] = "5"
		if u := str("username"); u != "" {
			out["username"] = u
		}
		if p := str("password"); p != "" {
			out["password"] = p
		}
	case "http":
		if u := str("username"); u != "" {
			out["username"] = u
		}
		if p := str("password"); p != "" {
			out["password"] = p
		}
		merge(tls(bln("tls"), nil))
	}
	return out
}

// buildRoute 生成 route 段（对齐 mock）：sniff 规则、hijack-dns、按模式的转发规则、rule_set。
// 引用校验：启用规则的 outbound 必须指向存在的组 / direct / block；rule_set 引用必须存在；
// final 和 global 模式用到的「节点选择」组必须存在。
func buildRoute(in Input, errs *[]string) map[string]any {
	g := generalFrom(in.General)
	groupOK := map[string]bool{}
	for _, gr := range in.Groups {
		groupOK[strOr(gr, "tag", "")] = true
	}
	rulesetOK := map[string]bool{}
	for _, rs := range in.Rulesets {
		rulesetOK[strOr(rs, "tag", "")] = true
	}

	validOutbound := func(tag string) bool {
		return tag == "direct" || tag == "block" || groupOK[tag]
	}

	rules := []any{
		sniffRule(g),
		map[string]any{"protocol": "dns", "action": "hijack-dns"},
	}
	// 任何模式均先保护局域网及共享地址段，避免被全局或容器默认代理截获。
	rules = append(rules, map[string]any{"ip_is_private": true, "action": "route", "outbound": "direct"},
		map[string]any{"ip_cidr": []string{"100.64.0.0/10", "169.254.0.0/16", "fe80::/10"}, "action": "route", "outbound": "direct"})
	switch g.Mode {
	case "direct":
		rules = append(rules, map[string]any{"action": "route", "outbound": "direct"})
	case "global":
		rules = append(rules, map[string]any{"action": "route", "outbound": "节点选择"})
	default: // rule
		for _, r := range in.Rules {
			if !boolOr(r, "enabled", true) {
				continue
			}
			outbound := strOr(r, "outbound", "")
			if !validOutbound(outbound) {
				*errs = append(*errs, fmt.Sprintf("路由规则「%s」的出站「%s」不存在（规则被跳过）", ruleLabel(r), outbound))
				continue
			}
			rule, refErrs := ruleOut(r, rulesetOK)
			if refErrs != "" {
				*errs = append(*errs, fmt.Sprintf("路由规则「%s」%s（规则被跳过）", ruleLabel(r), refErrs))
				continue
			}
			rules = append(rules, rule)
		}
		// 分流规则未命中时，按来源地址使用容器指定的默认出站。
		for _, c := range in.Containers {
			outbound := strOr(c, "outbound", "rule")
			ip := strOr(c, "ip", "")
			if !boolOr(c, "proxied", false) || ip == "" || outbound == "rule" || outbound == "" {
				continue
			}
			if !validOutbound(outbound) {
				*errs = append(*errs, fmt.Sprintf("容器「%s」的出站「%s」不存在（规则被跳过）", strOr(c, "name", ""), outbound))
				continue
			}
			rule := map[string]any{"source_ip_cidr": []string{ip + "/32"}, "action": "route", "outbound": outbound}
			if outbound == "block" {
				rule = map[string]any{"source_ip_cidr": []string{ip + "/32"}, "action": "reject"}
			}
			rules = append(rules, rule)
		}

	}
	if !groupOK["节点选择"] {
		*errs = append(*errs, "缺少名为「节点选择」的策略组（路由 final 和全局模式的默认出站指向它）")
	}

	ruleSets := []any{}
	for _, rs := range in.Rulesets {
		entry := map[string]any{
			"type":            "remote",
			"tag":             strOr(rs, "tag", ""),
			"format":          strOr(rs, "format", "binary"),
			"url":             strOr(rs, "url", ""),
			"update_interval": strconv.Itoa(intOr(rs, "update_interval_hours", 24)) + "h",
		}
		// 1.14 起用 http_client 指定下载出站（download_detour 已弃用，1.16 删除）。
		// 直连（空串或 direct，与面板手动刷新的语义一致）时不写：sing-box 1.14 遇到
		// detour 指向空的 direct 出站会报 "detour to an empty direct outbound makes no sense" 拒绝启动。
		if detour := strOr(rs, "detour", ""); detour != "" && detour != "direct" {
			entry["http_client"] = map[string]any{"detour": detour}
		}
		ruleSets = append(ruleSets, entry)
	}

	return map[string]any{
		"rules":                 rules,
		"rule_set":              ruleSets,
		"final":                 "节点选择",
		"auto_detect_interface": true,
	}
}

// sniffRule 对齐 mock：sniff 规则总是存在，override_destination 只在启用时写。
// （mock 里 settings.sniff 不参与生成，这是 mock 的既定行为，M4 再评估。）
func sniffRule(g generalSettings) map[string]any {
	m := map[string]any{"action": "sniff"}
	if g.SniffOverrideDestination {
		m["override_destination"] = true
	}
	return m
}

func ruleLabel(r Row) string {
	if note := strOr(r, "note", ""); note != "" {
		return note
	}
	return strOr(r, "type", "")
}

// ruleOut 把一条路由规则映射成 sing-box rule（对齐 mock ruleOut）。
// 返回引用了不存在规则集时的中文错误（空串表示无错误）。
func ruleOut(r Row, rulesetOK map[string]bool) (map[string]any, string) {
	condErr := ""
	cond := func(typ string, values []string) map[string]any {
		switch typ {
		case "port":
			ranges := []string{}
			ports := []int{}
			for _, v := range values {
				if strings.Contains(v, "-") {
					ranges = append(ranges, strings.Replace(v, "-", ":", 1))
				} else if p, err := strconv.Atoi(v); err == nil {
					ports = append(ports, p)
				}
			}
			return map[string]any{"port_range": ranges, "port": ports}
		case "geosite", "geoip":
			sets := make([]string, 0, len(values))
			for _, v := range values {
				sets = append(sets, typ+"-"+v)
			}
			for _, s := range sets {
				if !rulesetOK[s] {
					condErr = fmt.Sprintf("引用的规则集「%s」不存在", s)
				}
			}
			return map[string]any{"rule_set": sets}
		case "rule_set":
			for _, v := range values {
				if !rulesetOK[v] {
					condErr = fmt.Sprintf("引用的规则集「%s」不存在", v)
				}
			}
			return map[string]any{"rule_set": values}
		default:
			return map[string]any{typ: values}
		}
	}
	m := map[string]any{}
	typ := strOr(r, "type", "")
	if typ == "logical" {
		inner := []any{}
		for _, c := range jarr(r["conditions"]) {
			cm := jmap(c)
			inner = append(inner, cond(strOr(cm, "type", ""), strSlice(jarr(cm["values"]))))
		}
		m["type"] = "logical"
		m["mode"] = strOr(r, "logical_mode", "and")
		m["rules"] = inner
	} else {
		for k, v := range cond(typ, strSlice(jarr(r["match_values"]))) {
			m[k] = v
		}
	}
	if boolOr(r, "invert", false) {
		m["invert"] = true
	}
	if strOr(r, "outbound", "") == "block" {
		m["action"] = "reject"
	} else {
		m["action"] = "route"
		m["outbound"] = strOr(r, "outbound", "")
	}
	return m, condErr
}
