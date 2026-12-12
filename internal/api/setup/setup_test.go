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

func (fakeAdmin) Initialized() bool                                      { return false }
func (fakeAdmin) Setup(http.ResponseWriter, *http.Request, string) error { return nil }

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
