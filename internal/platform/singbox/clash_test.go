package singbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 字段形状取自 sing-box 1.14.8 实测输出（端口是字符串，chains 节点在前）。
const fakeConnectionsJSON = `{"connections":[
 {"chains":["d1","proxy"],"download":361833,"id":"e20a806b","metadata":{"destinationIP":"","destinationPort":"443","dnsMode":"normal","host":"speed.cloudflare.com","network":"tcp","processPath":"","sourceIP":"127.0.0.1","sourcePort":"50727","type":"mixed/mixed-in"},"rule":"domain_suffix=[example.com cloudflare.com] => route(proxy)","rulePayload":"","start":"2026-12-09T00:00:18.2619147+08:00","upload":673},
 {"chains":[],"download":1,"id":"u2","metadata":{"destinationIP":"1.1.1.1","destinationPort":53,"host":"","network":"udp","sourceIP":"172.30.0.5","sourcePort":4000,"type":"tproxy/tproxy-in"},"rule":"final","start":"2026-12-09T00:00:19Z","upload":2},
 {"id":"","metadata":{}}
],"downloadTotal":361834,"memory":4399104,"uploadTotal":675}`

func newFakeClash(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/connections":
			_, _ = w.Write([]byte(fakeConnectionsJSON))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/connections"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/traffic":
			for i := range 3 {
				fmt.Fprintf(w, "{\"up\":%d,\"down\":%d}\n", i, i*10)
				w.(http.Flusher).Flush()
			}
			// 返回即断流：模拟内核退出
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestClashConnectionsParse(t *testing.T) {
	srv, _ := newFakeClash(t)
	c := ClashClient{Addr: strings.TrimPrefix(srv.URL, "http://")}
	snap, err := c.Connections(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.UploadTotal != 675 || snap.DownloadTotal != 361834 || len(snap.Connections) != 2 {
		t.Fatalf("snap = %+v", snap)
	}
	a := snap.Connections[0]
	if a.ID != "e20a806b" || a.Network != "tcp" || a.SourcePort != 50727 || a.DestPort != 443 || a.Host != "speed.cloudflare.com" ||
		a.Upload != 673 || a.Download != 361833 || len(a.Chains) != 2 || a.Chains[0] != "d1" || a.Inbound != "mixed/mixed-in" ||
		a.Start.IsZero() || !strings.HasPrefix(a.Rule, "domain_suffix=") {
		t.Fatalf("conn[0] = %+v", a)
	}
	b := snap.Connections[1]
	if b.DestPort != 53 || b.SourcePort != 4000 || b.Chains == nil || b.DestIP != "1.1.1.1" {
		t.Fatalf("conn[1]（数字端口、空 chains）= %+v", b)
	}
}

func TestClashCloseAndTraffic(t *testing.T) {
	srv, calls := newFakeClash(t)
	c := ClashClient{Addr: strings.TrimPrefix(srv.URL, "http://")}
	ctx := context.Background()
	if err := c.CloseConnection(ctx, "a/b"); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseAllConnections(ctx); err != nil {
		t.Fatal(err)
	}
	var ticks []TrafficTick
	err := c.Traffic(ctx, func(tk TrafficTick) { ticks = append(ticks, tk) })
	if err == nil || len(ticks) != 3 || ticks[2] != (TrafficTick{Up: 2, Down: 20}) {
		t.Fatalf("traffic: ticks %v err %v（流结束应返回错误）", ticks, err)
	}
	want := []string{"DELETE /connections/a%2Fb", "DELETE /connections", "GET /traffic"}
	if strings.Join(*calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", *calls, want)
	}
}

func TestClashTrafficCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{\"up\":1,\"down\":1}\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := ClashClient{Addr: strings.TrimPrefix(srv.URL, "http://")}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Traffic(ctx, func(TrafficTick) { cancel() }) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Traffic 没有随 ctx 退出")
	}
}

func TestClashErrorsAndNotRunning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := ClashClient{Addr: strings.TrimPrefix(srv.URL, "http://")}
	if _, err := c.Connections(context.Background()); err == nil {
		t.Fatal("401 应报错")
	}
	if err := c.CloseAllConnections(context.Background()); err == nil {
		t.Fatal("401 应报错")
	}
	l := NewLocal(Options{DataDir: t.TempDir(), ClashAPI: strings.TrimPrefix(srv.URL, "http://")})
	if _, err := l.Connections(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Connections: %v", err)
	}
	if err := l.CloseConnection(context.Background(), "x"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("CloseConnection: %v", err)
	}
	if err := l.CloseAllConnections(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("CloseAllConnections: %v", err)
	}
	if err := l.Traffic(context.Background(), func(TrafficTick) {}); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Traffic: %v", err)
	}
}
