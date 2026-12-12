package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 每个占位路由：未登录 401；登录后 501，details 里带模块名和阶段。
func TestPlannedRoutes(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	modules := map[string]bool{}
	planned := 0
	for _, r := range p.Routes() {
		modules[r.Module] = true
		if r.Milestone == "" {
			continue
		}
		planned++
		method, path, _ := strings.Cut(r.Pattern, " ")
		path = strings.ReplaceAll(path, "{id}", "x")
		if strings.HasPrefix(path, "/ws/") {
			continue // WebSocket 握手另测
		}
		resp := request(t, method, srv.URL+path, "", "")
		errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")

		resp = request(t, method, srv.URL+path, "", cookie)
		var body struct {
			Error struct {
				Code    string
				Details struct{ Module, Milestone string }
			}
		}
		decode(t, resp, &body)
		if resp.StatusCode != http.StatusNotImplemented || body.Error.Code != "NOT_IMPLEMENTED" ||
			body.Error.Details.Module != r.Module || body.Error.Details.Milestone != r.Milestone {
			t.Fatalf("%s: status %d body %+v, want 501 from %s/%s", r.Pattern, resp.StatusCode, body, r.Module, r.Milestone)
		}
	}
	for _, m := range p.mounted {
		if !modules[m.Name()] {
			t.Errorf("模块 %s 没有注册路由", m.Name())
		}
	}
	if planned == 0 || len(modules) != len(p.mounted) {
		t.Fatalf("planned=%d modules=%d/%d", planned, len(modules), len(p.mounted))
	}
}

func TestNoModuleClaimsUnknownPath(t *testing.T) {
	p, _ := newTestServer(t)
	rec := httptest.NewRecorder()
	p.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}
