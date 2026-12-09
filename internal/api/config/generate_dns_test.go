package config

import (
	"strings"
	"testing"
)

func dnsOf(t *testing.T, in Input) (map[string]any, map[string]map[string]any, []any) {
	t.Helper()
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatalf("errs = %v", errs)
	}
	cfg := parse(t, compact)
	dns := cfg["dns"].(map[string]any)
	servers := map[string]map[string]any{}
	for _, s := range dns["servers"].([]any) {
		m := s.(map[string]any)
		servers[m["tag"].(string)] = m
	}
	return dns, servers, cfg["inbounds"].([]any)
}

func TestGenerateDNSInboundsAndSourceRules(t *testing.T) {
	in := baseInput()
	in.DNSInbound = "127.0.0.1:2054"
	in.DNSServers = []Row{{"tag": "ali", "type": "udp", "address": "223.5.5.5", "enabled": true}}
	in.DNSRules = []Row{
		{"match_type": "source_ip_cidr", "match_values": []any{"172.30.0.12/32"}, "server": "ali", "enabled": true, "disable_cache": true},
		{"match_type": "source_ip_cidr", "match_values": []any{"10.0.0.0/8"}, "server": "ali", "enabled": false},
		{"match_type": "domain_suffix", "match_values": []any{"lan"}, "server": "local-hosts", "enabled": true},
		{"match_type": "source_ip_cidr", "match_values": []any{"172.30.0.13/32"}, "server": "ali", "enabled": true},
	}
	dns, _, inbounds := dnsOf(t, in)
	want := map[string]float64{"dns-in": 2054, "dns-in-src-1": 2055, "dns-in-src-2": 2056}
	got := 0
	for _, ib := range inbounds {
		m := ib.(map[string]any)
		p, ok := want[m["tag"].(string)]
		if !ok {
			continue
		}
		got++
		if m["listen"] != "127.0.0.1" || m["type"] != "direct" || m["listen_port"] != p {
			t.Fatalf("inbound = %v", m)
		}
	}
	if got != 3 {
		t.Fatalf("dns inbounds = %v", inbounds)
	}
	rules := dns["rules"].([]any)
	first := rules[0].(map[string]any)
	sub := first["rules"].([]any)
	if first["type"] != "logical" || first["mode"] != "or" || first["disable_cache"] != true || first["server"] != "ali" ||
		sub[0].(map[string]any)["source_ip_cidr"].([]any)[0] != "172.30.0.12/32" ||
		sub[1].(map[string]any)["inbound"].([]any)[0] != "dns-in-src-1" {
		t.Fatalf("source rule = %v", first)
	}
	if third := rules[2].(map[string]any); third["rules"].([]any)[1].(map[string]any)["inbound"].([]any)[0] != "dns-in-src-2" {
		t.Fatalf("second source rule = %v", third)
	}
	// 默认入站地址只监听回环
	in.DNSInbound = ""
	_, _, inbounds = dnsOf(t, in)
	for _, ib := range inbounds {
		if m := ib.(map[string]any); m["tag"] == "dns-in" && (m["listen"] != "127.0.0.1" || m["listen_port"] != float64(1054)) {
			t.Fatalf("default dns-in = %v", m)
		}
	}
}

func TestGenerateDNSServerAddressMapping(t *testing.T) {
	in := baseInput()
	in.DNSServers = []Row{
		{"tag": "boot", "type": "udp", "address": "223.5.5.5", "server_group": "bootstrap", "enabled": true},
		{"tag": "pub", "type": "doh", "address": "https://doh.pub/dns-query", "server_group": "domestic", "enabled": true},
		{"tag": "custom", "type": "doh", "address": "https://1.1.1.1:8443/q", "enabled": true, "detour": "节点选择"},
		{"tag": "udp5353", "type": "udp", "address": "udp://9.9.9.9:5353", "enabled": true},
		{"tag": "dot", "type": "dot", "address": "tls://8.8.8.8", "enabled": true},
		{"tag": "dhcp", "type": "dhcp", "address": "dhcp://auto", "enabled": true},
		{"tag": "eth", "type": "dhcp", "address": "dhcp://eth0", "enabled": true},
	}
	in.DNSConfig = map[string]any{"cacheEnabled": true, "cacheSize": float64(8192), "strategy": "ipv4_only"}
	dns, s, _ := dnsOf(t, in)
	if s["pub"]["server"] != "doh.pub" || s["pub"]["domain_resolver"] != "boot" || s["pub"]["type"] != "https" {
		t.Fatalf("pub = %v", s["pub"])
	}
	if _, ok := s["pub"]["path"]; ok {
		t.Fatal("默认路径不应写出")
	}
	if c := s["custom"]; c["server_port"] != float64(8443) || c["path"] != "/q" || c["detour"] != "节点选择" {
		t.Fatalf("custom = %v", c)
	}
	if _, ok := s["custom"]["domain_resolver"]; ok {
		t.Fatal("IP 地址的上游不需要 domain_resolver")
	}
	if s["udp5353"]["server_port"] != float64(5353) || s["dot"]["type"] != "tls" {
		t.Fatalf("udp/dot = %v %v", s["udp5353"], s["dot"])
	}
	if _, ok := s["dhcp"]["server"]; ok || s["eth"]["interface"] != "eth0" {
		t.Fatalf("dhcp = %v %v", s["dhcp"], s["eth"])
	}
	if dns["cache_capacity"] != float64(8192) || dns["strategy"] != "ipv4_only" || dns["final"] != "boot" {
		t.Fatalf("dns = %v", dns)
	}
	if _, ok := s["local"]; ok {
		t.Fatal("有直连 IP 上游时不应补 local")
	}
}

func TestGenerateFakeIPExclude(t *testing.T) {
	in := baseInput()
	in.DNSServers = []Row{{"tag": "ali", "type": "udp", "address": "223.5.5.5", "enabled": true}}
	in.DNSConfig = map[string]any{"fakeip": map[string]any{"enabled": true, "inet4Range": "198.18.0.0/15", "inet6Range": "fc00::/18",
		"exclude": []any{"*.lan", "+.stun.*.*", "time.*.com"}}}
	dns, _, _ := dnsOf(t, in)
	rules := dns["rules"].([]any)
	excl := rules[len(rules)-2].(map[string]any)
	regs := excl["domain_regex"].([]any)
	if excl["server"] != "ali" || len(regs) != 3 || regs[0] != `^[^.]+\.lan$` || regs[1] != `^(.+\.)?stun\.[^.]+\.[^.]+$` || regs[2] != `^time\.[^.]+\.com$` {
		t.Fatalf("exclude rule = %v", excl)
	}
	if last := rules[len(rules)-1].(map[string]any); last["server"] != "fakeip" {
		t.Fatalf("fakeip rule = %v", last)
	}
}

func TestGenerateDNSReferenceErrors(t *testing.T) {
	in := baseInput()
	in.DNSServers = []Row{
		{"tag": "ali", "type": "udp", "address": "223.5.5.5", "enabled": true},
		{"tag": "off", "type": "udp", "address": "1.1.1.1", "enabled": false},
		{"tag": "bad", "type": "dot", "address": "https://x", "enabled": true},
	}
	in.DNSConfig = map[string]any{"finalServer": "off"}
	in.DNSRules = []Row{
		{"match_type": "domain", "match_values": []any{"a.com"}, "server": "missing", "enabled": true},
		{"match_type": "rule_set", "match_values": []any{"nope"}, "server": "ali", "enabled": true},
		{"match_type": "domain", "match_values": []any{"b.com"}, "server": "missing-but-disabled", "enabled": false},
	}
	_, _, errs := Generate(in)
	joined := strings.Join(errs, "\n")
	for _, want := range []string{"默认上游「off」", "上游「missing」", "规则集「nope」", "DNS 上游「bad」的地址不正确"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("errs missing %q: %v", want, errs)
		}
	}
	if strings.Contains(joined, "missing-but-disabled") {
		t.Fatalf("停用的规则不应报错: %v", errs)
	}
}

func TestGenerateFetchIncludesDNSDetour(t *testing.T) {
	in := baseInput()
	in.Fetch = FetchInbound{Addr: "127.0.0.1:9091", Password: "tok"}
	in.DNSServers = []Row{{"tag": "cf", "type": "doh", "address": "https://1.1.1.1/dns-query", "detour": "节点选择", "enabled": true}}
	_, compact, errs := Generate(in)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, ib := range parse(t, compact)["inbounds"].([]any) {
		if m := ib.(map[string]any); m["tag"] == "fetch-in" {
			return
		}
	}
	t.Fatal("经代理的 DNS 上游需要 fetch-in 通道")
}
