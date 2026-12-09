package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const testGroupSelector = `{
	"tag": "节点选择", "type": "selector", "members": ["香港 01"],
	"filter": "", "testUrl": "https://www.gstatic.com/generate_204", "intervalSec": 300, "toleranceMs": 50
}`

func postGroup(t *testing.T, base, cookie, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp := post(t, base+"/api/v1/groups", body, cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

func TestGroupsCRUDFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 空列表是 [] 而不是 null
	resp := get(t, srv.URL+"/api/v1/groups", cookie)
	var raw json.RawMessage
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty list body = %s, want []", raw)
	}

	// 创建
	resp, created := postGroup(t, srv.URL, cookie, testGroupSelector)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d, body %v", resp.StatusCode, created)
	}
	id, _ := created["id"].(string)
	if id == "" || created["tag"] != "节点选择" || created["type"] != "selector" || created["selected"] != nil {
		t.Fatalf("created group = %v", created)
	}
	if members, ok := created["members"].([]any); !ok || len(members) != 1 || members[0] != "香港 01" {
		t.Fatalf("members = %v", created["members"])
	}

	// tag 冲突 409（中文错误）
	resp, dup := postGroup(t, srv.URL, cookie, testGroupSelector)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate status = %d, body %v", resp.StatusCode, dup)
	}

	// 保留名 400
	resp = post(t, srv.URL+"/api/v1/groups",
		strings.Replace(testGroupSelector, `"节点选择"`, `"direct"`, 1), cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// GET 单个
	resp = get(t, srv.URL+"/api/v1/groups/"+id, cookie)
	var got map[string]any
	decode(t, resp, &got)
	if got["id"] != id || got["tag"] != "节点选择" {
		t.Fatalf("get = %v", got)
	}

	// PATCH 部分字段：只换成员列表
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/groups/"+id, `{"members":["香港 01","日本 01"]}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch status = %d body %v", resp.StatusCode, patched)
	}
	if members, ok := patched["members"].([]any); !ok || len(members) != 2 {
		t.Fatalf("patched members = %v", patched["members"])
	}
	if patched["tag"] != "节点选择" || patched["intervalSec"] != float64(300) {
		t.Fatalf("patched = %v", patched)
	}

	// PATCH null 拒绝
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/groups/"+id, `{"filter":null}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// PATCH/DELETE 不存在 404
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/groups/nope", `{"filter":""}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/groups/nope", "", cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	// 删除
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/groups/"+id, "", cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}

	// 内核未配置（测试面板没有 sing-box）：选择和测速如实报 503，不假成功
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/v1/groups/x/selected", `{"member":"a"}`},
		{http.MethodPost, "/api/v1/groups/x/delay", `{}`},
	} {
		resp := request(t, tc.method, srv.URL+tc.path, tc.body, cookie)
		errorCode(t, resp, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE")
	}

	// 未登录 401
	errorCode(t, get(t, srv.URL+"/api/v1/groups", ""), http.StatusUnauthorized, "UNAUTHORIZED")
}

func TestGroupsOrder(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	ids := []string{}
	for _, tag := range []string{"甲组", "乙组", "丙组"} {
		body := strings.Replace(testGroupSelector, `"节点选择"`, `"`+tag+`"`, 1)
		resp, g := postGroup(t, srv.URL, cookie, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create %s: %d %v", tag, resp.StatusCode, g)
		}
		ids = append(ids, g["id"].(string))
	}

	// 反转重排：list 顺序立即变化
	resp := request(t, http.MethodPut, srv.URL+"/api/v1/groups/order",
		`{"ids":["`+ids[2]+`","`+ids[1]+`","`+ids[0]+`"]}`, cookie)
	var okBody map[string]any
	decode(t, resp, &okBody)
	if resp.StatusCode != http.StatusOK || okBody["ok"] != true {
		t.Fatalf("reorder status %d body %v", resp.StatusCode, okBody)
	}
	resp = get(t, srv.URL+"/api/v1/groups", cookie)
	var list []map[string]any
	decode(t, resp, &list)
	if len(list) != 3 || list[0]["id"] != ids[2] || list[2]["id"] != ids[0] {
		t.Fatalf("list after reorder = %v", list)
	}

	// 集合不一致整体 400：少了、多了、重复
	for _, idsJSON := range []string{
		`["` + ids[0] + `","` + ids[1] + `"]`,
		`["` + ids[0] + `","` + ids[1] + `","` + ids[2] + `","extra"]`,
		`["` + ids[0] + `","` + ids[0] + `","` + ids[2] + `"]`,
		`null`,
	} {
		resp := request(t, http.MethodPut, srv.URL+"/api/v1/groups/order", `{"ids":`+idsJSON+`}`, cookie)
		errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	}
	// 被拒的重排没有改变顺序，也没有推进草稿
	resp = get(t, srv.URL+"/api/v1/groups", cookie)
	decode(t, resp, &list)
	if list[0]["id"] != ids[2] {
		t.Fatalf("order changed after rejected reorder: %v", list)
	}
	db := p.db.DB()
	rev, err := db.DraftRevision(t.Context())
	if err != nil || rev != 4 { // 3 次创建 + 1 次重排
		t.Fatalf("revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(t.Context())
	if err != nil || len(changes) != 4 || changes[3].Action != "reorder" || changes[3].Resource != "group" {
		t.Fatalf("changes = %+v", changes)
	}
}

const testRuleBody = `{
	"type": "domain_suffix", "values": ["google.com"], "logicalMode": "and",
	"conditions": [], "invert": false, "outbound": "节点选择", "note": "", "enabled": true
}`

func postRule(t *testing.T, base, cookie, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp := post(t, base+"/api/v1/rules", body, cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

func TestRulesCRUDFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	resp := get(t, srv.URL+"/api/v1/rules", cookie)
	var raw json.RawMessage
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty list body = %s, want []", raw)
	}

	resp, created := postRule(t, srv.URL, cookie, testRuleBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d, body %v", resp.StatusCode, created)
	}
	id, _ := created["id"].(string)
	// 响应形状：hits 固定 0 且存在；数组字段是数组不是 null
	if id == "" || created["hits"] != float64(0) || created["type"] != "domain_suffix" {
		t.Fatalf("created rule = %v", created)
	}
	if _, ok := created["hits"]; !ok {
		t.Fatal("hits key missing")
	}
	if conds, ok := created["conditions"].([]any); !ok || len(conds) != 0 {
		t.Fatalf("conditions = %v", created["conditions"])
	}

	// superRefine 校验：非 logical 空 values 400
	resp = post(t, srv.URL+"/api/v1/rules",
		strings.Replace(testRuleBody, `["google.com"]`, `[]`, 1), cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	// logical 少于两个条件 400
	resp = post(t, srv.URL+"/api/v1/rules",
		`{"type":"logical","values":[],"logicalMode":"and","conditions":[{"type":"port","values":["443"]}],"invert":false,"outbound":"x","note":"","enabled":true}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// PATCH 开关
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/rules/"+id, `{"enabled":false}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK || patched["enabled"] != false || patched["type"] != "domain_suffix" {
		t.Fatalf("patch status %d body %v", resp.StatusCode, patched)
	}

	// PATCH 不存在 404 / 删除后 404
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/rules/nope", `{"enabled":true}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/rules/"+id, "", cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp = get(t, srv.URL+"/api/v1/rules/"+id, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	errorCode(t, get(t, srv.URL+"/api/v1/rules", ""), http.StatusUnauthorized, "UNAUTHORIZED")
}

func TestRulesOrder(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	ids := []string{}
	for _, v := range []string{"a.com", "b.com", "c.com"} {
		body := strings.Replace(testRuleBody, `"google.com"`, `"`+v+`"`, 1)
		resp, r := postRule(t, srv.URL, cookie, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create: %d %v", resp.StatusCode, r)
		}
		ids = append(ids, r["id"].(string))
	}
	resp := request(t, http.MethodPut, srv.URL+"/api/v1/rules/order",
		`{"ids":["`+ids[2]+`","`+ids[0]+`","`+ids[1]+`"]}`, cookie)
	var okBody map[string]any
	decode(t, resp, &okBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reorder status %d", resp.StatusCode)
	}
	resp = get(t, srv.URL+"/api/v1/rules", cookie)
	var list []map[string]any
	decode(t, resp, &list)
	if len(list) != 3 || list[0]["id"] != ids[2] || list[1]["id"] != ids[0] {
		t.Fatalf("list after reorder = %v", list)
	}

	// 集合不一致 400，不推进草稿
	resp = request(t, http.MethodPut, srv.URL+"/api/v1/rules/order", `{"ids":["`+ids[0]+`"]}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	rev, err := p.db.DB().DraftRevision(t.Context())
	if err != nil || rev != 4 {
		t.Fatalf("revision = %d, %v", rev, err)
	}
}

// /rules/test 端到端：草稿规则按顺序命中、禁用跳过、出站链展开到 selector 选中成员。
func TestRulesTestEndpoint(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// selector 组的选中成员由内核维护，CRUD 里是 null：链路停在组本身
	resp, g := postGroup(t, srv.URL, cookie, testGroupSelector)
	if resp.StatusCode != http.StatusOK || g["id"] == nil {
		t.Fatalf("create group: %d %v", resp.StatusCode, g)
	}

	// 规则一（禁用）：google.com 走 block——禁用就必须跳过
	r1body := strings.Replace(testRuleBody, `"outbound": "节点选择"`, `"outbound": "block"`, 1)
	r1body = strings.Replace(r1body, `"enabled": true`, `"enabled": false`, 1)
	resp, r := postRule(t, srv.URL, cookie, r1body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create r1: %d %v", resp.StatusCode, r)
	}
	// 规则二：google.com 走 selector 组
	resp, r2 := postRule(t, srv.URL, cookie, testRuleBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create r2: %d %v", resp.StatusCode, r2)
	}
	ruleID := r2["id"].(string)

	test := func(input string) map[string]any {
		t.Helper()
		resp := post(t, srv.URL+"/api/v1/rules/test", `{"input":`+jsonStr(input)+`}`, cookie)
		var out map[string]any
		decode(t, resp, &out)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("test %s status %d body %v", input, resp.StatusCode, out)
		}
		return out
	}

	// 命中第二条（第一条禁用）：outbound 是组 tag，链停在组（selected 为 null）
	out := test("www.google.com")
	if out["outbound"] != "节点选择" {
		t.Fatalf("outbound = %v", out["outbound"])
	}
	chain, _ := out["chain"].([]any)
	if len(chain) != 1 || chain[0] != "节点选择" {
		t.Fatalf("chain = %v", out["chain"])
	}
	if out["index"] != float64(1) {
		t.Fatalf("index = %v, want 1", out["index"])
	}
	matched, _ := out["matched"].(map[string]any)
	if matched == nil || matched["id"] != ruleID {
		t.Fatalf("matched = %v", out["matched"])
	}
	trace, _ := out["trace"].([]any)
	if len(trace) != 2 {
		t.Fatalf("trace = %v", trace)
	}
	first := trace[0].(map[string]any)
	if first["matched"] != false || !strings.Contains(first["reason"].(string), "禁用") {
		t.Fatalf("trace[0] = %v", first)
	}

	// 无命中：落到 route.final「节点选择」，与生成的配置一致
	out = test("www.example.invalid")
	if out["matched"] != nil || out["outbound"] != "节点选择" {
		t.Fatalf("no match = %v", out)
	}

	// 带端口输入命中 port 规则
	resp = post(t, srv.URL+"/api/v1/rules",
		`{"type":"port","values":["443"],"logicalMode":"and","conditions":[],"invert":false,"outbound":"direct","note":"","enabled":true}`, cookie)
	resp.Body.Close()
	out = test("1.1.1.1:443")
	// port 规则排在最后，google 规则不命中 IP，最终命中 port 规则
	if out["outbound"] != "direct" || out["resolvedIp"] != "1.1.1.1" {
		t.Fatalf("port match = %v", out)
	}
	out = test("1.1.1.1")
	if out["outbound"] != "direct" || out["matched"] != nil {
		// 无端口：port 规则不匹配 → 无命中回退 direct，同样 outbound 但 matched 为 null
		t.Logf("no port: matched=%v outbound=%v", out["matched"], out["outbound"])
	}
	if out["matched"] != nil {
		t.Fatalf("bare ip must not match port rule: %v", out["matched"])
	}

	// 空输入 400
	resp = post(t, srv.URL+"/api/v1/rules/test", `{"input":""}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
}

// selector 已选成员时出站链展开到成员。
func TestRulesTestChainExpansion(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, g := postGroup(t, srv.URL, cookie, testGroupSelector)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create group: %d", resp.StatusCode)
	}
	resp, r := postRule(t, srv.URL, cookie, testRuleBody)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create rule: %d", resp.StatusCode)
	}

	// 模拟内核已选成员：selected 是内核立即生效操作维护的列，CRUD 不写
	db := p.db.DB()
	if db == nil {
		t.Fatal("database missing")
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE proxy_groups SET selected = '香港 01' WHERE tag = '节点选择'`); err != nil {
		t.Fatal(err)
	}

	resp = post(t, srv.URL+"/api/v1/rules/test", `{"input":"www.google.com"}`, cookie)
	var out map[string]any
	decode(t, resp, &out)
	chain, _ := out["chain"].([]any)
	if len(chain) != 2 || chain[0] != "节点选择" || chain[1] != "香港 01" {
		t.Fatalf("chain = %v", out["chain"])
	}
	_ = g
	_ = r
}
