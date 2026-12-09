// Package httpx 是所有接口模块共用的 HTTP 工具：JSON 读写、统一错误包络、
// 路由注册（自动加鉴权）和"尚未接入"占位。它不依赖任何业务包。
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
)

// DefaultBodyLimit 是 ReadJSON 的默认请求体上限；导入类接口用 ReadJSONLimit 放宽。
const DefaultBodyLimit = 4096

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func WriteOK(w http.ResponseWriter) {
	WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// WriteError 输出 {error:{code,message}}，前端按 code 显示提示。
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// WriteErrorDetails 同 WriteError，附带 details。
func WriteErrorDetails(w http.ResponseWriter, status int, code, message string, details any) {
	WriteJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message, "details": details}})
}

func NotImplemented(w http.ResponseWriter, r *http.Request) {
	WriteError(w, http.StatusNotImplemented, "NOT_IMPLEMENTED", "该功能尚未接入 Go 后端")
}

func ReadJSON(w http.ResponseWriter, r *http.Request, dest any) bool {
	return ReadJSONLimit(w, r, dest, DefaultBodyLimit)
}

// ReadJSONLimit 只接受 application/json、单个 JSON 值、无未知字段，且不超过 limit 字节。
func ReadJSONLimit(w http.ResponseWriter, r *http.Request, dest any, limit int64) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		WriteError(w, http.StatusUnsupportedMediaType, "VALIDATION_FAILED", "请求需要 application/json")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err = d.Decode(dest); err == nil {
		if err = d.Decode(new(any)); errors.Is(err, io.EOF) {
			return true
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		WriteError(w, http.StatusRequestEntityTooLarge, "VALIDATION_FAILED", "请求体过大")
	} else {
		WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
	}
	return false
}

// PeerIP 返回实际 TCP 对端（通常是 Next）；不信任客户端自报的 X-Forwarded-For。
func PeerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return strings.TrimPrefix(host, "::ffff:")
}

// ExtendDeadline 为耗时长的请求（批量测速、内核重载、下载）延长连接的读写期限。
// 只延长写期限不够：服务器的 ReadTimeout 到期后，net/http 的后台读会报错，接着取消请求 ctx
// 并断开连接，客户端收到 connection reset。所以读期限要一起延长。
// 底层连接不支持期限时（httptest 记录器等）忽略。
func ExtendDeadline(w http.ResponseWriter, d time.Duration) {
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(d)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}
