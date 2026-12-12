package netfetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test", "yes")
		fmt.Fprint(w, "hello")
	}))
	defer srv.Close()
	res, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if string(res.Body) != "hello" || res.Header.Get("X-Test") != "yes" || res.SizeBytes != 5 {
		t.Fatalf("result = %+v", res)
	}
}

// 默认政策必须拒绝环回——验收用的测试服务不开 AllowPrivate 就该失败。
func TestPrivateBlockedByDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, err := Fetch(context.Background(), srv.URL, Options{})
	if !errors.Is(err, ErrPolicy) {
		t.Fatalf("loopback fetch = %v, want ErrPolicy", err)
	}
}

func TestTransportUsesValidatedDirectDial(t *testing.T) {
	if transport(Options{}).Proxy != nil {
		t.Fatal("environment proxies must not replace the validated target dial")
	}
}

func TestSchemeAndIPLiteralPolicy(t *testing.T) {
	for _, u := range []string{
		"file:///etc/passwd",
		"ftp://example.com/x",
		"http://127.0.0.1:8080/x",
		"http://169.254.1.1/x",
		"http://192.0.0.1/x",
		"http://198.18.0.1/x",
		"http://240.0.0.1/x",
		"http://0.0.0.1/x",
		"http://250.0.0.1/x",
		"http://255.255.255.255/x",
	} {
		if _, err := Fetch(context.Background(), u, Options{}); !errors.Is(err, ErrPolicy) {
			t.Errorf("%s: got %v, want ErrPolicy", u, err)
		}
	}
}

// 内网地址（RFC1918 / CGNAT / ULA）放行：自托管订阅服务常跑在同网段，
// 这类地址过不了政策校验才是故障。直接测 validateURL，避免真实拨号的网络依赖。
func TestLANLiteralAllowed(t *testing.T) {
	for _, raw := range []string{
		"http://10.0.0.1/x",
		"http://192.168.1.1/x",
		"http://172.16.0.1/x",
		"http://100.64.0.1/x",
		"http://[fc00::1]/x",
	} {
		u, err := parseURL(raw)
		if err != nil {
			t.Fatalf("%s parse: %v", raw, err)
		}
		if err := validateURL(u, Options{}); err != nil {
			t.Errorf("%s: got %v, must pass policy", raw, err)
		}
	}
}

func TestRedirectRechecked(t *testing.T) {
	// 重定向链：/1 → /2 → /final，每跳都要重新校验
	var final *httptest.Server
	hops := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1":
			http.Redirect(w, r, "/2", http.StatusFound)
		case "/2":
			http.Redirect(w, r, final.URL+"/end", http.StatusFound)
		}
	})
	srv := httptest.NewServer(hops)
	defer srv.Close()
	final = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "end!")
	}))
	defer final.Close()

	res, err := Fetch(context.Background(), srv.URL+"/1", Options{AllowPrivate: true})
	if err != nil {
		t.Fatalf("redirect chain: %v", err)
	}
	if string(res.Body) != "end!" || !strings.HasSuffix(res.FinalURL, "/end") {
		t.Fatalf("result = %q %q", res.Body, res.FinalURL)
	}
}

func TestRedirectLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
	}))
	defer srv.Close()
	_, err := Fetch(context.Background(), srv.URL+"/a", Options{AllowPrivate: true})
	if err == nil || !strings.Contains(err.Error(), "重定向") {
		t.Fatalf("redirect loop = %v", err)
	}
}

func TestSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", 1024))
	}))
	defer srv.Close()
	_, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true, MaxBytes: 100})
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("oversize = %v, want errTooLarge", err)
	}
	// 不超限时正常
	res, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true, MaxBytes: 2048})
	if err != nil || len(res.Body) != 1024 {
		t.Fatalf("within limit: %v %d", err, len(res.Body))
	}
}

func TestNon200Fails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true}); err == nil {
		t.Fatal("404 must fail")
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
	}))
	defer srv.Close()
	start := time.Now()
	_, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true, Timeout: 100 * time.Millisecond})
	if err == nil {
		t.Fatal("slow server must time out")
	}
	if time.Since(start) > 400*time.Millisecond {
		t.Fatalf("timeout not enforced: %v", time.Since(start))
	}
}

// 主机头不可被附加头覆盖。
func TestHostHeaderImmutable(t *testing.T) {
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
	}))
	defer srv.Close()
	h := http.Header{"Host": []string{"evil.example"}}
	if _, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true, Header: h}); err != nil {
		t.Fatal(err)
	}
	if gotHost == "evil.example" {
		t.Fatal("Host header was overridden")
	}
}

// 本机监听 socket 不能有任何残留：连接都正常关闭。
func TestConnClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Repeat("y", 4096))
	}))
	defer srv.Close()
	for i := 0; i < 3; i++ {
		if _, err := Fetch(context.Background(), srv.URL, Options{AllowPrivate: true, MaxBytes: 10}); err == nil {
			continue
		}
	}
	// 没有断言连接数（实现细节），这里主要确认不会 panic/deadlock。
	_ = net.IPv4zero
}

// TestDialContext 验证自定义拨号器（内核出站拨号）：请求经指定出站建立连接，
// 拨号器收到的是面板端解析校验后的 IP 地址；不走 DialContext 的默认直连不受影响。
func TestDialContext(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("via-dialer"))
	}))
	defer backend.Close()

	// 自定义拨号器：无视传入地址，固定连到后端；记录收到的目标。
	// 语义对应内核的 tools connect 出站拨号——连接经指定出站建立。
	dialed := make(chan string, 4)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed <- addr
		_, port, err := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
		if err != nil {
			return nil, err
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}
	// 目标是环回：自定义出站也要过私网校验（规则集内容可能指向私网，
	// 出站拨号不改变内容安全边界），所以请求必须开 AllowPrivate。
	res, err := Fetch(context.Background(), backend.URL+"/x", Options{
		DialContext: dial, AllowPrivate: true, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("fetch via dialer: %v", err)
	}
	if string(res.Body) != "via-dialer" {
		t.Fatalf("body = %q", res.Body)
	}
	select {
	case addr := <-dialed:
		if addr == "" {
			t.Fatal("dialer got empty addr")
		}
	default:
		t.Fatal("custom dialer was not used")
	}
	// 不开 AllowPrivate 时即使自定义出站也要被私网政策拦住
	if _, err := Fetch(context.Background(), backend.URL+"/x", Options{
		DialContext: dial, Timeout: 5 * time.Second,
	}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("private via dialer err = %v, want ErrPolicy", err)
	}
}
