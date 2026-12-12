package rules

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"dockferry.local/core/internal/store"
)

func mustIP(t *testing.T, s string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatalf("parse ip %s: %v", s, err)
	}
	return a
}

// fakeResolver 是 DNS 替身：按表返回结果，未知域名报错，验证“解析失败不致命”。
type fakeResolver struct {
	ips  map[string][]net.IP
	fail bool
}

func (f fakeResolver) LookupIP(_ context.Context, host string) ([]net.IP, error) {
	if f.fail {
		return nil, errors.New("dns 服务器不可达")
	}
	if ips, ok := f.ips[host]; ok {
		return ips, nil
	}
	return nil, errors.New("no such host")
}

func TestParseInput(t *testing.T) {
	for _, tc := range []struct {
		input string
		host  string
		port  int
		isIP  bool
	}{
		{"www.netflix.com", "www.netflix.com", 0, false},
		{"WWW.Netflix.COM", "www.netflix.com", 0, false},
		{"https://www.netflix.com/browse?q=1", "www.netflix.com", 0, false},
		{"1.1.1.1", "1.1.1.1", 0, true},
		{"1.1.1.1:443", "1.1.1.1", 443, true},
		{"www.example.com:8443", "www.example.com", 8443, false},
		{"[2001:4860:4860::8888]:53", "2001:4860:4860::8888", 53, true},
		{"2001:4860:4860::8888", "2001:4860:4860::8888", 0, true},
	} {
		host, port, ip, ok := parseInput(tc.input)
		if !ok || host != tc.host || port != tc.port || ip.IsValid() != tc.isIP {
			t.Errorf("parseInput(%q) = %q/%d/%v/%v", tc.input, host, port, ip, ok)
		}
	}
	if _, _, _, ok := parseInput(""); ok {
		t.Error("empty input should not parse")
	}
}

func TestEvaluateDomainTypes(t *testing.T) {
	noIP := netip.Addr{}
	src := mustIP(t, "172.30.0.11")
	for _, tc := range []struct {
		name   string
		typ    string
		values []string
		host   string
		litIP  bool
		ip     netip.Addr
		want   bool
	}{
		{"domain 精确命中", "domain", []string{"www.google.com"}, "www.google.com", false, noIP, true},
		{"domain 子域不命中", "domain", []string{"google.com"}, "www.google.com", false, noIP, false},
		{"domain IP 输入不命中", "domain", []string{"1.1.1.1"}, "1.1.1.1", true, mustIP(t, "1.1.1.1"), false},
		{"domain 解析出 IP 仍命中", "domain", []string{"www.google.com"}, "www.google.com", false, mustIP(t, "142.250.80.4"), true},
		{"suffix 子域命中", "domain_suffix", []string{"google.com"}, "www.google.com", false, noIP, true},
		{"suffix 本体命中", "domain_suffix", []string{"google.com"}, "google.com", false, noIP, true},
		{"suffix 带点前缀", "domain_suffix", []string{".google.com"}, "www.google.com", false, noIP, true},
		{"suffix 部分串不命中", "domain_suffix", []string{"oogle.com"}, "www.google.com", false, noIP, false},
		{"suffix 相似名不命中", "domain_suffix", []string{"google.com"}, "notgoogle.com", false, noIP, false},
		{"keyword 命中", "domain_keyword", []string{"netflix"}, "www.netflix.com", false, noIP, true},
		{"keyword 不命中", "domain_keyword", []string{"netflix"}, "www.google.com", false, noIP, false},
		{"regex 命中", "domain_regex", []string{`^www\d+\.example\.com$`}, "www1.example.com", false, noIP, true},
		{"regex 不命中", "domain_regex", []string{`^cdn\.`}, "www.example.com", false, noIP, false},
	} {
		got, known, reason := evaluate(tc.typ, tc.values, tc.host, tc.litIP, tc.ip, src, 0, nil)
		if got != tc.want {
			t.Errorf("%s: got %v reason %q", tc.name, got, reason)
		}
		if !known {
			t.Errorf("%s: domain 类规则的结论必须是确定的", tc.name)
		}
		if reason == "" {
			t.Errorf("%s: reason empty", tc.name)
		}
	}
}

// 正则编译失败：视为不匹配且 reason 说明；混合好正则时正常评估。
func TestEvaluateRegexInvalid(t *testing.T) {
	got, _, reason := evaluate("domain_regex", []string{`([bad`}, "example.com", false, netip.Addr{}, netip.Addr{}, 0, nil)
	if got || !strings.Contains(reason, "无法编译") {
		t.Fatalf("invalid regex = %v %q", got, reason)
	}
	got, _, reason = evaluate("domain_regex", []string{`([bad`, `example\.com`}, "www.example.com", false, netip.Addr{}, netip.Addr{}, 0, nil)
	if !got || !strings.Contains(reason, "无法编译") {
		t.Fatalf("mixed regex = %v %q", got, reason)
	}
}

// geosite / geoip / rule_set 没有本地缓存时无法验证：不匹配但不是确定结论，reason 如实说明。
func TestEvaluateUnverifiableTypes(t *testing.T) {
	ip := mustIP(t, "1.1.1.1")
	src := mustIP(t, "172.30.0.11")
	for _, typ := range []string{"geosite", "geoip", "rule_set"} {
		got, known, reason := evaluate(typ, []string{"anything"}, "example.com", false, ip, src, 443, nil)
		if got {
			t.Errorf("%s must never match without cache", typ)
		}
		if known {
			t.Errorf("%s without cache must not be conclusive", typ)
		}
		if !strings.Contains(reason, "无法验证") {
			t.Errorf("%s reason %q must explain", typ, reason)
		}
	}
	// geosite 的 tag 按生成器规则展开成 geosite-值：reason 里要出现完整 tag。
	_, _, reason := evaluate("geosite", []string{"cn"}, "example.com", false, ip, src, 443, nil)
	if !strings.Contains(reason, "geosite-cn") {
		t.Errorf("geosite reason %q must mention expanded tag", reason)
	}
}

func TestEvaluateIPCIDR(t *testing.T) {
	src := mustIP(t, "172.30.0.11")
	// 命中 IPv4
	got, _, _ := evaluate("ip_cidr", []string{"1.0.0.0/8", "9.9.9.9/32"}, "x", false, mustIP(t, "1.1.1.1"), src, 0, nil)
	if !got {
		t.Error("ipv4 in cidr should match")
	}
	// 不命中
	got, _, reason := evaluate("ip_cidr", []string{"2.0.0.0/8"}, "x", false, mustIP(t, "1.1.1.1"), src, 0, nil)
	if got {
		t.Error("ipv4 outside cidr must not match")
	}
	if reason == "" {
		t.Error("reason empty")
	}
	// 域名解析失败（无 IP）：不确定而不是确定的不匹配
	got, known, reason := evaluate("ip_cidr", []string{"1.0.0.0/8"}, "example.com", false, netip.Addr{}, src, 0, nil)
	if got || known || !strings.Contains(reason, "解析") {
		t.Errorf("no resolved ip = %v/%v %q", got, known, reason)
	}
	// 非法 CIDR 写法被跳过
	got, _, _ = evaluate("ip_cidr", []string{"not-a-cidr", "1.0.0.0/8"}, "x", false, mustIP(t, "1.2.3.4"), src, 0, nil)
	if !got {
		t.Error("valid entry after garbage should still match")
	}
	// IPv6
	got, _, _ = evaluate("ip_cidr", []string{"2001:4860::/32"}, "x", false, mustIP(t, "2001:4860:4860::8888"), src, 0, nil)
	if !got {
		t.Error("ipv6 in cidr should match")
	}
}

func TestEvaluateSourceIPCIDR(t *testing.T) {
	ip := mustIP(t, "1.1.1.1")
	got, _, _ := evaluate("source_ip_cidr", []string{"172.30.0.0/24"}, "example.com", false, ip, mustIP(t, "172.30.0.11"), 0, nil)
	if !got {
		t.Error("source in cidr should match")
	}
	got, _, reason := evaluate("source_ip_cidr", []string{"172.30.0.0/24"}, "example.com", false, ip, netip.Addr{}, 0, nil)
	if got || !strings.Contains(reason, "来源") {
		t.Errorf("missing source = %v %q", got, reason)
	}
	got, _, _ = evaluate("source_ip_cidr", []string{"172.30.0.0/24"}, "example.com", false, ip, mustIP(t, "192.168.1.5"), 0, nil)
	if got {
		t.Error("source outside cidr must not match")
	}
}

func TestEvaluatePort(t *testing.T) {
	noIP := netip.Addr{}
	// 单端口、范围命中
	if got, _, _ := evaluate("port", []string{"443"}, "x.com", false, noIP, noIP, 443, nil); !got {
		t.Error("single port should match")
	}
	if got, _, _ := evaluate("port", []string{"8000-9000"}, "x.com", false, noIP, noIP, 8443, nil); !got {
		t.Error("range should match")
	}
	// 边界
	if got, _, _ := evaluate("port", []string{"8000-9000"}, "x.com", false, noIP, noIP, 8000, nil); !got {
		t.Error("range start is inclusive")
	}
	if got, _, _ := evaluate("port", []string{"8000-9000"}, "x.com", false, noIP, noIP, 9001, nil); got {
		t.Error("outside range must not match")
	}
	// 无端口输入不匹配
	got, _, reason := evaluate("port", []string{"443"}, "x.com", false, noIP, noIP, 0, nil)
	if got || !strings.Contains(reason, "未带端口") {
		t.Errorf("no port = %v %q", got, reason)
	}
	// 非法写法不匹配
	if got, _, _ := evaluate("port", []string{"abc", "443-xyz"}, "x.com", false, noIP, noIP, 443, nil); got {
		t.Error("garbage spec must not match")
	}
}

func testGroupsFixture() []store.Group {
	sel := "香港 01"
	return []store.Group{
		{ID: "g1", Tag: "节点选择", Type: "selector", Members: []string{"香港 01", "日本 01"}, Selected: &sel},
		{ID: "g2", Tag: "自动选择", Type: "urltest", Members: []string{"香港 01"}},
		{ID: "g3", Tag: "未选择组", Type: "selector", Members: []string{"香港 01"}},
		{ID: "g4", Tag: "嵌套组", Type: "selector", Members: []string{"节点选择"}, Selected: strptr("节点选择")},
		{ID: "g5", Tag: "循环甲", Type: "selector", Members: []string{"循环乙"}, Selected: strptr("循环乙")},
		{ID: "g6", Tag: "循环乙", Type: "selector", Members: []string{"循环甲"}, Selected: strptr("循环甲")},
	}
}

func strptr(s string) *string { return &s }

func TestResolveChain(t *testing.T) {
	groups := testGroupsFixture()
	for _, tc := range []struct {
		outbound string
		want     []string
	}{
		{"direct", []string{"direct"}},
		{"block", []string{"block"}},
		{"节点选择", []string{"节点选择", "香港 01"}},
		{"嵌套组", []string{"嵌套组", "节点选择", "香港 01"}},
		{"自动选择", []string{"自动选择"}},   // urltest 由内核运行时决定，停在组
		{"未选择组", []string{"未选择组"}},   // 没有选中成员，停在组
		{"香港 01", []string{"香港 01"}}, // 节点名是终点
	} {
		got := resolveChain(groups, tc.outbound)
		if len(got) != len(tc.want) {
			t.Fatalf("chain(%s) = %v, want %v", tc.outbound, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("chain(%s) = %v, want %v", tc.outbound, got, tc.want)
			}
		}
	}
	// 循环引用不能死循环
	chain := resolveChain(groups, "循环甲")
	if len(chain) > 9 {
		t.Fatalf("cyclic chain = %v", chain)
	}
}

func ruleFixture() []store.Rule {
	return []store.Rule{
		{ID: "r1", Position: 1, Type: "domain_suffix", Values: []string{"google.com"}, LogicalMode: "and", Outbound: "节点选择", Enabled: false}, // 禁用
		{ID: "r2", Position: 2, Type: "source_ip_cidr", Values: []string{"172.30.0.0/24"}, LogicalMode: "and", Outbound: "block", Enabled: true},
		{ID: "r3", Position: 3, Type: "domain_suffix", Values: []string{"google.com"}, LogicalMode: "and", Outbound: "节点选择", Enabled: true},
	}
}

func simulateWith(t *testing.T, resolver Resolver, input, srcIP string, rules []store.Rule, groups []store.Group) testResult {
	t.Helper()
	m := &Module{resolver: resolver, sets: newMatcherCache()}
	return m.simulate(context.Background(), input, srcIP, rules, groups)
}

// 端到端匹配流程：禁用跳过、第一条启用命中截断、trace 逐条给出。
func TestSimulateMatchingOrder(t *testing.T) {
	resolver := fakeResolver{ips: map[string][]net.IP{"www.google.com": {net.ParseIP("142.250.80.4")}}}
	got := simulateWith(t, resolver, "www.google.com", "10.0.0.5", ruleFixture(), testGroupsFixture())
	if got.Matched == nil || string(got.Matched) == "null" {
		t.Fatalf("must match r3: %+v", got)
	}
	if got.Index == nil || *got.Index != 2 {
		t.Fatalf("index = %v, want 2", got.Index)
	}
	if len(got.Trace) != 3 {
		t.Fatalf("trace = %+v", got.Trace)
	}
	if got.Trace[0].Matched || !strings.Contains(got.Trace[0].Reason, "禁用") {
		t.Fatalf("trace[0] = %+v", got.Trace[0])
	}
	if got.Trace[1].Matched || got.Trace[1].RuleID != "r2" {
		t.Fatalf("trace[1] = %+v", got.Trace[1])
	}
	if !got.Trace[2].Matched || !strings.Contains(got.Trace[2].Reason, "命中") {
		t.Fatalf("trace[2] = %+v", got.Trace[2])
	}
	if got.ResolvedIP == nil || *got.ResolvedIP != "142.250.80.4" {
		t.Fatalf("resolvedIp = %v", got.ResolvedIP)
	}
	if got.Outbound != "节点选择" {
		t.Fatalf("outbound = %q", got.Outbound)
	}
	want := []string{"节点选择", "香港 01"}
	if len(got.Chain) != len(want) || got.Chain[0] != want[0] || got.Chain[1] != want[1] {
		t.Fatalf("chain = %v", got.Chain)
	}
	// matched 的规则形状：hits 固定 0
	if !strings.Contains(string(got.Matched), `"hits":0`) {
		t.Fatalf("matched rule json = %s", got.Matched)
	}
}

// 无规则命中：outbound 落到 final「节点选择」，链路展开到它的选中成员（与真实内核一致）。
func TestSimulateNoMatch(t *testing.T) {
	resolver := fakeResolver{}
	got := simulateWith(t, resolver, "www.example.com", "10.0.0.5", ruleFixture(), testGroupsFixture())
	if string(got.Matched) != "null" || got.Index != nil {
		t.Fatalf("matched = %s index %v", got.Matched, got.Index)
	}
	if got.Outbound != "节点选择" || len(got.Chain) != 2 || got.Chain[0] != "节点选择" || got.Chain[1] != "香港 01" {
		t.Fatalf("outbound/chain = %q %v", got.Outbound, got.Chain)
	}
	if len(got.Trace) != 3 {
		t.Fatalf("trace len = %d", len(got.Trace))
	}
	// fixture 的规则都能验证（domain_suffix / source_ip_cidr），结果是确定的。
	if got.Inconclusive {
		t.Fatal("conclusive no-match must not be inconclusive")
	}
}

// 无法验证的规则（geosite/geoip/rule_set）没有命中不代表不命中：
// 兜底出站只是猜测，inconclusive 必须为 true，界面据此提示「无法确定」。
func TestSimulateInconclusive(t *testing.T) {
	resolver := fakeResolver{ips: map[string][]net.IP{"www.baidu.com": {net.ParseIP("111.63.65.247")}}}
	rules := []store.Rule{
		{ID: "r1", Position: 1, Type: "geosite", Values: []string{"cn"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
		{ID: "r2", Position: 2, Type: "geoip", Values: []string{"cn"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
	}
	got := simulateWith(t, resolver, "www.baidu.com", "172.30.0.2", rules, testGroupsFixture())
	if string(got.Matched) != "null" {
		t.Fatalf("geosite/geoip should not match in simulation: %s", got.Matched)
	}
	if !got.Inconclusive {
		t.Fatal("unverifiable rules must mark result inconclusive")
	}
	// 途中命中其他规则时不再是猜测：确定结果就是这条规则。
	rules = append([]store.Rule{{ID: "r0", Position: 0, Type: "domain_suffix", Values: []string{"baidu.com"}, LogicalMode: "and", Outbound: "direct", Enabled: true}}, rules...)
	got = simulateWith(t, resolver, "www.baidu.com", "172.30.0.2", rules, testGroupsFixture())
	if got.Inconclusive || got.Outbound != "direct" {
		t.Fatalf("matched before unverifiable must be conclusive: %+v", got)
	}
	// 禁用的无法验证规则不算数。
	rules = []store.Rule{
		{ID: "r1", Position: 1, Type: "geosite", Values: []string{"cn"}, LogicalMode: "and", Outbound: "direct", Enabled: false},
	}
	got = simulateWith(t, resolver, "www.baidu.com", "", rules, nil)
	if got.Inconclusive {
		t.Fatal("disabled unverifiable rule must not make result inconclusive")
	}
}

// DNS 解析失败：resolvedIp 为 null，但整体不报错，ip 类规则按无法验证不匹配。
func TestSimulateResolveFailureNotFatal(t *testing.T) {
	resolver := fakeResolver{fail: true}
	rules := []store.Rule{
		{ID: "r1", Position: 1, Type: "ip_cidr", Values: []string{"1.0.0.0/8"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
		{ID: "r2", Position: 2, Type: "domain_suffix", Values: []string{"example.com"}, LogicalMode: "and", Outbound: "block", Enabled: true},
	}
	got := simulateWith(t, resolver, "www.example.com", "", rules, nil)
	if got.ResolvedIP != nil {
		t.Fatalf("resolvedIp = %v, want null", got.ResolvedIP)
	}
	if got.Trace[0].Matched || !strings.Contains(got.Trace[0].Reason, "解析") {
		t.Fatalf("trace[0] = %+v", got.Trace[0])
	}
	// 域名类规则不依赖解析结果，照常命中
	if got.Outbound != "block" {
		t.Fatalf("outbound = %q", got.Outbound)
	}
}

// logical 组合：and 全真才中、or 任一即中、invert 取反。
func TestSimulateLogical(t *testing.T) {
	logicalAnd := store.Rule{
		ID: "r1", Position: 1, Type: "logical", LogicalMode: "and", Outbound: "节点选择", Enabled: true,
		Conditions: []store.RuleCondition{
			{Type: "source_ip_cidr", Values: []string{"172.30.0.0/24"}},
			{Type: "domain_suffix", Values: []string{"netflix.com"}},
		},
	}
	resolver := fakeResolver{}

	// 全真命中
	got := simulateWith(t, resolver, "www.netflix.com", "172.30.0.11", []store.Rule{logicalAnd}, testGroupsFixture())
	if got.Outbound != "节点选择" || !got.Trace[0].Matched {
		t.Fatalf("and both true = %+v trace %+v", got, got.Trace)
	}
	// 一真一假不命中
	got = simulateWith(t, resolver, "www.netflix.com", "192.168.1.5", []store.Rule{logicalAnd}, nil)
	if string(got.Matched) != "null" || got.Trace[0].Matched {
		t.Fatalf("and partial must not match: %+v", got)
	}

	// or：任一即中
	logicalOr := logicalAnd
	logicalOr.LogicalMode = "or"
	got = simulateWith(t, resolver, "www.example.com", "172.30.0.11", []store.Rule{logicalOr}, nil)
	if !got.Trace[0].Matched {
		t.Fatalf("or partial must match: %+v", got.Trace[0])
	}

	// invert 取反：原本不命中变成命中
	inverted := logicalAnd
	inverted.Invert = true
	got = simulateWith(t, resolver, "www.netflix.com", "192.168.1.5", []store.Rule{inverted}, nil)
	if !got.Trace[0].Matched || !strings.Contains(got.Trace[0].Reason, "取反") {
		t.Fatalf("invert false->true: %+v", got.Trace[0])
	}
	got = simulateWith(t, resolver, "www.netflix.com", "172.30.0.11", []store.Rule{inverted}, nil)
	if got.Trace[0].Matched {
		t.Fatalf("invert true->false: %+v", got.Trace[0])
	}
}

func TestSimulateUnavailableConditionDoesNotInvertIntoMatch(t *testing.T) {
	missing := store.RuleCondition{Type: "rule_set", Values: []string{"remote-fixture"}}
	hostMatch := store.RuleCondition{Type: "domain", Values: []string{"test.example"}}
	rule := store.Rule{
		ID: "unknown", Type: "rule_set", Values: missing.Values, Enabled: true, Invert: true, Outbound: "block",
	}
	got := simulateWith(t, fakeResolver{}, "test.example", "", []store.Rule{rule}, nil)
	if string(got.Matched) != "null" || got.Trace[0].Matched || !strings.Contains(got.Trace[0].Reason, "无法验证") {
		t.Fatalf("unavailable inverted rule matched: %+v", got)
	}
	rule.Type = "logical"
	rule.Conditions = []store.RuleCondition{missing, hostMatch}
	rule.LogicalMode = "and"
	got = simulateWith(t, fakeResolver{}, "test.example", "", []store.Rule{rule}, nil)
	if got.Trace[0].Matched || !strings.Contains(got.Trace[0].Reason, "无法验证") {
		t.Fatalf("unavailable logical match was inferred: %+v", got)
	}
	rule.LogicalMode = "or"
	rule.Invert = false
	got = simulateWith(t, fakeResolver{}, "test.example", "", []store.Rule{rule}, nil)
	if !got.Trace[0].Matched || got.Outbound != "block" {
		t.Fatalf("known true OR must still match: %+v", got)
	}
}

// 端口匹配只在输入带端口时生效。
func TestSimulatePortInput(t *testing.T) {
	rules := []store.Rule{
		{ID: "r1", Position: 1, Type: "port", Values: []string{"443"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
	}
	resolver := fakeResolver{}
	got := simulateWith(t, resolver, "example.com:443", "", rules, nil)
	if !got.Trace[0].Matched {
		t.Fatalf("host:port should match: %+v", got.Trace[0])
	}
	got = simulateWith(t, resolver, "example.com", "", rules, nil)
	if got.Trace[0].Matched || !strings.Contains(got.Trace[0].Reason, "未带端口") {
		t.Fatalf("bare host must not match port rule: %+v", got.Trace[0])
	}
	// IP:port
	got = simulateWith(t, resolver, "1.1.1.1:443", "", rules, nil)
	if !got.Trace[0].Matched || got.ResolvedIP == nil || *got.ResolvedIP != "1.1.1.1" {
		t.Fatalf("ip:port = %+v resolvedIp %v", got.Trace[0], got.ResolvedIP)
	}
}

// IP 输入跳过解析（替身不命中任何域名），直接用输入本身评估。
func TestSimulateIPInputSkipsResolve(t *testing.T) {
	resolver := fakeResolver{fail: true} // 解析必失败；IP 输入不应受影响
	rules := []store.Rule{
		{ID: "r1", Position: 1, Type: "ip_cidr", Values: []string{"1.0.0.0/8"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
	}
	got := simulateWith(t, resolver, "1.1.1.1", "", rules, nil)
	if !got.Trace[0].Matched {
		t.Fatalf("ip input cidr match: %+v", got.Trace[0])
	}
	if got.ResolvedIP == nil || *got.ResolvedIP != "1.1.1.1" {
		t.Fatalf("resolvedIp = %v", got.ResolvedIP)
	}
}
