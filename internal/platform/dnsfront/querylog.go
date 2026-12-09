package dnsfront

import (
	"crypto/rand"
	"sort"
	"sync"
)

// 查询日志：内存环形缓冲（docs/data-model.md：查询日志量大，不入库），/ws/dns 读取并推送。

const logLimit = 2000

// LogEntry 对应 web/schemas/dns.ts 的 dnsLogSchema。
type LogEntry struct {
	seq        uint64
	ID         string  `json:"id"`
	Time       int64   `json:"time"` // 毫秒时间戳
	ClientIP   string  `json:"clientIp"`
	Client     *string `json:"client"` // 容器名；无法映射时为 null
	Domain     string  `json:"domain"`
	QType      string  `json:"qtype"`
	Upstream   string  `json:"upstream"`
	DurationMs float64 `json:"durationMs"`
	Answer     string  `json:"answer"`
	Status     string  `json:"status"` // ok / cached / blocked / fakeip / error
}

func (e LogEntry) Seq() uint64 { return e.seq }

type queryLog struct {
	mu    sync.Mutex
	items []LogEntry
	next  uint64
	wake  chan struct{}
	stop  chan struct{}
	once  sync.Once
}

func newQueryLog() *queryLog {
	return &queryLog{wake: make(chan struct{}), stop: make(chan struct{})}
}

func (l *queryLog) add(e LogEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	e.seq = l.next
	e.ID = rand.Text()
	if len(l.items) == logLimit {
		copy(l.items, l.items[1:])
		l.items = l.items[:logLimit-1]
	}
	l.items = append(l.items, e)
	close(l.wake)
	l.wake = make(chan struct{})
}

// Since 返回 seq 大于 cursor 的记录，以及下一次有新记录时会关闭的通道。
// cursor 为 0 时只返回最近 limit 条（新连接不一次推完整个缓冲）。
func (l *queryLog) since(cursor uint64, limit int) ([]LogEntry, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []LogEntry{}
	for _, e := range l.items {
		if e.seq > cursor {
			out = append(out, e)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, l.wake
}

func (l *queryLog) close() { l.once.Do(func() { close(l.stop) }) }

// byClient 返回某个容器最近的查询（新的在前），最多 limit 条；容器详情页用。
func (l *queryLog) byClient(name string, limit int) []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []LogEntry{}
	for i := len(l.items) - 1; i >= 0 && len(out) < limit; i-- {
		if c := l.items[i].Client; c != nil && *c == name {
			out = append(out, l.items[i])
		}
	}
	return out
}

// DomainCount 是查询次数排行的一项。
type DomainCount struct {
	Domain string `json:"domain"`
	Count  int    `json:"count"`
}

// topDomains 统计 since 之后的查询次数前 limit 名（只在内存环形缓冲里统计，重启清零）。
func (l *queryLog) topDomains(since int64, limit int) []DomainCount {
	l.mu.Lock()
	counts := map[string]int{}
	for _, e := range l.items {
		if e.Time >= since && e.Domain != "" {
			counts[e.Domain]++
		}
	}
	l.mu.Unlock()
	out := make([]DomainCount, 0, len(counts))
	for d, n := range counts {
		out = append(out, DomainCount{d, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Domain < out[j].Domain
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
