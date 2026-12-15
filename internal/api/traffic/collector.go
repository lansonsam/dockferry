package traffic

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// Source 是采集器读取的内核能力：连接快照 + 当前内核实例的启动时间（用来识别重启）。
type Source interface {
	Connections(ctx context.Context) (singbox.Connections, error)
	StartedAt() time.Time
}

// LiveSource 是可选的实时每秒速率流（platform/singbox.Local 实现）。
// 采集器常驻订阅它并保留最近 5 分钟环形缓冲，避免浏览器关闭或刷新后仪表盘图表归零。
type LiveSource interface {
	Running() bool
	Traffic(ctx context.Context, fn func(singbox.TrafficTick)) error
}

// TimedTick 是带服务端毫秒时间戳的每秒上下行速率。
type TimedTick struct {
	T    int64 `json:"t"`
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

// liveRetention 是实时速率环形缓冲保留条数；liveFreshWindow 是「新鲜点」时间窗口：
// 超过这个时长没有新点（内核停止 / 断流）就把旧点视为过期，不再当成当前实时速率。
const (
	liveRetention     = 300 // 后台常驻保留最近 5 分钟（每秒 1 点）
	liveFreshWindowMs = 10_000
)

// Archive 写 traffic_stats。
type Archive interface {
	AddTraffic(ctx context.Context, rows []store.TrafficDelta) error
	PruneTraffic(ctx context.Context, before int64) (int64, error)
}

// Logger 写面板日志；采集失败只在状态变化时记一条，不刷屏。
type Logger interface{ Info(source, message string) }

// UnknownKey 是三个维度里“归不到具体对象”的键：没有来源 IP、没有出站链，
// 或者连接在两次采样之间开始又结束（只能从内核总计里推算出来）。
const UnknownKey = "未知"

// Retention 是 traffic_stats 的保留期：12m 视图需要 12 个自然月，多留 1 个月余量。
const Retention = 13

const hourMs = int64(time.Hour / time.Millisecond)

// Collector 周期性采样连接表，按连接 ID 计算上下行增量，按小时累加到 container / node / outbound 三个维度。
//
// 增量规则：
//   - 同一连接两次采样的差值；计数回退（不应发生）按从 0 开始计。
//   - 新连接整段计入；但采集器启动后的第一次采样里，早于采集器启动的连接只记基线
//     （它的历史字节可能已由上一次运行归档，宁少勿重）。
//   - 连接在两次采样之间关闭时，它最后一段字节不在连接表里：用内核总计（uploadTotal/downloadTotal）
//     的增量减去本次已归属的增量得到余量，按消失连接上一次的增量比例分摊；没有消失连接则归到“未知”。
//   - 内核重启（StartedAt 变化或总计回退）：丢弃旧连接状态，总计基线归零，不产生负增量。
//   - 内核未运行或 Clash API 失败：本次不采样，保留状态；断流期间的流量无从得知，不补 0。
type Collector struct {
	source     Source
	archive    Archive
	containers ContainerResolver
	log        Logger
	sample     time.Duration
	flushEvery time.Duration
	now        func() time.Time

	started   time.Time
	gen       time.Time // 上次成功采样时内核实例的启动时间
	havePrev  bool
	prevUp    int64
	prevDown  int64
	conns     map[string]connState
	pendingMu sync.Mutex // 保护 pending：Sample/Flush 写，HTTP history 读未刷盘增量
	pending   map[pendingKey]*[2]int64
	lastPrune time.Time
	lastErr   string

	// 按容器（container 维度的键）的实时速度：Sample 写、HTTP 读，单独加锁。
	speedMu   sync.Mutex
	speedHist []speedSample
	speeds    map[string][2]float64
	speedAt   time.Time
	lastAt    time.Time

	// 后台常驻每秒总速率环形缓冲 + WS 订阅广播，保证页面关闭重开后曲线不丢。
	liveMu   sync.Mutex
	liveRing []TimedTick
	liveSubs map[chan TimedTick]struct{}

	// historyMu 是历史查询与刷盘的协调锁：Flush 在写库 + 提交期间持写锁，history 的
	// 「读库 + 合并内存 pending」持读锁，避免读到旧库后恰逢交换导致整批两端都取不到。
	historyMu sync.RWMutex
}

type connState struct {
	up, down         int64 // 上次看到的累计字节
	lastUp, lastDown int64 // 上次采样的增量（分摊余量的权重）
	keys             [3]string
}

type pendingKey struct {
	bucket    int64
	dimension string
	key       string
}

var dimensions = [3]string{"container", "node", "outbound"}

// maxPending 限制写库失败时内存里积压的行数（每行是一个 小时×维度×键）。
const maxPending = 100_000

// NewCollector 创建采集器。sample 是采样周期，flush 是写库周期；零值取默认 2 秒 / 30 秒。
func NewCollector(source Source, archive Archive, containers ContainerResolver, log Logger, sample, flush time.Duration) *Collector {
	if sample <= 0 {
		sample = 2 * time.Second
	}
	if flush <= 0 {
		flush = 30 * time.Second
	}
	return &Collector{
		source: source, archive: archive, containers: containers, log: log,
		sample: sample, flushEvery: flush, now: time.Now,
		conns: map[string]connState{}, pending: map[pendingKey]*[2]int64{},
		liveSubs: map[chan TimedTick]struct{}{},
	}
}

// Run 阻塞到 ctx 取消；退出前用独立的超时把最后一批写库。
func (c *Collector) Run(ctx context.Context) {
	c.started = c.now()
	var liveWG sync.WaitGroup
	if live, ok := c.source.(LiveSource); ok {
		liveWG.Go(func() { c.runLive(ctx, live) })
	}
	sample := time.NewTicker(c.sample)
	defer sample.Stop()
	flush := time.NewTicker(c.flushEvery)
	defer flush.Stop()
	for {
		select {
		case <-ctx.Done():
			liveWG.Wait()
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			c.Sample(sctx)
			cancel()
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			c.Flush(fctx)
			cancel()
			return
		case <-sample.C:
			sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			c.Sample(sctx)
			cancel()
		case <-flush.C:
			fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			c.Flush(fctx)
			c.Prune(fctx)
			cancel()
		}
	}
}

// runLive 常驻订阅内核 /traffic 流；内核未启动或重启断流时退避重连，不依赖浏览器是否打开。
func (c *Collector) runLive(ctx context.Context, live LiveSource) {
	for {
		if ctx.Err() != nil {
			return
		}
		if live.Running() {
			_ = live.Traffic(ctx, func(t singbox.TrafficTick) {
				c.RecordLive(TimedTick{T: c.now().UnixMilli(), Up: t.Up, Down: t.Down})
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// RecordLive 写入一条实时速率并广播给所有在线订阅者（供后台流和测试调用）。
func (c *Collector) RecordLive(t TimedTick) {
	c.liveMu.Lock()
	if len(c.liveRing) == liveRetention {
		copy(c.liveRing, c.liveRing[1:])
		c.liveRing = c.liveRing[:liveRetention-1]
	}
	c.liveRing = append(c.liveRing, t)
	for ch := range c.liveSubs {
		select {
		case ch <- t:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- t:
			default:
			}
		}
	}
	c.liveMu.Unlock()
}

// RecentTicks 返回后台缓存的最近 limit 条实时速率（按时间正序）。
// 仅用末点判定断流，正常采集时保留请求窗口的全部历史。
func (c *Collector) RecentTicks(limit int) []TimedTick {
	c.liveMu.Lock()
	defer c.liveMu.Unlock()
	if limit <= 0 || limit > liveRetention {
		limit = liveRetention
	}
	now := c.now().UnixMilli()
	n := len(c.liveRing)
	if n == 0 || now-c.liveRing[n-1].T > liveFreshWindowMs {
		return []TimedTick{}
	}
	out := make([]TimedTick, 0, limit)
	for _, tick := range c.liveRing[max(0, n-limit):] {
		if now-tick.T <= int64(limit)*1000 {
			out = append(out, tick)
		}
	}
	return out
}

// SubscribeLive 订阅实时速率推送；返回只读通道和退订函数。
func (c *Collector) SubscribeLive() (<-chan TimedTick, func()) {
	ch := make(chan TimedTick, 4)
	c.liveMu.Lock()
	c.liveSubs[ch] = struct{}{}
	c.liveMu.Unlock()
	return ch, func() {
		c.liveMu.Lock()
		delete(c.liveSubs, ch)
		c.liveMu.Unlock()
	}
}

// PendingRows 返回尚未刷库的内存流量增量，供 /traffic/history 实时叠加展示。
func (c *Collector) PendingRows(dimension string, from, to int64) []store.TrafficRow {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	return c.pendingRowsLocked(dimension, from, to)
}

func (c *Collector) pendingRowsLocked(dimension string, from, to int64) []store.TrafficRow {
	var out []store.TrafficRow
	for k, v := range c.pending {
		if k.dimension == dimension && k.bucket >= from && k.bucket < to {
			out = append(out, store.TrafficRow{Bucket: k.bucket, Dimension: k.dimension, Key: k.key, Up: v[0], Down: v[1]})
		}
	}
	return out
}

// ReadHistory 在同一把读锁内完成「调用方读库 + 合并内存 pending」，与 Flush 的写锁互斥：
// 刷盘提交成功前，查询要么读到旧库 + 这批 pending，要么等刷盘结束后读到新库，不会漏计。
// 这一步持读锁执行期间，pending 不会被 Flush 交换走。
func (c *Collector) ReadHistory(dimension string, from, to int64, load func() ([]store.TrafficRow, error)) ([]store.TrafficRow, error) {
	c.historyMu.RLock()
	defer c.historyMu.RUnlock()
	rows, err := load()
	if err != nil {
		return nil, err
	}
	c.pendingMu.Lock()
	pending := c.pendingRowsLocked(dimension, from, to)
	c.pendingMu.Unlock()
	return append(rows, pending...), nil
}

func (c *Collector) keysOf(conn singbox.Connection) [3]string {
	container := conn.SourceIP
	if c.containers != nil && conn.SourceIP != "" {
		if name, ok := c.containers.NameByIP(conn.SourceIP); ok {
			container = name
		}
	}
	if container == "" {
		container = UnknownKey
	}
	node, outbound := UnknownKey, UnknownKey
	if n := len(conn.Chains); n > 0 {
		node, outbound = conn.Chains[0], conn.Chains[n-1] // Clash API 顺序：节点在前，规则命中的出站在后
	}
	return [3]string{container, node, outbound}
}

func (c *Collector) add(bucket int64, keys [3]string, up, down int64) {
	if up <= 0 && down <= 0 {
		return
	}
	up, down = max(up, 0), max(down, 0)
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	for i, dim := range dimensions {
		k := pendingKey{bucket, dim, keys[i]}
		p := c.pending[k]
		if p == nil {
			if len(c.pending) >= maxPending {
				c.report("流量归档积压过多，已丢弃新增量")
				return
			}
			p = &[2]int64{}
			c.pending[k] = p
		}
		p[0] += up
		p[1] += down
	}
}

// Sample 采样一次（Run 内部调用；导出给测试按步驱动）。
func (c *Collector) Sample(ctx context.Context) {
	if c.started.IsZero() {
		c.started = c.now()
	}
	snap, err := c.source.Connections(ctx)
	if err != nil {
		return // 内核没跑或 API 暂时失败：保留状态，等下一次
	}
	now := c.now()
	bucket := now.UnixMilli() / hourMs * hourMs
	gen := c.source.StartedAt()
	if c.havePrev && (!gen.Equal(c.gen) || snap.UploadTotal < c.prevUp || snap.DownloadTotal < c.prevDown) {
		// 内核重启：旧连接都已断开，最后一段无从得知；新实例的总计从 0 开始。
		c.conns = map[string]connState{}
		c.prevUp, c.prevDown = 0, 0
	}
	first := !c.havePrev
	var sumUp, sumDown int64
	perContainer := map[string][2]int64{}
	seen := make(map[string]bool, len(snap.Connections))
	for _, conn := range snap.Connections {
		seen[conn.ID] = true
		st, ok := c.conns[conn.ID]
		var du, dd int64
		switch {
		case ok:
			du, dd = conn.Upload-st.up, conn.Download-st.down
			if du < 0 {
				du = conn.Upload
			}
			if dd < 0 {
				dd = conn.Download
			}
		case first && conn.Start.Before(c.started):
			// 基线：只记当前值，不计入
		default:
			du, dd = conn.Upload, conn.Download
		}
		keys := st.keys
		if !ok {
			keys = c.keysOf(conn)
		}
		c.add(bucket, keys, du, dd)
		if du > 0 || dd > 0 {
			pc := perContainer[keys[0]]
			perContainer[keys[0]] = [2]int64{pc[0] + max(du, 0), pc[1] + max(dd, 0)}
		}
		sumUp += du
		sumDown += dd
		c.conns[conn.ID] = connState{up: conn.Upload, down: conn.Download, lastUp: du, lastDown: dd, keys: keys}
	}
	var gone []connState
	for id, st := range c.conns {
		if !seen[id] {
			gone = append(gone, st)
			delete(c.conns, id)
		}
	}
	if !first {
		c.distribute(bucket, gone, snap.UploadTotal-c.prevUp-sumUp, snap.DownloadTotal-c.prevDown-sumDown)
	}
	c.updateSpeeds(now, first, perContainer)
	c.prevUp, c.prevDown, c.gen, c.havePrev = snap.UploadTotal, snap.DownloadTotal, gen, true
}

// speedWindow 是算容器速度的窗口：sing-box 的连接计数成批更新（实测 2–3 秒一跳），
// 只看相邻两次采样会在 0 和尖峰之间跳。
const speedWindow = 6 * time.Second

type speedSample struct {
	from, to time.Time
	per      map[string][2]int64
}

// updateSpeeds 把本次采样的各容器增量记进窗口，速度 = 窗口内增量之和 / 窗口跨度
// （只算现存连接，已关闭连接的余量不计入）。
func (c *Collector) updateSpeeds(now time.Time, first bool, per map[string][2]int64) {
	c.speedMu.Lock()
	defer c.speedMu.Unlock()
	from := c.lastAt
	c.lastAt = now
	if first || !now.After(from) {
		c.speedHist, c.speeds, c.speedAt = nil, map[string][2]float64{}, now
		return
	}
	c.speedHist = append(c.speedHist, speedSample{from: from, to: now, per: per})
	for len(c.speedHist) > 1 && now.Sub(c.speedHist[1].from) >= speedWindow {
		c.speedHist = c.speedHist[1:]
	}
	span := now.Sub(c.speedHist[0].from).Seconds()
	sum := map[string][2]int64{}
	for _, h := range c.speedHist {
		for k, v := range h.per {
			s := sum[k]
			sum[k] = [2]int64{s[0] + v[0], s[1] + v[1]}
		}
	}
	sp := make(map[string][2]float64, len(sum))
	for k, v := range sum {
		sp[k] = [2]float64{float64(v[0]) / span, float64(v[1]) / span}
	}
	c.speeds, c.speedAt = sp, now
}

// ContainerSpeeds 返回最近一次采样的各容器速度（字节/秒）。采样停了（内核没跑）超过 3 个周期
// 就返回空，不把旧速度当实时值。
func (c *Collector) ContainerSpeeds() map[string][2]float64 {
	c.speedMu.Lock()
	defer c.speedMu.Unlock()
	if c.speedAt.IsZero() || c.now().Sub(c.speedAt) > 3*c.sample {
		return map[string][2]float64{}
	}
	return c.speeds
}

// distribute 把总计里没归属到现存连接的余量分给本次消失的连接（按上次增量加权）；
// 没有消失连接时归到“未知”（采样间隙里开始又结束的短连接）。
func (c *Collector) distribute(bucket int64, gone []connState, up, down int64) {
	up, down = max(up, 0), max(down, 0)
	if up == 0 && down == 0 {
		return
	}
	if len(gone) == 0 {
		c.add(bucket, [3]string{UnknownKey, UnknownKey, UnknownKey}, up, down)
		return
	}
	var wUp, wDown int64
	for _, g := range gone {
		wUp += g.lastUp + 1
		wDown += g.lastDown + 1
	}
	var restUp, restDown = up, down
	for i, g := range gone {
		su, sd := up*(g.lastUp+1)/wUp, down*(g.lastDown+1)/wDown
		if i == len(gone)-1 { // 整除余数给最后一个，保证总和不丢字节
			su, sd = restUp, restDown
		}
		restUp -= su
		restDown -= sd
		c.add(bucket, g.keys, su, sd)
	}
}

// Flush 把积压的增量写库；没有积压时不碰数据库。失败时保留积压，下次重试。
// 持 historyMu 写锁完成「交换 pending → 写库 → 提交成功」：期间 history 的「读库 + 合并 pending」
// 会等这次刷盘结束再读，不会出现读到旧库、pending 又已被取空的漏计窗口。
func (c *Collector) Flush(ctx context.Context) {
	c.historyMu.Lock()
	defer c.historyMu.Unlock()
	c.pendingMu.Lock()
	if len(c.pending) == 0 {
		c.pendingMu.Unlock()
		c.lastErr = ""
		return
	}
	snapshot := c.pending
	c.pending = map[pendingKey]*[2]int64{}
	c.pendingMu.Unlock()

	rows := make([]store.TrafficDelta, 0, len(snapshot))
	for k, v := range snapshot {
		rows = append(rows, store.TrafficDelta{Bucket: k.bucket, Dimension: k.dimension, Key: k.key, Up: v[0], Down: v[1]})
	}
	if err := c.archive.AddTraffic(ctx, rows); err != nil {
		// 写库失败：把这一批合并回 pending，下次重试不丢字节。
		c.pendingMu.Lock()
		for k, v := range snapshot {
			p := c.pending[k]
			if p == nil {
				p = &[2]int64{}
				c.pending[k] = p
			}
			p[0] += v[0]
			p[1] += v[1]
		}
		c.pendingMu.Unlock()
		if errors.Is(err, store.ErrUnavailable) {
			return // 面板尚未初始化：没有库可写，积压保留
		}
		c.report(fmt.Sprintf("流量归档写入失败，稍后重试：%v", err))
		return
	}
	c.lastErr = ""
}

// Prune 按保留期清理旧数据，每小时最多一次；只在周期刷库时调用，关闭时不做。
func (c *Collector) Prune(ctx context.Context) {
	now := c.now()
	if now.Sub(c.lastPrune) >= time.Hour {
		before := now.AddDate(0, -Retention, 0).UnixMilli()
		if _, err := c.archive.PruneTraffic(ctx, before); err != nil {
			if errors.Is(err, store.ErrUnavailable) {
				return
			}
			c.report(fmt.Sprintf("清理过期流量统计失败：%v", err))
			return
		}
		c.lastPrune = now
	}
	c.lastErr = ""
}

func (c *Collector) report(msg string) {
	if msg == c.lastErr || c.log == nil {
		return
	}
	c.lastErr = msg
	c.log.Info("core", msg)
}
