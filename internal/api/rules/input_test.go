package rules

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeOK(t *testing.T, body string) ruleInput {
	t.Helper()
	in, err := decodeRuleInput([]byte(body))
	if err != nil {
		t.Fatalf("decode(%s): %v", body, err)
	}
	return in
}

func decodeFails(t *testing.T, body, wantMsg string) {
	t.Helper()
	_, err := decodeRuleInput([]byte(body))
	if err == nil {
		t.Fatalf("decode(%s) succeeded, want failure %q", body, wantMsg)
	}
	ve, ok := err.(*validationError)
	if !ok || ve.msg != wantMsg {
		t.Fatalf("decode(%s) error = %v, want %q", body, err, wantMsg)
	}
}

const validRule = `{
	"type": "domain_suffix", "values": ["google.com"], "logicalMode": "and",
	"conditions": [], "invert": false, "outbound": "节点选择", "note": "", "enabled": true
}`

func TestDecodeRuleValid(t *testing.T) {
	in := decodeOK(t, validRule)
	if in.Type != "domain_suffix" || len(in.Values) != 1 || !in.Enabled {
		t.Fatalf("input = %+v", in)
	}
	logical := `{
		"type": "logical", "values": [], "logicalMode": "or",
		"conditions": [
			{"type": "source_ip_cidr", "values": ["172.30.0.0/24"]},
			{"type": "domain_suffix", "values": ["netflix.com"]}
		],
		"invert": false, "outbound": "流媒体", "note": "备注", "enabled": false
	}`
	in = decodeOK(t, logical)
	if len(in.Conditions) != 2 || in.Conditions[0].Type != "source_ip_cidr" {
		t.Fatalf("logical input = %+v", in)
	}
}

func TestDecodeRuleValidation(t *testing.T) {
	// superRefine：logical 少于两个条件
	body := `{"type":"logical","values":[],"logicalMode":"and","conditions":[{"type":"port","values":["443"]}],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "逻辑组合至少需要两个条件")
	// 非 logical 空 values
	body = `{"type":"domain","values":[],"logicalMode":"and","conditions":[],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "至少填写一个匹配值")
	// 条件里的空 values
	body = `{"type":"logical","values":[],"logicalMode":"and","conditions":[{"type":"port","values":[]},{"type":"port","values":["443"]}],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "至少一个值")
	// 条件里的 logical 不允许
	body = `{"type":"logical","values":[],"logicalMode":"and","conditions":[{"type":"logical","values":["x"]},{"type":"port","values":["443"]}],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "不支持的规则类型")
	// 未知类型
	body = `{"type":"asn","values":["x"],"logicalMode":"and","conditions":[],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "不支持的规则类型")
	// 空出站
	body = `{"type":"domain","values":["x"],"logicalMode":"and","conditions":[],"invert":false,"outbound":"","note":"","enabled":true}`
	decodeFails(t, body, "请选择出站")
	// 备注超长
	body = `{"type":"domain","values":["x"],"logicalMode":"and","conditions":[],"invert":false,"outbound":"x","note":"` + strings.Repeat("长", 81) + `","enabled":true}`
	decodeFails(t, body, "备注不能超过 80 个字符")
	// null 字段
	body = `{"type":null,"values":["x"],"logicalMode":"and","conditions":[],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "该字段不能为 null")
	// 未知字段（hits 是服务端字段，不是输入）
	body = `{"type":"domain","values":["x"],"logicalMode":"and","conditions":[],"invert":false,"outbound":"x","note":"","enabled":true,"hits":9}`
	decodeFails(t, body, "请求参数不正确")
	// 匹配值空白
	body = `{"type":"domain","values":["  "],"logicalMode":"and","conditions":[],"invert":false,"outbound":"x","note":"","enabled":true}`
	decodeFails(t, body, "匹配值不能为空")
}

func TestMergePatchRule(t *testing.T) {
	// 只改 enabled：其余沿用当前保存值
	merged, err := mergePatch([]byte(validRule), map[string]json.RawMessage{"enabled": json.RawMessage("false")})
	if err != nil {
		t.Fatal(err)
	}
	in, err := decodeRuleInput(merged)
	if err != nil || in.Enabled || in.Type != "domain_suffix" || len(in.Values) != 1 {
		t.Fatalf("merged = %+v err %v", in, err)
	}
	// null 拒绝
	if _, err := mergePatch([]byte(validRule), map[string]json.RawMessage{"enabled": json.RawMessage("null")}); err == nil {
		t.Fatal("null patch must be rejected")
	}
	// 切类型到 logical：必须同时提交合法 conditions，否则合并后校验失败
	merged, err = mergePatch([]byte(validRule), map[string]json.RawMessage{
		"type":       json.RawMessage(`"logical"`),
		"values":     json.RawMessage(`[]`),
		"conditions": json.RawMessage(`[{"type":"port","values":["443"]},{"type":"domain","values":["a.com"]}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err = decodeRuleInput(merged)
	if err != nil || in.Type != "logical" || len(in.Conditions) != 2 {
		t.Fatalf("switch to logical = %+v err %v", in, err)
	}
	// 缺一个条件：合并后的完整输入不满足 superRefine
	merged, err = mergePatch([]byte(validRule), map[string]json.RawMessage{"type": json.RawMessage(`"logical"`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRuleInput(merged); err == nil {
		t.Fatal("incomplete logical switch must fail validation")
	}
}
