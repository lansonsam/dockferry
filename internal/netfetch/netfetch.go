// Package netfetch：出站 HTTP 客户端，订阅、规则集、过滤列表的远程拉取共用。
//
// 政策：只允许 http/https；先解析再拨号，拒绝私网/环回目标；重定向逐跳重新校验（≤5 跳）；
// 响应体和总超时硬上限；TLS 必须验证。AllowPrivate 仅供测试（验收服务跑在 loopback）。
package netfetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

// ErrPolicy：违反出站政策（scheme、私网、重定向超限）。
var ErrPolicy = errors.New("fetch blocked by policy")

// Options 调整单次抓取。零值即安全默认值。
type Options struct {
	// MaxBytes 响应体上限，默认 4 MiB。超出按失败处理，不留半截数据。
	MaxBytes int64
	// Timeout 整次抓取（含重定向）的总时限，默认 20 秒。
	Timeout time.Duration
	// AllowPrivate 允许私网/环回目标。只应在测试里打开——验收用测试服务跑在 loopback。
	AllowPrivate bool
	// Header 附加请求头（例如订阅的 User-Agent 偏好）。不允许覆盖 Host。
	Header http.Header
	// DialContext 通过指定出站连接已校验的目标 IP。HTTP Host 和 TLS 校验继续使用原域名。
	DialContext func(context.Context, string, string) (net.Conn, error)
}

// Result 是一次成功抓取的结果。
type Result struct {
	Body      []byte
	FinalURL  string // 重定向往后的最终地址
	Header    http.Header
	SizeBytes int
}

const (
	defaultMaxBytes = 4 << 20
	maxRedirects    = 5
)

var errTooLarge = errors.New("response too large")

// Fetch 抓取 url；errors.Is(err, ErrPolicy) 可区分政策拒绝和网络失败。
func Fetch(ctx context.Context, rawURL string, opts Options) (*Result, error) {
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = defaultMaxBytes
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	client := &http.Client{
		Transport: transport(opts),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("%w: 重定向超过 %d 次", ErrPolicy, maxRedirects)
			}
			if len(req.Response.Header.Get("Location")) == 0 {
				return errors.New("redirect without location")
			}
			return validateURL(req.URL, opts)
		},
	}
	defer client.CloseIdleConnections()

	u, err := parseURL(rawURL)
	if err != nil {
		return nil, err
	}
	if err := validateURL(u, opts); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dockferry/0.1")
	for k, vs := range opts.Header {
		if k == "Host" {
			continue
		}
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("远程返回 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, opts.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > opts.MaxBytes {
		return nil, fmt.Errorf("%w: 超过 %d 字节上限", errTooLarge, opts.MaxBytes)
	}
	return &Result{Body: body, FinalURL: resp.Request.URL.String(), Header: resp.Header, SizeBytes: len(body)}, nil
}

func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("地址格式不正确: %w", err)
	}
	return u, nil
}

// transport 的拨号器先解析、校验，再将选中的 IP 交给直连或指定出站。
func transport(opts Options) *http.Transport {
	dial := opts.DialContext
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	t := &http.Transport{
		// 直连已校验的目标，避免由环境代理代为解析域名。
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		// 任何一个解析结果是私网就整体拒绝（只挑公网结果连等于没防）；直连选中的 IP，避免二次解析。
		if !opts.AllowPrivate {
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if a, ok := netip.AddrFromSlice(ip); ok && isPrivate(a.Unmap()) {
					return nil, fmt.Errorf("%w: 目标是私网或环回地址 %s", ErrPolicy, a.Unmap())
				}
			}
			if len(ips) > 0 {
				host = ips[0].String()
			}
		}
		return dial(ctx, network, net.JoinHostPort(host, port))
	}
	return t
}

func isPrivate(ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.Is4() {
		b := ip.As4()
		switch {
		case b[0] == 10: // 10/8
			return true
		case b[0] == 172 && b[1] >= 16 && b[1] <= 31: // 172.16/12
			return true
		case b[0] == 192 && b[1] == 168: // 192.168/16
			return true
		case b[0] == 100 && b[1] >= 64 && b[1] <= 127: // CGNAT 100.64/10
			return true
		case b[0] == 169 && b[1] == 254: // 链路本地（双重保险）
			return true
		case b[0] == 192 && b[1] == 0 && b[2] == 0: // IETF 协议分配
			return true
		case b[0] == 198 && (b[1] == 18 || b[1] == 19): // 基准测试网段
			return true
		}
		return false
	}
	// IPv6：ULA fc00::/7
	if ip.Is6() {
		b := ip.As16()
		if b[0]&0xfe == 0xfc {
			return true
		}
	}
	return false
}

func validateURL(u *url.URL, opts Options) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: 只允许 http/https", ErrPolicy)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("%w: 地址缺少主机名", ErrPolicy)
	}
	// URL 里直接写 IP 的，在拨号前就挡住；域名在拨号时按解析结果检查。
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && isPrivate(ip.Unmap()) && !opts.AllowPrivate {
		return fmt.Errorf("%w: 目标是私网或环回地址 %s", ErrPolicy, ip)
	}
	return nil
}
