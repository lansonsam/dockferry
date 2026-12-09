// Package version：版本与构建信息。
// GET /version 直接访问后端时用；GET /api/v1/version 经 Next 转发给前端用。两者都无需登录。
// 阶段：M2（已实现）。依赖：buildinfo、platform/singbox（内核版本，经窄接口注入）。
package version

import (
	"context"
	"net/http"

	"dockferry.local/core/internal/buildinfo"
	"dockferry.local/core/internal/httpx"
)

// Kernel 是版本信息需要的内核能力（platform/singbox 实现）。
type Kernel interface {
	Available() bool
	Running() bool
	Version(ctx context.Context) (string, error)
}

type Module struct {
	kernel Kernel
}

// New 组装版本模块。kernel 为 nil（未配置 sing-box）时响应里 singbox 为 null。
func New(kernel Kernel) *Module { return &Module{kernel: kernel} }

func (*Module) Name() string { return "version" }

func (m *Module) Mount(r *httpx.Router) {
	r.Public("GET /version", m.get)
	r.Public("GET /api/v1/version", m.get)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	// 内核不可用、读取失败都如实返回 null（字段本身就是 nullable 的探测信息）；
	// 版本命令只做一次（内核实现里有缓存），这个路由开销可以忽略。
	var singbox any
	if m.kernel != nil && m.kernel.Available() {
		if v, err := m.kernel.Version(r.Context()); err == nil {
			singbox = map[string]any{"version": v, "running": m.kernel.Running()}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"dockferry": buildinfo.Get(),
		"singbox":   singbox,
	})
}
