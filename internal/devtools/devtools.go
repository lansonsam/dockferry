// Package devtools 是开发模式下的 API 调试台（conf.yaml 里 dev: true 时由 internal/app 挂载）。
//
//	GET /api/v1/_debug                 调试页面（单文件 HTML，内嵌在二进制里；不带斜杠，避免和 Next 的去斜杠重定向打架）
//	GET /api/v1/_debug/routes          全部已注册路由 + 文档（docs.go）+ 左侧导航分组
//	GET /api/v1/_debug/direct/{path…}  在 Go 内部转发不在 /api/v1 下的 GET 接口（/healthz、/version）
//
// 放在 /api/v1 下是为了让 Next 的同源转发自动覆盖它：从 http://localhost:3000/api/v1/_debug
// 打开时，页面与面板同源，复用登录 Cookie，写请求和 WebSocket 都能通过 Origin 校验，
// 不需要为调试放宽任何安全检查。调试台本身不绕过鉴权：除公开接口外仍要先登录。
//
// 这几条路由不需要登录（只在开发模式存在）：页面和文档不含数据，路由清单前端代码里本来就有；
// direct 只转发已注册的 GET 路由，目标路由自己的鉴权照常生效。
// 它们直接挂在 mux 上，不进入 httpx.Router 的路由表，不影响启动日志和路由合同测试。
package devtools

import (
	_ "embed"
	"net/http"
	"strings"

	"dockferry.local/core/internal/httpx"
)

//go:embed index.html
var page []byte

const Path = "/api/v1/_debug"

// Route 是 /routes 返回的一项。
type Route struct {
	Module    string `json:"module"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	Public    bool   `json:"public"`
	Milestone string `json:"milestone,omitempty"` // 非空表示占位（501）
	WebSocket bool   `json:"websocket"`
	Direct    bool   `json:"direct"` // 不在 /api/v1、/ws 下，调试台要经 /_debug/direct 调用
	Doc       *Doc   `json:"doc,omitempty"`
}

func toRoute(ri httpx.RouteInfo) Route {
	method, path, _ := strings.Cut(ri.Pattern, " ")
	r := Route{
		Module: ri.Module, Method: method, Path: path, Public: ri.Public, Milestone: ri.Milestone,
		WebSocket: strings.HasPrefix(path, "/ws/"),
		Direct:    !strings.HasPrefix(path, "/api/v1/") && !strings.HasPrefix(path, "/ws/"),
	}
	if d, ok := docs[ri.Pattern]; ok {
		r.Doc = &d
	}
	return r
}

// Mount 把调试台挂到 mux 上。origin 是配置的面板 Origin（页面据此提示是否同源）；
// routes 在请求时调用，返回当前全部路由。
func Mount(mux *http.ServeMux, origin string, routes func() []httpx.RouteInfo) {
	mux.HandleFunc("GET "+Path+"/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, Path, http.StatusFound)
	})
	mux.HandleFunc("GET "+Path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self' ws: wss:; frame-ancestors 'none'")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("GET "+Path+"/routes", func(w http.ResponseWriter, _ *http.Request) {
		infos := routes()
		out := make([]Route, 0, len(infos))
		for _, ri := range infos {
			out = append(out, toRoute(ri))
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"origin": origin, "groups": groups, "routes": out})
	})
	// Next 只转发 /api/v1 和 /ws，/healthz、/version 从 3000 端口访问会落到 Next 自己的页面上。
	// 这里在 Go 内部把请求交给 mux，只允许已注册、不在 /api/v1 和 /ws 下的 GET 路由。
	mux.HandleFunc("GET "+Path+"/direct/{path...}", func(w http.ResponseWriter, r *http.Request) {
		target := "/" + r.PathValue("path")
		allowed := false
		for _, ri := range routes() {
			if rt := toRoute(ri); rt.Direct && rt.Method == http.MethodGet && rt.Path == target {
				allowed = true
				break
			}
		}
		if !allowed {
			httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "只能转发不在 /api/v1 下的已注册 GET 接口")
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path, r2.URL.RawPath, r2.RequestURI, r2.Pattern = target, "", target, ""
		mux.ServeHTTP(w, r2)
	})
}
