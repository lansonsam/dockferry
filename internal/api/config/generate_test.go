package config

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// 测试输入构造：行数据直接用列名 → 值的形态（和 scanRows 的输出一致）。

func nodeRow(name, protocol string, enabled bool, options map[string]any) Row {
	return Row{
		"id": "n-" + name, "position": 1, "name": name, "protocol": protocol,
		"server": "example.com", "port": float64(443), "region": "",
		"options": options, "enabled": enabled,
	}
}

func groupRow(tag, typ string, members []string, filter string) Row {
	arr := []any{}
	for _, m := range members {
		arr = append(arr, m)
	}
	return Row{
		"id": "g-" + tag, "position": 1, "tag": tag, "type": typ,
		"members": arr, "filter": filter, "test_url": "https://www.gstatic.com/generate_204",
		"interval_sec": float64(300), "tolerance_ms": float64(50),
	}
}

func baseInput() Input {
	return Input{
		Nodes: []Row{
			nodeRow("香港 01", "shadowsocks", true, map[string]any{"method": "aes-256-gcm", "password": "secret", "plugin": ""}),
			nodeRow("日本 01", "vless", true, map[string]any{
				"uuid": "a3e7c9d4-1234-4abc-8def-0123456789ab", "flow": "xtls-rprx-vision",
				"transport": "tcp", "tls": true, "sni": "a.com", "reality": true,
				"publicKey": "pk", "shortId": "ab", "fingerprint": "chrome",
			}),
		},
		Groups: []Row{
			groupRow("节点选择", "selector", []string{"自动选择", "香港 01"}, ""),
			groupRow("自动选择", "urltest", nil, "香港|日本"),
		},
		Rules: []Row{
			{"id": "r1", "type": "domain_suffix", "match_values": []any{"example.com"},
				"logical_mode": "and", "conditions": []any{}, "invert": false,
				"outbound": "节点选择", "note": "", "enabled": true, "position": 1},
		},
		Rulesets: []Row{
			{"id": "rs1", "tag": "geosite-cn", "url": "https://example.com/x.srs", "format": "binary",
				"update_interval_hours": float64(24), "detour": "direct"},
		},
		ClashAPI: "127.0.0.1:9090",
	}
}

func parse(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("generated config is not JSON: %v", err)
	}
	return m
}

// 带插件的 ss 节点：拆成 sing-box 的 plugin（名字）+ plugin_opts（参数串）。
func TestGenerateSSPluginSplit(t *testing.T) {
	in := baseInput()
	in.Nodes[0]["options"] = map[string]any{
		"method": "aes-256-gcm", "password": "secret", "plugin": "obfs-local;obfs=http;obfs-host=cdn.example.com"}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	for _, ob := range cfg["outbounds"].([]any) {
		m := ob.(map[string]any)
		if m["type"] == "shadowsocks" {
			if m["plugin"] != "obfs-local" || m["plugin_opts"] != "obfs=http;obfs-host=cdn.example.com" {
				t.Fatalf("plugin split = %v / %v", m["plugin"], m["plugin_opts"])
			}
			return
		}
	}
	t.Fatal("no shadowsocks outbound found")
}

func TestGenerateBasicStructure(t *testing.T) {
	pretty, compact, errs := Generate(baseInput())
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)

	// 顶层结构
	for _, key := range []string{"log", "dns", "inbounds", "outbounds", "route", "experimental"} {
		if _, ok := cfg[key]; !ok {
			t.Fatalf("missing top-level key %q", key)
		}
	}
	exp := cfg["experimental"].(map[string]any)
	if exp["clash_api"].(map[string]any)["external_controller"] != "127.0.0.1:9090" {
		t.Fatalf("clash_api = %v", exp)
	}

	// outbounds：两个组 + 两个节点 + direct
	outbounds := cfg["outbounds"].([]any)
	if len(outbounds) != 5 {
		t.Fatalf("outbounds = %d, want 5", len(outbounds))
	}
	first := outbounds[0].(map[string]any)
	if first["type"] != "selector" || first["tag"] != "节点选择" {
		t.Fatalf("first outbound = %v", first)
	}
	members := first["outbounds"].([]any)
	if len(members) != 2 || members[0] != "自动选择" || members[1] != "香港 01" {
		t.Fatalf("selector members = %v", members)
	}
	// urltest 组：filter 正则命中两个启用节点
	second := outbounds[1].(map[string]any)
	if second["type"] != "urltest" || second["interval"] != "300s" {
		t.Fatalf("urltest outbound = %v", second)
	}
	autoMembers := second["outbounds"].([]any)
	if len(autoMembers) != 2 {
		t.Fatalf("filter members = %v", autoMembers)
	}
	// 节点出站：字段映射抽查
	ssNode := outbounds[2].(map[string]any)
	if ssNode["type"] != "shadowsocks" || ssNode["tag"] != "香港 01" ||
		ssNode["method"] != "aes-256-gcm" || ssNode["password"] != "secret" ||
		ssNode["server_port"] != float64(443) {
		t.Fatalf("ss outbound = %v", ssNode)
	}
	if _, leaked := ssNode["plugin"]; leaked {
		t.Fatal("empty plugin should be omitted")
	}
	vlessNode := outbounds[3].(map[string]any)
	tls := vlessNode["tls"].(map[string]any)
	if tls["enabled"] != true || tls["server_name"] != "a.com" {
		t.Fatalf("vless tls = %v", tls)
	}
	reality := tls["reality"].(map[string]any)
	if reality["public_key"] != "pk" || reality["short_id"] != "ab" {
		t.Fatalf("vless reality = %v", reality)
	}
	if vlessNode["flow"] != "xtls-rprx-vision" {
		t.Fatalf("vless flow = %v", vlessNode["flow"])
	}
	direct := outbounds[4].(map[string]any)
	if direct["type"] != "direct" || direct["tag"] != "direct" {
		t.Fatalf("direct outbound = %v", direct)
	}

	// route：sniff + hijack-dns + 规则 + final + rule_set
	route := cfg["route"].(map[string]any)
	if route["final"] != "节点选择" || route["auto_detect_interface"] != true {
		t.Fatalf("route = %v", route)
	}
	rules := route["rules"].([]any)
	if len(rules) != 5 {
		t.Fatalf("route.rules = %d, want 5", len(rules))
	}
	r0 := rules[0].(map[string]any)
	if r0["action"] != "sniff" {
		t.Fatalf("first rule = %v", r0)
	}
	r2 := rules[4].(map[string]any)
	if r2["action"] != "route" || r2["outbound"] != "节点选择" {
		t.Fatalf("domain rule = %v", r2)
	}
	if dv, ok := r2["domain_suffix"].([]any); !ok || dv[0] != "example.com" {
		t.Fatalf("domain_suffix = %v", r2)
	}
	ruleSets := route["rule_set"].([]any)
	if len(ruleSets) != 1 {
		t.Fatalf("rule_set = %v", ruleSets)
	}
	rs := ruleSets[0].(map[string]any)
	if rs["type"] != "remote" || rs["tag"] != "geosite-cn" || rs["update_interval"] != "24h" {
		t.Fatalf("rule_set entry = %v", rs)
	}
	// 直连下载不写 http_client：sing-box 1.14 拒绝 detour 指向空的 direct 出站（NAS 实测启动失败）。
	if _, ok := rs["http_client"]; ok {
		t.Fatalf("直连规则集不应生成 http_client: %v", rs["http_client"])
	}
	if _, ok := rs["download_detour"]; ok {
		t.Fatal("download_detour 已弃用，不应再生成")
	}

	// inbounds：tproxy 只在 Linux 生成（Windows/macOS 内核起不来），dns-in 总是最后一个。
	inbounds := cfg["inbounds"].([]any)
	wantInbounds := 3
	if runtime.GOOS != "linux" {
		wantInbounds = 2
	}
	if len(inbounds) != wantInbounds {
		t.Fatalf("inbounds = %d", len(inbounds))
	}
	mixed := inbounds[0].(map[string]any)
	if mixed["type"] != "mixed" || mixed["listen_port"] != float64(17890) || mixed["listen"] != "0.0.0.0" {
		t.Fatalf("mixed inbound = %v", mixed)
	}

	// dns：local-hosts 总是存在；没有上游时补系统解析器 local，final 和出站域名解析都指向它
	dns := cfg["dns"].(map[string]any)
	servers := dns["servers"].([]any)
	tags := map[string]string{}
	for _, s := range servers {
		m := s.(map[string]any)
		tags[m["tag"].(string)] = m["type"].(string)
	}
	if tags["local-hosts"] != "hosts" || tags["local"] != "local" {
		t.Fatalf("dns servers = %v", servers)
	}
	if dns["final"] != "local" {
		t.Fatalf("dns final = %v", dns["final"])
	}
	if r := cfg["route"].(map[string]any)["default_domain_resolver"]; r != "local" {
		t.Fatalf("default_domain_resolver = %v", r)
	}
	if len(pretty) == 0 || !strings.Contains(string(pretty), "\n") {
		t.Fatal("pretty output empty or not indented")
	}
}

func TestGeneratePortRuleSplit(t *testing.T) {
	in := baseInput()
	in.Rules = []Row{
		{"id": "r1", "type": "port", "match_values": []any{"6881-6889", "51413"},
			"logical_mode": "and", "conditions": []any{}, "outbound": "direct", "enabled": true},
	}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	rules := cfg["route"].(map[string]any)["rules"].([]any)
	rule := rules[len(rules)-1].(map[string]any)
	ranges := rule["port_range"].([]any)
	ports := rule["port"].([]any)
	if len(ranges) != 1 || ranges[0] != "6881:6889" {
		t.Fatalf("port_range = %v", ranges)
	}
	if len(ports) != 1 || ports[0] != float64(51413) {
		t.Fatalf("port = %v", ports)
	}
}

func TestGenerateLogicalRule(t *testing.T) {
	in := baseInput()
	in.Rules = []Row{
		{"id": "r1", "type": "logical", "logical_mode": "and",
			"conditions": []any{
				map[string]any{"type": "source_ip_cidr", "values": []any{"172.30.0.20/32"}},
				map[string]any{"type": "domain_suffix", "values": []any{"nabucasa.com"}},
			},
			"match_values": []any{}, "outbound": "block", "invert": true, "enabled": true},
	}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	rules := cfg["route"].(map[string]any)["rules"].([]any)
	rule := rules[len(rules)-1].(map[string]any)
	if rule["type"] != "logical" || rule["mode"] != "and" || rule["invert"] != true {
		t.Fatalf("logical rule = %v", rule)
	}
	if rule["action"] != "reject" {
		t.Fatalf("block outbound should map to reject: %v", rule)
	}
	inner := rule["rules"].([]any)
	if len(inner) != 2 {
		t.Fatalf("logical inner rules = %v", inner)
	}
}

func TestGenerateModeDirectAndGlobal(t *testing.T) {
	for _, mode := range []string{"direct", "global"} {
		in := baseInput()
		in.General = map[string]any{"mode": mode}
		_, compact, errs := Generate(in)
		if len(errs) > 0 {
			t.Fatalf("%s: errs = %v", mode, errs)
		}
		cfg := parse(t, compact)
		rules := cfg["route"].(map[string]any)["rules"].([]any)
		last := rules[len(rules)-1].(map[string]any)
		want := "direct"
		if mode == "global" {
			want = "节点选择"
		}
		if last["outbound"] != want {
			t.Fatalf("%s mode: last rule = %v", mode, last)
		}
		if len(rules) != 5 {
			t.Fatalf("%s mode: rules = %d, want 5 (sniff+hijack+private+catch-all)", mode, len(rules))
		}
	}
}

func TestGenerateOverrideDeepMerge(t *testing.T) {
	in := baseInput()
	in.Override = overrideState{Enabled: true, JSON: `{
		"log": {"level": "debug", "output": "/var/log/sing.log"},
		"experimental": {"cache_file": {"enabled": true}}
	}`}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	log := cfg["log"].(map[string]any)
	// 深合并：level 被覆盖，timestamp 保留，output 新增。
	if log["level"] != "debug" || log["timestamp"] != true || log["output"] != "/var/log/sing.log" {
		t.Fatalf("merged log = %v", log)
	}
	exp := cfg["experimental"].(map[string]any)
	if _, ok := exp["cache_file"]; !ok {
		t.Fatal("cache_file not merged")
	}
	if _, ok := exp["clash_api"]; !ok {
		t.Fatal("clash_api lost after merge")
	}
}

func TestGenerateOverrideDisabled(t *testing.T) {
	in := baseInput()
	in.Override = overrideState{Enabled: false, JSON: `{"log":{"level":"debug"}}`}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	if cfg["log"].(map[string]any)["level"] != "info" {
		t.Fatal("disabled override should not apply")
	}
}

func TestGenerateDanglingMember(t *testing.T) {
	in := baseInput()
	in.Groups = append(in.Groups, groupRow("流媒体", "selector", []string{"不存在的节点"}, ""))
	_, _, errs := Generate(in)
	joined := strings.Join(errs, "\n")
	if !strings.Contains(joined, "流媒体") || !strings.Contains(joined, "不存在") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestGenerateDisabledNodeMember(t *testing.T) {
	in := baseInput()
	in.Nodes = append(in.Nodes, nodeRow("停用节点", "trojan", false, map[string]any{"password": "x"}))
	in.Groups = append(in.Groups, groupRow("流媒体", "selector", []string{"停用节点"}, ""))
	_, _, errs := Generate(in)
	if !strings.Contains(strings.Join(errs, "\n"), "已停用") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestGenerateGroupCycle(t *testing.T) {
	in := baseInput()
	in.Groups = append(in.Groups,
		groupRow("组A", "selector", []string{"组B"}, ""),
		groupRow("组B", "selector", []string{"组A"}, ""),
	)
	_, _, errs := Generate(in)
	if !strings.Contains(strings.Join(errs, "\n"), "循环引用") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestGenerateMissingFinalGroup(t *testing.T) {
	in := baseInput()
	in.Groups = nil
	_, _, errs := Generate(in)
	if !strings.Contains(strings.Join(errs, "\n"), "节点选择") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestGenerateDanglingRuleOutbound(t *testing.T) {
	in := baseInput()
	in.Rules = append(in.Rules, Row{
		"id": "rx", "type": "domain", "match_values": []any{"x.com"},
		"logical_mode": "and", "conditions": []any{}, "outbound": "幽灵组", "enabled": true,
	})
	_, _, errs := Generate(in)
	if !strings.Contains(strings.Join(errs, "\n"), "幽灵组") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestGenerateGeoRuleSetValidation(t *testing.T) {
	in := baseInput()
	in.Rules = append(in.Rules, Row{
		"id": "rx", "type": "geosite", "match_values": []any{"cn"},
		"logical_mode": "and", "conditions": []any{}, "outbound": "direct", "enabled": true,
	})
	// 只有 geosite-cn 规则集存在：geosite-cn 引用有效
	_, _, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	in.Rules[0] = Row{
		"id": "rx", "type": "geosite", "match_values": []any{"netflix"},
		"logical_mode": "and", "conditions": []any{}, "outbound": "direct", "enabled": true,
	}
	_, _, errs = Generate(in)
	if !strings.Contains(strings.Join(errs, "\n"), "geosite-netflix") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestGenerateDNSServers(t *testing.T) {
	in := baseInput()
	in.DNSServers = []Row{
		{"id": "d1", "tag": "阿里 DoH", "type": "doh", "address": "https://223.5.5.5/dns-query",
			"detour": "direct", "enabled": true, "server_group": "domestic"},
		{"id": "d2", "tag": "CF DoH", "type": "doh", "address": "https://1.1.1.1/dns-query",
			"detour": "节点选择", "enabled": true, "server_group": "foreign"},
	}
	in.DNSConfig = map[string]any{
		"finalServer": "CF DoH",
		"fakeip":      map[string]any{"enabled": true, "inet4Range": "198.18.0.0/15", "inet6Range": "fc00::/18"},
	}
	in.DNSRules = []Row{
		{"id": "dr1", "match_type": "geosite", "match_values": []any{"cn"}, "server": "阿里 DoH",
			"disable_cache": true, "enabled": true},
	}
	in.DNSRecords = []Row{
		{"id": "rec1", "domain": "nas.lan", "type": "A", "value": "192.168.50.31", "enabled": true},
	}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	dns := cfg["dns"].(map[string]any)
	if dns["final"] != "CF DoH" {
		t.Fatalf("dns final = %v", dns["final"])
	}
	servers := dns["servers"].([]any)
	first := servers[0].(map[string]any)
	if first["type"] != "https" || first["server"] != "223.5.5.5" {
		t.Fatalf("doh server = %v", first)
	}
	if _, ok := first["detour"]; ok {
		t.Fatal("direct detour should be omitted")
	}
	second := servers[1].(map[string]any)
	if second["detour"] != "节点选择" {
		t.Fatalf("detour = %v", second)
	}
	// fakeip 服务器 + 规则
	var hasFakeServer bool
	for _, s := range servers {
		if s.(map[string]any)["tag"] == "fakeip" {
			hasFakeServer = true
		}
	}
	if !hasFakeServer {
		t.Fatal("fakeip server missing")
	}
	rules := dns["rules"].([]any)
	lastRule := rules[len(rules)-1].(map[string]any)
	if lastRule["server"] != "fakeip" {
		t.Fatalf("fakeip rule = %v", lastRule)
	}
	firstRule := rules[0].(map[string]any)
	if firstRule["disable_cache"] != true || firstRule["server"] != "阿里 DoH" {
		t.Fatalf("dns rule = %v", firstRule)
	}
	// predefined hosts
	var hosts map[string]any
	for _, s := range servers {
		if s.(map[string]any)["tag"] == "local-hosts" {
			hosts = s.(map[string]any)
		}
	}
	pre := hosts["predefined"].(map[string]any)
	if v, _ := pre["nas.lan"].([]any); len(v) != 1 || v[0] != "192.168.50.31" {
		t.Fatalf("predefined = %v", pre)
	}
	// geosite 换成 geosite-<名字> 规则集（sing-box 1.12 起没有 geosite 数据库）
	if rs, _ := firstRule["rule_set"].([]any); len(rs) != 1 || rs[0] != "geosite-cn" {
		t.Fatalf("geosite rule = %v", firstRule)
	}
}

func TestGenerateEmptyGroupRejected(t *testing.T) {
	in := baseInput()
	in.Groups[1]["filter"] = "(unclosed"
	_, _, errs := Generate(in)
	if len(errs) == 0 {
		t.Fatal("空策略组不应应用")
	}
}

func TestVmessTransport(t *testing.T) {
	in := baseInput()
	in.Nodes = []Row{
		nodeRow("vmess ws", "vmess", true, map[string]any{
			"uuid": "a3e7c9d4-1234-4abc-8def-0123456789ab", "alterId": float64(0),
			"security": "auto", "transport": "ws", "path": "/ws", "tls": true, "sni": "s.example",
		}),
	}
	// 组的显式成员必须指向现存节点，否则引用校验会让生成失败
	in.Groups[0]["members"] = []any{"vmess ws"}
	in.Groups = in.Groups[:1]
	_, compact, _ := Generate(in)
	cfg := parse(t, compact)
	outbounds := cfg["outbounds"].([]any)
	var vmess map[string]any
	for _, o := range outbounds {
		if o.(map[string]any)["tag"] == "vmess ws" {
			vmess = o.(map[string]any)
		}
	}
	if vmess == nil {
		t.Fatal("vmess outbound missing")
	}
	tr := vmess["transport"].(map[string]any)
	if tr["type"] != "ws" || tr["path"] != "/ws" {
		t.Fatalf("transport = %v", tr)
	}
	if vmess["alter_id"] != float64(0) || vmess["security"] != "auto" {
		t.Fatalf("vmess = %v", vmess)
	}
}

func TestGenerateAnyTLSOutbound(t *testing.T) {
	out := nodeOutbound(Row{
		"protocol": "anytls", "name": "jp-01", "server": "jp.example.com", "port": 22001,
		"options": map[string]any{"password": "pw", "sni": "cdn.example.com", "alpn": "h2, http/1.1",
			"fingerprint": "chrome", "insecure": true},
	})
	if out["type"] != "anytls" || out["password"] != "pw" || out["server_port"] != 22001 {
		t.Fatalf("outbound = %v", out)
	}
	tls, _ := out["tls"].(map[string]any)
	if tls == nil || tls["enabled"] != true || tls["server_name"] != "cdn.example.com" || tls["insecure"] != true {
		t.Fatalf("tls = %v", out["tls"])
	}
	alpn, _ := tls["alpn"].([]string)
	if len(alpn) != 2 || alpn[0] != "h2" || alpn[1] != "http/1.1" {
		t.Fatalf("alpn = %v", tls["alpn"])
	}
	utls, _ := tls["utls"].(map[string]any)
	if utls == nil || utls["fingerprint"] != "chrome" {
		t.Fatalf("utls = %v", tls["utls"])
	}
	// 指纹和 ALPN 为空时不写对应字段（sing-box 用默认 TLS 客户端）
	plain := nodeOutbound(Row{"protocol": "anytls", "name": "n", "server": "s", "port": 443,
		"options": map[string]any{"password": "pw", "sni": "", "alpn": "", "fingerprint": "", "insecure": false}})
	pt := plain["tls"].(map[string]any)
	if _, ok := pt["utls"]; ok {
		t.Fatalf("empty fingerprint must not enable utls: %v", pt)
	}
	if _, ok := pt["alpn"]; ok {
		t.Fatalf("empty alpn must be omitted: %v", pt)
	}
	if _, ok := pt["insecure"]; ok {
		t.Fatalf("insecure=false must be omitted: %v", pt)
	}
}

func TestGenerateDomainResolverPrefersDirectUpstream(t *testing.T) {
	in := baseInput()
	in.DNSServers = []Row{
		{"tag": "proxied", "type": "doh", "address": "https://1.1.1.1/dns-query", "detour": "节点选择", "enabled": true},
		{"tag": "停用", "type": "udp", "address": "223.5.5.5", "detour": "direct", "enabled": false},
		{"tag": "ali", "type": "udp", "address": "223.5.5.5", "detour": "direct", "enabled": true},
	}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	// 经代理的上游不能解析代理服务器自己的域名；停用的不算
	if r := cfg["route"].(map[string]any)["default_domain_resolver"]; r != "ali" {
		t.Fatalf("default_domain_resolver = %v", r)
	}
	for _, s := range cfg["dns"].(map[string]any)["servers"].([]any) {
		if s.(map[string]any)["tag"] == "local" {
			t.Fatal("有直连上游时不应再补 local")
		}
	}
}

func TestGenerateFetchInbound(t *testing.T) {
	in := baseInput()
	in.Fetch = FetchInbound{Addr: "127.0.0.1:9091", Password: "tok"}
	// direct 和空串不需要通道；同一个出站被多个规则集引用只生成一个用户
	in.Rulesets = append(in.Rulesets,
		Row{"id": "rs2", "tag": "geoip-cn", "url": "https://example.com/y.srs", "format": "binary", "update_interval_hours": float64(24), "detour": "节点选择"},
		Row{"id": "rs3", "tag": "geosite-x", "url": "https://example.com/z.srs", "format": "binary", "update_interval_hours": float64(24), "detour": "节点选择"},
		Row{"id": "rs4", "tag": "geosite-y", "url": "https://example.com/w.srs", "format": "binary", "update_interval_hours": float64(24), "detour": ""},
	)
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	var fetch map[string]any
	for _, ib := range cfg["inbounds"].([]any) {
		if m := ib.(map[string]any); m["tag"] == "fetch-in" {
			fetch = m
		}
	}
	if fetch == nil || fetch["type"] != "http" || fetch["listen"] != "127.0.0.1" || fetch["listen_port"] != float64(9091) {
		t.Fatalf("fetch-in = %v", fetch)
	}
	users := fetch["users"].([]any)
	if len(users) != 1 || users[0].(map[string]any)["username"] != "fetch-1" || users[0].(map[string]any)["password"] != "tok" {
		t.Fatalf("users = %v", users)
	}
	rules := cfg["route"].(map[string]any)["rules"].([]any)
	// 顺序：sniff、hijack-dns、私网保护、fetch 路由、fetch 兜底拒绝、用户规则
	r2, r3 := rules[4].(map[string]any), rules[5].(map[string]any)
	if r2["outbound"] != "节点选择" || r2["auth_user"].([]any)[0] != "fetch-1" || r2["inbound"].([]any)[0] != "fetch-in" {
		t.Fatalf("fetch rule = %v", r2)
	}
	if r3["action"] != "reject" || r3["inbound"].([]any)[0] != "fetch-in" {
		t.Fatalf("fetch catch-all = %v", r3)
	}
	for _, x := range cfg["route"].(map[string]any)["rule_set"].([]any) {
		m := x.(map[string]any)
		if _, ok := m["http_client"]; m["tag"] == "geosite-y" && ok {
			t.Fatalf("空 detour 应按直连、不写 http_client: %v", m)
		}
	}

	// 缺密码（数据目录不可写）或没有非直连引用：不生成入站
	in.Fetch.Password = ""
	_, compact, _ = Generate(in)
	for _, ib := range parse(t, compact)["inbounds"].([]any) {
		if ib.(map[string]any)["tag"] == "fetch-in" {
			t.Fatal("缺少密码时不应生成 fetch-in")
		}
	}
}

// 容器指定出站：按固定地址生成来源规则，排在用户规则之前；跟随规则 / 未加入的容器不生成；
// 全局模式整体覆盖，不生成容器规则；出站不存在时报错并跳过。
func TestGenerateContainerRoutes(t *testing.T) {
	in := baseInput()
	in.Containers = []Row{
		{"name": "web", "proxied": true, "outbound": "节点选择", "ip": "172.30.0.2"},
		{"name": "db", "proxied": true, "outbound": "direct", "ip": "172.30.0.3"},
		{"name": "ads", "proxied": true, "outbound": "block", "ip": "172.30.0.4"},
		{"name": "follow", "proxied": true, "outbound": "rule", "ip": "172.30.0.5"},
		{"name": "gone", "proxied": false, "outbound": "节点选择", "ip": "172.30.0.6"},
	}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	rules := parse(t, compact)["route"].(map[string]any)["rules"].([]any)
	var src []map[string]any
	firstUser := -1
	for i, r := range rules {
		m := r.(map[string]any)
		if _, ok := m["source_ip_cidr"]; ok {
			if firstUser < 0 {
				t.Fatal("容器默认出口必须排在用户规则之后")
			}
			src = append(src, m)
		} else if m["domain_suffix"] != nil {
			firstUser = i
		}
	}
	if len(src) != 3 {
		t.Fatalf("container rules = %v", src)
	}
	if src[0]["outbound"] != "节点选择" || src[0]["source_ip_cidr"].([]any)[0] != "172.30.0.2/32" ||
		src[1]["outbound"] != "direct" || src[2]["action"] != "reject" {
		t.Fatalf("container rules = %v", src)
	}

	in.General = map[string]any{"mode": "global"}
	_, compact, _ = Generate(in)
	for _, r := range parse(t, compact)["route"].(map[string]any)["rules"].([]any) {
		if _, ok := r.(map[string]any)["source_ip_cidr"]; ok {
			t.Fatal("全局模式不应生成容器规则")
		}
	}

	in.General = nil
	in.Containers = []Row{{"name": "web", "proxied": true, "outbound": "不存在", "ip": "172.30.0.2"}}
	if _, _, errs := Generate(in); len(errs) == 0 || !strings.Contains(errs[0], "不存在") {
		t.Fatalf("errs = %v", errs)
	}
}

func TestLargeAutoPoolAndExplicitMembers(t *testing.T) {
	in := baseInput()
	in.Nodes = nil
	for i := 0; i < 234; i++ {
		in.Nodes = append(in.Nodes, nodeRow(fmt.Sprintf("香港 %03d", i), "socks", true, nil))
	}
	in.Nodes = append([]Row{nodeRow("剩余流量", "socks", true, nil), nodeRow("香港 10x", "socks", true, nil)}, in.Nodes...)
	g := groupRow("自动选择", "urltest", []string{"香港 10x"}, ".*")
	g["exclude_filter"] = "剩余|10x"
	got, _ := groupMembers(in, g, nil)
	if len(got) != 25 || got[0] != "香港 10x" || got[1] != "香港 000" || got[24] != "香港 023" {
		t.Fatalf("自动池错误 %v", got)
	}
	g["filter"] = "^香港"
	got, _ = groupMembers(in, g, nil)
	if len(got) != 235 {
		t.Fatal("精确筛选被截断")
	}
}
func TestCacheResolverAndRouteOrder(t *testing.T) {
	in := baseInput()
	in.DNSServers = []Row{{"tag": "other", "type": "udp", "address": "1.1.1.1"}, {"tag": "ali", "type": "udp", "server_group": "bootstrap", "address": "223.5.5.5", "detour": "direct"}, {"tag": "foreign", "type": "doh", "address": "https://dns.example.org/dns-query", "detour": "节点选择"}}
	in.Containers = []Row{{"proxied": true, "ip": "172.30.0.2", "outbound": "节点选择"}}
	in.Rules = append(in.Rules, Row{"type": "geosite", "match_values": []any{"cn"}, "outbound": "direct", "enabled": true})
	in.Groups[0]["selected"] = "香港 01"
	build := func() string {
		_, data, errs := Generate(in)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		cfg := parse(t, data)
		cache := cfg["experimental"].(map[string]any)["cache_file"].(map[string]any)
		if cache["enabled"] != true || cache["path"] != "dockferry.db" || cache["store_selected"] != nil {
			t.Fatal(cache)
		}
		out := cfg["outbounds"].([]any)
		if out[0].(map[string]any)["default"] != "香港 01" || out[2].(map[string]any)["domain_resolver"] != "ali" {
			t.Fatal("选择或自举错误")
		}
		dns := cfg["dns"].(map[string]any)
		if dns["optimistic"] == nil || dns["timeout"] != "5s" || dns["servers"].([]any)[2].(map[string]any)["domain_resolver"] != "ali" {
			t.Fatal(dns)
		}
		rules := cfg["route"].(map[string]any)["rules"].([]any)
		if rules[2].(map[string]any)["ip_is_private"] != true || rules[5].(map[string]any)["rule_set"] == nil || rules[6].(map[string]any)["source_ip_cidr"] == nil {
			t.Fatal(rules)
		}
		return cache["cache_id"].(string)
	}
	prev := build()
	if prev != build() {
		t.Fatal("相同配置未复用缓存")
	}
	in.Groups[0]["selection_epoch"] = "new"
	if prev == build() {
		t.Fatal("显式重选复用了旧缓存")
	}
}
