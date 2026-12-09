// Package querylog：GET /ws/dns：实时推送 DNS 查询记录（dnsLogSchema 数组）。
//
// 阶段：M4。依赖：Source（platform/dnsfront.Server 的内存查询日志）、Sessions（会话有效性）、浏览器 Origin。
// 鉴权和退出方式同 /ws/logs：握手前 Router 校验会话并核对 Origin；每批推送前和每次心跳都重新校验会话，
// 会话失效（登出、被踢、改密码）以 1008 关闭；前端关闭时以 1001 关闭。
package querylog

import (
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/session"
)

// Source 是查询日志来源。
type Source interface {
	Since(cursor uint64) ([]dnsfront.LogEntry, <-chan struct{})
	Done() <-chan struct{}
}

// Sessions 判断会话是否仍然有效。
type Sessions interface{ KeyValid(key string) bool }

type Module struct {
	origin   *httpx.Origins
	source   Source
	sessions Sessions
}

func New(origin *httpx.Origins, source Source, sessions Sessions) *Module {
	return &Module{origin: origin, source: source, sessions: sessions}
}

func (*Module) Name() string { return "dns.querylog" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /ws/dns", m.stream)
}

// 一批最多推送的条数；查询很密时合并成批，避免每条一帧。
const maxBatch = 500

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
		items, wake := m.source.Since(cursor)
		if !m.sessions.KeyValid(key) {
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "session expired"), time.Now().Add(time.Second))
			return
		}
		if len(items) > 0 {
			cursor = items[len(items)-1].Seq()
			if len(items) > maxBatch {
				items = items[len(items)-maxBatch:] // 积压太多时只推最新的
			}
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteJSON(items); err != nil {
				return
			}
		}
		select {
		case <-disconnected:
			return
		case <-m.source.Done():
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "shutdown"), time.Now().Add(time.Second))
			return
		case <-wake:
			// 合并短时间内的连续查询再推送。
			select {
			case <-time.After(200 * time.Millisecond):
			case <-disconnected:
				return
			}
		case <-tick.C:
			if !m.sessions.KeyValid(key) {
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "session expired"), time.Now().Add(time.Second))
				return
			}
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
				return
			}
		}
	}
}
