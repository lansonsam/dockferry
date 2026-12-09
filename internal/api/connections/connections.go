// Package connections：活动连接：断开单个 / 批量 / 全部；GET /ws/connections 每秒推送全量快照。
//
// 阶段：M5（已实现）。
// 依赖：Kernel（platform/singbox.Local 的 Clash API 连接表）、ContainerResolver（来源 IP → 容器名，可为 nil）、
// Sessions（会话有效性）、done（面板关闭信号）。
// 事件：无
package connections

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/session"
)

// Kernel 是本模块用到的内核能力；内核未运行时返回 singbox.ErrNotRunning。
type Kernel interface {
	Connections(ctx context.Context) (singbox.Connections, error)
	CloseConnection(ctx context.Context, id string) error
	CloseAllConnections(ctx context.Context) error
}

// ContainerResolver 把来源 IP 解析成容器名（M3 容器模块实现）；nil 时 source 为 null。
type ContainerResolver interface {
	NameByIP(ip string) (string, bool)
}

type Sessions interface{ KeyValid(key string) bool }

type Module struct {
	origin     *httpx.Origins
	kernel     Kernel
	containers ContainerResolver
	sessions   Sessions
	done       <-chan struct{}
	interval   time.Duration
}

func New(origin *httpx.Origins, kernel Kernel, containers ContainerResolver, sessions Sessions, done <-chan struct{}) *Module {
	return &Module{origin: origin, kernel: kernel, containers: containers, sessions: sessions, done: done, interval: time.Second}
}

func (*Module) Name() string { return "connections" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("DELETE /api/v1/connections/{id}", m.closeOne)
	r.Handle("DELETE /api/v1/connections", m.closeMany)
	r.Handle("GET /ws/connections", m.stream)
}

// writeKernelError 把内核错误映射成 HTTP：未运行是 409（状态冲突，不是服务故障），其余 502。
func writeKernelError(w http.ResponseWriter, err error) {
	if errors.Is(err, singbox.ErrNotRunning) {
		httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", "内核未在运行，请先应用配置")
		return
	}
	httpx.WriteError(w, http.StatusBadGateway, "KERNEL_API_FAILED", "访问内核 Clash API 失败")
}

func (m *Module) closeOne(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	snap, err := m.kernel.Connections(r.Context())
	if err != nil {
		writeKernelError(w, err)
		return
	}
	// sing-box 对不存在的 ID 也返回 204，先查快照，避免把“没找到”报成“已断开”。
	if !slices.ContainsFunc(snap.Connections, func(c singbox.Connection) bool { return c.ID == id }) {
		httpx.WriteError(w, http.StatusNotFound, "CONNECTION_NOT_FOUND", "连接不存在或已关闭")
		return
	}
	if err := m.kernel.CloseConnection(r.Context(), id); err != nil {
		writeKernelError(w, err)
		return
	}
	httpx.WriteOK(w)
}

const maxCloseIDs = 10000

func (m *Module) closeMany(w http.ResponseWriter, r *http.Request) {
	// 请求体可选：没有 body 或省略 ids 表示断开全部；ids 为空数组什么都不断开
	// （前端“断开筛选结果”在筛选为空时会发 []，不能误杀全部连接）。
	var body struct {
		IDs *[]string `json:"ids"`
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_BODY", "请求体过大或无法读取")
		return
	}
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &body); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_BODY", "请求体不是合法 JSON")
			return
		}
	}
	if body.IDs != nil && len(*body.IDs) > maxCloseIDs {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_IDS", "一次最多断开 10000 条连接；断开全部请省略 ids")
		return
	}
	snap, err := m.kernel.Connections(r.Context())
	if err != nil {
		writeKernelError(w, err)
		return
	}
	if body.IDs == nil {
		if err := m.kernel.CloseAllConnections(r.Context()); err != nil {
			writeKernelError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]int{"closed": len(snap.Connections)})
		return
	}
	live := make(map[string]bool, len(snap.Connections))
	for _, c := range snap.Connections {
		live[c.ID] = true
	}
	closed := 0
	for _, id := range *body.IDs {
		if !live[id] {
			continue // 已经不在了：不计数
		}
		delete(live, id) // 重复 ID 只算一次
		if err := m.kernel.CloseConnection(r.Context(), id); err != nil {
			writeKernelError(w, err)
			return
		}
		closed++
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]int{"closed": closed})
}

// stream 推送 connectionsSnapshotSchema。握手前先读一次快照：内核未运行直接 409，
// 不升级后推空列表冒充“没有连接”。这次快照只作速度基线，第一帧在一个周期后发出（速度才有意义）。
// 推送中途内核停止或 Clash API 失败，以 1013 关闭（前端显示重连，即断流）。
func (m *Module) stream(w http.ResponseWriter, r *http.Request) {
	if !m.origin.Allow(r.Header.Get("Origin")) {
		httpx.WriteError(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "请求来源不允许")
		return
	}
	first, err := m.fetch()
	if err != nil {
		writeKernelError(w, err)
		return
	}
	conn := httpx.UpgradeWS(w, r, m.origin)
	if conn == nil {
		return
	}
	defer conn.Close()
	key := session.Key(r)
	tr := newTracker(m.containers)
	tr.next(first, time.Now())

	// Ticker 在写慢时自动丢弃错过的 tick：跳帧，不堆积。
	tick := time.NewTicker(m.interval)
	defer tick.Stop()
	lastPing := time.Now()
	for {
		select {
		case <-conn.Gone():
			return
		case <-m.done:
			conn.CloseWith(httpx.WSCloseShutdown, "shutdown")
			return
		case <-tick.C:
		}
		if !m.sessions.KeyValid(key) {
			conn.CloseWith(httpx.WSCloseSessionExpired, "session expired")
			return
		}
		snap, err := m.fetch()
		if err != nil {
			conn.CloseWith(httpx.WSCloseKernelDown, "kernel unavailable")
			return
		}
		if err := conn.Send(tr.next(snap, time.Now())); err != nil {
			return
		}
		if time.Since(lastPing) >= httpx.WSHeartbeat {
			if err := conn.Ping(); err != nil {
				return
			}
			lastPing = time.Now()
		}
	}
}

func (m *Module) fetch() (singbox.Connections, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return m.kernel.Connections(ctx)
}
