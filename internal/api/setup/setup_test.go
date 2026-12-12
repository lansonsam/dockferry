package setup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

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
		m := New("test", fakeAdmin{}, fakeDB{}, nil, c.gw, nil, nil)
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
