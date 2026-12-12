package app

import (
	"log"
	"net/http"
	"net/netip"

	"dockferry.local/core/internal/api/access"
	"dockferry.local/core/internal/api/tokens"
	"dockferry.local/core/internal/devtools"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/session"
)

// 令牌校验和来源过滤必须复用管理接口的实例，确保配置修改立即生效。
func (a *App) mountHTTP(trusted []netip.Prefix, dev bool, deps dependencies) {
	tokenAPI := tokens.New(tokensStore{a.db}, a.logs)
	accessAPI := access.New(resourceStore{a.db}, a.session, trusted)
	mux := http.NewServeMux()
	a.router = httpx.NewRouter(mux, a.session)
	a.router.UseTokens(tokenAPI)
	a.ws = a.router.WebSockets(a.origin, func(r *http.Request) bool {
		return a.session.KeyValid(session.Key(r))
	})
	a.mounted = a.modules(deps, tokenAPI, accessAPI)
	for _, m := range a.mounted {
		m.Mount(a.router.For(m.Name()))
	}
	if dev {
		devtools.Mount(mux, a.origin.String(), a.router.Routes)
		a.logs.Info("core", "开发模式：API 调试台已启用 "+devtools.Path)
	}
	// 没有任何模块认领的路径：/api/v1 与 /ws 下先鉴权再 501，其余 404。
	mux.HandleFunc("/api/v1/", a.router.RequireSession(httpx.NotImplemented))
	mux.HandleFunc("/ws/", a.router.RequireSession(httpx.NotImplemented))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "接口不存在")
	})
	a.handler = httpx.ClientGate(accessAPI, a.middleware(mux))
	if dev {
		a.handler = devtools.AccessLog(a.handler, mux, a.router.Routes, log.Default())
	}
}

func (a *App) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Next 转发时会改变 Host；只信任配置允许的浏览器 Origin（见 httpx.Origins）。
		// 只带 Bearer 令牌、不带 Cookie 的请求来自脚本，不做 Origin 校验（理由见 httpx.BearerOnly）。
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !httpx.BearerOnly(r) && !a.origin.Allow(r.Header.Get("Origin")) {
			httpx.WriteError(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "请求来源不允许")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) Handler() http.Handler { return a.handler }

// Routes 返回所有模块注册的路由（含占位），用于启动日志和测试。
func (a *App) Routes() []httpx.RouteInfo { return a.router.Routes() }
