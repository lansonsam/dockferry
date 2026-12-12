package rules

// 规则集缓存内容的本地匹配，供 /rules/test 预演 geosite / geoip / rule_set 规则。
//
// 缓存内容是统一形状的 JSON（binary 缓存的是刷新时用内核反编译出的源 JSON，
// source 本来就是 JSON）：{"version":N,"rules":[{"domain":[…],"domain_suffix":[…],
// "ip_cidr":[…],…}]}。geosite/geoip 是 version 1，全部条目平铺在一条复合 rule 里；
// sing-box 对域名/IP 字段的语义是同名字段内 OR、规则的域名或 IP 任一部分命中即命中，
// 这里对齐这个语义。port、process_name 等主机无关字段预演无法评估，条目照收但不参与
// 匹配，命中不了也不伪装确定（见 matchSet 的 complete 返回）。
//
// 解析结果按 tag 缓存在内存里，refresh_version 变化时重新解析（内容重写即版本+1，
// 不存在「内容变了版本没变」的窗口）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync"

	"dockferry.local/core/internal/store"
)

// matcher 是一个规则集的查询结构。
type matcher struct {
	entries  int
	domains  map[string]bool  // domain 精确匹配（小写）
	suffixes map[string]bool  // domain_suffix：自身或任一父后缀命中（小写、无前导点）
	regexps  []*regexp.Regexp // domain_regex / domain_keyword（keyword 转义成正则）
	prefixes []netip.Prefix   // ip_cidr；geoip-cn 约 8k 条，线性扫一次几十微秒，不上索引结构
	hasIP    bool
	ignored  int // 无法本地评估的字段条目数（port、process_name 之类）
}

// matchDomain 报告 host 是否命中该规则集的域名部分。
func (m *matcher) matchDomain(host string) (hit bool, how string) {
	if m.domains[host] {
		return true, "域名精确匹配"
	}
	// 后缀匹配：host 自身和逐级父域名各查一次。geosite-cn 的后缀表有近万条，
	// 用哈希查询而不是遍历：查询成本是域名级数而不是规则集大小。
	if m.suffixes[host] {
		return true, "域名后缀匹配"
	}
	for i := 0; i < len(host); i++ {
		if host[i] == '.' && m.suffixes[host[i+1:]] {
			return true, "域名后缀匹配"
		}
	}
	for _, re := range m.regexps {
		if re.MatchString(host) {
			return true, "域名正则匹配"
		}
	}
	return false, ""
}

// matchIP 报告 ip 是否命中 ip_cidr 部分。
func (m *matcher) matchIP(ip netip.Addr) bool {
	for _, p := range m.prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// parseRuleset 解析缓存 JSON 成 matcher。返回错误表示缓存内容不是合法的规则集 JSON
// （例如升级前缓存的原始二进制——v7 迁移已清掉，这里兜底如实报无法展开）。
func parseRuleset(content []byte) (*matcher, error) {
	var doc struct {
		Version int                          `json:"version"`
		Rules   []map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(content, &doc); err != nil || doc.Rules == nil {
		return nil, fmt.Errorf("缓存内容不是规则集 JSON")
	}
	m := &matcher{
		domains:  map[string]bool{},
		suffixes: map[string]bool{},
	}
	// stringsIn 把数组字段的每个字符串条目逐个交给 fn，返回条目数。
	stringsIn := func(raw json.RawMessage, fn func(s string)) int {
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return 0
		}
		for _, s := range list {
			fn(s)
		}
		return len(list)
	}
	for _, rule := range doc.Rules {
		for field, raw := range rule {
			switch field {
			case "domain":
				m.entries += stringsIn(raw, func(s string) {
					m.domains[strings.ToLower(strings.TrimPrefix(s, "."))] = true
				})
			case "domain_suffix":
				m.entries += stringsIn(raw, func(s string) {
					m.suffixes[strings.ToLower(strings.TrimPrefix(s, "."))] = true
				})
			case "domain_regex":
				m.entries += stringsIn(raw, func(s string) {
					if re, err := regexp.Compile(s); err == nil {
						m.regexps = append(m.regexps, re)
					}
				})
			case "domain_keyword":
				// keyword 是 contains 语义，转义成普通正则子串匹配。
				m.entries += stringsIn(raw, func(s string) {
					if s == "" {
						return
					}
					if re, err := regexp.Compile(regexp.QuoteMeta(strings.ToLower(s))); err == nil {
						m.regexps = append(m.regexps, re)
					}
				})
			case "ip_cidr":
				m.entries += stringsIn(raw, func(s string) {
					if p, err := netip.ParsePrefix(s); err == nil {
						m.prefixes = append(m.prefixes, p.Masked())
					}
				})
				m.hasIP = m.hasIP || len(m.prefixes) > 0
			case "invert", "type", "mode":
				// 标量字段，不参与条目匹配。v2 的 logical 嵌套不展开（geo 数据全是 v1 平铺）。
			default:
				m.ignored += stringsIn(raw, func(string) {})
			}
		}
	}
	return m, nil
}

// cachedSet 是一次查询后某个 tag 的解析状态。
type cachedSet struct {
	m       *matcher // nil 表示没有可用缓存
	missing bool     // true = 未缓存/不存在/内容损坏，按无法验证处理
}

// matcherCache 按 tag 缓存解析结果；内容版本变化时惰性重解析。
type matcherCache struct {
	mu    sync.Mutex
	items map[string]parsedEntry
}

type parsedEntry struct {
	version int64
	m       *matcher
	err     bool
}

func newMatcherCache() *matcherCache {
	return &matcherCache{items: map[string]parsedEntry{}}
}

// rulesetCacheReader 是按 tag 批量读规则集缓存内容的窄接口。
// rules.Store 满足它；测试注入替身不必实现整个 Store。
type rulesetCacheReader interface {
	RulesetContentsByTags(ctx context.Context, tags []string) (map[string]store.RulesetCache, error)
}

// load 返回 tags 的解析状态。每次都查库拿当前版本（本地 SQLite 毫秒级，换来
// 「永不过期」）；解析是重活，只有版本变化才真正重做。查询失败返回错误。
func (c *matcherCache) load(ctx context.Context, st rulesetCacheReader, tags []string) (map[string]cachedSet, error) {
	rows, err := st.RulesetContentsByTags(ctx, tags)
	if err != nil {
		return nil, err
	}
	out := make(map[string]cachedSet, len(tags))
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, tag := range tags {
		row, ok := rows[tag]
		if !ok {
			// 没缓存内容（或 tag 不存在/内容被清空）：无法展开，旧解析一并失效。
			delete(c.items, tag)
			out[tag] = cachedSet{missing: true}
			continue
		}
		entry, ok := c.items[tag]
		if !ok || entry.version != row.RefreshVersion {
			m, perr := parseRuleset(row.Content)
			entry = parsedEntry{version: row.RefreshVersion, m: m, err: perr != nil}
			c.items[tag] = entry
		}
		if entry.err || entry.m == nil {
			out[tag] = cachedSet{missing: true}
			continue
		}
		out[tag] = cachedSet{m: entry.m}
	}
	return out, nil
}

// matchSet 用缓存内容评估一组 tag。返回（命中，评估完整，原因）：
//   - 任一 tag 命中即命中（sing-box 对多规则集引用是 OR）；
//   - 「完整」表示所有引用都成功展开、且输入能覆盖规则集的全部相关内容
//     （例如域名解析不出 IP 时只能算半个结论），不完整时不命中只是
//     「没证据」，不能当成确定的未命中。
func matchSet(sets map[string]cachedSet, tags []string, host string, literalIP bool, ip netip.Addr, label string) (hit, complete bool, reason string) {
	missing := []string{}
	anyEvaluable := false
	for _, tag := range tags {
		set, ok := sets[tag]
		if !ok || set.missing {
			missing = append(missing, tag)
			continue
		}
		anyEvaluable = true
		if !literalIP {
			if h, how := set.m.matchDomain(host); h {
				return true, true, "规则集「" + tag + "」" + how
			}
		}
		if ip.IsValid() && set.m.matchIP(ip) {
			return true, true, "规则集「" + tag + "」包含目标 IP"
		}
	}
	if len(missing) > 0 {
		return false, false, label + "「" + strings.Join(missing, "、") + "」没有本地缓存，无法验证（在「规则集」页刷新后可用）"
	}
	if !anyEvaluable {
		return false, false, label + "没有本地缓存，无法验证"
	}
	// 全部有缓存且没命中：还要看评估是否覆盖了规则集的全部相关内容。
	// 规则集带 ip_cidr 而输入没解析出 IP 时，不命中只是域名部分的结论。
	for _, tag := range tags {
		if sets[tag].m.hasIP && !ip.IsValid() {
			return false, false, "未能解析出目标 IP，无法核对规则集「" + tag + "」的 IP 段"
		}
	}
	return false, true, "目标不在规则集内"
}
