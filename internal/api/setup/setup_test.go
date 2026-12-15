package setup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dockferry.local/core/internal/gateway"
	"dockferry.local/core/internal/store"
)

type fakeAdmin struct{}

func (fakeAdmin) Initialized() bool                                                  { return false }
func (fakeAdmin) CreateAdmin(http.ResponseWriter, *http.Request, string, bool) error { return nil }
func (fakeAdmin) SetupPending() bool                                                 { return false }
func (fakeAdmin) VerifySetup(string) error                                           { return nil }
func (fakeAdmin) FinishSetup(http.ResponseWriter, *http.Request) error               { return nil }
func (fakeDB) SetupReady(context.Context, string) (bool, error)                      { return false, nil }

type fakeDB struct{}

func (fakeDB) Status() store.Status { return store.Status{} }
func (fakeDB) Install(context.Context, *store.Config) (*store.Pending, error) {
	return nil, errors.New("not used")
}

type fakeGateway struct{ err error }

func (g fakeGateway) Supported() error                                     { return g.err }
func (fakeGateway) Check(context.Context, bool, string) []gateway.EnvCheck { return nil }
func (fakeGateway) UpdateNetwork(context.Context, gateway.NetworkInput) (gateway.NetworkView, error) {
	return gateway.NetworkView{}, nil
}

// panelOnly 决定前端走「只建管理员」还是完整向导：只有宿主机支持容器分流时才走完整向导。
func TestStatusPanelOnly(t *testing.T) {
	cases := []struct {
		name string
		gw   Gateway
		want bool
	}{
		{"没有网关", nil, true},
		{"不支持（非 Linux / 没有 Docker socket）", fakeGateway{err: errors.New("unsupported")}, true},
		{"支持", fakeGateway{}, false},
	}
	for _, c := range cases {
		m := New("test", fakeAdmin{}, fakeDB{}, nil, c.gw, nil, nil, false, nil)
		rec := httptest.NewRecorder()
		m.status(rec, httptest.NewRequest(http.MethodGet, "/api/v1/setup/status", nil))
		var body struct {
			PanelOnly bool `json:"panelOnly"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if body.PanelOnly != c.want {
			t.Errorf("%s: panelOnly = %v，期望 %v", c.name, body.PanelOnly, c.want)
		}
	}
}

// AllowWizard 白名单表驱动正反例：只有列出的「方法 + 路由模板」在 pending 且 lease 有效时放行。
func TestAllowWizardTable(t *testing.T) {
	admin := &pendingAdmin{pending: true}
	m := New("test", admin, fakeDB{}, nil, nil, nil, nil, false, nil)
	rec := httptest.NewRecorder()
	m.issue(rec, time.Now())
	var cookie string
	for _, c := range rec.Result().Cookies() {
		if c.Name == leaseCookie {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatal("issue 未签发凭证 cookie")
	}
	req := func(pattern string, withCookie bool) *http.Request {
		r := httptest.NewRequest(methodOf(pattern), "/", nil)
		r.Pattern = pattern
		if withCookie {
			r.AddCookie(&http.Cookie{Name: leaseCookie, Value: cookie})
		}
		return r
	}
	allowed := []string{
		"POST /api/v1/setup/check", "POST /api/v1/setup/network",
		"GET /api/v1/containers", "PUT /api/v1/containers/{id}/proxy",
		"GET /api/v1/nodes", "POST /api/v1/nodes/import",
		"POST /api/v1/setup/subscription",
		"GET /api/v1/groups", "POST /api/v1/groups", "GET /api/v1/rules", "POST /api/v1/rules",
		"GET /api/v1/rulesets", "POST /api/v1/rulesets", "POST /api/v1/rulesets/{id}/refresh",
		"GET /api/v1/dns/servers", "POST /api/v1/dns/servers", "GET /api/v1/dns/rules", "POST /api/v1/dns/rules",
		"GET /api/v1/dns/config", "PATCH /api/v1/dns/config", "GET /api/v1/dns/filters", "POST /api/v1/dns/filters", "POST /api/v1/dns/filters/{id}/refresh",
		"GET /api/v1/config/pending", "POST /api/v1/config/apply",
	}
	for _, p := range allowed {
		if !m.Allows(p) {
			t.Errorf("Allows 白名单路由应为 true: %s", p)
		}
		if !m.AllowWizard(req(p, true)) {
			t.Errorf("白名单路由应放行: %s", p)
		}
		if m.AllowWizard(req(p, false)) {
			t.Errorf("缺少凭证不应放行: %s", p)
		}
	}
	// 不在白名单的路由 / 错误方法：拒绝
	denied := []string{
		"GET /api/v1/setup/status", "POST /api/v1/setup/claim", "POST /api/v1/setup/complete",
		"POST /api/v1/setup/admin", "DELETE /api/v1/containers/{id}", "POST /api/v1/containers/{id}/restart",
		"POST /api/v1/containers/{id}/dns/inject", "GET /api/v1/config/current", "DELETE /api/v1/config/pending",
		"GET /api/v1/auth/me", "POST /api/v1/auth/login", "DELETE /api/v1/nodes/{id}",
		"POST /api/v1/subscriptions", "POST /api/v1/subscriptions/{id}/refresh", "PATCH /api/v1/subscriptions/{id}", "GET /api/v1/subscriptions", "DELETE /api/v1/dns/rules/{id}",
	}
	for _, p := range denied {
		if m.Allows(p) {
			t.Errorf("Allows 非白名单路由应为 false: %s", p)
		}
		if m.AllowWizard(req(p, true)) {
			t.Errorf("非白名单路由不应放行: %s", p)
		}
	}
	// 方法不匹配（GET 变成 POST）：拒绝
	if m.AllowWizard(req("PUT /api/v1/nodes", true)) {
		t.Error("方法不匹配不应放行")
	}
	// 非 pending 阶段（已完成初始化）：全部拒绝
	admin.pending = false
	for _, p := range allowed {
		if m.AllowWizard(req(p, true)) {
			t.Errorf("非初始化阶段不应放行: %s", p)
		}
	}
}

// pendingAdmin 是 SetupPending 可切换的 fakeAdmin。
type pendingAdmin struct {
	fakeAdmin
	pending bool
}

func (a *pendingAdmin) SetupPending() bool { return a.pending }

func methodOf(pattern string) string {
	for i, r := range pattern {
		if r == ' ' {
			return pattern[:i]
		}
	}
	return "GET"
}

func TestClaimExclusiveAndExpiry(t *testing.T) {
	m := New("test", fakeAdmin{}, fakeDB{}, nil, nil, nil, nil, false, nil)
	var wins atomic.Int32
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			rec := httptest.NewRecorder()
			m.claim(rec, httptest.NewRequest("POST", "/api/v1/setup/claim", nil))
			switch rec.Code {
			case 200:
				wins.Add(1)
			case 423:
				if len(rec.Result().Cookies()) != 0 {
					t.Error("拒绝时不应签发凭证")
				}
			default:
				t.Errorf("异常状态码 %d", rec.Code)
			}
		})
	}
	group.Wait()
	if wins.Load() != 1 {
		t.Fatalf("成功领取次数 %d", wins.Load())
	}
	m.lease.expires = time.Now().Add(-time.Second)
	req := httptest.NewRequest("POST", "/api/v1/setup/claim", nil)
	rec := httptest.NewRecorder()
	m.claim(rec, req)
	if rec.Code != 200 || len(rec.Result().Cookies()) != 1 {
		t.Fatal("超时后应允许重新领取")
	}
	owner := rec.Result().Cookies()[0]
	req.AddCookie(owner)
	if !m.lease.authorize(httptest.NewRecorder(), req, time.Now()) {
		t.Fatal("新凭证不可用")
	}
	if m.lease.authorize(httptest.NewRecorder(), req, m.lease.expires) {
		t.Fatal("过期凭证仍可用")
	}
}
