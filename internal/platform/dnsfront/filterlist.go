package dnsfront

import (
	"bufio"
	"bytes"
	"errors"
	"net/netip"
	"strings"
)

// 过滤列表解析：远程列表（AdGuard 规则 / hosts 文件）→ 规范化的拦截域名列表。
// 刷新时解析一次，把规范化结果持久化（dns_filters.content），DNS 前端加载时不再重新解析原文。
//
// 规范化内容每行一条：<种类> <域名>
//   S  后缀拦截（域名本身和全部子域名，AdGuard ||x^）
//   E  精确拦截（只拦这个域名，hosts 文件和 AdGuard 纯域名行）
//   AS 后缀放行（AdGuard @@||x^）
//   AE 精确放行
//
// 只支持 DNS 层面能表达的规则：带路径、正则、通配中段、元素隐藏（##）以及
// 除 $important 以外的修饰符的行都跳过——这些规则在 DNS 拦截里没有意义或无法等价表达。

// ErrEmptyFilter：列表里没有一条可用的拦截规则（多半是地址或格式选错了）。
var ErrEmptyFilter = errors.New("过滤列表里没有可用的拦截规则")

// hosts 文件里常见的本机条目，不当作拦截域名。
var hostsSkip = map[string]bool{
	"localhost": true, "localhost.localdomain": true, "local": true, "broadcasthost": true,
	"ip6-localhost": true, "ip6-loopback": true, "ip6-localnet": true, "ip6-mcastprefix": true,
	"ip6-allnodes": true, "ip6-allrouters": true, "ip6-allhosts": true, "0.0.0.0": true,
}

// ParseFilter 解析远程列表原文，返回规范化内容和拦截条数（不含放行）。
func ParseFilter(format string, body []byte) (content []byte, entries int, err error) {
	var out bytes.Buffer
	seen := map[string]bool{}
	emit := func(kind, domain string) {
		key := kind + " " + domain
		if seen[key] {
			return
		}
		seen[key] = true
		out.WriteString(key)
		out.WriteByte('\n')
		if kind == "S" || kind == "E" {
			entries++
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		switch format {
		case "hosts":
			parseHostsLine(line, emit)
		case "adguard":
			parseAdguardLine(line, emit)
		default:
			return nil, 0, errors.New("不支持的过滤列表格式")
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	if entries == 0 {
		return nil, 0, ErrEmptyFilter
	}
	return out.Bytes(), entries, nil
}

func parseHostsLine(line string, emit func(kind, domain string)) {
	if i := strings.IndexByte(line, '#'); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return
	}
	if _, err := netip.ParseAddr(fields[0]); err != nil {
		return
	}
	for _, h := range fields[1:] {
		d := NormalizeDomain(h)
		if hostsSkip[d] || strings.HasPrefix(d, "*.") || !labelRe.MatchString(d) {
			continue
		}
		emit("E", d)
	}
}

func parseAdguardLine(line string, emit func(kind, domain string)) {
	if line[0] == '!' || line[0] == '#' || line[0] == '[' || strings.Contains(line, "##") || strings.Contains(line, "#@#") || strings.Contains(line, "#$#") {
		return
	}
	// AdGuard 列表也允许 hosts 语法。
	if f := strings.Fields(line); len(f) >= 2 {
		if _, err := netip.ParseAddr(f[0]); err == nil {
			parseHostsLine(line, emit)
		}
		return
	}
	allow := false
	if rest, ok := strings.CutPrefix(line, "@@"); ok {
		allow, line = true, rest
	}
	if i := strings.IndexByte(line, '$'); i >= 0 {
		if line[i+1:] != "important" {
			return
		}
		line = line[:i]
	}
	if strings.HasPrefix(line, "/") { // 正则规则
		return
	}
	suffix := false
	if rest, ok := strings.CutPrefix(line, "||"); ok {
		suffix, line = true, rest
	} else if strings.HasPrefix(line, "|") {
		return // |http://... 这类 URL 规则
	}
	line = strings.TrimSuffix(line, "^")
	line = strings.TrimSuffix(line, "|")
	d := NormalizeDomain(line)
	if strings.ContainsAny(d, "*/^|:?=&") || !labelRe.MatchString(d) || !strings.Contains(d, ".") {
		return
	}
	kind := "E"
	if suffix {
		kind = "S"
	}
	if allow {
		kind = "A" + kind
	}
	emit(kind, d)
}

// filterRules 是加载后的一个或多个过滤列表（拦截 + 放行）。
type filterRules struct {
	block *domainSet
	allow *domainSet
}

func newFilterRules() *filterRules {
	return &filterRules{block: newDomainSet(), allow: newDomainSet()}
}

// add 加入一份规范化内容（ParseFilter 的输出）。
func (f *filterRules) add(content []byte) {
	sc := bufio.NewScanner(bytes.NewReader(content))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		kind, d, ok := strings.Cut(sc.Text(), " ")
		if !ok || d == "" {
			continue
		}
		switch kind {
		case "S":
			f.block.suffix[d] = struct{}{}
		case "E":
			f.block.exact[d] = struct{}{}
		case "AS":
			f.allow.suffix[d] = struct{}{}
		case "AE":
			f.allow.exact[d] = struct{}{}
		}
	}
}

// blocked：命中拦截且没有被列表自己的放行规则排除。
func (f *filterRules) blocked(domain string) bool {
	if f == nil {
		return false
	}
	return f.block.match(domain) && !f.allow.match(domain)
}
