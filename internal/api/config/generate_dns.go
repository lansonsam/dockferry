package config

import (
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"dockferry.local/core/internal/platform/dnsfront"
)

// DNS 段生成（sing-box 1.14 新格式：servers 用 type/server/server_port，规则 action 默认 route）。
//
// 与 core 内置 DNS 前端（platform/dnsfront）的分工：
//   - 前端负责本地记录、过滤、缓存统计和查询日志，再把查询转发到这里生成的 dns-in；
//   - sing-box 负责按规则选上游、FakeIP、ECS、解析策略；
//   - dns-in 只监听回环（Input.DNSInbound，默认 127.0.0.1:1054），对外的 DNS 端口由前端占用；
//   - 每条启用的 source_ip_cidr 规则多一个 dns-in-src-<k> 入站（端口 +k），前端按原始客户端 IP 转发过来，
//     规则写成“来源 IP 或这个入站”，经 tproxy 劫持的容器查询仍按真实来源匹配（约定见 dnsfront/inbound.go）。

// dnsInbound 返回生成配置用的 DNS 入站地址。
func dnsInbound(in Input) string {
	if in.DNSInbound != "" {
		return in.DNSInbound
	}
	return dnsfront.DefaultUpstream
}

// sourceRuleCount 是启用的 source_ip_cidr DNS 规则数（决定专用入站数量，与前端的编号一致）。
func sourceRuleCount(in Input) int {
	n := 0
	for _, r := range in.DNSRules {
		if boolOr(r, "enabled", true) && strOr(r, "match_type", "") == "source_ip_cidr" {
			n++
		}
	}
	return n
}

// dnsInbounds 生成 dns-in 和来源规则专用入站。地址不合法时只生成主入站的回退地址不现实——
// 启动配置已校验过 dns_inbound，这里出错直接跳过（Generate 的错误由 buildDNS 报告）。
func dnsInbounds(in Input) []any {
	out := []any{}
	host, port, err := splitHostPort(dnsInbound(in))
	if err != nil {
		return out
	}
	out = append(out, map[string]any{"type": "direct", "tag": dnsfront.InboundTag, "listen": host, "listen_port": port})
	for k := 1; k <= sourceRuleCount(in); k++ {
		addr, err := dnsfront.SourceInboundAddr(dnsInbound(in), k)
		if err != nil {
			break
		}
		h, p, _ := splitHostPort(addr)
		out = append(out, map[string]any{"type": "direct", "tag": dnsfront.SourceInboundTag(k), "listen": h, "listen_port": p})
	}
	return out
}

func splitHostPort(addr string) (string, int, error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("端口不正确")
	}
	return host, port, nil
}

// serverHostIsIP：上游地址是 IP（或 DHCP），解析它不需要另一个 DNS。
func serverHostIsIP(r Row) bool {
	typ := strOr(r, "type", "udp")
	if typ == "dhcp" {
		return true
	}
	a, err := dnsfront.ParseServerAddress(typ, strOr(r, "address", ""))
	if err != nil {
		return false
	}
	_, err = netip.ParseAddr(a.Host)
	return err == nil
}

func isDirect(r Row) bool {
	d := strOr(r, "detour", "")
	return d == "" || d == "direct"
}

// directResolverTag 选 route.default_domain_resolver：第一个启用、直连且地址是 IP 的上游
// （地址本身是域名的上游需要别人先解析它，拿来兜底会绕成环）；没有就用系统解析器 local。
func directResolverTag(rows []Row) string {
	for _, r := range rows {
		if boolOr(r, "enabled", true) && isDirect(r) && serverHostIsIP(r) {
			if tag := strOr(r, "tag", ""); tag != "" {
				return tag
			}
		}
	}
	return "local"
}

// bootstrapTag 选解析上游自身域名（如 doh.pub）的服务器：优先 bootstrap 分组，其次任意直连 IP 上游。
func bootstrapTag(rows []Row) string {
	for _, r := range rows {
		if boolOr(r, "enabled", true) && strOr(r, "server_group", "") == "bootstrap" && isDirect(r) && serverHostIsIP(r) {
			return strOr(r, "tag", "")
		}
	}
	return directResolverTag(rows)
}

// buildDNS 生成 dns 段，并校验引用：规则和 finalServer 指向的上游必须存在且启用，
// 规则集必须存在，上游地址必须能解析。
func buildDNS(in Input, errs *[]string) map[string]any {
	dg := dnsGlobalFrom(in.DNSConfig)
	if _, _, err := splitHostPort(dnsInbound(in)); err != nil {
		*errs = append(*errs, fmt.Sprintf("DNS 入站地址「%s」不正确", dnsInbound(in)))
	}
	needLocal := false
	resolver := bootstrapTag(in.DNSServers)
	valid := map[string]bool{"local-hosts": true}
	servers := []any{}
	for _, d := range in.DNSServers {
		if !boolOr(d, "enabled", true) {
			continue
		}
		tag := strOr(d, "tag", "")
		typ := strOr(d, "type", "udp")
		addr, err := dnsfront.ParseServerAddress(typ, strOr(d, "address", ""))
		if err != nil {
			*errs = append(*errs, fmt.Sprintf("DNS 上游「%s」的地址不正确：%s", tag, err.Error()))
			continue
		}
		valid[tag] = true
		server := map[string]any{"tag": tag, "type": dnsServerType(typ)}
		if typ == "dhcp" {
			if addr.Host != "auto" {
				server["interface"] = addr.Host
			}
		} else {
			server["server"] = addr.Host
			if def := map[string]int{"udp": 53, "tcp": 53, "dot": 853, "doq": 853, "doh": 443}[typ]; addr.Port != def {
				server["server_port"] = addr.Port
			}
			if typ == "doh" && addr.Path != "/dns-query" {
				server["path"] = addr.Path
			}
			if _, err := netip.ParseAddr(addr.Host); err != nil && resolver != tag {
				server["domain_resolver"] = resolver
				needLocal = needLocal || resolver == "local"
			}
		}
		if !isDirect(d) {
			server["detour"] = strOr(d, "detour", "")
		}
		servers = append(servers, server)
	}
	if dg.FakeIPEnabled {
		valid["fakeip"] = true
		servers = append(servers, map[string]any{
			"tag": "fakeip", "type": "fakeip",
			"inet4_range": dg.Inet4Range, "inet6_range": dg.Inet6Range,
		})
	}
	// A/AAAA 本地记录也写进 sing-box 的 hosts 服务器（同一域名多条记录合成数组）。
	// 泛域名 hosts 服务器不支持，只由 DNS 前端处理。
	predefined := map[string]any{}
	for _, r := range in.DNSRecords {
		typ, domain := strOr(r, "type", ""), strOr(r, "domain", "")
		if !boolOr(r, "enabled", true) || (typ != "A" && typ != "AAAA") || strings.HasPrefix(domain, "*.") {
			continue
		}
		list, _ := predefined[domain].([]string)
		predefined[domain] = append(list, strOr(r, "value", ""))
	}
	servers = append(servers, map[string]any{"tag": "local-hosts", "type": "hosts", "predefined": predefined})

	final := dg.FinalServer
	if final != "" && !valid[final] {
		*errs = append(*errs, fmt.Sprintf("DNS 默认上游「%s」不存在或已停用", final))
	}
	if final == "" {
		// 没设默认上游：取第一个启用的上游；一个都没有时用系统解析器——hosts 服务器只认本地记录，
		// 拿它兜底会让所有域名 NXDOMAIN（节点域名、远程规则集都解析不了）。
		final = "local"
		for _, d := range in.DNSServers {
			if boolOr(d, "enabled", true) && valid[strOr(d, "tag", "")] {
				final = strOr(d, "tag", "")
				break
			}
		}
	}

	rulesetOK := map[string]bool{}
	for _, rs := range in.Rulesets {
		rulesetOK[strOr(rs, "tag", "")] = true
	}
	rules := []any{}
	k := 0
	for _, r := range in.DNSRules {
		if !boolOr(r, "enabled", true) {
			continue
		}
		mt := strOr(r, "match_type", "domain")
		values := strSlice(jarr(r["match_values"]))
		server := strOr(r, "server", "")
		label := mt + ": " + strings.Join(values, ",")
		if !valid[server] && server != "local" {
			*errs = append(*errs, fmt.Sprintf("DNS 规则「%s」的上游「%s」不存在或已停用", label, server))
		}
		needLocal = needLocal || server == "local"
		var rule map[string]any
		switch mt {
		case "geosite", "rule_set":
			sets := values
			if mt == "geosite" {
				// sing-box 1.12 起没有 geosite 数据库，按约定换成 geosite-<名字> 规则集（与路由规则一致）。
				sets = make([]string, len(values))
				for i, v := range values {
					sets[i] = "geosite-" + v
				}
			}
			for _, s := range sets {
				if !rulesetOK[s] {
					*errs = append(*errs, fmt.Sprintf("DNS 规则「%s」引用的规则集「%s」不存在", label, s))
				}
			}
			rule = map[string]any{"rule_set": sets}
		case "source_ip_cidr":
			k++
			rule = map[string]any{"type": "logical", "mode": "or", "rules": []any{
				map[string]any{"source_ip_cidr": values},
				map[string]any{"inbound": []string{dnsfront.SourceInboundTag(k)}},
			}}
		default:
			rule = map[string]any{mt: values}
		}
		rule["server"] = server
		if boolOr(r, "disable_cache", false) {
			rule["disable_cache"] = true
		}
		rules = append(rules, rule)
	}
	if dg.FakeIPEnabled {
		if regs := excludeRegexps(dg.Exclude); len(regs) > 0 {
			rules = append(rules, map[string]any{"query_type": []string{"A", "AAAA"}, "domain_regex": regs, "server": final})
		}
		rules = append(rules, map[string]any{"query_type": []string{"A", "AAAA"}, "server": "fakeip"})
	}
	if final == "local" || directResolverTag(in.DNSServers) == "local" {
		needLocal = true
	}
	if needLocal {
		servers = append(servers, map[string]any{"tag": "local", "type": "local"})
	}

	out := map[string]any{"servers": servers, "rules": rules, "final": final, "strategy": dg.Strategy}
	// 短时抖动时先用过期缓存，后台更新；尊重用户关闭缓存的设置。
	out["timeout"] = "5s"
	if dg.CacheEnabled {
		out["optimistic"] = map[string]any{"enabled": true, "timeout": "30s"}
	}
	if !dg.CacheEnabled {
		out["disable_cache"] = true
	} else if dg.CacheSize >= 1024 {
		// sing-box 小于 1024 的容量按默认值处理，不写。
		out["cache_capacity"] = dg.CacheSize
	}
	if dg.ECS && dg.Subnet != "" {
		out["client_subnet"] = dg.Subnet
	}
	return out
}

// excludeRegexps 把 Clash 风格的 FakeIP 排除写法转成 domain_regex：
// * 匹配一层标签，开头的 + 匹配任意层（含域名本身）。
func excludeRegexps(patterns []string) []string {
	out := []string{}
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		labels := strings.Split(p, ".")
		var b strings.Builder
		b.WriteString("^")
		for i, l := range labels {
			switch {
			case i == 0 && l == "+":
				b.WriteString(`(.+\.)?`)
				continue
			case l == "*":
				b.WriteString(`[^.]+`)
			default:
				b.WriteString(regexp.QuoteMeta(l))
			}
			if i < len(labels)-1 {
				b.WriteString(`\.`)
			}
		}
		b.WriteString("$")
		out = append(out, b.String())
	}
	return out
}

// dnsServerType：doh→https、dot→tls、doq→quic，其余原样。
func dnsServerType(t string) string {
	switch t {
	case "doh":
		return "https"
	case "dot":
		return "tls"
	case "doq":
		return "quic"
	}
	return t
}
