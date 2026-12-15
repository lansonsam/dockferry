package dnsfront

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// 上游地址解析与可用性测试（/dns/servers/{id}/test）。地址写法与 web/schemas/dns.ts 一致，
// 例如 223.5.5.5、tcp://1.1.1.1:53、tls://8.8.8.8、https://doh.pub/dns-query、quic://dns.quad9.net、dhcp://auto。
// config 生成器也用 ParseServerAddress 拆出 server / server_port / path。

// ServerAddr 是拆开的上游地址。
type ServerAddr struct {
	Host string // 主机名或 IP；dhcp 类型是网卡名或 auto
	Port int    // 0 表示 dhcp
	Path string // 只有 DoH 有
}

var defaultPorts = map[string]int{"udp": 53, "tcp": 53, "dot": 853, "doq": 853, "doh": 443}

// ParseServerAddress 按类型解析地址。
func ParseServerAddress(typ, address string) (ServerAddr, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return ServerAddr{}, errors.New("请输入地址")
	}
	if typ == "dhcp" {
		host := address
		if i := strings.Index(host, "://"); i >= 0 {
			if host[:i] != "dhcp" {
				return ServerAddr{}, errors.New("DHCP 上游的地址写成 dhcp://auto 或 dhcp://网卡名")
			}
			host = host[i+3:]
		}
		host = strings.Trim(host, "/")
		if host == "" {
			host = "auto"
		}
		if strings.ContainsAny(host, " /:") {
			return ServerAddr{}, errors.New("DHCP 网卡名不正确")
		}
		return ServerAddr{Host: host}, nil
	}
	defPort, ok := defaultPorts[typ]
	if !ok {
		return ServerAddr{}, errors.New("不支持的上游类型")
	}
	schemes := map[string][]string{"udp": {"udp"}, "tcp": {"tcp"}, "dot": {"tls"}, "doq": {"quic"}, "doh": {"https"}}[typ]
	if typ == "doh" && !strings.Contains(address, "://") {
		address = "https://" + address
	}
	if !strings.Contains(address, "://") {
		address = schemes[0] + "://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ServerAddr{}, errors.New("地址格式不正确")
	}
	okScheme := false
	for _, s := range schemes {
		okScheme = okScheme || u.Scheme == s
	}
	if !okScheme {
		return ServerAddr{}, fmt.Errorf("%s 上游的地址应以 %s:// 开头或省略协议", typ, schemes[0])
	}
	out := ServerAddr{Host: u.Hostname(), Port: defPort}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return ServerAddr{}, errors.New("端口不正确")
		}
		out.Port = n
	}
	if typ == "doh" {
		out.Path = u.EscapedPath()
		if out.Path == "" || out.Path == "/" {
			out.Path = "/dns-query"
		}
	} else if u.Path != "" && u.Path != "/" {
		return ServerAddr{}, errors.New("地址里不能带路径")
	}
	return out, nil
}

// HostPort 返回 host:port。
func (a ServerAddr) HostPort() string { return net.JoinHostPort(a.Host, strconv.Itoa(a.Port)) }

// ErrProbeUnsupported：该类型无法由面板直接测试（DoQ 需要 QUIC 栈，DHCP 依赖内核所在主机的网卡）。
var ErrProbeUnsupported = errors.New("该类型的上游暂不支持测试")

// Dialer 拨一个连接（直连或经 sing-box 出站的 CONNECT 通道）。
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// ProbeServer 向上游真实发一次查询（example.com A），返回往返耗时。
// 只要上游给出合法应答（NOERROR / NXDOMAIN）就算可用；SERVFAIL、REFUSED、超时都算失败。
// dial 为 nil 时直连；经代理时 dial 只能建 TCP 连接，UDP 上游改用同端口的 TCP 查询。
func ProbeServer(ctx context.Context, typ, address string, dial Dialer, proxied bool) (time.Duration, error) {
	addr, err := ParseServerAddress(typ, address)
	if err != nil {
		return 0, err
	}
	if typ == "doq" || typ == "dhcp" {
		return 0, ErrProbeUnsupported
	}
	if dial == nil {
		d := &net.Dialer{Timeout: 5 * time.Second}
		dial = d.DialContext
	}
	// 外部传入的 ctx 已经带了期限（例如 10 秒的测速选项）时尊重它，不被内部默认值截短；
	// 只有没有期限时才使用默认 8 秒上限。
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
	}
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	q.RecursionDesired = true
	start := time.Now()
	var resp *dns.Msg
	switch typ {
	case "doh":
		resp, err = probeDoH(ctx, addr, q, dial)
	default:
		network := "tcp"
		if typ == "udp" && !proxied {
			network = "udp"
		}
		resp, err = probeConn(ctx, typ, network, addr, q, dial)
	}
	elapsed := time.Since(start)
	if err != nil {
		return 0, err
	}
	if resp.Rcode != dns.RcodeSuccess && resp.Rcode != dns.RcodeNameError {
		return 0, fmt.Errorf("上游返回 %s", dns.RcodeToString[resp.Rcode])
	}
	return elapsed, nil
}

func probeConn(ctx context.Context, typ, network string, addr ServerAddr, q *dns.Msg, dial Dialer) (*dns.Msg, error) {
	raw, err := dial(ctx, network, addr.HostPort())
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(dl)
	}
	c := raw
	if typ == "dot" {
		tc := tls.Client(raw, &tls.Config{ServerName: addr.Host, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		c = tc
	}
	co := &dns.Conn{Conn: c, UDPSize: 4096}
	if err := co.WriteMsg(q); err != nil {
		return nil, err
	}
	resp, err := co.ReadMsg()
	if err != nil {
		return nil, err
	}
	if resp.Id != q.Id {
		return nil, errors.New("应答 ID 不匹配")
	}
	return resp, nil
}

func probeDoH(ctx context.Context, addr ServerAddr, q *dns.Msg, dial Dialer) (*dns.Msg, error) {
	q.Id = 0 // RFC 8484 建议 DoH 用 0，便于缓存
	wire, err := q.Pack()
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:         dial,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 5 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	defer tr.CloseIdleConnections()
	u := url.URL{Scheme: "https", Host: addr.HostPort(), Path: addr.Path}
	if addr.Port == 443 {
		u.Host = addr.Host
		if strings.Contains(addr.Host, ":") {
			u.Host = "[" + addr.Host + "]"
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DoH 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return nil, err
	}
	m := new(dns.Msg)
	if err := m.Unpack(body); err != nil {
		return nil, fmt.Errorf("DoH 应答不是合法的 DNS 报文: %w", err)
	}
	return m, nil
}
