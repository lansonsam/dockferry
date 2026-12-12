package httpx

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type testSeq uint64

func (s testSeq) Seq() uint64 { return uint64(s) }

func TestStreamBatchesCursorAndShutdown(t *testing.T) {
	const origin = "http://localhost"
	ws := NewRouter(http.NewServeMux(), nil).WebSockets(MustParseOrigins(origin), func(*http.Request) bool { return true })
	done := make(chan struct{})
	wake := make(chan struct{})
	since := func(cursor uint64) ([]testSeq, <-chan struct{}) {
		switch cursor {
		case 0:
			return []testSeq{1, 2, 3}, wake
		case 3:
			return []testSeq{4}, nil
		default:
			t.Errorf("意外的日志游标 %d", cursor)
			return nil, nil
		}
	}
	handler := ws.Handler(func(w http.ResponseWriter, r *http.Request) {
		conn := ws.Upgrade(w, r)
		if conn == nil {
			return
		}
		defer conn.Close()
		StreamBatches(conn, since, done, BatchOptions{MaxBatch: 2, Coalesce: time.Millisecond})
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"Origin": {origin}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for i, want := range [][]testSeq{{2, 3}, {4}} {
		if i == 1 {
			close(wake)
		}
		var got []testSeq
		if err := conn.ReadJSON(&got); err != nil || !slices.Equal(got, want) {
			t.Fatalf("第 %d 批日志为 %v，预期 %v，错误 %v", i+1, got, want, err)
		}
	}
	close(done)
	if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, WSCloseShutdown) {
		t.Fatalf("停机应收到 1001，实际错误为 %v", err)
	}
	ws.Drain()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Origin", origin)
	handler(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("停机后仍允许尝试升级，状态码 %d", rec.Code)
	}
}
