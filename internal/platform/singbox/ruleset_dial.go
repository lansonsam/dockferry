package singbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 面板经指定出站下载（规则集 detour）的通道：生成器在活跃配置里放一个只监听回环的
// http 入站 fetch-in，每个被引用的出站一个用户，路由规则按 auth_user 送到对应出站。
// 面板对它发 HTTP CONNECT。
//
// 不用 `sing-box tools connect`：它从 stdin 读第一块数据后上传方向就断了
// （Linux splice EAGAIN / Windows WSAENOTSOCK），TLS 握手需要多轮往返，必然失败。

// FetchInboundTag 是生成器写入的下载入站 tag；两边必须一致。
const FetchInboundTag = "fetch-in"

// FetchProxy 返回 fetch-in 入站的监听地址和认证密码（config 生成器写进配置）。
// 密码持久化在数据目录（0600），面板重启后不变，待应用的配置不会因此出现无意义的差异。
// 读写失败返回空密码：生成器据此不生成 fetch-in，经代理刷新如实报“请重新应用配置”。
func (l *Local) FetchProxy() (addr, password string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fetchToken == "" {
		token, err := loadOrCreateToken(filepath.Join(l.dir(), "fetch-token"))
		if err != nil {
			return l.FetchAddr, ""
		}
		l.fetchToken = token
	}
	return l.FetchAddr, l.fetchToken
}

func loadOrCreateToken(path string) (string, error) {
	if data, err := os.ReadFile(path); err == nil {
		if t := strings.TrimSpace(string(data)); len(t) >= 32 {
			return t, nil
		}
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		return "", err
	}
	return token, nil
}

// defaultFetchAddr 由 Clash API 地址推出：同一主机、端口 +1。
func defaultFetchAddr(clashAPI string) string {
	host, port, err := net.SplitHostPort(clashAPI)
	if err != nil {
		return "127.0.0.1:9091"
	}
	p, err := strconv.Atoi(port)
	if err != nil || p <= 0 || p >= 65535 {
		return "127.0.0.1:9091"
	}
	return net.JoinHostPort(host, strconv.Itoa(p+1))
}

// RulesetDialer 返回经活跃配置里指定出站连接目标的拨号器。
// 凭据、端口和出站映射都从活跃配置读：内核里跑的是什么，就用什么。
// 目标地址由调用方（netfetch）解析校验后以 IP:端口传入，CONNECT 不再让内核解析域名。
func (l *Local) RulesetDialer(ctx context.Context, detour string) (func(context.Context, string, string) (net.Conn, error), error) {
	raw, err := l.ActiveConfig(ctx)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("内核没有活跃配置")
	}
	proxyAddr, user, pass, err := fetchRoute(raw, detour)
	if err != nil {
		return nil, err
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	return func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		return dialConnect(dialCtx, proxyAddr, addr, auth)
	}, nil
}

// fetchRoute 在活跃配置里找 fetch-in 入站和送往 detour 的路由规则。
func fetchRoute(raw []byte, detour string) (addr, user, pass string, err error) {
	var cfg struct {
		Inbounds []struct {
			Type   string `json:"type"`
			Tag    string `json:"tag"`
			Listen string `json:"listen"`
			Port   int    `json:"listen_port"`
			Users  []struct {
				Username string `json:"username"`
				Password string `json:"password"`
			} `json:"users"`
		} `json:"inbounds"`
		Route struct {
			Rules []struct {
				Inbound  []string `json:"inbound"`
				AuthUser []string `json:"auth_user"`
				Outbound string   `json:"outbound"`
			} `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", "", "", errors.New("活跃配置不是合法 JSON")
	}
	for _, r := range cfg.Route.Rules {
		if len(r.Inbound) == 1 && r.Inbound[0] == FetchInboundTag && r.Outbound == detour && len(r.AuthUser) == 1 {
			user = r.AuthUser[0]
			break
		}
	}
	if user == "" {
		return "", "", "", fmt.Errorf("活跃配置里没有经「%s」下载的通道，请重新应用配置", detour)
	}
	for _, in := range cfg.Inbounds {
		if in.Tag != FetchInboundTag || in.Type != "http" || in.Port <= 0 {
			continue
		}
		for _, u := range in.Users {
			if u.Username == user {
				host := in.Listen
				if host == "" || host == "0.0.0.0" || host == "::" {
					host = "127.0.0.1"
				}
				return net.JoinHostPort(host, strconv.Itoa(in.Port)), user, u.Password, nil
			}
		}
	}
	return "", "", "", errors.New("活跃配置里的下载入站不完整，请重新应用配置")
}

// dialConnect 连到本机 fetch-in 入站并发 CONNECT；成功后返回的连接直接承载目标流量。
func dialConnect(ctx context.Context, proxyAddr, target, auth string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("连接内核下载入站失败: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\nProxy-Authorization: " + auth + "\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("内核下载入站响应异常: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("内核拒绝了下载连接（HTTP %d）", resp.StatusCode)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		// CONNECT 成功前服务端不该发隧道数据；真有残留就带着读，不丢字节。
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
