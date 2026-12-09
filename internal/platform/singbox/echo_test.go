package singbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 第一个服务失败（模拟 ipinfo 限流 429）时用下一个；ipinfo 形态的 country 是两位代码。
func TestEgressIPFallback(t *testing.T) {
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"status":429}`, http.StatusTooManyRequests)
	}))
	defer limited.Close()
	ipinfo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ip":"154.92.130.108","city":"Hong Kong","region":"Hong Kong","country":"hk"}`))
	}))
	defer ipinfo.Close()

	l := NewLocal(Options{DataDir: t.TempDir(), EchoAPIs: []string{limited.URL, ipinfo.URL}})
	ip, country, code, err := l.EgressIP(context.Background(), false)
	if err != nil || ip != "154.92.130.108" || code != "HK" || country != "Hong Kong" {
		t.Fatalf("EgressIP = %q %q %q %v", ip, country, code, err)
	}

	// 全部失败：错误里带每个服务的原因，便于排查
	l.EchoAPIs = []string{limited.URL}
	if _, _, _, err := l.EgressIP(context.Background(), false); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("all failed err = %v", err)
	}
}

func TestEgressIPDefaults(t *testing.T) {
	l := NewLocal(Options{DataDir: t.TempDir()})
	if len(l.EchoAPIs) != 2 || !strings.Contains(l.EchoAPIs[1], "ipinfo.io") {
		t.Fatalf("EchoAPIs = %v", l.EchoAPIs)
	}
}
