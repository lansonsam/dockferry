// Package traffic：流量：历史统计（按范围、按容器/节点/出站分组）；GET /ws/traffic 每秒推送上下行速率；
// 后台采集器 Collector 把连接表增量按小时归档进 traffic_stats。
//
// 阶段：M5（已实现）。
// 依赖：Kernel（platform/singbox.Local 的 /traffic 流和连接表）、Store（traffic_stats）、
// ContainerResolver（来源 IP → 容器名，可为 nil）、done（面板关闭信号）。
// 事件：无
package traffic

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// Kernel 是实时速率用到的内核能力。
type Kernel interface {
	Running() bool
	Traffic(ctx context.Context, fn func(singbox.TrafficTick)) error
}

// LiveProvider 是后台常驻采集器提供的实时缓冲与未刷盘增量视图。
type LiveProvider interface {
	RecentTicks(limit int) []TimedTick
	SubscribeLive() (<-chan TimedTick, func())
	PendingRows(dimension string, from, to int64) []store.TrafficRow
}

// HistoryReader 是可选接口：在同一把读锁内完成「读库 + 合并内存 pending」，
// 与采集器刷盘（持写锁）互斥，避免刷盘窗口短暂漏计。未实现时退化为读库 + PendingRows。
type HistoryReader interface {
	ReadHistory(dimension string, from, to int64, load func() ([]store.TrafficRow, error)) ([]store.TrafficRow, error)
}

// Store 读历史汇总。
type Store interface {
	TrafficHistory(ctx context.Context, dimension string, from, to int64) ([]store.TrafficRow, error)
}

// ContainerResolver 把来源 IP 解析成容器名（M3 容器模块实现）；nil 时按来源 IP 归档。
type ContainerResolver interface {
	NameByIP(ip string) (string, bool)
}

type Module struct {
	ws     *httpx.WebSockets
	kernel Kernel
	store  Store
	live   LiveProvider
	done   <-chan struct{}
	now    func() time.Time
	loc    *time.Location
}

func New(ws *httpx.WebSockets, kernel Kernel, st Store, done <-chan struct{}) *Module {
	return &Module{ws: ws, kernel: kernel, store: st, done: done, now: time.Now, loc: time.Local}
}

// SetLive 接入后台常驻采集器：/ws/traffic 建连先补发最近历史曲线，/traffic/history 实时叠加未刷盘增量。
func (m *Module) SetLive(p LiveProvider) *Module {
	m.live = p
	return m
}

func (*Module) Name() string { return "traffic" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/traffic/live", m.liveHistory)
	r.Handle("GET /api/v1/traffic/history", m.history)
	r.Handle("GET /ws/traffic", m.ws.Handler(m.stream))
}

// liveHistory 返回后台常驻采集器缓存的最近 N 秒实时速率，避免关闭或刷新网页后仪表盘图表归零。
func (m *Module) liveHistory(w http.ResponseWriter, r *http.Request) {
	window := 60
	if raw := r.URL.Query().Get("window"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			window = min(n, liveRetention)
		}
	}
	points := []TimedTick{}
	if m.live != nil {
		if hist := m.live.RecentTicks(window); len(hist) > 0 {
			points = hist
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"points": points})
}

// stream 把内核 /traffic 的每秒一行转发成 trafficTickSchema（含服务端毫秒时间戳 t）。
// 内核未运行时握手直接 409；若已接入后台常驻 LiveProvider，共享同一条内核流。
func (m *Module) stream(w http.ResponseWriter, r *http.Request) {
	if !m.kernel.Running() {
		httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", "内核未在运行，请先应用配置")
		return
	}
	conn := m.ws.Upgrade(w, r)
	if conn == nil {
		return
	}
	defer conn.Close()

	if m.live != nil {
		ch, unsub := m.live.SubscribeLive()
		defer unsub()
		heartbeat := time.NewTicker(httpx.WSHeartbeat)
		defer heartbeat.Stop()
		checkKernel := time.NewTicker(2 * time.Second)
		defer checkKernel.Stop()
		for {
			select {
			case <-conn.Gone():
				return
			case <-m.done:
				conn.CloseWith(httpx.WSCloseShutdown, "shutdown")
				return
			case t := <-ch:
				if err := conn.Send(TimedTick{T: t.T, Up: t.Up, Down: t.Down}); err != nil {
					return
				}
			case <-checkKernel.C:
				if !m.kernel.Running() {
					conn.CloseWith(httpx.WSCloseKernelDown, "kernel unavailable")
					return
				}
			case <-heartbeat.C:
				if err := conn.Ping(); err != nil {
					return
				}
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	latest := make(chan TimedTick, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = m.kernel.Traffic(ctx, func(t singbox.TrafficTick) {
			frame := TimedTick{T: m.now().UnixMilli(), Up: t.Up, Down: t.Down}
			select {
			case latest <- frame:
			default: // 上一帧还没发出去：丢掉旧的，换成最新的
				select {
				case <-latest:
				default:
				}
				select {
				case latest <- frame:
				default:
				}
			}
		})
	}()
	defer func() { cancel(); <-ended }()

	heartbeat := time.NewTicker(httpx.WSHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-conn.Gone():
			return
		case <-m.done:
			conn.CloseWith(httpx.WSCloseShutdown, "shutdown")
			return
		case <-ended:
			conn.CloseWith(httpx.WSCloseKernelDown, "kernel unavailable")
			return
		case t := <-latest:
			if err := conn.Send(t); err != nil {
				return
			}
		case <-heartbeat.C:
			if err := conn.Ping(); err != nil {
				return
			}
		}
	}
}

// otherKey 是排行第 6 名以后合并成的一组（和前端 mock 一致：最多 5 个具名 + 其他）。
const otherKey = "其他"

const maxNamedKeys = 5

type total struct {
	Key  string `json:"key"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

// History 对应 trafficHistorySchema。buckets 每项是 {t, <key>: 下载字节}（页面按下载堆叠）。
type History struct {
	Range   string           `json:"range"`
	GroupBy string           `json:"groupBy"`
	Keys    []string         `json:"keys"`
	Buckets []map[string]any `json:"buckets"`
	Totals  []total          `json:"totals"`
}

func (m *Module) history(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rng, groupBy := q.Get("range"), q.Get("groupBy")
	if rng == "" {
		rng = "24h"
	}
	if groupBy == "" {
		groupBy = "container"
	}
	starts, end, ok := Windows(rng, m.now(), m.loc)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_RANGE", "range 只能是 24h、7d、30d、12m")
		return
	}
	if groupBy != "container" && groupBy != "node" && groupBy != "outbound" {
		httpx.WriteError(w, http.StatusBadRequest, "INVALID_GROUP_BY", "groupBy 只能是 container、node、outbound")
		return
	}
	from, to := starts[0].UnixMilli(), end.UnixMilli()
	var rows []store.TrafficRow
	var err error
	if reader, ok := m.live.(HistoryReader); ok {
		rows, err = reader.ReadHistory(groupBy, from, to, func() ([]store.TrafficRow, error) {
			return m.store.TrafficHistory(r.Context(), groupBy, from, to)
		})
	} else {
		rows, err = m.store.TrafficHistory(r.Context(), groupBy, from, to)
		if err == nil && m.live != nil {
			rows = append(rows, m.live.PendingRows(groupBy, from, to)...)
		}
	}
	switch {
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
		return
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取流量历史失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, Build(rng, groupBy, rows, starts))
}

// Windows 返回某个范围的分桶起点（按 loc 的本地时间对齐）和右边界：
// 24h = 24 个整点小时，7d = 28 个 6 小时，30d = 30 个自然日，12m = 12 个自然月。
func Windows(rng string, now time.Time, loc *time.Location) (starts []time.Time, end time.Time, ok bool) {
	n := now.In(loc)
	y, mo, d := n.Date()
	h := n.Hour()
	var at func(i int) time.Time
	var count int
	switch rng {
	case "24h":
		count = 24
		at = func(i int) time.Time { return time.Date(y, mo, d, h-(count-1)+i, 0, 0, 0, loc) }
	case "7d":
		count = 28
		h6 := h / 6 * 6
		at = func(i int) time.Time { return time.Date(y, mo, d, h6-6*(count-1-i), 0, 0, 0, loc) }
	case "30d":
		count = 30
		at = func(i int) time.Time { return time.Date(y, mo, d-(count-1)+i, 0, 0, 0, 0, loc) }
	case "12m":
		count = 12
		at = func(i int) time.Time { return time.Date(y, mo-time.Month(count-1-i), 1, 0, 0, 0, 0, loc) }
	default:
		return nil, time.Time{}, false
	}
	starts = make([]time.Time, count)
	for i := range starts {
		starts[i] = at(i)
	}
	return starts, at(count), true
}

// Build 把小时汇总行聚合成前端形状。范围内一行数据都没有时 buckets 返回 []（页面显示“暂无流量数据”），
// 有数据时返回完整的连续分桶，没有流量的桶是 0——“无数据”和“零流量”由此区分。
func Build(rng, groupBy string, rows []store.TrafficRow, starts []time.Time) History {
	out := History{Range: rng, GroupBy: groupBy, Keys: []string{}, Buckets: []map[string]any{}, Totals: []total{}}
	if len(rows) == 0 {
		return out
	}
	sums := map[string]*total{}
	for _, r := range rows {
		k := bucketKey(r.Key)
		t := sums[k]
		if t == nil {
			t = &total{Key: k}
			sums[k] = t
		}
		t.Up += r.Up
		t.Down += r.Down
	}
	ranked := make([]*total, 0, len(sums))
	for _, t := range sums {
		ranked = append(ranked, t)
	}
	sort.Slice(ranked, func(i, j int) bool {
		a, b := ranked[i].Up+ranked[i].Down, ranked[j].Up+ranked[j].Down
		if a != b {
			return a > b
		}
		return ranked[i].Key < ranked[j].Key
	})
	label := map[string]string{}
	if len(ranked) > maxNamedKeys+1 {
		other := &total{Key: otherKey}
		for _, t := range ranked[maxNamedKeys:] {
			label[t.Key] = otherKey
			other.Up += t.Up
			other.Down += t.Down
		}
		ranked = append(ranked[:maxNamedKeys:maxNamedKeys], other)
	}
	for _, t := range ranked {
		out.Keys = append(out.Keys, t.Key)
		out.Totals = append(out.Totals, *t)
	}
	for _, s := range starts {
		b := map[string]any{"t": s.UTC().Format(time.RFC3339)}
		for _, k := range out.Keys {
			b[k] = int64(0)
		}
		out.Buckets = append(out.Buckets, b)
	}
	for _, r := range rows {
		ts := time.UnixMilli(r.Bucket)
		i := sort.Search(len(starts), func(i int) bool { return starts[i].After(ts) }) - 1
		if i < 0 {
			continue
		}
		k := bucketKey(r.Key)
		if l, ok := label[k]; ok {
			k = l
		}
		out.Buckets[i][k] = out.Buckets[i][k].(int64) + r.Down
	}
	return out
}

// bucketKey 处理和 buckets 时间字段 "t" 同名的键（例如名为 t 的容器），改名避免覆盖。
func bucketKey(k string) string {
	if k == "t" {
		return "t_"
	}
	return k
}
