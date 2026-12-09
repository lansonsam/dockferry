package netfilter

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type call struct {
	stdin string
	args  string
}

type fakeRunner struct {
	calls []call
	out   map[string]string // 命令前缀 → 输出
	fail  map[string]error
}

func (f *fakeRunner) Run(_ context.Context, stdin []byte, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call{string(stdin), line})
	for k, e := range f.fail {
		if strings.HasPrefix(line, k) {
			return "", e
		}
	}
	for k, v := range f.out {
		if strings.HasPrefix(line, k) {
			return v, nil
		}
	}
	return "", nil
}

func TestRuleset(t *testing.T) {
	s, err := Ruleset(Spec{Bridge: "df0", TProxyPort: 17893, DNSPort: 1053})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"table inet dockferry {}\ndelete table inet dockferry\n", // 原子替换
		`iifname "df0" meta l4proto { tcp, udp } th dport 53 redirect to :1053`,
		`iifname != "df0" return`,
		"ip daddr @bypass4 return",
		"tproxy ip to :17893 meta mark set 0x1d0 accept",
		"tproxy ip to :17893 meta mark set 0x1d0 accept\n\t\tmeta l4proto { tcp, udp } drop\n", // fail-closed：内核没监听时不能落到直连
		"100.64.0.0/10", "192.168.0.0/16",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("ruleset 缺少 %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "198.18") {
		t.Fatal("FakeIP 段不能被绕过")
	}
	// 不劫持 DNS 时没有 dns 链，也不跳过 53
	s, _ = Ruleset(Spec{Bridge: "df0", TProxyPort: 17893})
	if strings.Contains(s, "chain dns") || strings.Contains(s, "dport 53") {
		t.Fatalf("DNSPort=0 仍劫持 53:\n%s", s)
	}
	for _, bad := range []Spec{{Bridge: `df0" accept`, TProxyPort: 1}, {Bridge: "df0", TProxyPort: 0}, {Bridge: "averyveryverylongbridge", TProxyPort: 1}} {
		if _, err := Ruleset(bad); err == nil {
			t.Fatalf("非法参数未拒绝: %+v", bad)
		}
	}
}

func TestApplyIdempotentAndSafe(t *testing.T) {
	f := &fakeRunner{out: map[string]string{}}
	m := NewWithRunner(f)
	spec := Spec{Bridge: "df0", TProxyPort: 17893, DNSPort: 1053}
	if err := m.Apply(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	joined := ""
	for _, c := range f.calls {
		joined += c.args + "\n"
	}
	if !strings.Contains(joined, "ip -4 rule add fwmark 0x1d0 iif df0 lookup 233 priority 5100") ||
		!strings.Contains(joined, "ip -4 route replace local 0.0.0.0/0 dev lo table 233") {
		t.Fatalf("calls:\n%s", joined)
	}
	// 已存在时不重复添加
	f.calls = nil
	f.out["ip -4 rule show priority 5100"] = "5100:\tfrom all fwmark 0x1d0 iif df0 lookup 233\n"
	if err := m.Apply(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if strings.Contains(c.args, "rule add") {
			t.Fatal("规则已存在仍重复添加")
		}
	}
	// 旧版本留下的不带 iif 的规则（Tailscale 开了 src_valid_mark 时会让包被当成 martian 丢掉）：替换
	f.calls = nil
	f.out["ip -4 rule show priority 5100"] = "5100:\tfrom all fwmark 0x1d0 lookup 233\n"
	if err := m.Apply(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	joined = ""
	for _, c := range f.calls {
		joined += c.args + "\n"
	}
	if !strings.Contains(joined, "ip -4 rule del priority 5100") || !strings.Contains(joined, "rule add fwmark 0x1d0 iif df0 lookup 233") {
		t.Fatalf("旧规则没有被替换:\n%s", joined)
	}
	// 优先级被别人占了：拒绝覆盖
	f.out["ip -4 rule show priority 5100"] = "5100:\tfrom all lookup 99\n"
	if err := m.Apply(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "拒绝覆盖") {
		t.Fatalf("err = %v", err)
	}
	// 从不触碰 Tailscale 的优先级 / 表 52
	for _, c := range f.calls {
		for _, p := range []string{"5210", "5230", "5250", "5270", "table 52 ", "lookup 52"} {
			if strings.Contains(c.args+" ", p) {
				t.Fatalf("触碰了 Tailscale 规则: %s", c.args)
			}
		}
	}
}

func TestApplyNftFailure(t *testing.T) {
	f := &fakeRunner{fail: map[string]error{"nft -f": errors.New("Error: Could not process rule: No such file or directory")}}
	if err := NewWithRunner(f).Apply(context.Background(), Spec{Bridge: "df0", TProxyPort: 1}); err == nil || !strings.Contains(err.Error(), "nftables") {
		t.Fatalf("err = %v", err)
	}
}

func TestStatusAndRemove(t *testing.T) {
	spec := Spec{Bridge: "df0", TProxyPort: 17893, DNSPort: 1053}
	script, _ := Ruleset(spec)
	f := &fakeRunner{out: map[string]string{
		"nft list table inet dockferry": script,
		"ip -4 rule show priority 5100": "5100:\tfrom all fwmark 0x1d0 iif df0 lookup 233",
		"ip -4 route show table 233":    "local default dev lo scope host",
	}}
	m := NewWithRunner(f)
	for _, c := range m.Status(context.Background(), spec) {
		if !c.OK {
			t.Fatalf("check %+v", c)
		}
	}
	// 端口变了 → 漂移
	bad := false
	for _, c := range m.Status(context.Background(), Spec{Bridge: "df0", TProxyPort: 9999, DNSPort: 1053}) {
		bad = bad || !c.OK
	}
	if !bad {
		t.Fatal("端口不一致没有报漂移")
	}
	f.calls = nil
	if err := m.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	joined := ""
	for _, c := range f.calls {
		joined += c.args + "|" + c.stdin + "\n"
	}
	if !strings.Contains(joined, "delete table inet dockferry") || !strings.Contains(joined, "ip -4 rule del priority 5100") || !strings.Contains(joined, "route flush table 233") {
		t.Fatalf("remove calls:\n%s", joined)
	}
}

func TestValidPrefix(t *testing.T) {
	if p, err := ValidPrefix("172.30.0.5/24"); err != nil || p.String() != "172.30.0.0/24" {
		t.Fatalf("%v %v", p, err)
	}
	for _, bad := range []string{"8.8.8.0/24", "172.30.0.0/8", "fd00::/64", "abc"} {
		if _, err := ValidPrefix(bad); err == nil {
			t.Fatalf("%s 应被拒绝", bad)
		}
	}
}
