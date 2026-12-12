// Package logs：GET /ws/logs，推送日志批次（logLineSchema 数组）。
package logs

import (
	"net/http"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/logbuf"
)

type Source interface {
	Since(cursor uint64) ([]logbuf.Line, <-chan struct{})
	Done() <-chan struct{}
}

type Module struct {
	ws     *httpx.WebSockets
	source Source
}

func New(ws *httpx.WebSockets, source Source) *Module {
	return &Module{ws: ws, source: source}
}

func (*Module) Name() string { return "logs" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /ws/logs", m.ws.Handler(m.stream))
}

func (m *Module) stream(w http.ResponseWriter, r *http.Request) {
	conn := m.ws.Upgrade(w, r)
	if conn == nil {
		return
	}
	defer conn.Close()
	httpx.StreamBatches(conn, m.source.Since, m.source.Done(), httpx.BatchOptions{})
}
