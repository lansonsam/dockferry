package dnsfront

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func TestParseServerAddress(t *testing.T) {
	cases := []struct {
		typ, addr string
		want      ServerAddr
	}{
		{"udp", "223.5.5.5", ServerAddr{Host: "223.5.5.5", Port: 53}},
		{"udp", "udp://1.1.1.1:5353", ServerAddr{Host: "1.1.1.1", Port: 5353}},
		{"tcp", "tcp://[2400:3200::1]:53", ServerAddr{Host: "2400:3200::1", Port: 53}},
		{"dot", "tls://8.8.8.8", ServerAddr{Host: "8.8.8.8", Port: 853}},
		{"doh", "https://doh.pub/dns-query", ServerAddr{Host: "doh.pub", Port: 443, Path: "/dns-query"}},
		{"doh", "https://1.1.1.1:8443/custom", ServerAddr{Host: "1.1.1.1", Port: 8443, Path: "/custom"}},
		{"doh", "dns.google", ServerAddr{Host: "dns.google", Port: 443, Path: "/dns-query"}},
		{"doq", "quic://dns.quad9.net", ServerAddr{Host: "dns.quad9.net", Port: 853}},
		{"dhcp", "dhcp://auto", ServerAddr{Host: "auto"}},
		{"dhcp", "dhcp://eth0", ServerAddr{Host: "eth0"}},
	}
	for _, c := range cases {
		got, err := ParseServerAddress(c.typ, c.addr)
		if err != nil || got != c.want {
			t.Fatalf("%s %s = %+v, %v", c.typ, c.addr, got, err)
		}
	}
	for _, bad := range [][2]string{{"udp", "https://1.1.1.1"}, {"dot", "tls://8.8.8.8/x"}, {"udp", "1.1.1.1:99999"}, {"doh", ""}, {"smtp", "x"}} {
		if _, err := ParseServerAddress(bad[0], bad[1]); err == nil {
			t.Fatalf("%v should fail", bad)
		}
	}
}

func startTCPUpstream(t *testing.T, rcode int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := &dns.Server{Listener: ln, NotifyStartedFunc: func() { close(started) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetRcode(r, rcode)
		_ = w.WriteMsg(m)
	})}
	go func() { _ = srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return ln.Addr().String()
}

func TestProbeServer(t *testing.T) {
	up := startUpstream(t, "127.0.0.1:0", "203.0.113.1", 60)
	d, err := ProbeServer(context.Background(), "udp", up.addr, nil, false)
	if err != nil || d <= 0 {
		t.Fatalf("udp probe = %v, %v", d, err)
	}
	tcp := startTCPUpstream(t, dns.RcodeSuccess)
	if _, err := ProbeServer(context.Background(), "tcp", "tcp://"+tcp, nil, false); err != nil {
		t.Fatalf("tcp probe: %v", err)
	}
	// 经代理时 UDP 上游改用 TCP：拨号器只会收到 tcp
	var network string
	dial := func(ctx context.Context, n, addr string) (net.Conn, error) {
		network = n
		return (&net.Dialer{}).DialContext(ctx, "tcp", tcp)
	}
	if _, err := ProbeServer(context.Background(), "udp", "198.51.100.1", dial, true); err != nil || network != "tcp" {
		t.Fatalf("proxied udp probe: %v network %q", err, network)
	}
	refused := startTCPUpstream(t, dns.RcodeRefused)
	if _, err := ProbeServer(context.Background(), "tcp", refused, nil, false); err == nil {
		t.Fatal("REFUSED 应判为失败")
	}
	if _, err := ProbeServer(context.Background(), "doq", "quic://dns.quad9.net", nil, false); err != ErrProbeUnsupported {
		t.Fatalf("doq = %v", err)
	}
	// 没有服务的端口：失败而不是挂住
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	dead := pc.LocalAddr().String()
	pc.Close()
	start := time.Now()
	if _, err := ProbeServer(context.Background(), "tcp", dead, nil, false); err == nil || time.Since(start) > 9*time.Second {
		t.Fatalf("dead = %v", err)
	}
}
