package containers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"dockferry.local/core/internal/gateway"
)

type detailGateway struct {
	Gateway
	detail    gateway.ContainerDetail
	injectID  string
	injectErr error
}

func (g detailGateway) Container(context.Context, string) (gateway.ContainerDetail, error) {
	return g.detail, nil
}

func (g detailGateway) InjectDNS(context.Context, string) (string, error) {
	return g.injectID, g.injectErr
}

type testDNSLog map[string][]DNSEntry

func (d testDNSLog) RecentByClient(name string, limit int) []DNSEntry {
	return d[name][:min(len(d[name]), limit)]
}

// Docker 指定的上游、是否加入代理网络、有没有对应的日志是三个独立事实。
func TestDetailDNS(t *testing.T) {
	for _, tc := range []struct {
		name string
		dns  []string
		logs []DNSEntry
	}{
		{"Docker 默认且暂无日志", nil, nil},
		{"指定上游且暂无日志", []string{"10.42.0.1", "10.42.0.2"}, nil},
		{"Docker 默认也能收到查询", []string{}, []DNSEntry{{Domain: "example.org"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := detailGateway{detail: gateway.ContainerDetail{
				ContainerView: gateway.ContainerView{Name: "web", Proxied: true},
				ConfiguredDNS: tc.dns,
			}}
			m := New(g, nil, testDNSLog{"web": tc.logs, "other": {{Domain: "other.test"}}})
			w := httptest.NewRecorder()
			m.get(w, httptest.NewRequest(http.MethodGet, "/api/v1/containers/web", nil))
			var got struct {
				Proxied       bool       `json:"proxied"`
				ConfiguredDNS []string   `json:"configuredDns"`
				RecentDNS     []DNSEntry `json:"recentDns"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || !got.Proxied || got.ConfiguredDNS == nil || got.RecentDNS == nil ||
				!slices.Equal(got.ConfiguredDNS, tc.dns) || !slices.Equal(got.RecentDNS, tc.logs) {
				t.Fatalf("容器 DNS 详情与实际状态不符：%s", w.Body)
			}
		})
	}
}

func TestInjectDNSRoute(t *testing.T) {
	m := New(detailGateway{injectID: "new-id-123"}, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/containers/old-1/dns/inject", nil)
	req.SetPathValue("id", "old-1")
	w := httptest.NewRecorder()
	m.injectDNS(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["id"] != "new-id-123" {
		t.Fatalf("响应与预期不符：%s", w.Body)
	}

	mErr := New(detailGateway{injectErr: gateway.ErrInvalid}, nil, nil)
	w2 := httptest.NewRecorder()
	mErr.injectDNS(w2, req)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("ErrInvalid 应映射 400，实际 %d", w2.Code)
	}
}
