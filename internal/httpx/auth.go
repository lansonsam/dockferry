package httpx

import (
	"net/http"
	"strings"
)

// API Token 与访问控制的接入点。httpx 不依赖 store：令牌校验和来源判断都是窄接口，
// 由 internal/app 注入 api/tokens、api/access 的实现。

// TokenScope 是 API Token 的权限范围。
type TokenScope string

const (
	ScopeRead  TokenScope = "read"  // 只允许 GET / HEAD（含 WebSocket 握手）
	ScopeWrite TokenScope = "write" // 允许全部方法，但仍不能调用 SessionOnly 路由
)

// TokenVerifier 校验 Authorization: Bearer 里的令牌，返回其范围。
// 实现负责恒定时间比较和 last_used 节流；不能把令牌写进日志。
type TokenVerifier interface {
	VerifyToken(r *http.Request, token string) (TokenScope, bool)
}

// ClientPolicy 判断请求的客户端地址是否允许访问面板（access 模块实现）。
// err 非 nil 表示规则读不出来：按失败关闭处理，返回 503，不放行。
type ClientPolicy interface {
	AllowClient(r *http.Request) (bool, error)
}

// authHooks 由 Router 的所有副本共享（For 复制 Router 时只复制指针）。
type authHooks struct {
	tokens TokenVerifier
}

// UseTokens 启用 Bearer 令牌鉴权。在 Mount 之前或之后调用都可以。
func (r *Router) UseTokens(v TokenVerifier) { r.hooks.tokens = v }

// BearerToken 取出 Authorization 头里的 Bearer 令牌。has 表示请求带了 Authorization 头
// （无论格式对不对）——带了就只按令牌鉴权，不回落到 Cookie。
func BearerToken(r *http.Request) (token string, has bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	scheme, value, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", true
	}
	return strings.TrimSpace(value), true
}

// BearerOnly 表示请求带 Bearer 令牌且不带任何 Cookie。这类请求来自脚本等非浏览器客户端，
// 浏览器跨站无法在不经 CORS 预检的情况下附加 Authorization 头（本服务不响应 CORS），
// 所以不需要 Origin 校验；只要带了 Cookie 就仍按浏览器请求校验 Origin。
func BearerOnly(r *http.Request) bool {
	tok, has := BearerToken(r)
	return has && tok != "" && r.Header.Get("Cookie") == ""
}

// SessionOnly 注册只允许浏览器会话调用的路由：API Token 一律 403。
// 用于令牌管理、访问控制、改密码和会话管理——防止令牌给自己续命、提权或把管理员锁在外面。
func (r *Router) SessionOnly(pattern string, h http.HandlerFunc) {
	r.add(pattern, false, "", r.authorize(h, true))
}

// authorize 是 Handle / SessionOnly / Planned 共用的鉴权：
//   - 带 Authorization 头：只按令牌鉴权（无效 401；SessionOnly 403；只读令牌写操作 403）；
//   - 否则按会话 Cookie。
func (r *Router) authorize(h http.HandlerFunc, sessionOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if tok, has := BearerToken(req); has {
			var scope TokenScope
			ok := false
			if tok != "" && r.hooks.tokens != nil {
				scope, ok = r.hooks.tokens.VerifyToken(req, tok)
			}
			switch {
			case !ok:
				WriteError(w, http.StatusUnauthorized, "TOKEN_INVALID", "API Token 无效或已吊销")
			case sessionOnly:
				WriteError(w, http.StatusForbidden, "TOKEN_FORBIDDEN", "API Token 不能调用此接口，请登录面板后操作")
			case scope != ScopeWrite && req.Method != http.MethodGet && req.Method != http.MethodHead:
				WriteError(w, http.StatusForbidden, "TOKEN_READ_ONLY", "只读 API Token 不能修改数据")
			default:
				h(w, req)
			}
			return
		}
		if !r.guard.Authenticate(req) {
			WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "请先登录")
			return
		}
		h(w, req)
	}
}

// ClientGate 在最外层按客户端地址拦截：/healthz 不受限（容器健康检查），其余路径都检查。
func ClientGate(p ClientPolicy, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p != nil && r.URL.Path != "/healthz" {
			ok, err := p.AllowClient(r)
			if err != nil {
				WriteError(w, http.StatusServiceUnavailable, "ACCESS_UNAVAILABLE", "访问控制规则读取失败，暂时拒绝访问")
				return
			}
			if !ok {
				WriteError(w, http.StatusForbidden, "ACCESS_DENIED", "当前地址不在允许访问的网段内")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
