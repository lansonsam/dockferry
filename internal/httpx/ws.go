package httpx

import (
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// WSHeartbeat 是实时频道的心跳间隔：服务端按此发 ping，客户端两个周期没回 pong 视为断开。
const WSHeartbeat = 15 * time.Second

// WSConn 是监控类实时频道共用的服务端连接：握手时校验浏览器 Origin，
// 后台读循环只用来感知对端断开和续期 pong；写入全部在调用方的单个 goroutine 里完成。
type WSConn struct {
	conn *websocket.Conn
	gone chan struct{}
}

// UpgradeWS 校验 Origin 并升级为 WebSocket；失败时已写好错误响应，返回 nil。
// 鉴权由路由层（r.Handle）在这之前完成。
func UpgradeWS(w http.ResponseWriter, r *http.Request, origins *Origins) *WSConn {
	if !origins.Allow(r.Header.Get("Origin")) {
		WriteError(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "请求来源不允许")
		return nil
	}
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return origins.Allow(r.Header.Get("Origin")) },
		Error: func(w http.ResponseWriter, r *http.Request, status int, _ error) {
			WriteError(w, status, "WS_UPGRADE_FAILED", "需要有效的 WebSocket 握手")
		},
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return nil
	}
	c := &WSConn{conn: conn, gone: make(chan struct{})}
	conn.SetReadLimit(1024)
	_ = conn.SetReadDeadline(time.Now().Add(2 * WSHeartbeat))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(2 * WSHeartbeat)) })
	go func() {
		defer close(c.gone)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	return c
}

// Gone 在对端断开（或读超时）后关闭。
func (c *WSConn) Gone() <-chan struct{} { return c.gone }

// Send 写一条 JSON 消息。写超时 5 秒：客户端读得太慢时宁可断开，也不在服务端堆积消息。
func (c *WSConn) Send(v any) error {
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.conn.WriteJSON(v)
}

// Ping 发送心跳。
func (c *WSConn) Ping() error {
	return c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second))
}

// CloseWith 发送关闭帧（code 见 websocket.Close*）并关闭连接，等待读循环退出，不留 goroutine。
func (c *WSConn) CloseWith(code int, reason string) {
	_ = c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	c.Close()
}

// Close 直接关闭底层连接并等待读循环退出。
func (c *WSConn) Close() {
	_ = c.conn.Close()
	<-c.gone
}

// 实时频道的关闭码：前端据此区分“会话失效”“服务关闭”和“内核不可用”。
const (
	WSCloseSessionExpired = websocket.ClosePolicyViolation // 1008：会话失效，前端应回登录页
	WSCloseShutdown       = websocket.CloseGoingAway       // 1001：面板关闭
	WSCloseKernelDown     = websocket.CloseTryAgainLater   // 1013：内核未运行或 Clash API 中断（断流，不是零流量）
)
