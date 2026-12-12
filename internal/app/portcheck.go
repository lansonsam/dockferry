package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"

	"dockferry.local/core/internal/gateway"
)

// portCheck 是初始化向导「环境检查」里的端口占用检查：sing-box 要监听的端口被别的程序占了，
// 应用配置时内核会直接起不来（NAS 实测：宿主机上另一个 sing-box 占着 7890）。
// sing-box 正在运行时这些端口本来就由它占用，不做检查。
type portCheck struct{ a *App }

type portUse struct {
	name, network, addr, field string
}

func (p portCheck) Check(ctx context.Context) []gateway.EnvCheck {
	if p.a.kernel.Running() {
		return []gateway.EnvCheck{{ID: "ports", Name: "端口占用", Status: "pass", Detail: "sing-box 正在运行，端口由它占用"}}
	}
	g := struct {
		MixedPort  int  `json:"mixedPort"`
		TProxyPort int  `json:"tproxyPort"`
		AllowLan   bool `json:"allowLan"`
	}{MixedPort: 17890, TProxyPort: 17893, AllowLan: true}
	if db := p.a.db.DB(); db != nil {
		if raw, err := db.GetSettings(ctx, "general"); err == nil {
			_ = json.Unmarshal(raw, &g)
		}
	}
	mixedHost := "127.0.0.1"
	if g.AllowLan {
		mixedHost = "0.0.0.0"
	}
	uses := []portUse{
		{"混合代理（mixed）", "tcp", net.JoinHostPort(mixedHost, strconv.Itoa(g.MixedPort)), "设置 → 常规 → mixed 端口"},
		{"透明代理（tproxy）", "tcp", net.JoinHostPort("::", strconv.Itoa(g.TProxyPort)), "设置 → 常规 → tproxy 端口"},
		{"透明代理（tproxy）", "udp", net.JoinHostPort("::", strconv.Itoa(g.TProxyPort)), "设置 → 常规 → tproxy 端口"},
		{"sing-box DNS 入站", "udp", p.a.dnsInbound, "环境变量 DOCKFERRY_DNS_INBOUND"},
	}
	if addr := p.a.singbox.ClashAPI; addr != "" {
		uses = append(uses, portUse{"Clash API", "tcp", addr, "环境变量 DOCKFERRY_CLASH_API"})
	}
	return []gateway.EnvCheck{checkPorts(uses)}
}

// checkPorts 逐个试监听；任何一个占用即 fail，并给出改端口的位置。
func checkPorts(uses []portUse) gateway.EnvCheck {
	var busy, fixes, free []string
	for _, u := range uses {
		if err := tryListen(u.network, u.addr); err != nil {
			busy = append(busy, fmt.Sprintf("%s %s/%s 已被占用", u.name, u.addr, u.network))
			fixes = append(fixes, u.field)
			continue
		}
		free = append(free, u.addr+"/"+u.network)
	}
	if len(busy) > 0 {
		fix := "停掉占用端口的程序，或在新标签页打开面板的 " + strings.Join(dedupe(fixes), "、") + " 改成空闲端口，然后点「重新检查」"
		return gateway.EnvCheck{ID: "ports", Name: "端口占用", Status: "fail", Detail: strings.Join(busy, "；"), Fix: &fix}
	}
	return gateway.EnvCheck{ID: "ports", Name: "端口占用", Status: "pass", Detail: strings.Join(free, "、") + " 可用"}
}

func tryListen(network, addr string) error {
	if network == "udp" {
		c, err := net.ListenPacket("udp", addr)
		if err == nil {
			c.Close()
		}
		return err
	}
	l, err := net.Listen("tcp", addr)
	if err == nil {
		l.Close()
	}
	return err
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
