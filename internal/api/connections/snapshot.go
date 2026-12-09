package connections

import (
	"math"
	"slices"
	"strings"
	"time"

	"dockferry.local/core/internal/platform/singbox"
)

// Connection 对应 web/schemas/monitor.ts 的 connectionSchema。
type Connection struct {
	ID        string   `json:"id"`
	Start     int64    `json:"start"`
	Network   string   `json:"network"`
	SourceIP  string   `json:"sourceIp"`
	Source    *string  `json:"source"`
	Host      string   `json:"host"`
	DestIP    string   `json:"destIp"`
	DestPort  int      `json:"destPort"`
	Rule      string   `json:"rule"`
	Chain     []string `json:"chain"`
	Upload    int64    `json:"upload"`
	Download  int64    `json:"download"`
	UpSpeed   int64    `json:"upSpeed"`
	DownSpeed int64    `json:"downSpeed"`
}

// Snapshot 对应 connectionsSnapshotSchema。
type Snapshot struct {
	Connections   []Connection `json:"connections"`
	UploadTotal   int64        `json:"uploadTotal"`
	DownloadTotal int64        `json:"downloadTotal"`
}

// tracker 用最近一个窗口（rateWindow）内的字节增量算每条连接的速度（字节/秒）。
// 不能只看相邻两次：sing-box 的连接计数是成批更新的（NAS 实测约每 2–3 秒跳一次），
// 每秒采样会在 0 和尖峰之间来回跳，界面上大部分时间显示 0。
// 每个 WebSocket 连接各有一个，不跨客户端共享。
type tracker struct {
	containers ContainerResolver
	hist       []sample // 时间升序：窗口内的采样，外加一个刚好在窗口边界外的作起点
}

type sample struct {
	at    time.Time
	bytes map[string][2]int64
}

const rateWindow = 3 * time.Second

func newTracker(containers ContainerResolver) *tracker {
	return &tracker{containers: containers}
}

// next 把内核快照转换成前端形状并更新历史。速度 = (当前累计 − 窗口起点累计) / 间隔；
// 窗口起点里没有的新连接用它出现后的最早一次采样作起点；只出现过一次的连接、计数回退的连接记 0。
func (t *tracker) next(snap singbox.Connections, now time.Time) Snapshot {
	out := Snapshot{Connections: make([]Connection, 0, len(snap.Connections)), UploadTotal: snap.UploadTotal, DownloadTotal: snap.DownloadTotal}
	// 窗口起点：至少 rateWindow 之前的最近一次采样；更老的丢掉。
	for len(t.hist) > 1 && now.Sub(t.hist[1].at) >= rateWindow {
		t.hist = t.hist[1:]
	}
	cur := make(map[string][2]int64, len(snap.Connections))
	for _, c := range snap.Connections {
		cur[c.ID] = [2]int64{c.Upload, c.Download}
		conn := convert(c, t.containers)
		for _, h := range t.hist { // 从最老的开始，找到第一个包含这条连接的采样
			p, ok := h.bytes[c.ID]
			if !ok {
				continue
			}
			if dt := now.Sub(h.at).Seconds(); dt > 0 {
				conn.UpSpeed = rate(c.Upload-p[0], dt)
				conn.DownSpeed = rate(c.Download-p[1], dt)
			}
			break
		}
		out.Connections = append(out.Connections, conn)
	}
	t.hist = append(t.hist, sample{at: now, bytes: cur})
	return out
}

func rate(delta int64, dt float64) int64 {
	if delta <= 0 {
		return 0
	}
	return int64(math.Round(float64(delta) / dt))
}

func convert(c singbox.Connection, containers ContainerResolver) Connection {
	network := strings.ToLower(c.Network)
	if network != "udp" {
		network = "tcp"
	}
	var source *string
	if containers != nil && c.SourceIP != "" {
		if name, ok := containers.NameByIP(c.SourceIP); ok {
			source = &name
		}
	}
	return Connection{
		ID: c.ID, Start: c.Start.UnixMilli(), Network: network,
		SourceIP: c.SourceIP, Source: source, Host: c.Host, DestIP: c.DestIP, DestPort: c.DestPort,
		Rule: RuleLabel(c.Rule), Chain: ForwardChain(c.Chains),
		Upload: c.Upload, Download: c.Download,
	}
}

// ForwardChain 把 Clash API 的 chains（节点在前、策略组在后）翻转成前端的顺序：
// chain[0] 是规则命中的出站，chain[len-1] 是实际发出的节点。
func ForwardChain(chains []string) []string {
	out := slices.Clone(chains)
	if out == nil {
		return []string{}
	}
	slices.Reverse(out)
	return out
}

// RuleLabel 去掉 sing-box 规则描述里的 " => route(出站)" 尾巴（出站已经在 chain 里展示）。
func RuleLabel(rule string) string {
	if head, _, ok := strings.Cut(rule, " => "); ok {
		return head
	}
	return rule
}
