package traffic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// fakeClash 是可变的假 Clash API：测试改 conns / totals，GET /connections 返回当前值。
type fakeClash struct {
	mu       sync.Mutex
	conns    []map[string]any
	up, down int64
	down503  bool
}

func (f *fakeClash) set(up, down int64, conns ...map[string]any) {
	f.mu.Lock()
	f.up, f.down, f.conns = up, down, conns
	f.mu.Unlock()
}

func (f *fakeClash) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down503 {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	conns := f.conns
	if conns == nil {
		conns = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"uploadTotal": f.up, "downloadTotal": f.down, "connections": conns})
}

func conn(id, src string, up, down int64, start time.Time, chains ...string) map[string]any {
	return map[string]any{
		"id": id, "upload": up, "download": down, "start": start.Format(time.RFC3339Nano), "chains": chains,
		"metadata": map[string]any{"network": "tcp", "sourceIP": src, "sourcePort": "1234", "destinationPort": "443", "host": "x"},
	}
}

type fakeSource struct {
	singbox.ClashClient
	gen time.Time
}

func (s *fakeSource) StartedAt() time.Time { return s.gen }

type memArchive struct {
	sum    map[[2]string][2]int64 // (dimension, key) → up/down
	fail   bool
	pruned int64
}

func (a *memArchive) AddTraffic(_ context.Context, rows []store.TrafficDelta) error {
	if a.fail {
		return context.DeadlineExceeded
	}
	for _, r := range rows {
		if r.Up < 0 || r.Down < 0 {
			panic("负增量")
		}
		v := a.sum[[2]string{r.Dimension, r.Key}]
		a.sum[[2]string{r.Dimension, r.Key}] = [2]int64{v[0] + r.Up, v[1] + r.Down}
	}
	return nil
}

func (a *memArchive) PruneTraffic(_ context.Context, before int64) (int64, error) {
	a.pruned = before
	return 0, nil
}

type names map[string]string

func (n names) NameByIP(ip string) (string, bool) { v, ok := n[ip]; return v, ok }

func newTestCollector(t *testing.T) (*Collector, *fakeClash, *fakeSource, *memArchive) {
	t.Helper()
	fc := &fakeClash{}
	srv := httptest.NewServer(fc)
	t.Cleanup(srv.Close)
	src := &fakeSource{ClashClient: singbox.ClashClient{Addr: strings.TrimPrefix(srv.URL, "http://")}, gen: time.Unix(100, 0)}
	arc := &memArchive{sum: map[[2]string][2]int64{}}
	c := NewCollector(src, arc, names{"172.30.0.5": "jellyfin"}, nil, time.Second, time.Second)
	return c, fc, src, arc
}

func (a *memArchive) get(dim, key string) [2]int64 { return a.sum[[2]string{dim, key}] }

func TestCollectorDeltas(t *testing.T) {
	c, fc, src, arc := newTestCollector(t)
	ctx := context.Background()
	t0 := time.Now()
	c.started = t0
	old := t0.Add(-time.Hour)
	later := t0.Add(time.Second)

	// 第一次采样：早于采集器启动的连接只记基线；之后启动的整段计入。
	fc.set(1000, 10000,
		conn("old", "172.30.0.5", 500, 5000, old, "香港 01", "节点选择"),
		conn("new", "10.0.0.9", 10, 100, later, "direct"))
	c.Sample(ctx)
	// 第二次：old 增长，new 消失（最后一段只体现在总计里），出现无 chains 的 nochain。
	fc.set(1000+100+10+7, 10000+1000+100+70,
		conn("old", "172.30.0.5", 600, 6000, old, "香港 01", "节点选择"),
		conn("nochain", "", 3, 30, later))
	c.Sample(ctx)
	c.Flush(ctx)
	c.Prune(ctx)

	// container：old 第一次只记基线，jellyfin 只计第二次的增量 100/1000。
	if got := arc.get("container", "jellyfin"); got != [2]int64{100, 1000} {
		t.Fatalf("jellyfin = %v", got)
	}
	// 总计增量 117/1170，已归属 old 100/1000 + nochain 3/30，余量 14/140 全给唯一消失的 new。
	if got := arc.get("container", "10.0.0.9"); got != [2]int64{10 + 14, 100 + 140} {
		t.Fatalf("10.0.0.9 = %v", got)
	}
	if got := arc.get("container", UnknownKey); got != [2]int64{3, 30} {
		t.Fatalf("未知来源 = %v", got)
	}
	if got := arc.get("node", "香港 01"); got != [2]int64{100, 1000} {
		t.Fatalf("node 香港 01 = %v", got)
	}
	if got := arc.get("outbound", "节点选择"); got != [2]int64{100, 1000} {
		t.Fatalf("outbound 节点选择 = %v", got)
	}
	if got := arc.get("outbound", "direct"); got != [2]int64{24, 240} {
		t.Fatalf("outbound direct = %v", got)
	}
	if got := arc.get("node", UnknownKey); got != [2]int64{3, 30} {
		t.Fatalf("node 未知 = %v", got)
	}
	if arc.pruned == 0 || time.UnixMilli(arc.pruned).After(time.Now().AddDate(0, -12, 0)) {
		t.Fatalf("prune before = %v，应为 13 个月前", time.UnixMilli(arc.pruned))
	}

	// 内核重启：StartedAt 变化、总计归零重新累计；旧连接状态丢弃，不出现负增量。
	src.gen = time.Unix(200, 0)
	fc.set(50, 500, conn("r1", "172.30.0.5", 20, 200, time.Now(), "香港 01", "节点选择"))
	c.Sample(ctx)
	c.Flush(ctx)
	if got := arc.get("container", "jellyfin"); got != [2]int64{120, 1200} {
		t.Fatalf("重启后 jellyfin = %v", got)
	}
	// 余量 30/300：重启后开始又结束的短连接，归到“未知”。
	if got := arc.get("container", UnknownKey); got != [2]int64{33, 330} {
		t.Fatalf("重启后未知 = %v", got)
	}

	// 总计回退（同一 StartedAt 也视为重启）；计数比上次小的连接不产生负数。
	fc.set(5, 50, conn("r1", "172.30.0.5", 5, 50, time.Now(), "香港 01", "节点选择"))
	c.Sample(ctx)
	c.Flush(ctx)
	if got := arc.get("container", "jellyfin"); got != [2]int64{125, 1250} {
		t.Fatalf("总计回退后 jellyfin = %v", got)
	}
}

func TestCollectorKernelDownKeepsState(t *testing.T) {
	c, fc, _, arc := newTestCollector(t)
	ctx := context.Background()
	c.started = time.Now().Add(-time.Minute)
	fc.set(10, 10, conn("a", "172.30.0.5", 10, 10, time.Now(), "direct"))
	c.Sample(ctx)
	fc.mu.Lock()
	fc.down503 = true
	fc.mu.Unlock()
	c.Sample(ctx) // 失败：不采样、不清状态
	fc.mu.Lock()
	fc.down503 = false
	fc.mu.Unlock()
	fc.set(15, 15, conn("a", "172.30.0.5", 15, 15, time.Now(), "direct"))
	c.Sample(ctx)
	c.Flush(ctx)
	if got := arc.get("container", "jellyfin"); got != [2]int64{15, 15} {
		t.Fatalf("jellyfin = %v（断流不应重复计数）", got)
	}
}

func TestCollectorFlushRetry(t *testing.T) {
	c, fc, _, arc := newTestCollector(t)
	ctx := context.Background()
	c.started = time.Now().Add(-time.Minute)
	fc.set(10, 10, conn("a", "172.30.0.5", 10, 10, time.Now(), "direct"))
	c.Sample(ctx)
	arc.fail = true
	c.Flush(ctx)
	arc.fail = false
	c.Flush(ctx)
	c.Flush(ctx) // 第二次 flush 没有积压，不重复写
	if got := arc.get("container", "jellyfin"); got != [2]int64{10, 10} {
		t.Fatalf("jellyfin = %v", got)
	}
}

func TestCollectorRunFlushesOnStop(t *testing.T) {
	c, fc, _, arc := newTestCollector(t)
	c.sample, c.flushEvery = time.Hour, time.Hour // 只靠退出时的最后一次采样和刷库
	fc.set(10, 10, conn("a", "172.30.0.5", 10, 10, time.Now().Add(time.Second), "direct"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run 没有退出")
	}
	if got := arc.get("container", "jellyfin"); got != [2]int64{10, 10} {
		t.Fatalf("退出时应刷最后一批，jellyfin = %v", got)
	}
}

// 容器页的实时速度来自采集器：按容器名聚合相邻两次采样的增量 / 间隔；采样停了就不再报旧速度。
func TestCollectorContainerSpeeds(t *testing.T) {
	c, fc, _, _ := newTestCollector(t)
	ctx := context.Background()
	now := time.Unix(1_000_000, 0)
	c.now = func() time.Time { return now }
	c.started = now.Add(-time.Minute)
	start := now.Add(-time.Second) // 采集器启动之后的连接
	fc.set(0, 0, conn("a", "172.30.0.5", 0, 0, start, "d"))
	c.Sample(ctx)
	if sp := c.ContainerSpeeds(); len(sp) != 0 {
		t.Fatalf("第一次采样只记基线: %v", sp)
	}
	now = now.Add(2 * time.Second)
	fc.set(0, 0, conn("a", "172.30.0.5", 200, 4000, start, "d"))
	c.Sample(ctx)
	if sp := c.ContainerSpeeds(); sp["jellyfin"] != [2]float64{100, 2000} {
		t.Fatalf("speeds = %v", sp)
	}
	// 计数成批更新：这 2 秒没动，但窗口（6 秒）内仍有流量，不能报 0。
	now = now.Add(2 * time.Second)
	fc.set(0, 0, conn("a", "172.30.0.5", 200, 4000, start, "d"))
	c.Sample(ctx)
	if sp := c.ContainerSpeeds(); sp["jellyfin"] != [2]float64{50, 1000} {
		t.Fatalf("窗口内速度 = %v，want 50/1000", sp)
	}
	now = now.Add(10 * time.Second) // 超过 3 个采样周期没有新采样（内核停了）
	if sp := c.ContainerSpeeds(); len(sp) != 0 {
		t.Fatalf("采样停止后仍报旧速度: %v", sp)
	}
}
