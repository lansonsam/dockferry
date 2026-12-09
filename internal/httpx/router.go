package httpx

import (
	"net/http"
	"strings"
)

// Module 是一个接口文件夹（internal/api/<名字>）对外暴露的唯一东西。
// 模块之间互不 import；它们需要的能力由 internal/app 通过构造函数注入。
type Module interface {
	Name() string
	Mount(r *Router)
}

// Guard 判断请求是否带有有效会话（由 internal/session 实现）。
type Guard interface {
	Authenticate(r *http.Request) bool
}

// RouteInfo 记录已注册的路由，供启动日志和测试核对。
type RouteInfo struct {
	Module    string
	Pattern   string
	Public    bool
	Milestone string // 非空表示占位，返回 501
}

// Router 包装 http.ServeMux：默认所有路由都要登录，公开路由必须显式声明。
type Router struct {
	mux    *http.ServeMux
	guard  Guard
	module string
	routes *[]RouteInfo
	hooks  *authHooks // Bearer 令牌校验（auth.go），所有副本共享
}

func NewRouter(mux *http.ServeMux, guard Guard) *Router {
	return &Router{mux: mux, guard: guard, routes: new([]RouteInfo), hooks: &authHooks{}}
}

// For 返回给某个模块用的 Router，注册的路由会记到该模块名下。
func (r *Router) For(module string) *Router {
	c := *r
	c.module = module
	return &c
}

// Handle 注册需要登录的路由，pattern 形如 "GET /api/v1/nodes/{id}"。
func (r *Router) Handle(pattern string, h http.HandlerFunc) {
	r.add(pattern, false, "", r.RequireSession(h))
}

// Public 注册无需登录的路由（初始化、登录、健康检查）。
func (r *Router) Public(pattern string, h http.HandlerFunc) {
	r.add(pattern, true, "", h)
}

// Planned 把尚未实现的接口先占住：先鉴权，再返回 501 NOT_IMPLEMENTED 和所属阶段。
func (r *Router) Planned(milestone string, patterns ...string) {
	h := func(w http.ResponseWriter, req *http.Request) {
		WriteErrorDetails(w, http.StatusNotImplemented, "NOT_IMPLEMENTED", "该功能尚未接入 Go 后端",
			map[string]string{"module": r.module, "milestone": milestone})
	}
	for _, p := range patterns {
		r.add(p, false, milestone, r.RequireSession(h))
	}
}

// RequireSession 要求有效会话或有效 API Token（规则见 auth.go 的 authorize）。
func (r *Router) RequireSession(h http.HandlerFunc) http.HandlerFunc { return r.authorize(h, false) }

func (r *Router) add(pattern string, public bool, milestone string, h http.HandlerFunc) {
	if !strings.Contains(pattern, " ") {
		panic("httpx: route pattern needs a method: " + pattern)
	}
	r.mux.HandleFunc(pattern, h)
	*r.routes = append(*r.routes, RouteInfo{Module: r.module, Pattern: pattern, Public: public, Milestone: milestone})
}

func (r *Router) Routes() []RouteInfo { return append([]RouteInfo(nil), *r.routes...) }
