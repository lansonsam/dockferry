package httpx

import (
	"net/http"
	"strconv"
)

// ProbeOptions 只允许在本次请求中选用预设地址，不改面板常规设置，也不接受任意探测目标。
func ProbeOptions(w http.ResponseWriter, r *http.Request, target string, timeout int) (string, int, bool) {
	q := r.URL.Query()
	if raw := q.Get("timeoutMs"); raw != "" {
		switch raw {
		case "2000", "3000", "5000", "10000":
			timeout, _ = strconv.Atoi(raw)
		default:
			WriteError(w, 400, "VALIDATION_FAILED", "不支持的测速超时")
			return "", 0, false
		}
	}
	if raw := q.Get("target"); raw != "" {
		switch raw {
		case "https://www.gstatic.com/generate_204", "https://cp.cloudflare.com/generate_204", "https://www.apple.com/library/test/success.html":
			target = raw
		default:
			WriteError(w, 400, "VALIDATION_FAILED", "不支持的测速地址")
			return "", 0, false
		}
	}
	return target, timeout, true
}
