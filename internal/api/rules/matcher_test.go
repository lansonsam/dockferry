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

// geositeFixture 对齐真实 .srs 反编译出的 version 1 形状：一条复合 rule，
// 数组值平铺，domain_suffix 带前导点。
const geositeFixture = `{"version":1,"rules":[{
	"domain":["baidu.com"],
	"domain_suffix":[".cn",".alibaba-inc.com"],
	"domain_keyword":["weixin"],
	"domain_regex":["^cnzz\\."],
	"port":["53"]
}]}`

const geoipFixture = `{"version":1,"rules":[{"ip_cidr":["1.0.1.0/24","1.0.2.0/23","103.27.4.0/22"]}]}`

func parseFixture(t *testing.T, content string) *matcher {
	t.Helper()
	m, err := parseRuleset([]byte(content))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}

func TestParseRuleset(t *testing.T) {
	m := parseFixture(t, geositeFixture)
	if !m.domains["baidu.com"] {
		t.Error("exact domain missing")
	}
	// 前导点要剥掉：.cn 的后缀语义是 cn 及 *.cn。
	if !m.suffixes["cn"] || !m.suffixes["alibaba-inc.com"] {
		t.Error("suffix normalization wrong")
	}
	if len(m.regexps) != 2 {
		t.Errorf("keyword+regex should produce 2 regexps, got %d", len(m.regexps))
	}
	if m.ignored != 1 {
		t.Errorf("port entries should be counted as ignored, got %d", m.ignored)
	}
	if m.entries == 0 {
		t.Error("entries not counted")
	}

	ip := parseFixture(t, geoipFixture)
	if !ip.hasIP || len(ip.prefixes) != 3 {
		t.Fatalf("prefixes = %v hasIP %v", ip.prefixes, ip.hasIP)
	}
}

// 非法内容（比如升级前缓存的原始 .srs 二进制）必须解析失败而不是静默放空。
func TestParseRulesetRejectsGarbage(t *testing.T) {
	if _, err := parseRuleset([]byte("SRS binary garbage")); err == nil {
		t.Fatal("garbage parsed as ruleset")
	}
	if _, err := parseRuleset([]byte(`{"version":1}`)); err == nil {
		t.Fatal("missing rules accepted")
	}
}

func TestMatchDomain(t *testing.T) {
	m := parseFixture(t, geositeFixture)
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"baidu.com", true},        // 精确
		{"www.baidu.com", false},   // 精确不含子域
		{"test.cn", true},          // 后缀 .cn 剥点
		{"cn", true},               // 后缀语义含本体
		{"a.alibaba-inc.com", true},
		{"alibaba-inc.com", true},
		{"notalibaba-inc.com", false},
		{"mch.weixin.qq.com", true}, // keyword contains
		{"cnzz.example.com", true},  // regex
		{"google.com", false},
	} {
		got, _ := m.matchDomain(tc.host)
		if got != tc.want {
			t.Errorf("matchDomain(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestMatchIP(t *testing.T) {
	m := parseFixture(t, geoipFixture)
	if !m.matchIP(netip.MustParseAddr("1.0.1.5")) {
		t.Error("in cidr should match")
	}
	if m.matchIP(netip.MustParseAddr("1.1.1.1")) {
		t.Error("outside cidr must not match")
	}
	// /23 掩码归一化后 1.0.2.255 在 1.0.2.0/23 内
	if !m.matchIP(netip.MustParseAddr("1.0.3.200")) {
		t.Error("wide prefix should contain host")
	}
}

func loadedSets(t *testing.T, geosite, geoip bool) map[string]cachedSet {
	t.Helper()
	sets := map[string]cachedSet{}
	if geosite {
		sets["geosite-cn"] = cachedSet{m: parseFixture(t, geositeFixture)}
	}
	if geoip {
		sets["geoip-cn"] = cachedSet{m: parseFixture(t, geoipFixture)}
	}
	return sets
}

func TestMatchSetCached(t *testing.T) {
	sets := loadedSets(t, true, true)

	// geosite 域名命中
	hit, complete, _ := matchSet(sets, []string{"geosite-cn"}, "www.test.cn", false, netip.Addr{}, "规则集")
	if !hit || !complete {
		t.Fatal("suffix hit must be conclusive")
	}
	// 确定的不命中：有缓存、输入评估完整
	hit, complete, reason := matchSet(sets, []string{"geosite-cn"}, "google.com", false, netip.Addr{}, "规则集")
	if hit || !complete || !strings.Contains(reason, "不在规则集内") {
		t.Fatalf("clean miss should be conclusive: %v %v %q", hit, complete, reason)
	}
	// geoip 命中（输入是字面 IP）
	hit, complete, _ = matchSet(sets, []string{"geoip-cn"}, "1.0.1.5", true, netip.MustParseAddr("1.0.1.5"), "规则集")
	if !hit || !complete {
		t.Fatal("geoip hit must be conclusive")
	}
	// 域名输入解析不出 IP 时，带 ip_cidr 的规则集不命中是不完整的
	hit, complete, reason = matchSet(sets, []string{"geoip-cn"}, "example.com", false, netip.Addr{}, "规则集")
	if hit || complete {
		t.Fatalf("unresolved ip against geoip must be incomplete: %v %v %q", hit, complete, reason)
	}
	// 字面 IP 输入带完整 IP，结论完整
	hit, complete, _ = matchSet(sets, []string{"geoip-cn"}, "8.8.8.8", true, netip.MustParseAddr("8.8.8.8"), "规则集")
	if hit || !complete {
		t.Fatal("literal ip non-hit must be conclusive")
	}
}

func TestMatchSetMissing(t *testing.T) {
	sets := loadedSets(t, true, false)
	// 混合引用：一个有一个没有 → 未命中但不完整
	hit, complete, reason := matchSet(sets, []string{"geosite-cn", "geoip-cn"}, "google.com", false, netip.Addr{}, "规则集")
	if hit || complete || !strings.Contains(reason, "geoip-cn") {
		t.Fatalf("partial missing: %v %v %q", hit, complete, reason)
	}
	// 但命中的证据优先：即便引用了缺失的集，命中就是命中
	hit, complete, _ = matchSet(sets, []string{"geosite-cn", "geoip-cn"}, "test.cn", false, netip.Addr{}, "规则集")
	if !hit || !complete {
		t.Fatal("hit must win over missing cache")
	}
}

// fakeCacheReader 按表返回缓存内容，模拟 store 查询。
type fakeCacheReader struct {
	rows map[string]store.RulesetCache
	err  error
}

func (f fakeCacheReader) RulesetContentsByTags(_ context.Context, tags []string) (map[string]store.RulesetCache, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]store.RulesetCache{}
	for _, tag := range tags {
		if row, ok := f.rows[tag]; ok {
			out[tag] = row
		}
	}
	return out, nil
}

// fakeStore 是 rules.Store 的最小实现：simulate 只会用到缓存读取，
// CRUD 方法不是这条测试路径，调到了就说明接错线。
type fakeStore struct {
	reader fakeCacheReader
}

func (f fakeStore) RulesetContentsByTags(ctx context.Context, tags []string) (map[string]store.RulesetCache, error) {
	return f.reader.RulesetContentsByTags(ctx, tags)
}

func (fakeStore) ListRules(context.Context) ([]store.Rule, error)   { panic("unused") }
func (fakeStore) ListGroups(context.Context) ([]store.Group, error) { panic("unused") }
func (fakeStore) GetRule(context.Context, string) (store.Rule, error) {
	panic("unused")
}
func (fakeStore) CreateRule(context.Context, store.NewRule) (store.Rule, int64, error) {
	panic("unused")
}
func (fakeStore) UpdateRule(context.Context, string, store.Rule, store.NewRule) (store.Rule, int64, error) {
	panic("unused")
}
func (fakeStore) DeleteRule(context.Context, string) (int64, error)    { panic("unused") }
func (fakeStore) ReorderRules(context.Context, []string) (int64, error) { panic("unused") }

func TestMatcherCacheLoad(t *testing.T) {
	reader := fakeCacheReader{rows: map[string]store.RulesetCache{
		"geosite-cn": {Content: []byte(geositeFixture), RefreshVersion: 3},
	}}
	c := newMatcherCache()
	ctx := context.Background()

	sets, err := c.load(ctx, reader, []string{"geosite-cn", "geoip-cn"})
	if err != nil {
		t.Fatal(err)
	}
	if sets["geosite-cn"].missing || sets["geosite-cn"].m == nil {
		t.Fatal("cached set should load")
	}
	if !sets["geoip-cn"].missing {
		t.Fatal("uncached set must be missing")
	}

	// 版本不变不重解析：同一指针。
	first := sets["geosite-cn"].m
	sets, err = c.load(ctx, reader, []string{"geosite-cn"})
	if err != nil || sets["geosite-cn"].m != first {
		t.Fatal("same version must reuse parsed matcher")
	}
	// 版本变化重新解析。
	reader.rows["geosite-cn"] = store.RulesetCache{Content: []byte(geositeFixture), RefreshVersion: 4}
	sets, err = c.load(ctx, reader, []string{"geosite-cn"})
	if err != nil || sets["geosite-cn"].m == first {
		t.Fatal("version bump must reparse")
	}
	// 内容被清空（编辑 URL/格式后缓存失效）：旧解析立即作废。
	reader.rows = map[string]store.RulesetCache{}
	sets, err = c.load(ctx, reader, []string{"geosite-cn"})
	if err != nil || !sets["geosite-cn"].missing {
		t.Fatal("cleared content must invalidate parse cache")
	}
	// 查询失败如实报错（调用方降级为全部无法验证）。
	if _, err := c.load(ctx, fakeCacheReader{err: errors.New("db down")}, []string{"x"}); err == nil {
		t.Fatal("reader error must propagate")
	}
}

// 端到端：有缓存的规则集在 simulate 里给出确定结论，baidu.com 命中国内直连。
func TestSimulateWithCachedSets(t *testing.T) {
	reader := fakeCacheReader{rows: map[string]store.RulesetCache{
		"geosite-cn": {Content: []byte(geositeFixture), RefreshVersion: 1},
		"geoip-cn":   {Content: []byte(geoipFixture), RefreshVersion: 1},
	}}
	m := &Module{
		store: fakeStore{reader: reader},
		// google.com 能解析出 IP，geoip 的 IP 段才算核对过，不命中才是确定结论。
		resolver: fakeResolver{ips: map[string][]net.IP{"google.com": {net.ParseIP("142.250.80.4")}}},
		sets:     newMatcherCache(),
	}
	rules := []store.Rule{
		{ID: "r1", Position: 1, Type: "geosite", Values: []string{"cn"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
		{ID: "r2", Position: 2, Type: "geoip", Values: []string{"cn"}, LogicalMode: "and", Outbound: "direct", Enabled: true},
	}
	// baidu.com 在 geosite-cn 的 domain 里：第一条命中、结论确定。
	got := m.simulate(context.Background(), "baidu.com", "172.30.0.2", rules, testGroupsFixture())
	if got.Outbound != "direct" || got.Inconclusive {
		t.Fatalf("cached geosite hit: outbound %q inconclusive %v", got.Outbound, got.Inconclusive)
	}
	if !strings.Contains(got.Trace[0].Reason, "命中") {
		t.Fatalf("trace[0] = %+v", got.Trace[0])
	}
	// google.com 不在任何集里：两条都确定地不命中，兜底结论也确定。
	got = m.simulate(context.Background(), "google.com", "172.30.0.2", rules, testGroupsFixture())
	if string(got.Matched) != "null" || got.Inconclusive {
		t.Fatalf("cached miss must be conclusive: %+v inconclusive %v", got.Matched, got.Inconclusive)
	}
	// IP 输入命中 geoip
	got = m.simulate(context.Background(), "1.0.1.5", "", rules, nil)
	if got.Outbound != "direct" {
		t.Fatalf("geoip hit outbound = %q", got.Outbound)
	}
}
