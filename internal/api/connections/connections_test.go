package connections

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/singbox"
)

func TestTrackerSpeedsAndShape(t *testing.T) {
	tr := newTracker(names{"172.30.0.5": "jellyfin"})
	t0 := time.Unix(1000, 0)
	start := time.UnixMilli(1_700_000_000_123)
	mk := func(up, down int64) singbox.Connections {
		return singbox.Connections{UploadTotal: up, DownloadTotal: down, Connections: []singbox.Connection{
			{ID: "a", Network: "TCP", SourceIP: "172.30.0.5", Host: "example.com", DestPort: 443, Upload: up, Download: down,
				Start: start, Chains: []string{"香港 01", "节点选择"}, Rule: "domain_suffix=[example.com] => route(节点选择)"},
			{ID: "b", Network: "udp", SourceIP: "10.0.0.1", Upload: 1, Download: 1},
		}}
	}
	first := tr.next(mk(100, 1000), t0)
	if first.Connections[0].UpSpeed != 0 || first.Connections[0].DownSpeed != 0 {
		t.Fatalf("首个快照没有基线，速度应为 0：%+v", first.Connections[0])
	}
	second := tr.next(mk(300, 5000), t0.Add(2*time.Second))
	a := second.Connections[0]
	if a.UpSpeed != 100 || a.DownSpeed != 2000 {
		t.Fatalf("speed = %d/%d, want 100/2000", a.UpSpeed, a.DownSpeed)
	}
	if a.Network != "tcp" || a.Source == nil || *a.Source != "jellyfin" || a.Rule != "domain_suffix=[example.com]" ||
		strings.Join(a.Chain, ",") != "节点选择,香港 01" || a.Start != 1_700_000_000_123 {
		t.Fatalf("a = %+v", a)
	}
	b := second.Connections[1]
	if b.Source != nil || b.Network != "udp" || b.Chain == nil {
		t.Fatalf("b = %+v", b)
	}
	// 计数回退：速度记 0，不出现负数。
	third := tr.next(mk(10, 10), t0.Add(3*time.Second))
	if third.Connections[0].UpSpeed != 0 || third.Connections[0].DownSpeed != 0 {
		t.Fatalf("回退后速度 = %+v", third.Connections[0])
	}
	data, _ := json.Marshal(newTracker(nil).next(singbox.Connections{}, t0))
	if string(data) != `{"connections":[],"uploadTotal":0,"downloadTotal":0}` {
		t.Fatalf("空快照 = %s", data)
	}
}

type names map[string]string

// sing-box 的连接计数成批更新：每秒采样时字节数可能连续几秒不变再一次跳一大段。
// 速度按 3 秒窗口算，不能在 0 和尖峰之间来回跳。
func TestTrackerSmoothsBurstyCounters(t *testing.T) {
	tr := newTracker(nil)
	t0 := time.Unix(2000, 0)
	at := func(sec int, down int64) Connection {
		s := tr.next(singbox.Connections{Connections: []singbox.Connection{{ID: "x", Download: down}}}, t0.Add(time.Duration(sec)*time.Second))
		return s.Connections[0]
	}
	at(0, 0)
	at(1, 900) // 一次跳 900
	for sec := 2; sec <= 3; sec++ {
		if c := at(sec, 900); c.DownSpeed == 0 { // 计数没动，但窗口内仍有流量
			t.Fatalf("第 %d 秒速度为 0（窗口内应有流量）", sec)
		}
	}
	if c := at(4, 1800); c.DownSpeed != 300 { // 窗口起点是第 1 秒（900），(1800-900)/3
		t.Fatalf("down = %d, want 300", c.DownSpeed)
	}
}

func (n names) NameByIP(ip string) (string, bool) { v, ok := n[ip]; return v, ok }

// fakeKernel 用 httptest 起的假 Clash API 实现 Kernel；running=false 时模拟内核未运行。
type fakeKernel struct {
	singbox.ClashClient
	running bool
}

func (k *fakeKernel) Connections(ctx context.Context) (singbox.Connections, error) {
	if !k.running {
		return singbox.Connections{}, singbox.ErrNotRunning
	}
	return k.ClashClient.Connections(ctx)
}

func (k *fakeKernel) CloseConnection(ctx context.Context, id string) error {
	if !k.running {
		return singbox.ErrNotRunning
	}
	return k.ClashClient.CloseConnection(ctx, id)
}

func (k *fakeKernel) CloseAllConnections(ctx context.Context) error {
	if !k.running {
		return singbox.ErrNotRunning
	}
	return k.ClashClient.CloseAllConnections(ctx)
}

func newModule(t *testing.T) (*Module, *fakeKernel, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deletes = append(deletes, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"uploadTotal":3,"downloadTotal":3,"connections":[
			{"id":"c1","metadata":{"network":"tcp","sourceIP":"1.1.1.1","sourcePort":"1","destinationPort":"443"},"upload":1,"download":1,"chains":["direct"]},
			{"id":"c2","metadata":{"network":"tcp","sourceIP":"1.1.1.1","sourcePort":"2","destinationPort":"443"},"upload":2,"download":2,"chains":["direct"]}]}`))
	}))
	t.Cleanup(srv.Close)
	k := &fakeKernel{ClashClient: singbox.ClashClient{Addr: strings.TrimPrefix(srv.URL, "http://")}, running: true}
	return New(httpx.MustParseOrigins("http://localhost"), k, nil, nil, nil), k, &deletes
}

func do(m *Module, h http.HandlerFunc, path, body string, id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(body))
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestCloseConnections(t *testing.T) {
	m, k, deletes := newModule(t)
	if rec := do(m, m.closeOne, "/api/v1/connections/c1", "", "c1"); rec.Code != http.StatusOK {
		t.Fatalf("close c1: %d %s", rec.Code, rec.Body)
	}
	if rec := do(m, m.closeOne, "/api/v1/connections/zz", "", "zz"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "CONNECTION_NOT_FOUND") {
		t.Fatalf("close 不存在: %d %s", rec.Code, rec.Body)
	}
	rec := do(m, m.closeMany, "/api/v1/connections", `{"ids":["c2","c2","gone"]}`, "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"closed":1}` {
		t.Fatalf("closeMany ids: %d %s", rec.Code, rec.Body)
	}
	rec = do(m, m.closeMany, "/api/v1/connections", "", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"closed":2}` {
		t.Fatalf("closeMany all: %d %s", rec.Code, rec.Body)
	}
	if rec := do(m, m.closeMany, "/api/v1/connections", `{"ids":[]}`, ""); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"closed":0}` {
		t.Fatalf("空 ids 不应断开任何连接: %d %s", rec.Code, rec.Body)
	}
	if rec := do(m, m.closeMany, "/api/v1/connections", `{`, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("坏 JSON: %d", rec.Code)
	}
	if strings.Join(*deletes, ",") != "/connections/c1,/connections/c2,/connections" {
		t.Fatalf("deletes = %v", *deletes)
	}
	k.running = false
	for _, rec := range []*httptest.ResponseRecorder{
		do(m, m.closeOne, "/api/v1/connections/c1", "", "c1"),
		do(m, m.closeMany, "/api/v1/connections", "", ""),
	} {
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "KERNEL_NOT_RUNNING") {
			t.Fatalf("内核未运行: %d %s", rec.Code, rec.Body)
		}
	}
}
