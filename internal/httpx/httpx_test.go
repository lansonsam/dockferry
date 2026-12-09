package httpx

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 复现：服务器 ReadTimeout 到期后后台读报错，请求 ctx 被取消、连接被断开（客户端 connection reset）。
// 处理函数用 ExtendDeadline 延长读写期限后，长请求能正常拿到响应。
func TestExtendDeadlineSurvivesReadTimeout(t *testing.T) {
	slow := func(extend bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if extend {
				ExtendDeadline(w, 5*time.Second)
			}
			select {
			case <-time.After(800 * time.Millisecond):
				WriteOK(w)
			case <-r.Context().Done():
			}
		}
	}
	run := func(extend bool) error {
		srv := httptest.NewUnstartedServer(slow(extend))
		srv.Config.ReadTimeout = 300 * time.Millisecond
		srv.Config.WriteTimeout = 300 * time.Millisecond
		srv.Start()
		defer srv.Close()
		resp, err := http.Post(srv.URL, "application/json", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		if err == nil && resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		return err
	}
	if err := run(false); err == nil {
		t.Fatal("不延长期限时应当失败（否则这个测试复现不了原问题）")
	}
	if err := run(true); err != nil {
		t.Fatalf("延长期限后仍失败: %v", err)
	}
}
