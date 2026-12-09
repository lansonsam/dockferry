package dnsfront

import (
	"regexp"
	"strings"
)

// 域名匹配。两种写法：
//   - example.com    只匹配这个域名本身；
//   - *.example.com  匹配它的任意层子域名，不含 example.com 本身（与 AdGuard Home 的 *. 一致）。
//
// 过滤列表另有“后缀”规则（AdGuard 的 ||example.com^）：域名本身加全部子域名。

var labelRe = regexp.MustCompile(`^(\*\.)?[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// NormalizeDomain 转小写并去掉结尾的点。
func NormalizeDomain(d string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
}

// ValidPattern 校验域名写法（可带 *. 前缀），与 web/schemas/dns.ts 的记录域名正则一致。
func ValidPattern(p string) bool {
	p = NormalizeDomain(p)
	return len(p) <= 253 && labelRe.MatchString(p)
}

// domainSet 是一组精确 / 子域名 / 后缀规则，查找按标签逐级向上，不遍历规则。
type domainSet struct {
	exact  map[string]struct{}
	sub    map[string]struct{} // *.x：只匹配子域名
	suffix map[string]struct{} // ||x^：x 本身和子域名
}

func newDomainSet() *domainSet {
	return &domainSet{exact: map[string]struct{}{}, sub: map[string]struct{}{}, suffix: map[string]struct{}{}}
}

// addPattern 按 example.com / *.example.com 写法加入；非法写法忽略（写入时已校验）。
func (s *domainSet) addPattern(p string) {
	p = NormalizeDomain(p)
	if !labelRe.MatchString(p) {
		return
	}
	if rest, ok := strings.CutPrefix(p, "*."); ok {
		s.sub[rest] = struct{}{}
		return
	}
	s.exact[p] = struct{}{}
}

func (s *domainSet) size() int { return len(s.exact) + len(s.sub) + len(s.suffix) }

func (s *domainSet) match(domain string) bool {
	if s == nil || s.size() == 0 {
		return false
	}
	if _, ok := s.exact[domain]; ok {
		return true
	}
	if _, ok := s.suffix[domain]; ok {
		return true
	}
	for d := domain; ; {
		i := strings.IndexByte(d, '.')
		if i < 0 {
			return false
		}
		d = d[i+1:]
		if _, ok := s.sub[d]; ok {
			return true
		}
		if _, ok := s.suffix[d]; ok {
			return true
		}
	}
}
