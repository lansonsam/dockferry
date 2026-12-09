// Package logs：GET /ws/logs，推送日志批次（logLineSchema 数组）。
// 阶段：M1（已实现，面板日志）；M2 起加入 sing-box 内核日志与 ?level= 过滤。
// 依赖：Source（logbuf.Buffer 实现）、Sessions（会话有效性）、浏览器 Origin。
package logs

import (
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/logbuf"
	"dockferry.local/core/internal/session"
)

type Source interface {
	Since(cursor uint64) ([]logbuf.Line, <-chan struct{})
	Done() <-chan struct{}
}

type Sessions interface{ KeyValid(key string) bool }

type Module struct {
	origin   *httpx.Origins
	source   Source
	sessions Sessions
}

func New(origin *httpx.Origins, source Source, sessions Sessions) *Module {
	return &Module{origin: origin, source: source, sessions: sessions}
}

func (*Module) Name() string { return "logs" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /ws/logs", m.stream)
}

func (m *Module) stream(w http.ResponseWriter, r *http.Request) {
	if !m.origin.Allow(r.Header.Get("Origin")) {
		httpx.WriteError(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "请求来源不允许")
		return
	}
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return m.origin.Allow(r.Header.Get("Origin")) },
		Error: func(w http.ResponseWriter, r *http.Request, status int, _ error) {
			httpx.WriteError(w, status, "WS_UPGRADE_FAILED", "需要有效的 WebSocket 握手")
		},
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	const heartbeat = 15 * time.Second
	conn.SetReadLimit(1024)
	_ = conn.SetReadDeadline(time.Now().Add(2 * heartbeat))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(2 * heartbeat)) })
	disconnected := make(chan struct{})
	go func() {
		defer close(disconnected)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	key := session.Key(r)
	var cursor uint64
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		// 先取通知通道再校验会话，避免在两者之间漏掉撤销。
		lines, wake := m.source.Since(cursor)
		if !m.sessions.KeyValid(key) {
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "session expired"), time.Now().Add(time.Second))
			return
		}
		if len(lines) > 0 {
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteJSON(lines); err != nil {
				return
			}
			cursor = lines[len(lines)-1].Seq()
		}
		select {
		case <-disconnected:
			return
		case <-m.source.Done():
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "shutdown"), time.Now().Add(time.Second))
			return
		case <-wake:
		case <-tick.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
				return
			}
		}
	}
}
