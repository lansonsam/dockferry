package settings

import (
	"encoding/json"
	"strings"
	"testing"
)

func patchOf(t *testing.T, s string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad test patch: %v", err)
	}
	return m
}

func mustMerge(t *testing.T, patch string) json.RawMessage {
	t.Helper()
	merged, err := mergePatch(defaults, patchOf(t, patch))
	if err != nil {
		t.Fatalf("merge %s: %v", patch, err)
	}
	return merged
}

func TestMergePatch(t *testing.T) {
	// 单字段合并：其余键保持默认
	merged := mustMerge(t, `{"mode":"global"}`)
	var doc map[string]any
	if err := json.Unmarshal(merged, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["mode"] != "global" || doc["mixedPort"] != float64(17890) || doc["allowLan"] != true {
		t.Fatalf("merged = %v", doc)
	}
	// 布尔 false 不能被当成缺失吞掉
	merged = mustMerge(t, `{"allowLan":false,"ipv6":true}`)
	json.Unmarshal(merged, &doc)
	if doc["allowLan"] != false || doc["ipv6"] != true {
		t.Fatalf("bool merge = %v", doc)
	}
	// 未知键、null 拒绝
	if _, err := mergePatch(defaults, patchOf(t, `{"nope":1}`)); err == nil {
		t.Fatal("unknown key should fail")
	}
	if _, err := mergePatch(defaults, patchOf(t, `{"mode":null}`)); err == nil {
		t.Fatal("null should fail")
	}
}

func TestValidateSettings(t *testing.T) {
	// 默认值本身必须是合法文档
	if err := validateSettings(defaults); err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	cases := map[string]string{
		"非法 mode":        `{"mode":"smart"}`,
		"非法 defaultMode": `{"defaultMode":"smart"}`,
		"端口为 0":          `{"mixedPort":0}`,
		"端口超界":           `{"tproxyPort":65536}`,
		"端口小数":           `{"mixedPort":7890.5}`,
		"非法日志级别":         `{"logLevel":"verbose"}`,
		"非法测速地址":         `{"delayTestUrl":"not a url"}`,
		"超时过小":           `{"delayTimeoutMs":499}`,
		"超时过大":           `{"delayTimeoutMs":30001}`,
		"超时为小数":          `{"delayTimeoutMs":1000.5}`,
		"空出站":            `{"subscriptionDetour":""}`,
	}
	for name, patch := range cases {
		merged := mustMerge(t, patch)
		if err := validateSettings(merged); err == nil {
			t.Fatalf("%s: should fail", name)
		} else if _, ok := err.(*validationError); !ok {
			t.Fatalf("%s: error type %T", name, err)
		}
	}
	// 合并布尔/枚举的合法值后仍合法
	for _, patch := range []string{
		`{"mode":"direct","defaultMode":"direct"}`,
		`{"logLevel":"debug"}`,
		`{"delayTimeoutMs":500}`,
		`{"delayTimeoutMs":30000}`,
		`{"sniffOverrideDestination":true}`,
		`{"subscriptionDetour":"节点选择"}`,
	} {
		merged := mustMerge(t, patch)
		if err := validateSettings(merged); err != nil {
			t.Fatalf("%s: %v", patch, err)
		}
	}
	// 缺字段的文档不合法（外部篡改场景）
	missing := strings.Replace(string(defaults), "\t\"mode\": \"rule\",\n", "", 1)
	if err := validateSettings(json.RawMessage(missing)); err == nil {
		t.Fatal("missing key should fail")
	}
	// 多出的字段不合法
	extra := strings.Replace(string(defaults), `"mode": "rule"`, `"mode": "rule","unknownKey":1`, 1)
	if err := validateSettings(json.RawMessage(extra)); err == nil {
		t.Fatal("extra key should fail")
	}
}
