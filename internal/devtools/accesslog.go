package devtools

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"dockferry.local/core/internal/httpx"
)

// AccessLog 是开发模式的请求日志：每个请求结束后打印一行
//
//	POST   /api/v1/auth/login                       200   12.0ms  auth · POST /api/v1/auth/login
//	GET    /api/v1/nodes/abc                        501    0.3ms  nodes · GET /api/v1/nodes/{id} · 占位 M2
//
// 只打印方法、路径（不含查询串）、状态码、耗时和匹配到的路由；不打印请求体、查询串、
// Cookie 和请求头，避免把密码、会话或订阅地址写进终端。
// 放在最外层，Origin 拒绝（403）和未知路径也会记录。WebSocket 在连接关闭时记一行，状态记为 101。
// mux 用来在请求没走到路由（例如被 Origin 校验提前拒绝）时补查它本来会匹配的路由。
func AccessLog(next http.Handler, mux *http.ServeMux, routes func() []httpx.RouteInfo, logger *log.Logger) http.Handler {
	byPattern := map[string]httpx.RouteInfo{}
	for _, ri := range routes() {
		byPattern[ri.Pattern] = ri
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		pattern, note := r.Pattern, ""
		if pattern == "" {
			// 中间件提前返回，mux 没有机会写 r.Pattern。
			_, pattern = mux.Handler(r)
			if rec.code() == http.StatusForbidden {
				note = " · Origin 拒绝"
			}
		}
		logger.Print(formatLine(r.Method, r.URL.Path, rec.code(), time.Since(start), pattern, byPattern) + note)
	})
}

func formatLine(method, path string, status int, d time.Duration, pattern string, byPattern map[string]httpx.RouteInfo) string {
	route := "未匹配"
	if ri, ok := byPattern[pattern]; ok {
		route = ri.Module + " · " + ri.Pattern
		if ri.Milestone != "" {
			route += " · 占位 " + ri.Milestone
		}
	} else if strings.HasPrefix(pattern, "GET "+Path) {
		route = "devtools · " + pattern
	} else if pattern != "" && pattern != "/" && pattern != "/api/v1/" && pattern != "/ws/" {
		route = pattern
	}
	return fmt.Sprintf("%-6s %-40s %3d %8s  %s", method, path, status, roundDuration(d), route)
}

func roundDuration(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
}

// statusRecorder 记下状态码；实现 Hijacker（gorilla/websocket 直接断言）和 Flusher，
// 并提供 Unwrap 给 http.ResponseController。
type statusRecorder struct {
	http.ResponseWriter
	status   int
	hijacked bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) code() int {
	switch {
	case s.hijacked:
		return http.StatusSwitchingProtocols
	case s.status == 0:
		return http.StatusOK
	}
	return s.status
}

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("devtools: underlying ResponseWriter does not support hijacking")
	}
	conn, brw, err := h.Hijack()
	if err == nil {
		s.hijacked = true
	}
	return conn, brw, err
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
