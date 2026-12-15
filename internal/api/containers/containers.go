// Package containers：容器：列表、详情、加入/移出代理网络（立即生效，确认实际状态后才报成功）、重启。
//
// 阶段：M3。
// 依赖：Gateway（internal/gateway：Docker + nftables 编排）、Monitor（实时速度、24 小时流量、连接；可为 nil）、
// DNSLog（最近 DNS 查询；可为 nil）
// 事件：gateway 发布 container.changed；出站变化记草稿并发布 config.draft.changed
package containers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"dockferry.local/core/internal/gateway"
	"dockferry.local/core/internal/httpx"
)

// Gateway 是本模块需要的容器编排能力。
type Gateway interface {
	Containers(ctx context.Context) ([]gateway.ContainerView, error)
	Container(ctx context.Context, id string) (gateway.ContainerDetail, error)
	SetProxy(ctx context.Context, id string, enabled bool, outbound string) (gateway.ContainerView, int64, error)
	Restart(ctx context.Context, id string) error
	InjectDNS(ctx context.Context, id string) (string, error)
}

// Monitor 提供按容器名聚合的实时速度、24 小时流量和当前连接（M5 实现；nil 时为空）。
type Monitor interface {
	ContainerSpeeds(ctx context.Context) map[string][2]float64 // name → [up, down] 字节/秒
	ContainerTraffic24h(ctx context.Context, name string) []TrafficPoint
	ContainerConnections(ctx context.Context, name string) []Conn
}

// DNSLog 提供某个容器最近的 DNS 查询（M4 实现；nil 时为空）。
type DNSLog interface {
	RecentByClient(name string, limit int) []DNSEntry
}

type TrafficPoint struct {
	T    string `json:"t"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

type Conn struct {
	ID    string `json:"id"`
	Host  string `json:"host"`
	Rule  string `json:"rule"`
	Chain string `json:"chain"`
	Up    int64  `json:"up"`
	Down  int64  `json:"down"`
}

type DNSEntry struct {
	Time   string `json:"time"`
	Domain string `json:"domain"`
	QType  string `json:"qtype"`
	Status string `json:"status"`
	Answer string `json:"answer"`
}

type Module struct {
	gw  Gateway
	mon Monitor
	dns DNSLog
}

func New(gw Gateway, mon Monitor, dns DNSLog) *Module { return &Module{gw: gw, mon: mon, dns: dns} }

func (*Module) Name() string { return "containers" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/containers", m.list)
	r.Handle("GET /api/v1/containers/{id}", m.get)
	r.Handle("PUT /api/v1/containers/{id}/proxy", m.setProxy)
	r.Handle("POST /api/v1/containers/{id}/restart", m.restart)
	r.Handle("POST /api/v1/containers/{id}/dns/inject", m.injectDNS)
}

// item 是 containerSchema：编排视图 + 实时速度。
type item struct {
	gateway.ContainerView
	UpSpeed   float64 `json:"upSpeed"`
	DownSpeed float64 `json:"downSpeed"`
}

func (m *Module) withSpeed(v gateway.ContainerView, speeds map[string][2]float64) item {
	sp := speeds[v.Name]
	return item{ContainerView: v, UpSpeed: sp[0], DownSpeed: sp[1]}
}

func (m *Module) speeds(ctx context.Context) map[string][2]float64 {
	if m.mon == nil {
		return nil
	}
	return m.mon.ContainerSpeeds(ctx)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	list, err := m.gw.Containers(r.Context())
	if !writeErr(w, err) {
		return
	}
	sp := m.speeds(r.Context())
	out := make([]item, 0, len(list))
	for _, c := range list {
		out = append(out, m.withSpeed(c, sp))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	v, err := m.gw.Container(r.Context(), r.PathValue("id"))
	if !writeErr(w, err) {
		return
	}
	detail := struct {
		item
		Traffic24h    []TrafficPoint `json:"traffic24h"`
		RecentDNS     []DNSEntry     `json:"recentDns"`
		Connections   []Conn         `json:"connections"`
		Env           []string       `json:"env"`
		ConfiguredDNS []string       `json:"configuredDns"`
	}{
		item:       m.withSpeed(v.ContainerView, m.speeds(r.Context())),
		Traffic24h: []TrafficPoint{}, RecentDNS: []DNSEntry{}, Connections: []Conn{},
		Env: v.Env, ConfiguredDNS: v.ConfiguredDNS,
	}
	if m.mon != nil {
		if t := m.mon.ContainerTraffic24h(r.Context(), v.Name); t != nil {
			detail.Traffic24h = t
		}
		if c := m.mon.ContainerConnections(r.Context(), v.Name); c != nil {
			detail.Connections = c
		}
	}
	if m.dns != nil {
		if d := m.dns.RecentByClient(v.Name, 50); d != nil {
			detail.RecentDNS = d
		}
	}
	if detail.Env == nil {
		detail.Env = []string{}
	}
	if detail.ConfiguredDNS == nil {
		detail.ConfiguredDNS = []string{}
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (m *Module) setProxy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled  *bool   `json:"enabled"`
		Outbound *string `json:"outbound"`
	}
	if !httpx.ReadJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil || body.Outbound == nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确：需要 enabled 和 outbound")
		return
	}
	v, _, err := m.gw.SetProxy(r.Context(), r.PathValue("id"), *body.Enabled, strings.TrimSpace(*body.Outbound))
	if !writeErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.withSpeed(v, m.speeds(r.Context())))
}

func (m *Module) restart(w http.ResponseWriter, r *http.Request) {
	if !writeErr(w, m.gw.Restart(r.Context(), r.PathValue("id"))) {
		return
	}
	httpx.WriteOK(w)
}

func (m *Module) injectDNS(w http.ResponseWriter, r *http.Request) {
	httpx.ExtendDeadline(w, 2*time.Minute)
	newID, err := m.gw.InjectDNS(r.Context(), r.PathValue("id"))
	if !writeErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"id": newID})
}

// writeErr 把编排错误映射成 HTTP；没有错误时返回 true。
// 错误消息都是网关产出的中文脱敏说明（不含原始守护进程报错与宿主机路径），直接展示。
// 容器相关接口的冲突/参数错误使用稳定的 DNS 注入错误码（DNS_INJECT_*），其余错误码按原有约定。
func writeErr(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	var ge *gateway.Error
	msg := "Docker 操作失败，请查看面板日志"
	if errors.As(err, &ge) {
		msg = ge.Msg
	}
	switch {
	case errors.Is(err, gateway.ErrUnsupported):
		httpx.WriteError(w, http.StatusServiceUnavailable, "GATEWAY_UNAVAILABLE", msg)
	case errors.Is(err, gateway.ErrInvalid):
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", msg)
	case errors.Is(err, gateway.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", msg)
	case errors.Is(err, gateway.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", msg)
	default:
		httpx.WriteError(w, http.StatusBadGateway, "DOCKER_FAILED", msg)
	}
	return false
}
