package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"dockferry.local/core/internal/session"
	"dockferry.local/core/internal/store"
)

// call 发请求：token 非空时带 Bearer；cookie 非空时带会话；origin 为 false 时不带 Origin 头。
func call(t *testing.T, method, url, body, token, cookie string, origin bool, headers ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if origin {
		req.Header.Set("Origin", testOrigin)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != "" {
		req.Header.Set("Cookie", session.CookieName+"="+cookie)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func status(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	body := readBody(t, resp)
	if resp.StatusCode != want {
		t.Fatalf("status = %d, want %d: %s", resp.StatusCode, want, body)
	}
}

type createdToken struct {
	ID, Name, Prefix, Scope, Secret, CreatedAt string
	LastUsed                                   *string
}

func createToken(t *testing.T, base, cookie, scope string) createdToken {
	t.Helper()
	resp := post(t, base+"/api/v1/auth/tokens", `{"name":"脚本 `+scope+`","scope":"`+scope+`"}`, cookie)
	var out createdToken
	decode(t, resp, &out)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create token: %d", resp.StatusCode)
	}
	return out
}

var tokenPattern = regexp.MustCompile(`^dft_[0-9a-f]{12}_[A-Za-z0-9_-]{43}$`)

func TestAPITokens(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	ro := createToken(t, srv.URL, cookie, "read")
	rw := createToken(t, srv.URL, cookie, "write")
	for _, tk := range []createdToken{ro, rw} {
		if !tokenPattern.MatchString(tk.Secret) || tk.Prefix != tk.Secret[:16] || tk.LastUsed != nil {
			t.Fatalf("created token %+v", tk)
		}
	}

	// 列表不含明文；库里只有前缀和 SHA-256。
	listBody := readBody(t, get(t, srv.URL+"/api/v1/auth/tokens", cookie))
	if strings.Contains(listBody, ro.Secret) || strings.Contains(listBody, rw.Secret) || strings.Contains(listBody, `"secret"`) {
		t.Fatalf("list leaks secret: %s", listBody)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(listBody), &list); err != nil || len(list) != 2 {
		t.Fatalf("list: %s", listBody)
	}
	row, err := p.db.DB().APITokenByPrefix(context.Background(), ro.Prefix)
	sum := sha256.Sum256([]byte(ro.Secret))
	if err != nil || string(row.SecretHash) != string(sum[:]) || strings.Contains(string(row.SecretHash), ro.Secret) {
		t.Fatalf("stored hash mismatch: %v", err)
	}

	// 权限矩阵。Bearer 请求不带 Origin 也可以。
	status(t, call(t, "GET", srv.URL+"/api/v1/settings", "", ro.Secret, "", false), 200)
	status(t, call(t, "HEAD", srv.URL+"/api/v1/settings", "", ro.Secret, "", false), 200)
	errorCode(t, call(t, "PATCH", srv.URL+"/api/v1/settings", `{"mode":"global"}`, ro.Secret, "", false), 403, "TOKEN_READ_ONLY")
	errorCode(t, call(t, "POST", srv.URL+"/api/v1/import", `{}`, ro.Secret, "", false), 403, "TOKEN_READ_ONLY")
	status(t, call(t, "PATCH", srv.URL+"/api/v1/settings", `{"mode":"global"}`, rw.Secret, "", false), 200)
	status(t, call(t, "GET", srv.URL+"/api/v1/export", "", ro.Secret, "", false), 200)
	// 只读令牌能通过 /ws 的握手鉴权（未接入的路径随后返回 501，说明已过鉴权）。
	errorCode(t, call(t, "GET", srv.URL+"/ws/unknown", "", ro.Secret, "", false), 501, "NOT_IMPLEMENTED")

	// 令牌不能管理令牌、访问控制、密码和会话。
	forbidden := [][3]string{
		{"GET", "/api/v1/auth/tokens", ""},
		{"POST", "/api/v1/auth/tokens", `{"name":"x","scope":"write"}`},
		{"DELETE", "/api/v1/auth/tokens/" + ro.ID, ""},
		{"GET", "/api/v1/auth/access", ""},
		{"PUT", "/api/v1/auth/access", `{"enabled":false,"cidrs":[],"loginRateLimit":5}`},
		{"POST", "/api/v1/auth/password", `{"current":"first-password","next":"second-password"}`},
		{"GET", "/api/v1/auth/sessions", ""},
		{"DELETE", "/api/v1/auth/sessions/x", ""},
	}
	for _, f := range forbidden {
		for _, tk := range []string{ro.Secret, rw.Secret} {
			errorCode(t, call(t, f[0], srv.URL+f[1], f[2], tk, "", false), 403, "TOKEN_FORBIDDEN")
		}
	}

	// 无效令牌：格式不对、伪造密钥、非 Bearer。带了 Authorization 就不回落到 Cookie。
	forged := ro.Secret[:len(ro.Secret)-1] + "A"
	if forged == ro.Secret {
		forged = ro.Secret[:len(ro.Secret)-1] + "B"
	}
	for _, bad := range []string{"nope", forged, ro.Prefix} {
		errorCode(t, call(t, "GET", srv.URL+"/api/v1/settings", "", bad, "", false), 401, "TOKEN_INVALID")
	}
	errorCode(t, call(t, "GET", srv.URL+"/api/v1/settings", "", "", cookie, true, "Authorization", "Basic YTpi"), 401, "TOKEN_INVALID")

	// Cookie 请求仍校验 Origin；Bearer 混带 Cookie 也按浏览器请求处理。
	errorCode(t, call(t, "PATCH", srv.URL+"/api/v1/settings", `{"mode":"rule"}`, "", cookie, false), 403, "ORIGIN_FORBIDDEN")
	errorCode(t, call(t, "PATCH", srv.URL+"/api/v1/settings", `{"mode":"rule"}`, rw.Secret, cookie, false), 403, "ORIGIN_FORBIDDEN")

	// last_used 已记录。
	listBody = readBody(t, get(t, srv.URL+"/api/v1/auth/tokens", cookie))
	_ = json.Unmarshal([]byte(listBody), &list)
	for _, item := range list {
		if item["lastUsed"] == nil {
			t.Fatalf("lastUsed not recorded: %s", listBody)
		}
	}

	// 吊销后立即失效。
	status(t, request(t, "DELETE", srv.URL+"/api/v1/auth/tokens/"+ro.ID, "", cookie), 200)
	errorCode(t, call(t, "GET", srv.URL+"/api/v1/settings", "", ro.Secret, "", false), 401, "TOKEN_INVALID")
	errorCode(t, request(t, "DELETE", srv.URL+"/api/v1/auth/tokens/"+ro.ID, "", cookie), 404, "NOT_FOUND")
	status(t, call(t, "GET", srv.URL+"/api/v1/settings", "", rw.Secret, "", false), 200)

	// 校验
	errorCode(t, post(t, srv.URL+"/api/v1/auth/tokens", `{"name":" ","scope":"read"}`, cookie), 400, "VALIDATION_FAILED")
	errorCode(t, post(t, srv.URL+"/api/v1/auth/tokens", `{"name":"a","scope":"admin"}`, cookie), 400, "VALIDATION_FAILED")
	// 未登录不能管理令牌
	errorCode(t, get(t, srv.URL+"/api/v1/auth/tokens", ""), 401, "UNAUTHORIZED")
}

func newAccessServer(t *testing.T, trusted []string) (*App, *httptest.Server, string) {
	t.Helper()
	a, err := New(Config{Origin: testOrigin, DataDir: t.TempDir(), TrustedProxies: trusted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return a, srv, setupAdmin(t, srv.URL)
}

// direct 绕过 TCP，直接指定对端地址调用 handler。
func direct(a *App, method, path, remote string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAccessControlDirect(t *testing.T) {
	a, srv, cookie := newAccessServer(t, nil)
	var got map[string]any
	decode(t, get(t, srv.URL+"/api/v1/auth/access", cookie), &got)
	if got["enabled"] != false || got["loginRateLimit"] != float64(5) || got["cidrs"] == nil {
		t.Fatalf("defaults: %v", got)
	}

	// 防自锁：测试客户端是 127.0.0.1。
	errorCode(t, request(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":["192.168.50.0/24"],"loginRateLimit":5}`, cookie), 400, "ACCESS_SELF_LOCK")
	// 不受信时 X-Forwarded-For 不起作用：伪造成局域网地址也不行。
	errorCode(t, call(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":["192.168.50.0/24"],"loginRateLimit":5}`, "", cookie, true, "X-Forwarded-For", "192.168.50.10"), 400, "ACCESS_SELF_LOCK")
	errorCode(t, request(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":[],"loginRateLimit":5}`, cookie), 400, "VALIDATION_FAILED")
	errorCode(t, request(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":["not-a-cidr"],"loginRateLimit":5}`, cookie), 400, "VALIDATION_FAILED")
	errorCode(t, request(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":false,"cidrs":[],"loginRateLimit":0}`, cookie), 400, "VALIDATION_FAILED")

	resp := request(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":["192.168.50.7/24","127.0.0.1"," "],"loginRateLimit":3}`, cookie)
	decode(t, resp, &got)
	if resp.StatusCode != 200 || mustMarshal(got["cidrs"]) != `["192.168.50.0/24","127.0.0.1/32"]` {
		t.Fatalf("put: %d %v", resp.StatusCode, got)
	}

	// 生效：其他地址 403，/healthz 不受限，伪造转发头无效。
	if rec := direct(a, "GET", "/api/v1/auth/me", "10.0.0.5:4000"); rec.Code != 403 || !strings.Contains(rec.Body.String(), "ACCESS_DENIED") {
		t.Fatalf("denied: %d %s", rec.Code, rec.Body)
	}
	if rec := direct(a, "GET", "/api/v1/setup/status", "10.0.0.5:4000", "X-Forwarded-For", "192.168.50.10"); rec.Code != 403 {
		t.Fatalf("spoofed XFF: %d", rec.Code)
	}
	if rec := direct(a, "GET", "/healthz", "10.0.0.5:4000"); rec.Code != 200 {
		t.Fatalf("healthz: %d", rec.Code)
	}
	if rec := direct(a, "GET", "/api/v1/setup/status", "192.168.50.99:4000"); rec.Code != 200 {
		t.Fatalf("allowed lan: %d", rec.Code)
	}
	if rec := direct(a, "GET", "/api/v1/setup/status", "[::ffff:192.168.50.99]:4000"); rec.Code != 200 {
		t.Fatalf("mapped v6: %d", rec.Code)
	}
	status(t, get(t, srv.URL+"/api/v1/auth/me", cookie), 200)

	// 登录限流跟随设置：连续输错 3 次后锁定。
	for range 3 {
		resp, _ := login(t, srv.URL, "wrong-password")
		readBody(t, resp)
	}
	resp, _ = login(t, srv.URL, "first-password")
	errorCode(t, resp, 429, "RATE_LIMITED")

	// 重启后规则仍在（从库里读）。
	b, err := New(Config{Origin: testOrigin, DataDir: a.dataDir})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if rec := direct(b, "GET", "/api/v1/setup/status", "10.0.0.5:4000"); rec.Code != 403 {
		t.Fatalf("after restart: %d", rec.Code)
	}
}

func mustMarshal(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestAccessControlTrustedProxy(t *testing.T) {
	a, srv, cookie := newAccessServer(t, []string{"127.0.0.1/32"})
	// 经受信代理转发：按 X-Forwarded-For 最右侧的不受信地址判断。
	errorCode(t, call(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":["192.168.50.0/24"],"loginRateLimit":5}`, "", cookie, true, "X-Forwarded-For", "10.9.9.9"), 400, "ACCESS_SELF_LOCK")
	status(t, call(t, "PUT", srv.URL+"/api/v1/auth/access", `{"enabled":true,"cidrs":["192.168.50.0/24"],"loginRateLimit":5}`, "", cookie, true, "X-Forwarded-For", "192.168.50.10"), 200)

	if rec := direct(a, "GET", "/api/v1/setup/status", "127.0.0.1:1", "X-Forwarded-For", "192.168.50.20"); rec.Code != 200 {
		t.Fatalf("forwarded lan: %d", rec.Code)
	}
	// 客户端自己在最左边伪造局域网地址：最右侧（代理追加的真实对端）才算数。
	if rec := direct(a, "GET", "/api/v1/setup/status", "127.0.0.1:1", "X-Forwarded-For", "192.168.50.20, 10.0.0.5"); rec.Code != 403 {
		t.Fatalf("spoofed left-most: %d", rec.Code)
	}
	// 没有转发头时就是代理本身（127.0.0.1），不在允许网段。
	if rec := direct(a, "GET", "/api/v1/setup/status", "127.0.0.1:1"); rec.Code != 403 {
		t.Fatalf("proxy itself: %d", rec.Code)
	}
	// 不受信的对端带转发头：忽略转发头。
	if rec := direct(a, "GET", "/api/v1/setup/status", "10.0.0.5:1", "X-Forwarded-For", "192.168.50.20"); rec.Code != 403 {
		t.Fatalf("untrusted peer: %d", rec.Code)
	}
	if rec := direct(a, "GET", "/api/v1/setup/status", "127.0.0.1:1", "X-Forwarded-For", "garbage"); rec.Code != 403 {
		t.Fatalf("garbage xff: %d", rec.Code)
	}
	if rec := direct(a, "GET", "/healthz", "127.0.0.1:1", "X-Forwarded-For", "10.0.0.5"); rec.Code != 200 {
		t.Fatalf("healthz: %d", rec.Code)
	}

	if _, err := New(Config{Origin: testOrigin, DataDir: t.TempDir(), TrustedProxies: []string{"nope"}}); err == nil {
		t.Fatal("invalid trusted proxy accepted")
	}
}

const (
	nodeSecret = "node-secret-pw-8812"
	subURL     = "https://sub.example.com/api/v1/client/subscribe?token=sub-secret-4471"
)

func seedBackup(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	sub, _, err := db.CreateSubscription(ctx, store.NewSubscription{Name: "机场", URL: subURL, Enabled: true, AutoUpdateHours: 24})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CreateNode(ctx, store.NewNode{Name: "香港 01", Protocol: "trojan", Server: "hk.example.com", Port: 443,
		Options: []byte(`{"password":"` + nodeSecret + `","sni":"hk.example.com"}`), Enabled: true, SubscriptionID: &sub.ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CreateNode(ctx, store.NewNode{Name: "日本 01", Protocol: "hysteria2", Server: "jp.example.com", Port: 8443,
		Options: []byte(`{"password":"` + nodeSecret + `-2","obfsPassword":""}`), Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

func exportBackup(t *testing.T, base, cookie string) (string, map[string]any) {
	t.Helper()
	resp := get(t, base+"/api/v1/export", cookie)
	if resp.Header.Get("X-DockFerry-Backup-Redacted") != "true" {
		t.Fatalf("missing redacted header")
	}
	body := readBody(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("export: %d %s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return body, out
}

func nodeOptions(t *testing.T, db *store.DB) map[string]string {
	t.Helper()
	nodes, err := db.ListNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, n := range nodes {
		var m map[string]any // 导入会重新序列化 JSON，按语义比较（键排序）
		if err := json.Unmarshal(n.Options, &m); err != nil {
			t.Fatal(err)
		}
		out[n.Name] = mustMarshal(m)
	}
	return out
}

func TestBackupExportImport(t *testing.T) {
	p, srv, cookie := newAccessServer(t, nil)
	db := p.db.DB()
	seedBackup(t, db)
	_ = db.PutSettings(context.Background(), "access", []byte(`{"enabled":false,"cidrs":[],"loginRateLimit":5}`))
	tok := createToken(t, srv.URL, cookie, "write")

	body, file := exportBackup(t, srv.URL, cookie)
	for _, secret := range []string{nodeSecret, subURL, tok.Secret, tok.Prefix, "first-password", "loginRateLimit"} {
		if strings.Contains(body, secret) {
			t.Fatalf("export leaks %q", secret)
		}
	}
	if file["format"] != "dockferry-backup" || file["version"] != float64(1) || file["redacted"] != true ||
		file["schemaVersion"] != float64(store.LatestSchema()) || file["dockferryVersion"] == "" {
		t.Fatalf("export header: %v", file)
	}
	tables := file["tables"].(map[string]any)
	if _, ok := tables["api_tokens"]; ok {
		t.Fatal("api_tokens exported")
	}
	if len(tables["nodes"].([]any)) != 2 || len(tables["subscriptions"].([]any)) != 1 {
		t.Fatalf("tables: %v", tables)
	}

	// 脱敏备份导入到已有数据上：不会把密钥和订阅地址覆盖成空。
	before := nodeOptions(t, db)
	resp := post(t, srv.URL+"/api/v1/import", body, cookie)
	var res struct {
		OK       bool
		Warnings []string
	}
	decode(t, resp, &res)
	if resp.StatusCode != 200 || !res.OK || len(res.Warnings) != 0 {
		t.Fatalf("import: %d %+v", resp.StatusCode, res)
	}
	if after := nodeOptions(t, db); mustMarshal(after) != mustMarshal(before) {
		t.Fatalf("secrets changed:\n%v\n%v", before, after)
	}
	subs, _ := db.ListSubscriptions(context.Background())
	if len(subs) != 1 || subs[0].URL != subURL {
		t.Fatalf("subscription url lost: %+v", subs)
	}
	// 草稿里有一条备份变更。
	pending := readBody(t, get(t, srv.URL+"/api/v1/config/pending", cookie))
	if !strings.Contains(pending, `"resource":"backup"`) {
		t.Fatalf("pending: %s", pending)
	}

	// 往返：清空后导入，资源与导出时一致（凭据没有原值可保留，给出提示）。
	mustExecApp(t, db, `DELETE FROM nodes`)
	mustExecApp(t, db, `DELETE FROM subscriptions`)
	resp = post(t, srv.URL+"/api/v1/import", body, cookie)
	decode(t, resp, &res)
	if resp.StatusCode != 200 || len(res.Warnings) != 2 {
		t.Fatalf("import into empty: %d %+v", resp.StatusCode, res)
	}
	_, again := exportBackup(t, srv.URL, cookie)
	if mustMarshal(again["tables"]) != mustMarshal(file["tables"]) || mustMarshal(again["settings"]) != mustMarshal(file["settings"]) {
		t.Fatalf("round trip mismatch\n%s\n%s", mustMarshal(file["tables"]), mustMarshal(again["tables"]))
	}
	if raw, _ := db.GetSettings(context.Background(), "access"); !strings.Contains(string(raw), "loginRateLimit") {
		t.Fatal("access settings touched by import")
	}
	if _, err := db.APITokenByPrefix(context.Background(), tok.Prefix); err != nil {
		t.Fatalf("token removed by import: %v", err)
	}

	// 格式错误、版本不兼容：400，且一行都不改。
	snapshot := mustMarshal(again["tables"])
	rev, _ := db.DraftRevision(context.Background())
	mutate := func(f func(m map[string]any)) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(body), &m)
		f(m)
		return mustMarshal(m)
	}
	cases := []struct{ body, code string }{
		{`[]`, "IMPORT_INVALID"},
		{`{"version":1,"nodes":[]}`, "IMPORT_INVALID"},
		{mutate(func(m map[string]any) { m["version"] = 2 }), "IMPORT_UNSUPPORTED"},
		{mutate(func(m map[string]any) { m["schemaVersion"] = 999 }), "IMPORT_UNSUPPORTED"},
		{mutate(func(m map[string]any) { delete(m, "tables") }), "IMPORT_INVALID"},
		{mutate(func(m map[string]any) { m["settings"].(map[string]any)["access"] = map[string]any{"enabled": true} }), "IMPORT_INVALID"},
		{mutate(func(m map[string]any) { m["tables"].(map[string]any)["api_tokens"] = []any{} }), "IMPORT_INVALID"},
		{mutate(func(m map[string]any) {
			tb := m["tables"].(map[string]any)
			tb["proxy_groups"] = []any{}
			nodes := tb["nodes"].([]any)
			bad := map[string]any{}
			for k, v := range nodes[0].(map[string]any) {
				bad[k] = v
			}
			bad["id"] = "another"
			tb["nodes"] = append(nodes, bad) // 重名节点，最后一行才失败
		}), "IMPORT_INVALID"},
		{mutate(func(m map[string]any) {
			m["tables"].(map[string]any)["nodes"].([]any)[1].(map[string]any)["port; DROP TABLE nodes"] = 1
		}), "IMPORT_INVALID"},
	}
	for i, c := range cases {
		errorCode(t, post(t, srv.URL+"/api/v1/import", c.body, cookie), 400, c.code)
		_, now := exportBackup(t, srv.URL, cookie)
		if mustMarshal(now["tables"]) != snapshot {
			t.Fatalf("case %d changed data", i)
		}
		if r, _ := db.DraftRevision(context.Background()); r != rev {
			t.Fatalf("case %d moved draft revision", i)
		}
	}
}

func mustExecApp(t *testing.T, db *store.DB, q string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), q); err != nil {
		t.Fatal(err)
	}
}
