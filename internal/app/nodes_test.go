package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"dockferry.local/core/internal/store"
)

const testNodeVLESS = `{
	"protocol": "vless", "name": "香港 01", "server": "hk.example.com", "port": 443, "region": "HK",
	"uuid": "a3e7c9d4-1234-4abc-8def-0123456789ab", "flow": "xtls-rprx-vision", "transport": "tcp",
	"tls": true, "sni": "", "reality": true, "publicKey": "abc", "shortId": "", "fingerprint": "chrome"
}`

func postNode(t *testing.T, base, cookie, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp := request(t, http.MethodPost, base+"/api/v1/nodes", body, cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

func TestNodesCRUDFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 空列表是 [] 而不是 null
	resp := get(t, srv.URL+"/api/v1/nodes", cookie)
	var raw json.RawMessage
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty list body = %s, want []", raw)
	}

	// 创建：返回完整节点形状
	resp, created := postNode(t, srv.URL, cookie, testNodeVLESS)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d, body %v", resp.StatusCode, created)
	}
	id, _ := created["id"].(string)
	if id == "" || created["protocol"] != "vless" || created["name"] != "香港 01" ||
		created["enabled"] != true || created["uuid"] != "" {
		t.Fatalf("created node = %v", created)
	}
	if _, ok := created["latency"]; !ok {
		t.Fatal("latency key missing")
	}
	if created["latency"] != nil || created["subscriptionId"] != nil || created["testedAt"] != nil {
		t.Fatalf("fresh node meta = %v", created)
	}

	// 重名 409
	resp, dup := postNode(t, srv.URL, cookie, testNodeVLESS)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate status = %d, body %v", resp.StatusCode, dup)
	}

	// 校验失败 400，带中文说明
	resp = request(t, http.MethodPost, srv.URL+"/api/v1/nodes",
		strings.Replace(testNodeVLESS, `"port": 443`, `"port": 70000`, 1), cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// GET 单个
	resp = get(t, srv.URL+"/api/v1/nodes/"+id, cookie)
	var got map[string]any
	decode(t, resp, &got)
	if got["id"] != id || got["uuid"] != "" {
		t.Fatalf("get = %v", got)
	}

	// PATCH 只改 enabled（前端开关场景）
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id, `{"enabled":false}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK || patched["enabled"] != false || patched["name"] != "香港 01" {
		t.Fatalf("patch enabled: status %d body %v", resp.StatusCode, patched)
	}

	// PATCH 完整表单（编辑场景）
	full := strings.Replace(testNodeVLESS, `"香港 01"`, `"香港 02"`, 1)
	full = strings.Replace(full, `"a3e7c9d4-1234-4abc-8def-0123456789ab"`, `""`, 1)
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id, full, cookie)
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK || patched["name"] != "香港 02" || patched["enabled"] != false || patched["uuid"] != "" {
		t.Fatalf("patch full: %v", patched)
	}

	// PATCH 任意字段子集（NodePatch 合同）：只改名字，其余沿用
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id, `{"name":"单字段改名"}`, cookie)
	var partial map[string]any
	decode(t, resp, &partial)
	if resp.StatusCode != http.StatusOK || partial["name"] != "单字段改名" || partial["port"] != float64(443) {
		t.Fatalf("partial patch: status %d body %v", resp.StatusCode, partial)
	}

	// PATCH/DELETE 不存在 404
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/nope", `{"enabled":true}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/nodes/nope", "", cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	// 删除
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/nodes/"+id, "", cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 删除后列表为空数组
	resp = get(t, srv.URL+"/api/v1/nodes", cookie)
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("list after delete = %s", raw)
	}

	// 未登录一律 401
	resp = get(t, srv.URL+"/api/v1/nodes", "")
	errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")
}

// 初始化前没有有效会话，鉴权 401 先于一切；store 代理的 503 只会在
// 异常场景出现（有会话但数据库连接缺失）。代理本身的行为单独验证。
func TestNodesBeforeSetupIs401(t *testing.T) {
	_, srv := newTestServer(t)
	resp := get(t, srv.URL+"/api/v1/nodes", "")
	errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")
}

func TestNodesStoreUnavailableWhenNoDB(t *testing.T) {
	mgr, err := store.NewManager(t.TempDir())
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	s := resourceStore{mgr}
	for _, err := range []error{
		func() error { _, e := s.ListNodes(t.Context()); return e }(),
		func() error { _, _, e := s.CreateNode(t.Context(), store.NewNode{}); return e }(),
		func() error { _, e := s.DeleteNode(t.Context(), "x"); return e }(),
	} {
		if !errors.Is(err, store.ErrUnavailable) {
			t.Fatalf("before init = %v, want ErrUnavailable", err)
		}
	}
}

// PATCH 显式 null：拒绝而不是吞掉。
func TestNodesPatchInvalidFieldTypes(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, created := postNode(t, srv.URL, cookie, testNodeVLESS)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id, _ := created["id"].(string)
	for _, patch := range []string{`{"enabled":null}`, `{"port":"8443"}`} {
		resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id, patch, cookie)
		errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	}
}

// 草稿随写操作推进：创建两次、改一次、删一次后 revision 是 4，记录 4 条。
func TestNodesDraftTracking(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, n1 := postNode(t, srv.URL, cookie, testNodeVLESS)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create #1: %d", resp.StatusCode)
	}
	body2 := strings.Replace(testNodeVLESS, `"香港 01"`, `"日本 01"`, 1)
	resp, n2 := postNode(t, srv.URL, cookie, body2)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create #2: %d", resp.StatusCode)
	}
	id1, _ := n1["id"].(string)
	id2, _ := n2["id"].(string)
	request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id1, `{"enabled":false}`, cookie).Body.Close()
	request(t, http.MethodDelete, srv.URL+"/api/v1/nodes/"+id2, "", cookie).Body.Close()

	db := p.db.DB()
	if db == nil {
		t.Fatal("database missing after setup")
	}
	rev, err := db.DraftRevision(t.Context())
	if err != nil || rev != 4 {
		t.Fatalf("revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(t.Context())
	if err != nil || len(changes) != 4 {
		t.Fatalf("changes = %v, %v", changes, err)
	}
	if changes[0].Summary != "新增节点「香港 01」" || changes[2].Action != "update" || changes[3].Action != "delete" {
		t.Fatalf("changes = %+v", changes)
	}
}

const testNodeTrojan = `{
	"protocol": "trojan", "name": "日本 01", "server": "jp.example.com", "port": 443, "region": "JP",
	"password": "real-secret-pw", "sni": "jp.example.com", "transport": "tcp", "insecure": false
}`

// 凭据脱敏与保留：响应里的密码是空串；编辑时提交空串保留原值，提交新值更换。
func TestNodesSecretMasking(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, created := postNode(t, srv.URL, cookie, testNodeTrojan)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d %v", resp.StatusCode, created)
	}
	// 创建响应本身也脱敏
	if created["password"] != "" {
		t.Fatalf("create response leaks password: %v", created["password"])
	}
	id := created["id"].(string)

	// GET 和 LIST 都脱敏
	resp = get(t, srv.URL+"/api/v1/nodes/"+id, cookie)
	var one map[string]any
	decode(t, resp, &one)
	if one["password"] != "" {
		t.Fatalf("get leaks password: %v", one["password"])
	}
	resp = get(t, srv.URL+"/api/v1/nodes", cookie)
	var list []map[string]any
	decode(t, resp, &list)
	if len(list) != 1 || list[0]["password"] != "" {
		t.Fatalf("list leaks password: %v", list)
	}

	// 编辑表单提交：空密码 = 保留。改名后密码应该还是原值（如果密码被清空，
	// trojan 的必填校验会拒绝这次 PATCH——所以成功本身就证明保留语义生效了一半）。
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id,
		`{"protocol":"trojan","name":"改名","server":"jp.example.com","port":443,"region":"JP","password":"","sni":"jp.example.com","transport":"tcp","insecure":false}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch with empty password (keep) must succeed: %d %v", resp.StatusCode, patched)
	}

	// 直接读数据库验证密码确实保留，没有被覆盖成空串
	db := p.db.DB()
	if db == nil {
		t.Fatal("database missing")
	}
	stored, err := db.GetNode(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored.Options), "real-secret-pw") {
		t.Fatalf("stored options must keep the secret: %s", stored.Options)
	}

	// 提交新密码 = 更换
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id, `{"password":"new-secret-pw"}`, cookie)
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replace password: %d %v", resp.StatusCode, patched)
	}
	stored, err = db.GetNode(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored.Options), "new-secret-pw") {
		t.Fatalf("stored options must have the new secret: %s", stored.Options)
	}
}

// 协议切换：vless → http，旧协议字段不能残留。
func TestNodesProtocolSwitch(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, created := postNode(t, srv.URL, cookie, testNodeVLESS)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id := created["id"].(string)
	patch := `{"protocol":"http","name":"香港 01","server":"hk.example.com","port":443,"region":"HK","username":"","password":"","tls":false}`
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/nodes/"+id, patch, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("protocol switch: status %d body %v", resp.StatusCode, patched)
	}
	if patched["protocol"] != "http" || patched["name"] != "香港 01" {
		t.Fatalf("patched = %v", patched)
	}
	if _, leaked := patched["uuid"]; leaked {
		t.Fatalf("stale vless field leaked: %v", patched)
	}
}

func TestNodesClearOptionalSecret(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	input := `{"protocol":"http","name":"测试节点","server":"example.invalid","port":443,"region":"","username":"user","password":"fixture","tls":true}`
	resp, created := postNode(t, srv.URL, cookie, input)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id := created["id"].(string)
	path := srv.URL + "/api/v1/nodes/" + id
	for _, tc := range []struct {
		patch    string
		password string
	}{
		{`{"password":""}`, "fixture"},
		{`{"password":null}`, ""},
	} {
		resp := request(t, http.MethodPatch, path, tc.patch, cookie)
		var response map[string]any
		decode(t, resp, &response)
		if resp.StatusCode != http.StatusOK || response["password"] != "" {
			t.Fatalf("unexpected PATCH response, status %d", resp.StatusCode)
		}
		n, err := p.db.DB().GetNode(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		var options struct{ Password string }
		if err := json.Unmarshal(n.Options, &options); err != nil || options.Password != tc.password {
			t.Fatalf("unexpected persisted password state after %s", tc.patch)
		}
	}
}
