// Package health：GET /healthz，只表示 Go 进程就绪，不代表 sing-box 或 Docker 健康。
// 阶段：M1（已实现）。依赖：无。
package health

import (
	"net/http"

	"dockferry.local/core/internal/httpx"
)

type Module struct{}

func New() *Module { return &Module{} }

func (*Module) Name() string { return "health" }

func (*Module) Mount(r *httpx.Router) {
	r.Public("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { httpx.WriteOK(w) })
}
