package dnsfront

import (
	"container/list"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

// 应答缓存：按 (域名, 类型) 缓存上游应答，按 TTL 过期，容量满时淘汰最久未用的条目（LRU）。
// 只缓存 NOERROR / NXDOMAIN；TTL 为 0 的应答不缓存。命中时把剩余 TTL 写回应答。

const (
	maxCacheTTL      = 24 * time.Hour
	negativeCacheTTL = 60 * time.Second // NXDOMAIN / 空应答没有 SOA 时的缓存时长
)

type cacheEntry struct {
	key     string
	domain  string
	qtype   string
	msg     *dns.Msg
	expires time.Time
	hits    int64
	size    int
}

type cache struct {
	mu    sync.Mutex
	cap   int
	ll    *list.List
	items map[string]*list.Element
	bytes int
	now   func() time.Time
}

func newCache(capacity int, now func() time.Time) *cache {
	return &cache{cap: capacity, ll: list.New(), items: map[string]*list.Element{}, now: now}
}

func cacheKey(domain, qtype string) string { return domain + "|" + qtype }

// setCapacity 调整容量；变小时立即淘汰多出的条目，0 表示清空并停用。
func (c *cache) setCapacity(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cap = n
	for c.ll.Len() > max(n, 0) {
		c.removeElement(c.ll.Back())
	}
}

// get 返回未过期的缓存应答（已复制并改写剩余 TTL）。
func (c *cache) get(domain, qtype string) (*dns.Msg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[cacheKey(domain, qtype)]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	remain := e.expires.Sub(c.now())
	if remain <= 0 {
		c.removeElement(el)
		return nil, false
	}
	e.hits++
	c.ll.MoveToFront(el)
	m := e.msg.Copy()
	ttl := uint32(remain / time.Second)
	if ttl == 0 {
		ttl = 1
	}
	for _, sec := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range sec {
			if rr.Header().Rrtype != dns.TypeOPT {
				rr.Header().Ttl = ttl
			}
		}
	}
	return m, true
}

// put 缓存一条上游应答；不可缓存时直接忽略。
func (c *cache) put(domain, qtype string, m *dns.Msg) {
	ttl, ok := cacheTTL(m)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cap <= 0 {
		return
	}
	key := cacheKey(domain, qtype)
	if el, ok := c.items[key]; ok {
		c.removeElement(el)
	}
	stored := m.Copy()
	e := &cacheEntry{key: key, domain: domain, qtype: qtype, msg: stored, expires: c.now().Add(ttl), size: stored.Len() + len(key)}
	c.items[key] = c.ll.PushFront(e)
	c.bytes += e.size
	for c.ll.Len() > c.cap {
		c.removeElement(c.ll.Back())
	}
}

func (c *cache) removeElement(el *list.Element) {
	e := el.Value.(*cacheEntry)
	c.ll.Remove(el)
	delete(c.items, e.key)
	c.bytes -= e.size
}

// cacheTTL 取应答里最小的 TTL；否定应答取 SOA 的 minimum。
func cacheTTL(m *dns.Msg) (time.Duration, bool) {
	if m == nil || m.Truncated || (m.Rcode != dns.RcodeSuccess && m.Rcode != dns.RcodeNameError) {
		return 0, false
	}
	var minTTL uint32
	found := false
	for _, rr := range m.Answer {
		if !found || rr.Header().Ttl < minTTL {
			minTTL, found = rr.Header().Ttl, true
		}
	}
	if !found {
		for _, rr := range m.Ns {
			if soa, ok := rr.(*dns.SOA); ok {
				minTTL, found = min(soa.Minttl, soa.Hdr.Ttl), true
			}
		}
	}
	if !found {
		return negativeCacheTTL, true
	}
	if minTTL == 0 {
		return 0, false
	}
	return min(time.Duration(minTTL)*time.Second, maxCacheTTL), true
}

// CacheEntry 对应 dnsCacheSchema.entries 的一项。
type CacheEntry struct {
	Domain string `json:"domain"`
	Type   string `json:"type"`
	Answer string `json:"answer"`
	TTL    int64  `json:"ttl"`
	Hits   int64  `json:"hits"`
}

// snapshot 返回未过期的条目（按命中数降序，最多 limit 条）和总数、内存估算。
// q 非空时只返回域名包含 q 的条目，total 也按过滤后计数。
func (c *cache) snapshot(q string, limit int) (entries []CacheEntry, total int, bytes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entries = []CacheEntry{}
	for el := c.ll.Front(); el != nil; {
		next := el.Next()
		e := el.Value.(*cacheEntry)
		remain := e.expires.Sub(now)
		if remain <= 0 {
			c.removeElement(el)
			el = next
			continue
		}
		if q == "" || strings.Contains(e.domain, q) {
			total++
			entries = append(entries, CacheEntry{Domain: e.domain, Type: e.qtype, Answer: answerText(e.msg), TTL: int64(remain / time.Second), Hits: e.hits})
		}
		el = next
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Hits > entries[j].Hits })
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, total, c.bytes
}

func (c *cache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// clear 删除全部条目（domain 为空）或某个域名的全部类型，返回删除条数。
func (c *cache) clear(domain string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for el := c.ll.Front(); el != nil; {
		next := el.Next()
		if domain == "" || el.Value.(*cacheEntry).domain == domain {
			c.removeElement(el)
			n++
		}
		el = next
	}
	return n
}
