package app

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/api/access"
	"dockferry.local/core/internal/api/tokens"
	"dockferry.local/core/internal/devtools"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/session"
)

// clientIPResolver 是 access 模块提供的客户端地址解析能力（可信代理判断 + X-Forwarded-For）。
type clientIPResolver interface {
	ClientIP(r *http.Request) (netip.Addr, bool)
}

// 令牌校验和来源过滤必须复用管理接口的实例，确保配置修改立即生效。
func (a *App) mountHTTP(trusted []netip.Prefix, dev bool, deps dependencies) {
	tokenAPI := tokens.New(tokensStore{a.db}, a.logs)
	accessAPI := access.New(resourceStore{a.db}, a.session, trusted)
	mux := http.NewServeMux()
	a.router = httpx.NewRouter(mux, appGuard{a})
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
	// 向导提交边界：middleware 先做 Origin 校验等；wizardGateOnMux 在 ServeMux 匹配写入 r.Pattern 后
	// 再按路由模板获取读锁 / 写锁，覆盖整个 handler 执行期间。
	a.clientIPResolver = accessAPI
	a.handler = a.accessLog(httpx.ClientGate(accessAPI, a.middleware(a.wizardGateOnMux(mux))), mux)
	if dev {
		a.handler = devtools.AccessLog(a.handler, mux, a.router.Routes, log.Default())
	}
}

// wizardGateOnMux 包装 ServeMux，使向导提交边界在路由匹配完成后、进入 handler 前生效：
//   - 经 AllowWizard 白名单放行的非 GET 写请求持读锁；
//   - POST /api/v1/setup/complete 从校验 SetupReady 到 FinishSetup 落盘完成持写锁。
//
// 这样同一浏览器两个标签页并发提交向导写操作与最终完成时，不会出现「校验通过后、签发会话前
// 又混入未应用草稿」的窗口：完成流程会等所有在途向导写入结束后再复核，并在持写锁期间独占提交。
//
// 注意：
//   - 只读 r.Pattern 判断路由模板：Pattern 是 ServeMux 在路由匹配时唯一写入 r 的东西，
//     用 mux.Handler(r) 另取 handler 不会填充命名通配符（r.PathValue 为空），所以必须把请求交回 mux.ServeHTTP。
func (a *App) wizardGateOnMux(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 先让 ServeMux 做一次「只匹配不改写」的路由判定：用 mux.Handler 拿到模板。
		_, pattern := mux.Handler(r)
		if a.session.SetupPending() && r.Method != http.MethodGet && r.Method != http.MethodHead && a.wizard != nil && a.wizard.Allows(pattern) {
			a.wizardMu.RLock()
			defer a.wizardMu.RUnlock()
		}
		mux.ServeHTTP(w, r)
	})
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
		if a.session.SetupPending() && (r.Header.Get("Authorization") != "" || r.URL.Path == "/api/v1/auth/login") {
			httpx.WriteError(w, http.StatusLocked, "SETUP_IN_PROGRESS", "当前正在初始化，禁止访问")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// accessLog 常驻记录面板 API / WS 访问日志到日志缓冲（source = "access"）。
// 安全边界：只记录方法、纯路径（不含查询串）、状态码、耗时、来源 IP 和模块名，
// 绝不记录请求体、查询参数、Cookie、Authorization 或凭据。
// 优先记录路由模板；未知路径按解码后的纯路径记录并限长（同时由 logbuf.Add 统一转义控制字符）。
func (a *App) accessLog(next http.Handler, mux *http.ServeMux) http.Handler {
	byPattern := map[string]string{}
	for _, ri := range a.router.Routes() {
		byPattern[ri.Pattern] = ri.Module
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &accessRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		code := rec.code()
		dur := time.Since(start)
		pattern := r.Pattern
		if pattern == "" {
			_, pattern = mux.Handler(r)
		}
		mod := byPattern[pattern]
		ip := a.clientIP(r)
		level := "debug"
		switch {
		case code >= 500:
			level = "error"
		case code >= 400:
			level = "warn"
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			level = "info"
		case code == http.StatusSwitchingProtocols:
			level = "info"
		}
		// 已匹配路由模板时记录模板（不暴露具体资源 ID / 未知路径）；否则记录限长后的纯路径。
		// 兜底路由（/api/v1/ 与 /）的 pattern 是 ServeMux 的 catch-all，不是真实路由，按未知路径处理。
		display := pattern
		if display == "" || display == "/api/v1/" || display == "/" || display == "/ws/" {
			display = truncatePath(r.URL.Path)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s %s %d %s", r.Method, display, code, formatAccessDur(dur))
		if ip != "" {
			fmt.Fprintf(&b, " · %s", ip)
		}
		if mod != "" {
			fmt.Fprintf(&b, " [%s]", mod)
		}
		a.logs.Add(level, "access", b.String())
	})
}

// maxPathLen 是未知路径在访问日志里的最大字符数：拒绝 / 404 请求的路径来自外部输入，不能无界。
const maxPathLen = 200

func truncatePath(p string) string {
	if p == "" {
		return "/"
	}
	if utf8.RuneCountInString(p) <= maxPathLen {
		return p
	}
	r := []rune(p)
	return string(r[:maxPathLen]) + "…"
}

// clientIP 返回访问日志用的客户端地址：经可信代理转发时用 X-Forwarded-For 解析出的真实客户端，
// 否则是 TCP 对端地址（与 access 模块的访问控制同源）。
func (a *App) clientIP(r *http.Request) string {
	if a.clientIPResolver != nil {
		if ip, ok := a.clientIPResolver.ClientIP(r); ok {
			return ip.String()
		}
	}
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	return ip
}

func formatAccessDur(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
}

type accessRecorder struct {
	http.ResponseWriter
	status   int
	hijacked bool
}

func (s *accessRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *accessRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *accessRecorder) code() int {
	switch {
	case s.hijacked:
		return http.StatusSwitchingProtocols
	case s.status == 0:
		return http.StatusOK
	}
	return s.status
}

func (s *accessRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("app: ResponseWriter does not support hijacking")
	}
	conn, brw, err := h.Hijack()
	if err == nil {
		s.hijacked = true
	}
	return conn, brw, err
}

func (s *accessRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *accessRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (a *App) Handler() http.Handler { return a.handler }

// Routes 返回所有模块注册的路由（含占位），用于启动日志和测试。
func (a *App) Routes() []httpx.RouteInfo { return a.router.Routes() }

type appGuard struct{ app *App }

func (g appGuard) Authenticate(r *http.Request) bool {
	return g.app.session.Authenticate(r) || g.app.wizard.AllowWizard(r)
}
