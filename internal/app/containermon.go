package app

import (
	"context"
	"strings"
	"time"

	"dockferry.local/core/internal/api/connections"
	"dockferry.local/core/internal/api/containers"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// containerMonitor 把 M5 的数据源（内核连接快照、traffic_stats）按容器名聚合，供容器页使用。
// 归属靠 gateway.NameByIP（来源 IP → 容器名），和流量归档用的是同一个解析器。
type containerMonitor struct {
	kernel interface {
		Connections(ctx context.Context) (singbox.Connections, error)
	}
	names interface{ NameByIP(ip string) (string, bool) }
	db    trafficStore

	speeds interface{ ContainerSpeeds() map[string][2]float64 } // traffic.Collector：每 2 秒采样算出的速度
}

// snapshot 取内核连接；内核没跑或调用失败时返回空（容器页照常可用，只是没有实时数据）。
func (m *containerMonitor) snapshot(ctx context.Context) []singbox.Connection {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	snap, err := m.kernel.Connections(ctx)
	if err != nil {
		return nil
	}
	return snap.Connections
}

// ContainerSpeeds 直接用流量采集器每次采样算出的速度（按容器名聚合，和归档同一份数据）。
func (m *containerMonitor) ContainerSpeeds(context.Context) map[string][2]float64 {
	return m.speeds.ContainerSpeeds()
}

// ContainerConnections 返回来源属于该容器的当前连接（最多 50 条）。
func (m *containerMonitor) ContainerConnections(ctx context.Context, name string) []containers.Conn {
	out := []containers.Conn{}
	for _, c := range m.snapshot(ctx) {
		if n, ok := m.names.NameByIP(c.SourceIP); !ok || n != name {
			continue
		}
		host := c.Host
		if host == "" {
			host = c.DestIP
		}
		out = append(out, containers.Conn{ID: c.ID, Host: host, Rule: connections.RuleLabel(c.Rule),
			Chain: strings.Join(connections.ForwardChain(c.Chains), " → "), Up: c.Upload, Down: c.Download})
		if len(out) == 50 {
			break
		}
	}
	return out
}

// ContainerTraffic24h 返回最近 24 个整点的上下行字节（traffic_stats 的 container 维度）。
func (m *containerMonitor) ContainerTraffic24h(ctx context.Context, name string) []containers.TrafficPoint {
	end := time.Now().Truncate(time.Hour)
	start := end.Add(-23 * time.Hour)
	rows, err := m.db.TrafficHistory(ctx, "container", start.UnixMilli(), end.Add(time.Hour).UnixMilli())
	if err != nil {
		return nil
	}
	byHour := map[int64]store.TrafficRow{}
	for _, r := range rows {
		if r.Key == name {
			byHour[r.Bucket] = r
		}
	}
	out := make([]containers.TrafficPoint, 0, 24)
	for h := start; !h.After(end); h = h.Add(time.Hour) {
		r := byHour[h.UnixMilli()]
		out = append(out, containers.TrafficPoint{T: h.UTC().Format(time.RFC3339), Up: r.Up, Down: r.Down})
	}
	return out
}

// containerDNS 把 DNS 前端的查询日志按容器名筛出来给容器详情页。
type containerDNS struct {
	src interface {
		RecentByClient(name string, limit int) []dnsfront.LogEntry
	}
}

func (d containerDNS) RecentByClient(name string, limit int) []containers.DNSEntry {
	out := []containers.DNSEntry{}
	for _, e := range d.src.RecentByClient(name, limit) {
		out = append(out, containers.DNSEntry{Time: time.UnixMilli(e.Time).UTC().Format(time.RFC3339), Domain: e.Domain,
			QType: e.QType, Status: e.Status, Answer: e.Answer})
	}
	return out
}
