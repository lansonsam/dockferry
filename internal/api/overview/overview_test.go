package overview

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dockferry.local/core/internal/httpx"
)

type allow struct{}

func (allow) Authenticate(*http.Request) bool { return true }

type fakeGW struct{ ok bool }

func (f fakeGW) Overview(context.Context) (GatewayOverview, bool) {
	var o GatewayOverview
	o.Mode = "rule"
	o.Containers.Total = 3
	o.Top.Containers, o.Top.Domains, o.Top.Nodes = []NamedBytes{}, []DomainCount{}, []NamedBytes{}
	return o, f.ok
}

func get(t *testing.T, gw Gateway) map[string]any {
	t.Helper()
	mux := http.NewServeMux()
	r := httpx.NewRouter(mux, allow{})
	New("1.0", time.Now(), func() []string { return []string{"containers"} }, gw).Mount(r.For("overview"))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/overview", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return out
}

// 网关可用时返回网关形状；不可用（或没注入）时回落到面板形状，不用 0 冒充网关数据。
func TestOverviewShape(t *testing.T) {
	if o := get(t, fakeGW{ok: true}); o["mode"] != "rule" || o["panel"] != nil {
		t.Fatalf("网关可用时应返回网关形状: %v", o)
	}
	for _, gw := range []Gateway{fakeGW{ok: false}, nil} {
		o := get(t, gw)
		if o["panel"] == nil || o["mode"] != nil {
			t.Fatalf("网关不可用时应返回面板形状: %v", o)
		}
	}
}
