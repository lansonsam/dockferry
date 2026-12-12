// Package querylog：GET /ws/dns：实时推送 DNS 查询记录（dnsLogSchema 数组）。
package querylog

import (
	"net/http"
	"time"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/dnsfront"
)

// Source 是查询日志来源。
type Source interface {
	Since(cursor uint64) ([]dnsfront.LogEntry, <-chan struct{})
	Done() <-chan struct{}
}

type Module struct {
	ws     *httpx.WebSockets
	source Source
}

func New(ws *httpx.WebSockets, source Source) *Module {
	return &Module{ws: ws, source: source}
}

func (*Module) Name() string { return "dns.querylog" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /ws/dns", m.ws.Handler(m.stream))
}

func (m *Module) stream(w http.ResponseWriter, r *http.Request) {
	conn := m.ws.Upgrade(w, r)
	if conn == nil {
		return
	}
	defer conn.Close()
	httpx.StreamBatches(conn, m.source.Since, m.source.Done(), httpx.BatchOptions{MaxBatch: 500, Coalesce: 200 * time.Millisecond})
}
