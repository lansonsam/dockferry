package groups

import (
	"dockferry.local/core/internal/store"
	"encoding/json"
	"testing"
)

func decodeOK(t *testing.T, body string) groupInput {
	t.Helper()
	in, err := decodeGroupInput([]byte(body))
	if err != nil {
		t.Fatalf("decode(%s): %v", body, err)
	}
	return in
}

func decodeFails(t *testing.T, body, wantMsg string) {
	t.Helper()
	_, err := decodeGroupInput([]byte(body))
	if err == nil {
		t.Fatalf("decode(%s) succeeded, want failure %q", body, wantMsg)
	}
	ve, ok := err.(*validationError)
	if !ok || ve.msg != wantMsg {
		t.Fatalf("decode(%s) error = %v, want %q", body, err, wantMsg)
	}
}

const validGroup = `{
	"tag": "节点选择", "type": "selector", "members": ["香港 01"],
	"filter": "", "testUrl": "https://www.gstatic.com/generate_204", "intervalSec": 300, "toleranceMs": 50
}`

func TestDecodeGroupValid(t *testing.T) {
	in := decodeOK(t, validGroup)
	if in.Tag != "节点选择" || len(in.Members) != 1 {
		t.Fatalf("input = %+v", in)
	}
	// 空成员合法（可以只靠 filter 匹配）
	body := `{"tag":"自动","type":"urltest","members":[],"filter":"香港","testUrl":"","intervalSec":600,"toleranceMs":0}`
	in = decodeOK(t, body)
	if len(in.Members) != 0 || in.Filter != "香港" {
		t.Fatalf("input = %+v", in)
	}
}

func TestDecodeGroupValidation(t *testing.T) {
	// 保留名
	body := `{"tag":"direct","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "不能使用保留名称")
	body = `{"tag":"block","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "不能使用保留名称")
	// 空名、超长
	body = `{"tag":"  ","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "请输入组名")
	// 未知类型
	body = `{"tag":"x","type":"roundrobin","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "策略组类型不正确")
	// 间隔越界（含小数——Zod .int()）
	body = `{"tag":"x","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":5,"toleranceMs":50}`
	decodeFails(t, body, "测速间隔范围 10-86400 秒")
	body = `{"tag":"x","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300.5,"toleranceMs":50}`
	decodeFails(t, body, "测速间隔范围 10-86400 秒")
	body = `{"tag":"x","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":2001}`
	decodeFails(t, body, "容差范围 0-2000 毫秒")
	// null 字段
	body = `{"tag":null,"type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "该字段不能为 null")
	body = `{"tag":"x","type":"selector","members":null,"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "该字段不能为 null")
	// 未知字段（selected 是服务端状态，不是输入）
	body = `{"tag":"x","type":"selector","members":[],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50,"selected":"y"}`
	decodeFails(t, body, "请求参数不正确")
	// 空白成员名
	body = `{"tag":"x","type":"selector","members":["  "],"filter":"","testUrl":"","intervalSec":300,"toleranceMs":50}`
	decodeFails(t, body, "成员名称不能为空")
}

func TestMergePatchGroup(t *testing.T) {
	// 只改 filter：其余沿用
	merged, err := mergePatch([]byte(validGroup), map[string]json.RawMessage{"filter": json.RawMessage(`"HK"`)})
	if err != nil {
		t.Fatal(err)
	}
	in, err := decodeGroupInput(merged)
	if err != nil || in.Filter != "HK" || in.Tag != "节点选择" || len(in.Members) != 1 {
		t.Fatalf("merged = %+v err %v", in, err)
	}
	// null 拒绝
	if _, err := mergePatch([]byte(validGroup), map[string]json.RawMessage{"members": json.RawMessage("null")}); err == nil {
		t.Fatal("null patch must be rejected")
	}
	// 改成保留名：合并后的完整输入被拒绝
	merged, err = mergePatch([]byte(validGroup), map[string]json.RawMessage{"tag": json.RawMessage(`"direct"`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeGroupInput(merged); err == nil {
		t.Fatal("reserved tag via patch must fail validation")
	}
}

func TestDisabledExplicitMemberSkipped(t *testing.T) {
	got := effectiveMembers(store.Group{Members: []string{"停用", "可用", "子组"}, Filter: ".*"}, []store.Node{{Name: "可用", Enabled: true}, {Name: "停用"}})
	if len(got) != 2 || got[0] != "可用" || got[1] != "子组" {
		t.Fatal(got)
	}
}
