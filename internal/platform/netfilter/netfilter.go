// Package netfilter 是 Linux 路由与防火墙适配层（M3）：nftables、TPROXY、策略路由。
//
// 只增删项目自己的表和规则：nftables 表 inet dockferry、ip rule 优先级 RulePriority、
// 路由表 RouteTable。不碰 Tailscale 的 ip rule 5210–5270 / 路由表 52，
// 不全局清理宿主机策略或防火墙。初版不为受管网络启用 IPv6。
//
// 数据流：受管网桥（如 df0）进来的流量
//   - 目的端口 53（TCP/UDP）→ nat 重定向到 core 的 DNS 前端（DNSPort）；
//   - 目的地址是私网 / 本机 / 组播（bypass4）→ 放行，按宿主机路由正常转发；
//   - 其余 TCP/UDP → TPROXY 到 sing-box 的 tproxy 入站（TProxyPort），打标记 Mark；
//     策略路由把带标记的包送到本机（RouteTable 里 local 0.0.0.0/0 dev lo）。
package netfilter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
)

const (
	Table        = "dockferry" // nftables 表名（family inet）
	Mark         = 0x1d0       // TPROXY 标记；不与 Tailscale 的 0xff0000 掩码位重叠
	RouteTable   = 233         // 策略路由表；不是 Tailscale 的 52
	RulePriority = 5100        // ip rule 优先级：排在 Tailscale 5210–5270 之前，
	// 即使 Tailscale 启用 exit node（表 52 出现默认路由），透明代理的包也先回本机
)

// 保留区间：代码层面再校验一次，防止常量被误改。
func init() {
	if RulePriority >= 5210 && RulePriority <= 5270 || RouteTable == 52 {
		panic("netfilter: 规则优先级 / 路由表与 Tailscale 冲突")
	}
}

// bypass4 是不经代理的目的地址：私网、CGNAT（含 Tailscale 100.64/10）、本机、链路本地、组播、保留段。
// FakeIP 段（198.18.0.0/15）故意不在里面——它必须进 sing-box。
var bypass4 = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
}

// Spec 是要下发的透明代理参数。
type Spec struct {
	Bridge     string // 受管网桥名，如 df0
	TProxyPort int    // sing-box tproxy 入站端口
	DNSPort    int    // core DNS 前端端口（0 表示不劫持 DNS）
}

func (s Spec) validate() error {
	if s.Bridge == "" || strings.ContainsAny(s.Bridge, "\" \t\n;{}") || len(s.Bridge) > 15 {
		return fmt.Errorf("网桥名不合法: %q", s.Bridge)
	}
	if s.TProxyPort <= 0 || s.TProxyPort > 65535 {
		return fmt.Errorf("tproxy 端口不合法: %d", s.TProxyPort)
	}
	if s.DNSPort < 0 || s.DNSPort > 65535 {
		return fmt.Errorf("DNS 端口不合法: %d", s.DNSPort)
	}
	return nil
}

// Ruleset 生成 nft -f 的脚本：先确保表存在再删除重建，整个脚本是一个事务，
// 不会出现“删了旧表、新表没建上”的中间状态。
func Ruleset(s Spec) (string, error) {
	if err := s.validate(); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %s {}\ndelete table inet %s\n", Table, Table)
	fmt.Fprintf(&b, "table inet %s {\n", Table)
	fmt.Fprintf(&b, "\tset bypass4 {\n\t\ttype ipv4_addr\n\t\tflags interval\n\t\telements = { %s }\n\t}\n", strings.Join(bypass4, ", "))
	if s.DNSPort > 0 {
		fmt.Fprintf(&b, "\tchain dns {\n\t\ttype nat hook prerouting priority dstnat; policy accept;\n")
		fmt.Fprintf(&b, "\t\tiifname %q meta l4proto { tcp, udp } th dport 53 redirect to :%d\n\t}\n", s.Bridge, s.DNSPort)
	}
	fmt.Fprintf(&b, "\tchain proxy {\n\t\ttype filter hook prerouting priority mangle; policy accept;\n")
	fmt.Fprintf(&b, "\t\tiifname != %q return\n", s.Bridge)
	fmt.Fprintf(&b, "\t\tmeta nfproto != ipv4 return\n")
	if s.DNSPort > 0 {
		b.WriteString("\t\tmeta l4proto { tcp, udp } th dport 53 return\n")
	}
	b.WriteString("\t\tip daddr @bypass4 return\n")
	fmt.Fprintf(&b, "\t\tmeta l4proto { tcp, udp } tproxy ip to :%d meta mark set 0x%x accept\n", s.TProxyPort, Mark)
	// fail-closed：sing-box 没在监听时 tproxy 找不到套接字，规则不生效，包会继续往下按宿主机路由
	// 直接转发出去（NAS 实测停掉 core 后容器出口变成直连 IP）。这里兜底丢弃，宁可断网也不泄漏。
	b.WriteString("\t\tmeta l4proto { tcp, udp } drop\n\t}\n")
	b.WriteString("}\n")
	return b.String(), nil
}

// Runner 执行系统命令（参数数组，不经 shell）；测试注入替身。
type Runner interface {
	Run(ctx context.Context, stdin []byte, name string, args ...string) (stdout string, err error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

// Manager 下发和撤销透明代理规则。
type Manager struct {
	run Runner
}

func New() *Manager { return &Manager{run: execRunner{}} }

// NewWithRunner 用于测试。
func NewWithRunner(r Runner) *Manager { return &Manager{run: r} }

// Apply 幂等下发：nft 表（原子替换）+ ip rule + 路由表。
func (m *Manager) Apply(ctx context.Context, s Spec) error {
	script, err := Ruleset(s)
	if err != nil {
		return err
	}
	if _, err := m.run.Run(ctx, []byte(script), "nft", "-f", "-"); err != nil {
		return fmt.Errorf("下发 nftables 规则失败: %w", err)
	}
	if err := m.ensureRule(ctx, s.Bridge); err != nil {
		return err
	}
	if _, err := m.run.Run(ctx, nil, "ip", "-4", "route", "replace", "local", "0.0.0.0/0", "dev", "lo", "table", strconv.Itoa(RouteTable)); err != nil {
		return fmt.Errorf("写入策略路由表失败: %w", err)
	}
	return nil
}

// ruleSpec 是本项目的策略路由：只匹配从受管网桥进来、带 TPROXY 标记的包。
//
// 必须带 iif：Tailscale 会把 net.ipv4.conf.all.src_valid_mark 设为 1，反向路径校验也带着标记查路由。
// 不限 iif 时反查同样命中表 233 的 local default，容器的源地址被当成本机地址，包按 martian 丢弃
// （NAS 实测：SYN 进了 TPROXY 却到不了 INPUT）。反查时 iif 是 lo，限定 iif 后不会命中这条规则。
func ruleSpec(bridge string) string {
	return fmt.Sprintf("fwmark 0x%x iif %s lookup %d", Mark, bridge, RouteTable)
}

// ensureRule 保证优先级 RulePriority 上恰好是本项目的规则：没有就添加；是本项目的旧形式
// （fwmark + 表 233，但 iif 不同或没有 iif）就替换；别人的规则拒绝覆盖。
func (m *Manager) ensureRule(ctx context.Context, bridge string) error {
	prio := strconv.Itoa(RulePriority)
	out, err := m.run.Run(ctx, nil, "ip", "-4", "rule", "show", "priority", prio)
	if err != nil {
		return fmt.Errorf("读取策略路由失败: %w", err)
	}
	cur := strings.TrimSpace(out)
	if strings.Contains(cur, ruleSpec(bridge)) && strings.Count(cur, "\n") == 0 {
		return nil
	}
	if cur != "" {
		if !ownRule(cur) {
			return fmt.Errorf("优先级 %d 上已有不是 DockFerry 的策略路由（%s），拒绝覆盖", RulePriority, cur)
		}
		for range strings.Split(cur, "\n") {
			if _, err := m.run.Run(ctx, nil, "ip", "-4", "rule", "del", "priority", prio); err != nil {
				return fmt.Errorf("替换旧的策略路由失败: %w", err)
			}
		}
	}
	args := []string{"-4", "rule", "add", "fwmark", fmt.Sprintf("0x%x", Mark), "iif", bridge, "lookup", strconv.Itoa(RouteTable), "priority", prio}
	if _, err := m.run.Run(ctx, nil, "ip", args...); err != nil {
		return fmt.Errorf("添加策略路由失败: %w", err)
	}
	return nil
}

// ownRule 判断优先级 RulePriority 上的每一行都是本项目的规则（标记和路由表都对得上）。
func ownRule(out string) bool {
	for _, l := range strings.Split(out, "\n") {
		if !strings.Contains(l, fmt.Sprintf("fwmark 0x%x", Mark)) || !strings.Contains(l, fmt.Sprintf("lookup %d", RouteTable)) {
			return false
		}
	}
	return true
}

// Remove 撤销本项目的全部规则（不存在也不报错）。
func (m *Manager) Remove(ctx context.Context) error {
	var errs []error
	if _, err := m.run.Run(ctx, []byte(fmt.Sprintf("table inet %s {}\ndelete table inet %s\n", Table, Table)), "nft", "-f", "-"); err != nil {
		errs = append(errs, err)
	}
	out, _ := m.run.Run(ctx, nil, "ip", "-4", "rule", "show", "priority", strconv.Itoa(RulePriority))
	if cur := strings.TrimSpace(out); cur != "" && ownRule(cur) {
		for range strings.Split(cur, "\n") {
			if _, err := m.run.Run(ctx, nil, "ip", "-4", "rule", "del", "priority", strconv.Itoa(RulePriority)); err != nil {
				errs = append(errs, err)
				break
			}
		}
	}
	_, _ = m.run.Run(ctx, nil, "ip", "-4", "route", "flush", "table", strconv.Itoa(RouteTable))
	return errors.Join(errs...)
}

// Check 是一项状态检查（对应前端 networkSchema.nftables）。
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// Status 核对实际状态：表和链在不在、端口对不对、策略路由在不在。
func (m *Manager) Status(ctx context.Context, s Spec) []Check {
	checks := []Check{}
	out, err := m.run.Run(ctx, nil, "nft", "list", "table", "inet", Table)
	if err != nil {
		checks = append(checks, Check{"nftables 表 inet " + Table, false, "不存在：" + firstLine(err.Error())})
	} else {
		checks = append(checks, Check{"nftables 表 inet " + Table, true, "已下发"})
		tp := fmt.Sprintf("tproxy ip to :%d", s.TProxyPort)
		checks = append(checks, check("TPROXY → sing-box :"+strconv.Itoa(s.TProxyPort), strings.Contains(out, tp) && strings.Contains(out, fmt.Sprintf("iifname != %q", s.Bridge)), "规则与网桥 "+s.Bridge))
		if s.DNSPort > 0 {
			checks = append(checks, check("DNS 劫持 → :"+strconv.Itoa(s.DNSPort), strings.Contains(out, fmt.Sprintf("redirect to :%d", s.DNSPort)), "53 端口重定向到 DNS 前端"))
		}
	}
	rule, _ := m.run.Run(ctx, nil, "ip", "-4", "rule", "show", "priority", strconv.Itoa(RulePriority))
	checks = append(checks, check(fmt.Sprintf("策略路由 优先级 %d", RulePriority), strings.Contains(rule, ruleSpec(s.Bridge)), fmt.Sprintf("fwmark 0x%x iif %s → 表 %d", Mark, s.Bridge, RouteTable)))
	route, _ := m.run.Run(ctx, nil, "ip", "-4", "route", "show", "table", strconv.Itoa(RouteTable))
	checks = append(checks, check(fmt.Sprintf("路由表 %d", RouteTable), strings.Contains(route, "local default dev lo") || strings.Contains(route, "local 0.0.0.0/0 dev lo"), "local default dev lo"))
	return checks
}

func check(name string, ok bool, detail string) Check {
	if !ok {
		detail = "缺失或与预期不一致（" + detail + "），可执行修复"
	}
	return Check{Name: name, OK: ok, Detail: detail}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// ValidPrefix 校验受管网络子网：IPv4、长度 16–28、私网段。
func ValidPrefix(subnet string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("子网格式不正确，例如 172.30.0.0/24")
	}
	if p.Bits() < 16 || p.Bits() > 28 {
		return netip.Prefix{}, fmt.Errorf("子网长度需在 /16 到 /28 之间")
	}
	if !p.Addr().IsPrivate() {
		return netip.Prefix{}, fmt.Errorf("子网必须是私网地址段")
	}
	return p.Masked(), nil
}

// CheckScript 用 nft -c 让内核校验脚本（不提交任何改动），用于环境检查。
func (m *Manager) CheckScript(ctx context.Context, script string) (string, error) {
	return m.run.Run(ctx, []byte(script), "nft", "-c", "-f", "-")
}

// Sysctl 读取一个内核参数（只读）。
func (m *Manager) Sysctl(ctx context.Context, key string) (string, error) {
	out, err := m.run.Run(ctx, nil, "sysctl", "-n", key)
	return strings.TrimSpace(out), err
}

// Rules 列出全部 IPv4 策略路由（只读，环境检查时识别 Tailscale）。
func (m *Manager) Rules(ctx context.Context) (string, error) {
	return m.run.Run(ctx, nil, "ip", "-4", "rule", "show")
}

// DNSRedirectReady 必须在同一条规则中匹配网桥、目的端口和重定向端口。
func (m *Manager) DNSRedirectReady(ctx context.Context, s Spec) bool {
	out, err := m.run.Run(ctx, nil, "nft", "list", "table", "inet", Table)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, fmt.Sprintf("iifname %q", s.Bridge)) && strings.Contains(line, "dport 53 ") && strings.Contains(line, "udp") && strings.Contains(line, "tcp") && strings.HasSuffix(strings.TrimSpace(line), fmt.Sprintf("redirect to :%d", s.DNSPort)) {
			return true
		}
	}
	return false
}
