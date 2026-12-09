package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"dockferry.local/core/internal/devtools"
)

func serve(t *testing.T, a *App, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestDevConsoleEnabled(t *testing.T) {
	a, err := New(Config{Origin: testOrigin, DataDir: t.TempDir(), Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)

	rec := serve(t, a, http.MethodGet, devtools.Path)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(rec.Body.String(), "API 调试台") {
		t.Fatalf("page: status %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("page CSP %q", csp)
	}

	if rec := serve(t, a, http.MethodGet, devtools.Path+"/"); rec.Code != http.StatusFound || rec.Header().Get("Location") != devtools.Path {
		t.Fatalf("trailing slash: status %d location %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = serve(t, a, http.MethodGet, devtools.Path+"/routes")
	var body struct {
		Origin string
		Routes []devtools.Route
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("routes: status %d err %v", rec.Code, err)
	}
	if body.Origin != testOrigin || len(body.Routes) != len(a.Routes()) {
		t.Fatalf("routes: origin %q, %d routes, want %d", body.Origin, len(body.Routes), len(a.Routes()))
	}
	var login, planned, nodes, logs bool
	for _, r := range body.Routes {
		switch r.Method + " " + r.Path {
		case "POST /api/v1/auth/login":
			login = r.Public && r.Module == "auth" && r.Milestone == ""
		case "POST /api/v1/core/upgrade":
			planned = !r.Public && r.Milestone == "M2"
		case "GET /api/v1/nodes":
			nodes = !r.Public && r.Milestone == ""
		case "GET /ws/logs":
			logs = r.WebSocket
		}
	}
	if !login || !planned || !nodes || !logs {
		t.Fatalf("route flags wrong: login=%v planned=%v nodes=%v logs=%v", login, planned, nodes, logs)
	}
	// 调试台的路由不进入路由表，不影响启动日志和占位路由合同。
	for _, r := range a.Routes() {
		if strings.Contains(r.Pattern, "_debug") {
			t.Fatalf("debug route leaked into route table: %s", r.Pattern)
		}
	}
}

// 未开启开发模式时调试台不存在：和其他未知 /api/v1 路径一样，先鉴权再 501。
func TestDevConsoleDisabled(t *testing.T) {
	a := newTestPanel(t, testOrigin, t.TempDir())
	for _, p := range []string{devtools.Path, devtools.Path + "/routes"} {
		if rec := serve(t, a, http.MethodGet, p); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status %d, want 401", p, rec.Code)
		}
	}
}

// 每条已注册路由都要有文档，路径参数一一对应，示例是合法 JSON，模块都有导航分组。
func TestDevConsoleDocsCoverAllRoutes(t *testing.T) {
	a, err := New(Config{Origin: testOrigin, DataDir: t.TempDir(), Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	rec := serve(t, a, http.MethodGet, devtools.Path+"/routes")
	var body struct {
		Groups []devtools.Group
		Routes []devtools.Route
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	grouped := map[string]bool{}
	for _, g := range body.Groups {
		grouped[g.Module] = true
	}
	for _, r := range body.Routes {
		key := r.Method + " " + r.Path
		if !grouped[r.Module] {
			t.Errorf("%s: module %q has no navigation group in devtools/docs.go", key, r.Module)
		}
		if r.Doc == nil || r.Doc.Title == "" {
			t.Errorf("%s: missing doc in devtools/docs.go", key)
			continue
		}
		var want []string
		for _, m := range regexp.MustCompile(`\{([^}.]+)(\.\.\.)?\}`).FindAllStringSubmatch(r.Path, -1) {
			want = append(want, m[1])
		}
		var got []string
		for _, p := range r.Doc.Params {
			got = append(got, p.Name)
		}
		if strings.Join(want, ",") != strings.Join(got, ",") {
			t.Errorf("%s: path params %v, doc params %v", key, want, got)
		}
		for name, v := range map[string]json.RawMessage{"example": r.Doc.Example, "response": r.Doc.Response} {
			if len(v) > 0 && !json.Valid(v) {
				t.Errorf("%s: %s is not valid JSON", key, name)
			}
		}
	}
}

// /healthz、/version 不在 /api/v1 下，Next 不转发；调试台经 /_debug/direct 在 Go 内部调用。
func TestDevConsoleDirect(t *testing.T) {
	a, err := New(Config{Origin: testOrigin, DataDir: t.TempDir(), Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if rec := serve(t, a, http.MethodGet, devtools.Path+"/direct/healthz"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("direct healthz: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, a, http.MethodGet, devtools.Path+"/direct/version"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dockferry") {
		t.Fatalf("direct version: %d %s", rec.Code, rec.Body)
	}
	// 只放行已注册、不在 /api/v1 下的 GET 路由，不能拿来绕路访问别的路径。
	for _, p := range []string{"/direct/api/v1/auth/me", "/direct/nope", "/direct/api/v1/_debug/routes"} {
		if rec := serve(t, a, http.MethodGet, devtools.Path+p); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d, want 404", p, rec.Code)
		}
	}
}
