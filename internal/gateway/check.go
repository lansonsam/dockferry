package gateway

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"dockferry.local/core/internal/platform/netfilter"
)

// —— 环境检查（setup/check）——

type EnvCheck struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Status string  `json:"status"` // pass / warn / fail
	Detail string  `json:"detail"`
	Fix    *string `json:"fix"`
}

func strp(s string) *string { return &s }

// Check 逐项检查容器分流需要的环境。每项都实际探测，不凭配置猜。
func (s *Service) Check(ctx context.Context, kernelAvailable bool, kernelVersion string) []EnvCheck {
	out := []EnvCheck{}
	add := func(id, name, status, detail string, fix *string) {
		out = append(out, EnvCheck{ID: id, Name: name, Status: status, Detail: detail, Fix: fix})
	}
	if !s.opts.Linux {
		add("os", "操作系统", "fail", "容器分流只支持 Linux（当前 "+runtime.GOOS+"）", strp("在 Linux 主机上用 Docker 部署 DockFerry"))
		return out
	}
	add("os", "操作系统", "pass", "Linux", nil)
	// Docker
	if s.docker == nil || !s.docker.Available() {
		add("docker", "Docker socket", "fail", "找不到 Docker socket", strp("挂载 /var/run/docker.sock:/var/run/docker.sock"))
	} else if v, err := s.docker.Version(ctx); err != nil {
		add("docker", "Docker socket", "fail", "无法连接 Docker："+err.Error(), strp("检查 socket 权限（容器内需要 root 或 docker 组）"))
	} else {
		major, _ := strconv.Atoi(strings.SplitN(v.Version, ".", 2)[0])
		if major < 28 {
			add("docker", "Docker 版本", "fail", "Docker "+v.Version+"：需要 28 及以上（加入网络时用 gw-priority 切换默认路由）", strp("升级 Docker Engine"))
		} else {
			add("docker", "Docker 版本", "pass", "Docker "+v.Version+"（API "+v.APIVersion+"）", nil)
		}
	}
	// nftables + TPROXY：用 nft -c（只做内核校验，不改任何东西）验证 tproxy 表达式可用
	probe, _ := netfilter.Ruleset(netfilter.Spec{Bridge: "df-probe", TProxyPort: 1, DNSPort: 1})
	if out2, err := s.nf.CheckScript(ctx, probe); err != nil {
		add("nftables", "nftables / TPROXY", "fail", "内核校验失败："+firstLine(err.Error()+out2), strp("需要 nftables 和内核模块 nft_tproxy、nf_tproxy_ipv4（容器需 cap_add: NET_ADMIN）"))
	} else {
		add("nftables", "nftables / TPROXY", "pass", "nft 可用，内核支持 TPROXY", nil)
	}
	// sing-box
	if kernelAvailable {
		add("singbox", "sing-box 内核", "pass", "sing-box "+kernelVersion, nil)
	} else {
		add("singbox", "sing-box 内核", "fail", "找不到 sing-box", strp("镜像里应自带 sing-box；或设置 DOCKFERRY_SINGBOX"))
	}
	// 转发
	if fwd, err := s.nf.Sysctl(ctx, "net.ipv4.ip_forward"); err != nil || fwd != "1" {
		add("forward", "IPv4 转发", "fail", "net.ipv4.ip_forward 不是 1", strp("sysctl -w net.ipv4.ip_forward=1（Docker 通常已开启）"))
	} else {
		add("forward", "IPv4 转发", "pass", "已开启", nil)
	}
	// Tailscale：只检测并说明不冲突，不改动
	if rules, err := s.nf.Rules(ctx); err == nil && strings.Contains(rules, "lookup 52") {
		add("tailscale", "Tailscale", "pass", fmt.Sprintf("检测到 Tailscale（规则 5210–5270 / 表 52）；DockFerry 使用优先级 %d / 表 %d，不会改动 Tailscale 的规则", netfilter.RulePriority, netfilter.RouteTable), nil)
	} else {
		add("tailscale", "Tailscale", "pass", "未检测到 Tailscale", nil)
	}
	// 子网
	if cfg, err := s.networkConfig(ctx); err == nil && s.docker != nil && s.docker.Available() {
		if err := s.validateNetwork(ctx, cfg); err != nil {
			if n, nerr := s.docker.Network(ctx, cfg.Name); nerr == nil && n.Managed() {
				add("subnet", "代理网络子网", "pass", "代理网络 "+cfg.Name+" 已存在（"+cfg.Subnet+"）", nil)
			} else {
				add("subnet", "代理网络子网", "warn", err.Error(), strp("在向导里换一个不冲突的子网"))
			}
		} else {
			add("subnet", "代理网络子网", "pass", cfg.Subnet+" 可用", nil)
		}
	}
	return out
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
