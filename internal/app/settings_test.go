package app

import (
	"encoding/json"
	"net/http"
	"testing"
)

func getSettings(t *testing.T, base, cookie string) (*http.Response, map[string]any) {
	t.Helper()
	resp := get(t, base+"/api/v1/settings", cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

// settingsSchema 的 12 个字段必须在 GET 响应里全部在场（零值也不能缺键）。
var settingsKeys = []string{
	"defaultMode", "mode", "mixedPort", "tproxyPort", "allowLan", "logLevel",
	"sniff", "sniffOverrideDestination", "ipv6", "delayTestUrl", "delayTimeoutMs", "subscriptionDetour",
}

func TestSettingsGetDefaults(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, body := getSettings(t, srv.URL, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get: %d", resp.StatusCode)
	}
	for _, k := range settingsKeys {
		if _, ok := body[k]; !ok {
			t.Fatalf("missing key %q in %v", k, body)
		}
	}
	// 默认值与前端 mock 种子一致
	want := map[string]any{
		"defaultMode": "rule", "mode": "rule",
		"mixedPort": float64(17890), "tproxyPort": float64(17893),
		"allowLan": true, "logLevel": "info",
		"sniff": true, "sniffOverrideDestination": false, "ipv6": false,
		"delayTestUrl":   "https://www.gstatic.com/generate_204",
		"delayTimeoutMs": float64(5000), "subscriptionDetour": "节点选择",
	}
	for k, v := range want {
		if body[k] != v {
			t.Fatalf("%s = %v, want %v", k, body[k], v)
		}
	}

	// 未登录 401
	resp = get(t, srv.URL+"/api/v1/settings", "")
	errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")
}

func TestSettingsPatchMerge(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 部分合并：只改 mode 和日志级别，其余保持默认，返回完整形状
	resp := request(t, http.MethodPatch, srv.URL+"/api/v1/settings", `{"mode":"global","logLevel":"debug"}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch: %d %v", resp.StatusCode, patched)
	}
	if patched["mode"] != "global" || patched["logLevel"] != "debug" || patched["mixedPort"] != float64(17890) || patched["allowLan"] != true {
		t.Fatalf("patched = %v", patched)
	}
	for _, k := range settingsKeys {
		if _, ok := patched[k]; !ok {
			t.Fatalf("patched response missing key %q", k)
		}
	}

	// 再 PATCH 一次叠加：mode 保留上次的 global
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/settings", `{"sniffOverrideDestination":true}`, cookie)
	decode(t, resp, &patched)
	if patched["mode"] != "global" || patched["sniffOverrideDestination"] != true {
		t.Fatalf("second patch = %v", patched)
	}

	// 布尔 false 明确写入不能被吞掉
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/settings", `{"allowLan":false}`, cookie)
	decode(t, resp, &patched)
	if patched["allowLan"] != false {
		t.Fatalf("bool patch = %v", patched)
	}

	// GET 读到的是持久化后的合并结果
	_, got := getSettings(t, srv.URL, cookie)
	if got["mode"] != "global" || got["allowLan"] != false || got["logLevel"] != "debug" {
		t.Fatalf("persisted = %v", got)
	}

	// PATCH 推进草稿版本（3 次写操作）
	db := p.db.DB()
	rev, err := db.DraftRevision(t.Context())
	if err != nil || rev != 3 {
		t.Fatalf("revision = %d, %v, want 3", rev, err)
	}
	changes, _ := db.DraftChanges(t.Context())
	if len(changes) != 3 || changes[0].Resource != "settings" || changes[0].ResourceID != "general" {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestSettingsPatchInvalid(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	for _, patch := range []string{
		`{"mode":"smart"}`,
		`{"mixedPort":70000}`,
		`{"tproxyPort":7893.5}`,
		`{"logLevel":"verbose"}`,
		`{"delayTestUrl":"not a url"}`,
		`{"delayTimeoutMs":100}`,
		`{"subscriptionDetour":""}`,
		`{"evil":1}`,
		`{"mode":null}`,
		`{"mixedPort":"7890"}`,
	} {
		resp := request(t, http.MethodPatch, srv.URL+"/api/v1/settings", patch, cookie)
		errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	}

	// 非法 PATCH 什么都没写：GET 还是默认值，草稿版本不推进
	_, got := getSettings(t, srv.URL, cookie)
	if got["mode"] != "rule" || got["mixedPort"] != float64(17890) {
		t.Fatalf("invalid patch mutated settings: %v", got)
	}
	rev, err := p.db.DB().DraftRevision(t.Context())
	if err != nil || rev != 0 {
		t.Fatalf("revision = %d, %v, want 0", rev, err)
	}
}

// PATCH 空对象不是合法操作（没有要合并的内容）。
func TestSettingsPatchEmpty(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp := request(t, http.MethodPatch, srv.URL+"/api/v1/settings", `{}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
}

// mode 写入影响生成配置，所以 PATCH 要发布草稿事件——通过数据库 revision 验证过了；
// 这里验证合同细节：响应永远是完整文档且键稳定（顺序无关）。
func TestSettingsResponseShape(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp := request(t, http.MethodPatch, srv.URL+"/api/v1/settings", `{"mode":"direct"}`, cookie)
	var raw json.RawMessage
	decode(t, resp, &raw)
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc) != len(settingsKeys) {
		t.Fatalf("response has %d keys, want %d: %v", len(doc), len(settingsKeys), doc)
	}
}
