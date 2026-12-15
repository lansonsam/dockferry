package traffic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"dockferry.local/core/internal/store"
)

func TestWindows(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 3, 15, 13, 47, 0, 0, loc)
	cases := []struct {
		rng        string
		n          int
		first, end time.Time
	}{
		{"24h", 24, time.Date(2026, 3, 14, 14, 0, 0, 0, loc), time.Date(2026, 3, 15, 14, 0, 0, 0, loc)},
		{"7d", 28, time.Date(2026, 3, 8, 18, 0, 0, 0, loc), time.Date(2026, 3, 15, 18, 0, 0, 0, loc)},
		{"30d", 30, time.Date(2026, 2, 14, 0, 0, 0, 0, loc), time.Date(2026, 3, 16, 0, 0, 0, 0, loc)},
		{"12m", 12, time.Date(2025, 4, 1, 0, 0, 0, 0, loc), time.Date(2026, 4, 1, 0, 0, 0, 0, loc)},
	}
	for _, c := range cases {
		starts, end, ok := Windows(c.rng, now, loc)
		if !ok || len(starts) != c.n || !starts[0].Equal(c.first) || !end.Equal(c.end) {
			t.Fatalf("%s: n=%d first=%v end=%v ok=%v", c.rng, len(starts), starts[0], end, ok)
		}
	}
	if _, _, ok := Windows("1y", now, loc); ok {
		t.Fatal("非法 range 应失败")
	}
}

func TestBuild(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 3, 15, 13, 10, 0, 0, loc)
	starts, _, _ := Windows("24h", now, loc)
	// 无数据：buckets 为空数组，前端显示“暂无流量数据”。
	empty := Build("24h", "container", nil, starts)
	data, _ := json.Marshal(empty)
	if string(data) != `{"range":"24h","groupBy":"container","keys":[],"buckets":[],"totals":[]}` {
		t.Fatalf("empty = %s", data)
	}
	h := int64(3600_000)
	last := starts[23].UnixMilli()
	var rows []store.TrafficRow
	for i, k := range []string{"a", "b", "c", "d", "e", "f", "g", "t"} {
		rows = append(rows, store.TrafficRow{Bucket: last, Key: k, Up: 1, Down: int64(100 - i)})
	}
	rows = append(rows, store.TrafficRow{Bucket: last - h, Key: "a", Up: 5, Down: 50})
	out := Build("24h", "container", rows, starts)
	if len(out.Buckets) != 24 || len(out.Keys) != 6 || out.Keys[0] != "a" || out.Keys[5] != otherKey {
		t.Fatalf("keys = %v buckets = %d", out.Keys, len(out.Buckets))
	}
	if out.Buckets[23]["a"] != int64(100) || out.Buckets[22]["a"] != int64(50) || out.Buckets[0]["a"] != int64(0) {
		t.Fatalf("bucket a = %v / %v / %v", out.Buckets[23]["a"], out.Buckets[22]["a"], out.Buckets[0]["a"])
	}
	// 其他 = f(95) + g(94) + t_(93)；名为 t 的键不覆盖时间字段。
	if out.Buckets[23][otherKey] != int64(95+94+93) || out.Buckets[23]["t"] != starts[23].Format(time.RFC3339) {
		t.Fatalf("bucket[23] = %v", out.Buckets[23])
	}
	if out.Totals[0] != (total{Key: "a", Up: 6, Down: 150}) || out.Totals[5] != (total{Key: otherKey, Up: 3, Down: 282}) {
		t.Fatalf("totals = %v", out.Totals)
	}
}

type memHistory []store.TrafficRow

func (m memHistory) TrafficHistory(_ context.Context, dim string, from, to int64) ([]store.TrafficRow, error) {
	out := []store.TrafficRow{}
	for _, r := range m {
		if r.Dimension == dim && r.Bucket >= from && r.Bucket < to {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestHistoryHandlerValidation(t *testing.T) {
	m := New(nil, nil, memHistory{}, nil)
	for _, q := range []string{"range=1y", "groupBy=rule", "range=24h&groupBy=nodes"} {
		rec := httptest.NewRecorder()
		m.history(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/history?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d", q, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	m.history(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("默认参数: %d %s", rec.Code, rec.Body)
	}
}

func TestLiveBufferAndPendingHistory(t *testing.T) {
	c := NewCollector(nil, nil, nil, nil, time.Second, time.Minute)
	now := time.Date(2026, 3, 15, 13, 10, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	// 验证环形缓冲保留最新 liveRetention 条并推送给订阅者
	ch, unsub := c.SubscribeLive()
	defer unsub()
	for i := range liveRetention + 5 {
		c.RecordLive(TimedTick{T: now.UnixMilli() + int64(i)*1000, Up: int64(i), Down: int64(i * 2)})
	}
	got := c.RecentTicks(10)
	if len(got) != 10 || got[9].Up != int64(liveRetention+4) {
		t.Fatalf("recent = %+v", got)
	}
	select {
	case tick := <-ch:
		if tick.Up < 0 {
			t.Fatalf("unexpected tick: %+v", tick)
		}
	default:
		t.Fatal("订阅者未收到实时推送")
	}

	// 验证未刷盘的 pending 增量会实时出现在 /traffic/history 里
	bucket := now.UnixMilli() / hourMs * hourMs
	c.add(bucket, [3]string{"web-app", "hk-01", "proxy"}, 123, 456)
	m := New(nil, nil, memHistory{}, nil).SetLive(c)
	m.now = func() time.Time { return now }
	m.loc = time.UTC
	rec := httptest.NewRecorder()
	m.history(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/history?range=24h&groupBy=container", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body)
	}
	var hist History
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(hist.Totals) != 1 || hist.Totals[0].Key != "web-app" || hist.Totals[0].Down != 456 || hist.Totals[0].Up != 123 {
		t.Fatalf("pending 未合并进 history: %+v", hist.Totals)
	}

	// 验证 /api/v1/traffic/live 返回后台缓存的最近实时点
	liveRec := httptest.NewRecorder()
	m.liveHistory(liveRec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/live?window=5", nil))
	if liveRec.Code != http.StatusOK {
		t.Fatalf("live status = %d", liveRec.Code)
	}
	var liveBody struct {
		Points []TimedTick `json:"points"`
	}
	if err := json.Unmarshal(liveRec.Body.Bytes(), &liveBody); err != nil || len(liveBody.Points) != 5 {
		t.Fatalf("live body = %s, err = %v", liveRec.Body, err)
	}
}

// 刷盘并发：history 在「读库 + 合并 pending」期间，刷盘（持写锁）必须等待，不能出现
// 「读到旧库、pending 又已被取空」的漏计窗口。
func TestHistoryFlushNoGap(t *testing.T) {
	now := time.Date(2026, 3, 15, 13, 10, 0, 0, time.UTC)
	bucket := now.UnixMilli() / hourMs * hourMs

	// 带阻塞的 archive：AddTraffic 开始后停住，直到测试放行。
	started := make(chan struct{})
	release := make(chan struct{})
	arch := &blockingArchive{started: started, release: release}
	c := NewCollector(nil, arch, nil, nil, time.Second, time.Minute)
	c.now = func() time.Time { return now }

	c.add(bucket, [3]string{"web-app", "hk-01", "proxy"}, 123, 456)

	flushDone := make(chan struct{})
	go func() {
		c.Flush(context.Background())
		close(flushDone)
	}()
	<-started // 刷盘已经开始（pending 已被交换出来），但还没提交

	// 此时发起 history 查询：必须在刷盘提交后再读，不能读到「旧库 + 空 pending」。
	// 关键：history 必须在刷盘提交后读到 123/456；若在提交前读，就会漏计。
	historyDone := make(chan History, 1)
	go func() {
		m := New(nil, nil, arch, nil).SetLive(c)
		m.now = func() time.Time { return now }
		m.loc = time.UTC
		rec := httptest.NewRecorder()
		m.history(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/history?range=24h&groupBy=container", nil))
		var out History
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		historyDone <- out
	}()
	// 刷盘提交前，history 不应返回（被写锁挡住），这样就不会在「库还是旧的、pending 已空」时读
	select {
	case h := <-historyDone:
		t.Fatalf("刷盘提交前 history 不应返回: %+v", h)
	case <-time.After(150 * time.Millisecond):
	}
	close(release) // 放行刷盘，archive 返回前已把行记进内存库
	<-flushDone

	h := <-historyDone
	if h.Totals == nil {
		t.Fatal("history 应包含合并后的统计")
	}
	if len(h.Totals) != 1 || h.Totals[0].Key != "web-app" || h.Totals[0].Up != 123 || h.Totals[0].Down != 456 {
		t.Fatalf("刷盘后 history 统计不对（漏计或重复）: %+v", h.Totals)
	}
}

type blockingArchive struct {
	started chan struct{}
	release chan struct{}
	rows    []store.TrafficDelta
}

func (a *blockingArchive) AddTraffic(ctx context.Context, rows []store.TrafficDelta) error {
	if a.started != nil {
		close(a.started)
		a.started = nil
	}
	if a.release != nil {
		<-a.release
	}
	a.rows = append(a.rows, rows...)
	return nil
}

func (a *blockingArchive) PruneTraffic(context.Context, int64) (int64, error) { return 0, nil }
func (a *blockingArchive) TrafficHistory(_ context.Context, dim string, from, to int64) ([]store.TrafficRow, error) {
	out := []store.TrafficRow{}
	for _, r := range a.rows {
		if r.Dimension == dim && r.Bucket >= from && r.Bucket < to {
			out = append(out, store.TrafficRow{Bucket: r.Bucket, Dimension: r.Dimension, Key: r.Key, Up: r.Up, Down: r.Down})
		}
	}
	return out, nil
}

// 过期点清理：内核停止 / 断流后旧点不再被当作当前实时速率返回。
func TestRecentTicksExpiresStalePoints(t *testing.T) {
	now := time.Date(2026, 3, 15, 13, 10, 0, 0, time.UTC)
	c := NewCollector(nil, nil, nil, nil, time.Second, time.Minute)
	c.now = func() time.Time { return now }
	// 写入 20 秒前的点（已过期）
	c.RecordLive(TimedTick{T: now.Add(-20 * time.Second).UnixMilli(), Up: 1, Down: 2})
	c.RecordLive(TimedTick{T: now.Add(-15 * time.Second).UnixMilli(), Up: 3, Down: 4})
	// 写入刚产生的点（新鲜）
	c.RecordLive(TimedTick{T: now.Add(-1 * time.Second).UnixMilli(), Up: 5, Down: 6})
	got := c.RecentTicks(10)
	if len(got) != 1 || got[0].Up != 5 {
		t.Fatalf("过期点应被过滤: %+v", got)
	}
	// 时间推进到全部过期后，返回空
	c.now = func() time.Time { return now.Add(time.Minute) }
	if got := c.RecentTicks(10); len(got) != 0 {
		t.Fatalf("全部过期后应返回空: %+v", got)
	}
}

func TestFullLiveWindows(t *testing.T) {
	now := time.Now()
	c := NewCollector(nil, nil, nil, nil, time.Second, time.Minute)
	c.now = func() time.Time { return now }
	for i := 299; i >= 0; i-- {
		c.RecordLive(TimedTick{T: now.UnixMilli() - int64(i)*1000, Up: 1})
	}
	m := New(nil, nil, memHistory{}, nil).SetLive(c)
	for _, n := range []int{60, 300} {
		rec := httptest.NewRecorder()
		m.liveHistory(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/live?window="+strconv.Itoa(n), nil))
		var body struct{ Points []TimedTick }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body.Points) != n || body.Points[0].T != now.UnixMilli()-int64(n-1)*1000 || body.Points[n-1].T != now.UnixMilli() {
			t.Fatalf("实时接口窗口 %d 不完整", n)
		}
		if got := len(c.RecentTicks(n)); got != n {
			t.Fatalf("窗口 %d 只有 %d 点", n, got)
		}
	}
	now = now.Add(time.Minute)
	if len(c.RecentTicks(300)) != 0 {
		t.Fatal("历史窗口异常")
	}
	c.RecordLive(TimedTick{T: now.UnixMilli()})
	if len(c.RecentTicks(300)) < 230 {
		t.Fatal("历史窗口异常")
	}
}
