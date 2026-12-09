package rulesets

import (
	"encoding/json"
	"strings"
	"testing"

	"dockferry.local/core/internal/store"
)

func TestCountEntries(t *testing.T) {
	source := `{"version":1,"rules":[{"domain":["a.com","b.com"]},{"domain_suffix":["c.cn"],"ip_cidr":["1.0.0.0/8"]}]}`
	n, err := countSourceEntries([]byte(source))
	if err != nil || n != 2 {
		t.Fatalf("source entries = %d, %v, want 2", n, err)
	}
	// 空 rules 数组合法，0 条
	n, err = countSourceEntries([]byte(`{"version":1,"rules":[]}`))
	if err != nil || n != 0 {
		t.Fatalf("empty rules = %d, %v", n, err)
	}
	// 非 JSON 或缺 rules 字段：解析失败
	for _, bad := range []string{`not json`, `{"version":1}`, `[1,2]`, `{"rules":[]}`, `{"version":99,"rules":[]}`, `{"version":1,"rules":[null]}`, `{"version":1,"rules":[42]}`} {
		if _, err := countSourceEntries([]byte(bad)); err == nil {
			t.Fatalf("bad input %q should fail", bad)
		}
	}
}

func TestDecodeRulesetInput(t *testing.T) {
	good := `{"tag":"geosite-cn","url":"https://example.com/a.srs","format":"binary","updateIntervalHours":24,"detour":"节点选择"}`
	in, err := decodeRulesetInput([]byte(good))
	if err != nil || in.Tag != "geosite-cn" || in.UpdateIntervalHours != 24 {
		t.Fatalf("good input = %+v, %v", in, err)
	}
	// 带 ! 的 tag（前端内置规则集里就有 geosite-geolocation-!cn）
	ok := strings.Replace(good, `"geosite-cn"`, `"geosite-geolocation-!cn"`, 1)
	if _, err := decodeRulesetInput([]byte(ok)); err != nil {
		t.Fatalf("bang tag = %v", err)
	}
	for name, bad := range map[string]string{
		"空标签":     strings.Replace(good, `"geosite-cn"`, `""`, 1),
		"非法字符":    strings.Replace(good, `"geosite-cn"`, `"bad tag"`, 1),
		"非法地址":    strings.Replace(good, `"https://example.com/a.srs"`, `"not-a-url"`, 1),
		"非法格式":    strings.Replace(good, `"binary"`, `"yaml"`, 1),
		"间隔为0":    strings.Replace(good, `24`, `0`, 1),
		"间隔超界":    strings.Replace(good, `24`, `721`, 1),
		"间隔小数":    strings.Replace(good, `24`, `2.5`, 1),
		"未知字段":    strings.Replace(good, `"detour":"节点选择"`, `"detour":"节点选择","extra":1`, 1),
		"null 字段": strings.Replace(good, `"节点选择"`, `null`, 1),
	} {
		if _, err := decodeRulesetInput([]byte(bad)); err == nil {
			t.Fatalf("%s: should fail", name)
		} else if _, isVal := err.(*validationError); !isVal {
			t.Fatalf("%s: error type %T", name, err)
		}
	}
}

func TestMergePatch(t *testing.T) {
	cur := store.Ruleset{
		ID: "rs1", Tag: "geosite-cn", URL: "https://example.com/a.srs", Format: "binary",
		UpdateIntervalHours: 24, Detour: "节点选择", Entries: 100,
	}
	// 部分字段合并：只改 tag，其余沿用
	merged, err := mergePatch(cur, map[string]json.RawMessage{"tag": json.RawMessage(`"geosite-netflix"`)})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err := decodeRulesetInput(merged)
	if err != nil || in.Tag != "geosite-netflix" || in.URL != cur.URL || in.UpdateIntervalHours != 24 {
		t.Fatalf("merged = %+v, %v", in, err)
	}
	// 只读字段拒绝
	for _, k := range []string{"id", "entries", "lastUpdated", "builtin", "usedBy"} {
		if _, err := mergePatch(cur, map[string]json.RawMessage{k: json.RawMessage(`1`)}); err == nil {
			t.Fatalf("readonly %s should fail", k)
		}
	}
	// 未知字段、null 拒绝
	if _, err := mergePatch(cur, map[string]json.RawMessage{"nope": json.RawMessage(`1`)}); err == nil {
		t.Fatal("unknown key should fail")
	}
	if _, err := mergePatch(cur, map[string]json.RawMessage{"detour": json.RawMessage(`null`)}); err == nil {
		t.Fatal("null should fail")
	}
}
