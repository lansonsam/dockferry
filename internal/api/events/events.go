// Package events：GET /ws/events：把 eventbus 上的系统事件推给前端，前端据此刷新查询并弹提示。
//
// 阶段：M5（已实现）。
// 依赖：Bus（eventbus.Bus，订阅全部主题）、Sessions（会话有效性）、done（面板关闭信号）。
// 事件：只订阅，不发布。session.revoked 不转发，只触发本连接的会话复查。
package events

import (
	"net/http"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/session"
)

type Bus interface {
	Subscribe(topics ...string) (<-chan eventbus.Event, func())
}

type Sessions interface{ KeyValid(key string) bool }

type Module struct {
	origin   *httpx.Origins
	bus      Bus
	sessions Sessions
	done     <-chan struct{}
}

func New(origin *httpx.Origins, bus Bus, sessions Sessions, done <-chan struct{}) *Module {
	return &Module{origin: origin, bus: bus, sessions: sessions, done: done}
}

func (*Module) Name() string { return "events" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /ws/events", m.stream)
}

// Message 对应 web/schemas/monitor.ts 的 systemEventSchema：每条 WebSocket 消息一个事件。
type Message struct {
	Topic   string `json:"topic"`
	Time    int64  `json:"time"`
	Payload any    `json:"payload,omitempty"`
}

// forwarded 是推给前端的主题；新增主题时在这里登记，避免把内部信号原样外泄。
var forwarded = map[string]bool{
	eventbus.DraftChanged:          true,
	eventbus.ConfigApplied:         true,
	eventbus.ConfigApplyFailed:     true,
	eventbus.SubscriptionRefreshed: true,
	eventbus.RulesetRefreshed:      true,
	eventbus.ContainerChanged:      true,
	eventbus.CoreStateChanged:      true,
}

// stream 只推送连上之后真实发生的事件，不回放、不造事件。
// 背压：eventbus 每个订阅者有 32 条缓冲，满了由发布方丢弃（Publish 非阻塞），这里不再另外排队；
// 写超时 5 秒，客户端读不动就断开。
func (m *Module) stream(w http.ResponseWriter, r *http.Request) {
	conn := httpx.UpgradeWS(w, r, m.origin)
	if conn == nil {
		return
	}
	defer conn.Close()
	key := session.Key(r)
	events, cancel := m.bus.Subscribe()
	defer cancel()

	heartbeat := time.NewTicker(httpx.WSHeartbeat)
	defer heartbeat.Stop()
	for {
		// 订阅之后再校验，避免在两者之间漏掉撤销。
		if !m.sessions.KeyValid(key) {
			conn.CloseWith(httpx.WSCloseSessionExpired, "session expired")
			return
		}
		select {
		case <-conn.Gone():
			return
		case <-m.done:
			conn.CloseWith(httpx.WSCloseShutdown, "shutdown")
			return
		case e, ok := <-events:
			if !ok {
				return
			}
			if !forwarded[e.Topic] {
				continue // session.revoked 等：回到循环顶部复查会话
			}
			if err := conn.Send(Message{Topic: e.Topic, Time: time.Now().UnixMilli(), Payload: e.Payload}); err != nil {
				return
			}
		case <-heartbeat.C:
			if err := conn.Ping(); err != nil {
				return
			}
		}
	}
}
