package app

import "testing"

func TestDNSPortFromListen(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want int
	}{
		{Config{DNSListen: "0.0.0.0:1053"}, 1053},
		{Config{DNSListen: ""}, 0},                           // 前端没启用：不劫持
		{Config{DNSListen: "0.0.0.0:1053", DNSPort: 53}, 53}, // 显式配置优先
		{Config{DNSListen: "bad"}, 0},
	} {
		if got := dnsPort(c.cfg); got != c.want {
			t.Fatalf("dnsPort(%+v) = %d, want %d", c.cfg, got, c.want)
		}
	}
}
