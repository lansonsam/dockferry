package singbox

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeConnectProxy 模拟 sing-box 的 http 入站：校验 Basic 认证后建立 CONNECT 隧道，
// 记录收到的 CONNECT 目标。
func fakeConnectProxy(t *testing.T, user, pass string) (addr string, targets chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	targets = make(chan string, 8)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if req.Method != http.MethodConnect || req.Header.Get("Proxy-Authorization") != want {
					_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
					return
				}
				targets <- req.Host
				up, err := net.Dial("tcp", req.Host)
				if err != nil {
					_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer up.Close()
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
				go func() { _, _ = io.Copy(up, br) }()
				_, _ = io.Copy(c, up)
			}(c)
		}
	}()
	return ln.Addr().String(), targets
}

func writeActiveConfig(t *testing.T, l *Local, proxyAddr, detour, user, pass string) {
	t.Helper()
	host, port, _ := net.SplitHostPort(proxyAddr)
	p, _ := strconv.Atoi(port)
	cfg := map[string]any{
		"inbounds": []any{map[string]any{
			"type": "http", "tag": FetchInboundTag, "listen": host, "listen_port": p,
			"users": []any{map[string]any{"username": user, "password": pass}},
		}},
		"route": map[string]any{"rules": []any{
			map[string]any{"inbound": []string{FetchInboundTag}, "auth_user": []string{user}, "action": "route", "outbound": detour},
			map[string]any{"inbound": []string{FetchInboundTag}, "action": "reject"},
		}},
	}
	data, _ := json.Marshal(cfg)
	if err := os.MkdirAll(l.dir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.configPath(), data, 0600); err != nil {
		t.Fatal(err)
	}
}

// TestRulesetDialerConnect 验证拨号器经 fetch-in 入站的 CONNECT 隧道收发多轮数据
// （tools connect 方案正是在第二次上传时断掉的）。
func TestRulesetDialerConnect(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok:"+r.URL.Path)
	}))
	defer backend.Close()
	l := NewLocal(Options{DataDir: t.TempDir()})
	proxyAddr, targets := fakeConnectProxy(t, "fetch-1", "secret")
	writeActiveConfig(t, l, proxyAddr, "节点选择", "fetch-1", "secret")

	dial, err := l.RulesetDialer(context.Background(), "节点选择")
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 5 * time.Second}
	for _, path := range []string{"/a", "/b"} { // 同一连接上多次请求 = 多轮上传
		resp, err := client.Get(backend.URL + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "ok:"+path {
			t.Fatalf("body = %q", body)
		}
	}
	if got := <-targets; got != strings.TrimPrefix(backend.URL, "http://") {
		t.Fatalf("CONNECT target = %q", got)
	}

	// 配置里没有该出站的通道：如实报错，提示重新应用
	if _, err := l.RulesetDialer(context.Background(), "别的组"); err == nil || !strings.Contains(err.Error(), "重新应用") {
		t.Fatalf("missing route err = %v", err)
	}
	// 密码不对（配置与入站不一致）：内核拒绝，错误带状态码
	writeActiveConfig(t, l, proxyAddr, "节点选择", "fetch-1", "wrong")
	dial, err = l.RulesetDialer(context.Background(), "节点选择")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dial(context.Background(), "tcp", strings.TrimPrefix(backend.URL, "http://")); err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("bad auth err = %v", err)
	}
}

func TestRulesetDialerNoActiveConfig(t *testing.T) {
	l := NewLocal(Options{DataDir: t.TempDir()})
	if _, err := l.RulesetDialer(context.Background(), "节点选择"); err == nil {
		t.Fatal("没有活跃配置时应报错")
	}
}

func TestFetchProxyTokenPersisted(t *testing.T) {
	dir := t.TempDir()
	l := NewLocal(Options{DataDir: dir, ClashAPI: "127.0.0.1:19090"})
	addr, tok := l.FetchProxy()
	if addr != "127.0.0.1:19091" || len(tok) < 32 {
		t.Fatalf("FetchProxy = %q %q", addr, tok)
	}
	info, err := os.Stat(filepath.Join(dir, "singbox", "fetch-token"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Fatal("token 未落盘")
	}
	// 面板重启（新实例）后 token 不变，待应用配置不会凭空出现差异
	if _, again := NewLocal(Options{DataDir: dir, ClashAPI: "127.0.0.1:19090"}).FetchProxy(); again != tok {
		t.Fatalf("token changed across restarts: %q -> %q", tok, again)
	}
	if got := defaultFetchAddr("bad"); got != "127.0.0.1:9091" {
		t.Fatalf("defaultFetchAddr(bad) = %q", got)
	}
}
