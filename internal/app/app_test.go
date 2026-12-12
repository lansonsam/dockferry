package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/session"
)

const testOrigin = "http://localhost:3000"

func newTestPanel(t *testing.T, origin, dir string) *App {
	t.Helper()
	p, err := newPanel(t, origin, filepath.Join(dir, "admin.json"))
	if err != nil {
		t.Fatalf("newPanel: %v", err)
	}
	return p
}

func newTestServer(t *testing.T) (*App, *httptest.Server) {
	t.Helper()
	return newServerWith(t, testConfig(t.TempDir()), dependencies{})
}

// 仅在显式注入的测试实例内允许访问 httptest 的回环地址。
func fetchLoopback(ctx context.Context, url string, opts netfetch.Options) (*netfetch.Result, error) {
	opts.AllowPrivate = true
	return netfetch.Fetch(ctx, url, opts)
}

func newServerWith(t *testing.T, cfg Config, deps dependencies) (*App, *httptest.Server) {
	t.Helper()
	p, err := newApp(cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return p, srv
}

// request issues a request and returns the response after reading the body.
func request(t *testing.T, method, url, body, cookie string) *http.Response {
	t.Helper()
	if cookie != "" {
		cookie = session.CookieName + "=" + cookie
	}
	return requestCookies(t, method, url, body, cookie)
}

func requestCookies(t *testing.T, method, url, body, cookie string) *http.Response {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Origin", testOrigin)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func get(t *testing.T, url, cookie string) *http.Response {
	t.Helper()
	return request(t, http.MethodGet, url, "", cookie)
}

func post(t *testing.T, url, body, cookie string) *http.Response {
	t.Helper()
	return request(t, http.MethodPost, url, body, cookie)
}

func decode(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decode response (status %d): %v", resp.StatusCode, err)
	}
}

func errorCode(t *testing.T, resp *http.Response, wantStatus int, wantCode string) {
	t.Helper()
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	decode(t, resp, &body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
	}
	if body.Error.Code != wantCode || body.Error.Message == "" {
		t.Fatalf("error = %+v, want code %s with message", body.Error, wantCode)
	}
}

// sessionCookieValue extracts the session token from a Set-Cookie response.
func sessionCookieValue(t *testing.T, resp *http.Response) string {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == session.CookieName {
			return c.Value
		}
	}
	t.Fatalf("no %s cookie in response (status %d)", session.CookieName, resp.StatusCode)
	return ""
}

func claimSetup(t *testing.T, base string) string {
	t.Helper()
	resp := post(t, base+"/api/v1/setup/claim", "", "")
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == "dockferry_setup" && c.HttpOnly && c.SameSite == http.SameSiteStrictMode && c.Path == "/api/v1/setup" && c.MaxAge > 0 && c.Value != "" {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatalf("未领取初始化凭证，状态码 %d", resp.StatusCode)
	return ""
}

func submitSetup(t *testing.T, base, body, credential string) *http.Response {
	t.Helper()
	return requestCookies(t, http.MethodPost, base+"/api/v1/setup/complete", body, credential)
}

// setupAdmin completes initialisation and returns a session cookie.
func setupAdmin(t *testing.T, base string) string {
	t.Helper()
	resp := submitSetup(t, base, `{"password":"first-password"}`, claimSetup(t, base))
	cookie := sessionCookieValue(t, resp)
	var body map[string]any
	decode(t, resp, &body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setup status = %d, body %v", resp.StatusCode, body)
	}
	return cookie
}

func login(t *testing.T, base, password string) (*http.Response, string) {
	t.Helper()
	resp := post(t, base+"/api/v1/auth/login", `{"password":`+jsonStr(password)+`}`, "")
	var cookie string
	if resp.StatusCode == http.StatusOK {
		cookie = sessionCookieValue(t, resp)
	}
	return resp, cookie
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestHealthzAndNotFound(t *testing.T) {
	_, srv := newTestServer(t)

	resp := get(t, srv.URL+"/healthz", "")
	var ok map[string]bool
	decode(t, resp, &ok)
	if resp.StatusCode != http.StatusOK || !ok["ok"] {
		t.Fatalf("healthz: status %d body %v", resp.StatusCode, ok)
	}

	errorCode(t, get(t, srv.URL+"/totally-unknown", ""), http.StatusNotFound, "NOT_FOUND")
}

func TestUnauthenticated(t *testing.T) {
	_, srv := newTestServer(t)
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/overview", "/api/v1/nodes", "/api/v1/groups"} {
		errorCode(t, get(t, srv.URL+path, ""), http.StatusUnauthorized, "UNAUTHORIZED")
	}

	cookie := setupAdmin(t, srv.URL)
	errorCode(t, get(t, srv.URL+"/ws/other", cookie), http.StatusNotImplemented, "NOT_IMPLEMENTED")

	resp := get(t, srv.URL+"/api/v1/auth/me", cookie)
	var me map[string]any
	decode(t, resp, &me)
	if resp.StatusCode != http.StatusOK || me["username"] != "admin" {
		t.Fatalf("me: status %d body %v", resp.StatusCode, me)
	}
}

func TestOriginEnforcement(t *testing.T) {
	_, srv := newTestServer(t)

	for _, origin := range []string{"", "http://evil.example"} {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/login", strings.NewReader(`{"password":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		errorCode(t, resp, http.StatusForbidden, "ORIGIN_FORBIDDEN")
	}
}

func TestOriginList(t *testing.T) {
	p := newTestPanel(t, "http://localhost:3088,http://192.168.1.10:3088", t.TempDir())
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	cases := []struct {
		origin    string
		forbidden bool
	}{
		{"http://localhost:3088", false},
		{"http://192.168.1.10:3088", false},
		{"http://192.168.1.11:3088", true},
		{"http://evil.example", true},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/login", strings.NewReader(`{"password":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", c.origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if c.forbidden {
			errorCode(t, resp, http.StatusForbidden, "ORIGIN_FORBIDDEN")
		} else if resp.StatusCode == http.StatusForbidden {
			t.Errorf("Origin %s 不应被拒绝", c.origin)
		}
		resp.Body.Close()
	}
}

func TestReadJSON(t *testing.T) {
	_, srv := newTestServer(t)
	url := srv.URL + "/api/v1/auth/login"

	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"password":"x"}`))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	errorCode(t, resp, http.StatusUnsupportedMediaType, "VALIDATION_FAILED")

	for _, body := range []string{
		`{"password":`,
		`{"password":"x","extra":1}`,
		`{"password":"x"} {"more":true}`,
	} {
		errorCode(t, post(t, url, body, ""), http.StatusBadRequest, "VALIDATION_FAILED")
	}

	big := `{"password":"` + strings.Repeat("a", 5000) + `"}`
	errorCode(t, post(t, url, big, ""), http.StatusRequestEntityTooLarge, "VALIDATION_FAILED")
}

func TestSetupStatusFresh(t *testing.T) {
	_, srv := newTestServer(t)
	resp := get(t, srv.URL+"/api/v1/setup/status", "")
	var status struct {
		Initialized bool `json:"initialized"`
		PanelOnly   bool `json:"panelOnly"`
	}
	decode(t, resp, &status)
	if resp.StatusCode != http.StatusOK || status.Initialized || !status.PanelOnly {
		t.Fatalf("status: code %d body %+v", resp.StatusCode, status)
	}
}

func TestLoginBeforeInit(t *testing.T) {
	_, srv := newTestServer(t)
	resp, _ := login(t, srv.URL, "whatever")
	errorCode(t, resp, http.StatusConflict, "NOT_INITIALIZED")
}

func TestSetupCompleteValidation(t *testing.T) {
	_, srv := newTestServer(t)
	errorCode(t, submitSetup(t, srv.URL, `{"password":"short"}`, claimSetup(t, srv.URL)),
		http.StatusBadRequest, "VALIDATION_FAILED")
}

func TestSetupBrowserOwnership(t *testing.T) {
	_, srv := newTestServer(t)
	const body = `{"password":"first-password"}`
	errorCode(t, submitSetup(t, srv.URL, body, ""), 403, "SETUP_TOKEN_REQUIRED")
	owner := claimSetup(t, srv.URL)
	errorCode(t, post(t, srv.URL+"/api/v1/setup/claim", "", ""), 423, "SETUP_IN_PROGRESS")
	for _, cookie := range []string{"", "dockferry_setup=wrong"} {
		errorCode(t, submitSetup(t, srv.URL, body, cookie), 423, "SETUP_IN_PROGRESS")
	}
	refreshed := requestCookies(t, "POST", srv.URL+"/api/v1/setup/claim", "", owner)
	refreshed.Body.Close()
	if refreshed.StatusCode != 200 {
		t.Fatal("原浏览器刷新失败")
	}
	resp := submitSetup(t, srv.URL, body, owner)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal("原浏览器提交失败")
	}
	for _, c := range resp.Cookies() {
		if c.Name == "dockferry_setup" && c.MaxAge < 0 {
			return
		}
	}
	t.Fatal("成功后未清理初始化凭证")
}

func TestSetupCompleteConcurrent(t *testing.T) {
	_, srv := newTestServer(t)
	owner := claimSetup(t, srv.URL)
	const n = 20
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/setup/complete",
				strings.NewReader(`{"password":"a-good-password"}`))
			if err != nil {
				return
			}
			req.Header.Set("Origin", testOrigin)
			req.Header.Set("Cookie", owner)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			statuses[i] = resp.StatusCode
			resp.Body.Close()
		}(i)
	}
	wg.Wait()
	var ok, conflict int
	for _, s := range statuses {
		switch s {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		default:
			t.Fatalf("unexpected status %d", s)
		}
	}
	if ok != 1 || conflict != n-1 {
		t.Fatalf("got %d ok / %d conflict, want 1 / %d", ok, conflict, n-1)
	}
	// A second sequential attempt is also rejected.
	errorCode(t, post(t, srv.URL+"/api/v1/setup/complete", `{"password":"a-good-password"}`, ""),
		http.StatusConflict, "ALREADY_INITIALIZED")
}

func TestSessionCookieAttributes(t *testing.T) {
	_, srv := newTestServer(t)
	resp := submitSetup(t, srv.URL, `{"password":"a-good-password"}`, claimSetup(t, srv.URL))
	var found *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == session.CookieName {
			found = c
		}
	}
	resp.Body.Close()
	if found == nil {
		t.Fatal("no session cookie")
	}
	if !found.HttpOnly || found.SameSite != http.SameSiteStrictMode || found.Path != "/" || found.Secure {
		t.Fatalf("cookie attributes: %+v", found)
	}
	if found.MaxAge != int(session.MaxAge/time.Second) {
		t.Fatalf("cookie MaxAge = %d, want %d", found.MaxAge, int(session.MaxAge/time.Second))
	}

	// HTTPS origin sets Secure.
	secure := newTestPanel(t, "https://panel.example", t.TempDir())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/setup/complete", strings.NewReader(`{"password":"a-good-password"}`))
	req.Header.Set("Origin", "https://panel.example")
	req.Header.Set("Content-Type", "application/json")
	claim := httptest.NewRequest(http.MethodPost, "/api/v1/setup/claim", nil)
	claim.Header.Set("Origin", "https://panel.example")
	claimed := httptest.NewRecorder()
	secure.Handler().ServeHTTP(claimed, claim)
	cookies := claimed.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatal("HTTPS 初始化凭证缺少 Secure")
	}
	req.AddCookie(cookies[0])
	secure.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatalf("https cookie missing Secure: %s", rec.Header().Get("Set-Cookie"))
	}
}

func TestNewPanelRejectsBadOrigins(t *testing.T) {
	dir := t.TempDir()
	for _, origin := range []string{
		"http://8.8.8.8:3000",
		"http://panel.example",
		"http://localhost:3000/path",
		"ftp://localhost",
		"http://localhost:3000?q=1",
	} {
		if _, err := newPanel(t, origin, filepath.Join(dir, "admin.json")); err == nil {
			t.Fatalf("newPanel(t, %q) succeeded, want error", origin)
		}
	}
	for _, origin := range []string{"https://panel.example", "http://192.168.1.2:3088", "http://localhost:3088,http://10.0.0.5:3088"} {
		if _, err := newPanel(t, origin, filepath.Join(dir, "admin.json")); err != nil {
			t.Fatalf("newPanel(t, %q): %v", origin, err)
		}
	}
}

func TestRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.json")

	p1, err := newPanel(t, testOrigin, path)
	if err != nil {
		t.Fatal(err)
	}
	srv1 := httptest.NewServer(p1.Handler())
	old := setupAdmin(t, srv1.URL)
	srv1.Close()

	p2, err := newPanel(t, testOrigin, path)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(p2.Handler())
	defer srv2.Close()

	resp := get(t, srv2.URL+"/api/v1/setup/status", "")
	var status struct{ Initialized bool }
	decode(t, resp, &status)
	if !status.Initialized {
		t.Fatal("expected initialized after restart")
	}

	errorCode(t, get(t, srv2.URL+"/api/v1/auth/me", old), http.StatusUnauthorized, "UNAUTHORIZED")

	resp, cookie := login(t, srv2.URL, "first-password")
	decode(t, resp, new(map[string]any))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login after restart: %d", resp.StatusCode)
	}
	resp = get(t, srv2.URL+"/api/v1/auth/me", cookie)
	decode(t, resp, new(map[string]any))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me after restart: %d", resp.StatusCode)
	}
}

func TestChangePassword(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// Wrong current password.
	resp := post(t, srv.URL+"/api/v1/auth/password",
		`{"current":"wrong-password","next":"second-password"}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "INVALID_PASSWORD")

	// Change twice; the second save must replace the existing admin.json.
	current := "first-password"
	for _, next := range []string{"second-password", "third-password"} {
		resp, other := login(t, srv.URL, current)
		decode(t, resp, new(map[string]any))
		if resp.StatusCode != http.StatusOK || other == "" {
			t.Fatalf("login with %s: %d", current, resp.StatusCode)
		}
		resp = post(t, srv.URL+"/api/v1/auth/password",
			`{"current":`+jsonStr(current)+`,"next":`+jsonStr(next)+`}`, cookie)
		decode(t, resp, new(map[string]any))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("change to %s: status %d", next, resp.StatusCode)
		}
		// Other sessions are revoked; current session survives.
		errorCode(t, get(t, srv.URL+"/api/v1/auth/me", other), http.StatusUnauthorized, "UNAUTHORIZED")
		resp = get(t, srv.URL+"/api/v1/auth/me", cookie)
		decode(t, resp, new(map[string]any))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("current session after change: %d", resp.StatusCode)
		}
		// Old password rejected, new accepted.
		resp, _ = login(t, srv.URL, current)
		errorCode(t, resp, http.StatusUnauthorized, "INVALID_PASSWORD")
		resp, _ = login(t, srv.URL, next)
		decode(t, resp, new(map[string]any))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login with %s: %d", next, resp.StatusCode)
		}
		current = next
	}
}

func TestLogout(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	resp := post(t, srv.URL+"/api/v1/auth/logout", `{}`, cookie)
	var cleared *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == session.CookieName {
			cleared = c
		}
	}
	decode(t, resp, new(map[string]any))
	if resp.StatusCode != http.StatusOK || cleared == nil || cleared.MaxAge > 0 {
		t.Fatalf("logout: status %d cookie %+v", resp.StatusCode, cleared)
	}
	errorCode(t, get(t, srv.URL+"/api/v1/auth/me", cookie), http.StatusUnauthorized, "UNAUTHORIZED")
}

func TestSessionsListAndRevoke(t *testing.T) {
	_, srv := newTestServer(t)
	first := setupAdmin(t, srv.URL)
	_, second := login(t, srv.URL, "first-password")

	resp := get(t, srv.URL+"/api/v1/auth/sessions", first)
	var list []session.Info
	decode(t, resp, &list)
	if len(list) != 2 {
		t.Fatalf("sessions = %d, want 2", len(list))
	}
	var current, otherID string
	for _, s := range list {
		if s.Current {
			current = s.ID
		} else {
			otherID = s.ID
		}
	}
	if current == "" || otherID == "" {
		t.Fatalf("sessions list %+v", list)
	}

	// Cannot revoke own session.
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/auth/sessions/"+current, "", first)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// Unknown id.
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/auth/sessions/does-not-exist", "", first)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	// Revoking the other session invalidates its cookie.
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/auth/sessions/"+otherID, "", first)
	decode(t, resp, new(map[string]any))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	errorCode(t, get(t, srv.URL+"/api/v1/auth/me", second), http.StatusUnauthorized, "UNAUTHORIZED")
	resp = get(t, srv.URL+"/api/v1/auth/me", first)
	decode(t, resp, new(map[string]any))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("remaining session: %d", resp.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	_, srv := newTestServer(t)
	setupAdmin(t, srv.URL)

	for i := 0; i < session.MaxFailures; i++ {
		resp, _ := login(t, srv.URL, "wrong-password")
		errorCode(t, resp, http.StatusUnauthorized, "INVALID_PASSWORD")
	}
	// Even the correct password is rejected while limited.
	resp, _ := login(t, srv.URL, "first-password")
	if resp.StatusCode != http.StatusTooManyRequests {
		resp.Body.Close()
		t.Fatalf("6th attempt: status %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("429 missing Retry-After")
	}
	errorCode(t, resp, http.StatusTooManyRequests, "RATE_LIMITED")
	// 窗口到期后恢复登录的行为在 internal/session 的单元测试里覆盖。
}

func TestCorruptCredential(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.json")
	if err := os.WriteFile(path, []byte("not json at all"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newPanel(t, testOrigin, path); err == nil {
		t.Fatal("garbage admin.json: newPanel succeeded")
	}

	bad := `{"version":1,"salt":"AA==","hash":"` + strings.Repeat("AA", 32) + `"}`
	if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newPanel(t, testOrigin, path); err == nil {
		t.Fatal("wrong salt length: newPanel succeeded")
	}
}

func wsDial(t *testing.T, base, cookie, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	url := "ws" + strings.TrimPrefix(base, "http") + "/ws/logs"
	header := http.Header{}
	if cookie != "" {
		header.Set("Cookie", session.CookieName+"="+cookie)
	}
	if origin != "" {
		header.Set("Origin", origin)
	}
	return websocket.DefaultDialer.Dial(url, header)
}

func TestWebSocketLogs(t *testing.T) {
	_, srv := newTestServer(t)
	wsCookie := setupAdmin(t, srv.URL)

	// No cookie → 401.
	conn, resp, err := wsDial(t, srv.URL, "", testOrigin)
	if err == nil {
		conn.Close()
		t.Fatal("dial without cookie succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-cookie dial: resp %v err %v", resp, err)
	}

	// Bad Origin → 403.
	conn, resp, err = wsDial(t, srv.URL, wsCookie, "http://evil.example")
	if err == nil {
		conn.Close()
		t.Fatal("dial with bad origin succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad-origin dial: resp %v err %v", resp, err)
	}

	// Valid → upgrade, first message is a JSON array of log lines.
	conn, resp, err = wsDial(t, srv.URL, wsCookie, testOrigin)
	if err != nil {
		t.Fatalf("dial: %v (resp %v)", err, resp)
	}
	defer conn.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var lines []map[string]any
	if err := conn.ReadJSON(&lines); err != nil {
		t.Fatalf("read first message: %v", err)
	}
	if len(lines) == 0 {
		t.Fatal("first message empty, want startup log")
	}
	found := false
	for _, line := range lines {
		for _, k := range []string{"id", "time", "level", "source", "message"} {
			if _, ok := line[k]; !ok {
				t.Fatalf("log line missing %q: %v", k, line)
			}
		}
		if msg, _ := line["message"].(string); strings.Contains(msg, "启动") {
			found = true
		}
	}
	if !found {
		t.Fatalf("startup message not in %v", lines)
	}

	// Revoke the WS session from another session → close with policy violation.
	_, admin := login(t, srv.URL, "first-password")
	resp2 := get(t, srv.URL+"/api/v1/auth/sessions", admin)
	var list []session.Info
	decode(t, resp2, &list)
	var wsID string
	for _, s := range list {
		if !s.Current {
			wsID = s.ID
		}
	}
	if wsID == "" {
		t.Fatal("WS session not in list")
	}
	resp2 = request(t, http.MethodDelete, srv.URL+"/api/v1/auth/sessions/"+wsID, "", admin)
	resp2.Body.Close()

	// The revocation itself is logged first; keep reading until the close frame.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, _, err = conn.ReadMessage()
		if err != nil {
			break
		}
	}
	closeErr, ok := err.(*websocket.CloseError)
	if !ok || closeErr.Code != websocket.ClosePolicyViolation {
		t.Fatalf("read after revoke: err %v, want ClosePolicyViolation", err)
	}
}

func TestWebSocketStopLogs(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	conn, _, err := wsDial(t, srv.URL, cookie, testOrigin)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	var lines []map[string]any
	if err := conn.ReadJSON(&lines); err != nil {
		t.Fatalf("read: %v", err)
	}
	p.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err = conn.ReadMessage()
	closeErr, ok := err.(*websocket.CloseError)
	if !ok || closeErr.Code != websocket.CloseGoingAway {
		t.Fatalf("read after stopLogs: err %v, want CloseGoingAway", err)
	}
}

// testConfig 返回不依赖宿主环境的测试配置：Docker socket 指向数据目录里不存在的路径，
// 否则在装了 Docker 的 Linux CI 上 gateway 会判定容器分流可用，setup 状态的 panelOnly 等断言随环境漂移。
func testConfig(dir string) Config {
	return Config{Origin: testOrigin, DataDir: dir, DockerSocket: filepath.Join(dir, "no-such-docker.sock")}
}

// newPanel 保留旧测试的写法：path 是 admin.json 的完整路径。
// 打开成功的 App 会在测试结束时关闭（Windows 上不关闭数据库文件就删不掉临时目录）。
func newPanel(t *testing.T, origin, path string) (*App, error) {
	cfg := testConfig(filepath.Dir(path))
	cfg.Origin = origin
	a, err := New(cfg)
	if err == nil {
		t.Cleanup(a.Close)
	}
	return a, err
}
