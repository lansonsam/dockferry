package devtools

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"dockferry.local/core/internal/httpx"
)

type allowAll struct{}

func (allowAll) Authenticate(*http.Request) bool { return true }

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func newLoggedServer(t *testing.T) (*httptest.Server, *syncBuffer) {
	t.Helper()
	mux := http.NewServeMux()
	router := httpx.NewRouter(mux, allowAll{})
	r := router.For("auth")
	r.Public("POST /api/v1/auth/login", func(w http.ResponseWriter, _ *http.Request) { httpx.WriteOK(w) })
	router.For("nodes").Planned("M2", "GET /api/v1/nodes/{id}")
	router.For("logs").Handle("GET /ws/logs", func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte("hi"))
		conn.Close()
	})
	Mount(mux, "http://localhost:3000", router.Routes)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })

	buf := &syncBuffer{}
	// 模拟 app 的 Origin 中间件：来源不对的写请求在到达 mux 之前就被拒绝。
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Header.Get("Origin") == "http://evil.example" {
			httpx.WriteError(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "请求来源不允许")
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(AccessLog(guarded, mux, router.Routes, log.New(buf, "", 0)))
	t.Cleanup(srv.Close)
	return srv, buf
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func TestAccessLog(t *testing.T) {
	srv, buf := newLoggedServer(t)
	cases := []struct {
		method, path, origin string
		want                 []string
	}{
		{"POST", "/api/v1/auth/login", "", []string{"POST", "/api/v1/auth/login", "200", "auth · POST /api/v1/auth/login"}},
		{"POST", "/api/v1/auth/login", "http://evil.example", []string{"403", "auth · POST /api/v1/auth/login · Origin 拒绝"}},
		{"GET", "/api/v1/nodes/abc", "", []string{"GET", "/api/v1/nodes/abc", "501", "nodes · GET /api/v1/nodes/{id} · 占位 M2"}},
		{"GET", "/nope", "", []string{"/nope", "404", "未匹配"}},
		{"GET", Path + "/routes", "", []string{"200", "devtools · GET " + Path + "/routes"}},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		line := lastLine(buf.String())
		for _, w := range c.want {
			if !strings.Contains(line, w) {
				t.Fatalf("%s %s: log line %q missing %q", c.method, c.path, line, w)
			}
		}
	}
}

// 查询串可能带令牌或订阅地址，不能进终端。
func TestAccessLogOmitsQuery(t *testing.T) {
	srv, buf := newLoggedServer(t)
	resp, err := http.Get(srv.URL + "/api/v1/nodes/abc?token=s3cret-value")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if strings.Contains(buf.String(), "s3cret-value") || strings.Contains(buf.String(), "token=") {
		t.Fatalf("query string leaked into log: %q", buf.String())
	}
}

// 包装后的 ResponseWriter 仍要支持 Hijack，否则 WebSocket 升级会失败。
func TestAccessLogWebSocket(t *testing.T) {
	srv, buf := newLoggedServer(t)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/logs", nil)
	if err != nil {
		t.Fatalf("dial through access log: %v", err)
	}
	if _, msg, err := conn.ReadMessage(); err != nil || string(msg) != "hi" {
		t.Fatalf("read: %q %v", msg, err)
	}
	conn.Close()
	// 处理函数返回后才记日志；等服务端那一行出现。
	for i := 0; i < 100 && !strings.Contains(buf.String(), "/ws/logs"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	line := lastLine(buf.String())
	if !strings.Contains(line, "/ws/logs") || !strings.Contains(line, "101") || !strings.Contains(line, "logs · GET /ws/logs") {
		t.Fatalf("websocket log line %q", line)
	}
}
