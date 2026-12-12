package rules

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dockferry.local/core/internal/store"
)

// /rules/test 的匹配模拟：对当前草稿（资源表本身就是草稿工作区）按 position 逐条评估，
// 命中第一条启用规则为止。这是面板内的预演，和 sing-box 内核的真实行为尽量对齐。
// geosite / geoip / rule_set 用规则集的本地缓存内容展开（见 matcher.go）；
// 没有缓存或无法完整评估时按「无法验证」处理——不命中只是没证据，
// 不能当成确定的未命中，逐条在 reason 里说明而不是伪装成功。
//
// 输入解析：剥掉协议前缀和路径；host:port 拆出端口（没有显式端口时 port 类规则不匹配）。
// input 是 IP 则跳过解析；是域名则用系统 resolver 尝试解析出 resolvedIp 供 ip_cidr/geoip 评估，
// 解析失败记 null 并继续——不能因为 DNS 不可用整个测试报 500。

// Resolver 是可注入的域名解析能力（测试用替身，生产用系统 resolver）。
type Resolver interface {
	LookupIP(ctx context.Context, host string) ([]net.IP, error)
}

type systemResolver struct{}

func (systemResolver) LookupIP(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}

type traceEntry struct {
	RuleID  string `json:"ruleId"`
	Index   int    `json:"index"`
	Matched bool   `json:"matched"`
	Reason  string `json:"reason"`
}

type testResult struct {
	Input      string          `json:"input"`
	ResolvedIP *string         `json:"resolvedIp"`
	Matched    json.RawMessage `json:"matched"`
	Index      *int            `json:"index"`
	Outbound   string          `json:"outbound"`
	Chain      []string        `json:"chain"`
	Trace      []traceEntry    `json:"trace"`
	// Inconclusive：没有任何规则命中，但途中存在无法验证的规则（geosite/geoip/rule_set），
	// 真实内核可能命中它们——「走默认出站」在这种情况下只是猜测，界面必须如实提示。
	Inconclusive bool `json:"inconclusive"`
}

// parseInput 拆出主机、端口（无显式端口为 0）和可能的字面量 IP。
func parseInput(input string) (host string, port int, ip netip.Addr, ok bool) {
	s := strings.TrimSpace(strings.ToLower(input))
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return "", 0, netip.Addr{}, false
	}
	host = s
	// netip.ParseAddrPort 同时处理 "1.2.3.4:443" 和 "[v6]:443"；失败再试裸地址/主机名。
	if ap, err := netip.ParseAddrPort(s); err == nil {
		host = ap.Addr().String()
		port = int(ap.Port())
		ip = ap.Addr()
		return host, port, ip, true
	}
	// 非 bracket 的 host:port（IPv4/主机名 + 端口）
	if h, p, err := net.SplitHostPort(s); err == nil {
		host = strings.ToLower(h)
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n <= 65535 {
			port = n
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		ip = addr
	}
	return host, port, ip, true
}

// evaluate 评估一个匹配条件，返回（命中，结论确定，面向用户的中文原因）。
// 「结论确定」为 false 表示评估无法覆盖全部证据（没有缓存、缺 IP、缺端口等），
// 此时命中与否都不可信——true 时结果可用，false 时命中也按 hit 如实报（命中本身就是证据）。
// literalIP 表示输入本身就是 IP 字面量（区别于域名解析出的 IP）：
// sing-box 的域名类规则对纯 IP 请求不生效，域名解析出 IP 不影响域名匹配。
// sets 是本次测试预载的规则集缓存解析结果（见 matcher.go），nil 表示没有可用缓存。
func evaluate(ruleType string, values []string, host string, literalIP bool, ip netip.Addr, sourceIP netip.Addr, port int, sets map[string]cachedSet) (hit, known bool, reason string) {
	switch ruleType {
	case "domain":
		if literalIP {
			return false, true, "输入是 IP，域名类规则不匹配"
		}
		for _, v := range values {
			if host == strings.ToLower(v) {
				return true, true, "域名精确匹配"
			}
		}
		return false, true, "域名不匹配"
	case "domain_suffix":
		if literalIP {
			return false, true, "输入是 IP，域名类规则不匹配"
		}
		for _, v := range values {
			v = strings.TrimPrefix(strings.ToLower(v), ".")
			if host == v || strings.HasSuffix(host, "."+v) {
				return true, true, "域名后缀匹配"
			}
		}
		return false, true, "域名后缀不匹配"
	case "domain_keyword":
		if literalIP {
			return false, true, "输入是 IP，域名类规则不匹配"
		}
		for _, v := range values {
			if strings.Contains(host, strings.ToLower(v)) {
				return true, true, "域名关键字匹配"
			}
		}
		return false, true, "域名关键字不匹配"
	case "domain_regex":
		if literalIP {
			return false, true, "输入是 IP，域名类规则不匹配"
		}
		matched, bad := false, 0
		for _, v := range values {
			re, err := regexp.Compile(v)
			if err != nil {
				bad++
				continue
			}
			if re.MatchString(host) {
				matched = true
			}
		}
		reason := "域名正则不匹配"
		if matched {
			reason = "域名正则匹配"
		}
		if bad > 0 {
			reason += "（有正则无法编译，已跳过）"
		}
		return matched, true, reason
	case "geosite", "geoip":
		// 与配置生成器一致：geosite cn 展开成规则集 tag「geosite-cn」。
		tags := make([]string, 0, len(values))
		for _, v := range values {
			tags = append(tags, ruleType+"-"+v)
		}
		hit, complete, reason := matchSet(sets, tags, host, literalIP, ip, "规则集")
		return hit, complete, reason
	case "rule_set":
		hit, complete, reason := matchSet(sets, values, host, literalIP, ip, "规则集")
		return hit, complete, reason
	case "ip_cidr":
		if !ip.IsValid() {
			return false, false, "未能解析出目标 IP"
		}
		for _, v := range values {
			p, err := netip.ParsePrefix(v)
			if err != nil {
				continue // 非法 CIDR 写法无法匹配；创建时不校验，应用配置时统一核对
			}
			if p.Contains(ip) {
				return true, true, "目标 IP 在 " + v + " 内"
			}
		}
		return false, true, "目标 IP 不在任一 IP 段内"
	case "source_ip_cidr":
		if !sourceIP.IsValid() {
			return false, false, "未提供有效的来源 IP"
		}
		for _, v := range values {
			p, err := netip.ParsePrefix(v)
			if err != nil {
				continue
			}
			if p.Contains(sourceIP) {
				return true, true, "来源 IP 在 " + v + " 内"
			}
		}
		return false, true, "来源 IP 不在任一 IP 段内"
	case "port":
		if port == 0 {
			return false, false, "输入未带端口"
		}
		for _, v := range values {
			if inPortSpec(port, v) {
				return true, true, "端口匹配"
			}
		}
		return false, true, "端口不匹配"
	default:
		return false, true, "未知规则类型"
	}
}

// inPortSpec 匹配单端口 "443" 或范围 "8000-9000"；写法非法视为不匹配。
func inPortSpec(port int, spec string) bool {
	a, b, found := strings.Cut(spec, "-")
	start, err1 := strconv.Atoi(strings.TrimSpace(a))
	if !found {
		return err1 == nil && port == start
	}
	end, err2 := strconv.Atoi(strings.TrimSpace(b))
	return err1 == nil && err2 == nil && port >= start && port <= end
}

// resolveChain 展开出站链：selector 组展开到当前选中的成员；成员仍是 selector 组就继续展开。
// 组没有选中成员（内核未接入、从未选择）或自动类组（urltest 等由内核运行时决定）就停在组本身；
// direct/block 和未识别的名字（视为节点）是终点。深度上限防循环引用。
func resolveChain(groups []store.Group, outbound string) []string {
	chain := []string{outbound}
	cur := outbound
	for depth := 0; depth < 8; depth++ {
		var g *store.Group
		for i := range groups {
			if groups[i].Tag == cur {
				g = &groups[i]
				break
			}
		}
		if g == nil || g.Type != "selector" || g.Selected == nil || *g.Selected == "" {
			break
		}
		chain = append(chain, *g.Selected)
		cur = *g.Selected
	}
	return chain
}

// collectSetTags 收集启用规则引用到的全部规则集 tag（geosite/geoip 按生成器的
// 「类型-值」展开，rule_set 直接用值），去重后返回。禁用规则不参与预演，不预载。
func collectSetTags(rules []store.Rule) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(typ string, values []string) {
		for _, v := range values {
			tag := v
			if typ == "geosite" || typ == "geoip" {
				tag = typ + "-" + v
			}
			if !seen[tag] {
				seen[tag] = true
				out = append(out, tag)
			}
		}
	}
	for i := range rules {
		rule := &rules[i]
		if !rule.Enabled {
			continue
		}
		switch rule.Type {
		case "geosite", "geoip", "rule_set":
			add(rule.Type, rule.Values)
		case "logical":
			for _, c := range rule.Conditions {
				if c.Type == "geosite" || c.Type == "geoip" || c.Type == "rule_set" {
					add(c.Type, c.Values)
				}
			}
		}
	}
	return out
}

// simulate 执行一次规则测试。input 解析失败（空）时 outbound 为空串、trace 为空——
// 入参校验在调用方。这里假定 input 非空。
// finalOutbound 是路由兜底出站，和配置生成器的 route.final 保持一致（模块不能互相 import，两处同步）。
const finalOutbound = "节点选择"

func (m *Module) simulate(ctx context.Context, input, sourceIP string, rules []store.Rule, groups []store.Group) testResult {
	host, port, ip, ok := parseInput(input)
	result := testResult{
		Input: strings.TrimSpace(input),
		Chain: []string{},
		Trace: []traceEntry{},
	}
	if !ok {
		result.Outbound = ""
		return result
	}

	// IP 输入直接用它评估；域名尝试解析（失败不致命，ip 类规则按无法验证不匹配）
	if !ip.IsValid() {
		resolver := m.resolver
		if resolver == nil {
			resolver = systemResolver{}
		}
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		ips, err := resolver.LookupIP(rctx, host)
		cancel()
		if err == nil {
			for _, netIP := range ips {
				if addr, ok2 := netip.AddrFromSlice(netIP); ok2 {
					ip = addr.Unmap()
					break
				}
			}
		}
	}
	if ip.IsValid() {
		s := ip.String()
		result.ResolvedIP = &s
	}

	src, _ := netip.ParseAddr(strings.TrimSpace(sourceIP))
	// 输入本身是不是 IP 字面量（区别于域名解析出的 IP）
	_, parseErr := netip.ParseAddr(host)
	literalIP := parseErr == nil

	// 预载全部启用规则引用到的规则集缓存（一次查询）；读库失败按全部无缓存降级，
	// 测试接口不能因为缓存读取问题整个报错——结果里逐条如实写「无法验证」。
	tags := collectSetTags(rules)
	sets := map[string]cachedSet{}
	if len(tags) > 0 && m.store != nil {
		if loaded, err := m.sets.load(ctx, m.store, tags); err == nil {
			sets = loaded
		}
	}

	var matched *store.Rule
	matchedIdx := -1
	inconclusive := false
	for i := range rules {
		rule := &rules[i]
		idx := i // 接口沿用前端的零起始索引，界面显示时加一。
		entry := traceEntry{RuleID: rule.ID, Index: idx}
		if !rule.Enabled {
			entry.Reason = "规则已禁用，跳过"
			result.Trace = append(result.Trace, entry)
			continue
		}
		var hit bool
		var reason string
		known := true
		if rule.Type == "logical" {
			and := rule.LogicalMode != "or"
			hit = and && len(rule.Conditions) > 0
			var unavailable string
			for _, c := range rule.Conditions {
				matched, condKnown, why := evaluate(c.Type, c.Values, host, literalIP, ip, src, port, sets)
				if !condKnown {
					unavailable = why
					continue
				}
				// AND 有已知假值或 OR 有已知真值时，结果已确定。
				if matched != and {
					hit = matched
					unavailable = ""
					break
				}
			}
			reason = "逻辑组合（" + rule.LogicalMode + "）"
			if unavailable != "" {
				known = false
				reason += "无法验证：" + unavailable
			} else if hit {
				reason += "成立"
			} else {
				reason += "不成立"
			}
		} else {
			hit, known, reason = evaluate(rule.Type, rule.Values, host, literalIP, ip, src, port, sets)
		}
		if !known {
			hit = false
			inconclusive = true
		} else if rule.Invert {
			hit = !hit
			reason += "；取反"
		}
		entry.Matched = hit
		if hit {
			entry.Reason = "命中：" + reason
		} else {
			entry.Reason = "未命中：" + reason
		}
		result.Trace = append(result.Trace, entry)
		if hit {
			matched = rule
			matchedIdx = idx
			break
		}
	}

	if matched != nil {
		result.Matched = ruleJSON(*matched)
		result.Index = &matchedIdx
		result.Outbound = matched.Outbound
	} else {
		result.Matched = json.RawMessage("null")
		// 与生成器一致：route.final 固定是「节点选择」（internal/api/config buildRoute）。
		// 原来回退 direct，和真实内核相反，没命中规则的流量会被误读成直连。
		result.Outbound = finalOutbound
		result.Inconclusive = inconclusive
	}
	result.Chain = resolveChain(groups, result.Outbound)
	return result
}
