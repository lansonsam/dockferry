package app

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"dockferry.local/core/internal/api/overview"
	"dockferry.local/core/internal/store"
)

// gatewayOverview 聚合仪表盘的网关概览：内核状态、代理模式、容器数、今日 / 本月流量（traffic_stats）、
// 活动连接数、DNS 统计和排行。网关不可用（非 Linux、Docker 不通）或数据库未初始化时 ok=false，
// 前端回落到面板形状。各项数据源失败时该项记 0 / 空，不让整个仪表盘不可用。
type gatewayOverview struct{ a *App }

func (g gatewayOverview) Overview(ctx context.Context) (overview.GatewayOverview, bool) {
	a := g.a
	var o overview.GatewayOverview
	db := a.db.DB()
	if db == nil || a.gateway.Supported() != nil {
		return o, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	o.Core.Running = a.kernel.Running()
	if o.Core.Running {
		if at := a.kernel.StartedAt(); !at.IsZero() {
			o.Core.UptimeSec = time.Since(at).Seconds()
		}
		if conns, err := a.kernel.Connections(ctx); err == nil {
			o.ActiveConnections = len(conns.Connections)
		}
	}
	if v, err := a.kernel.Version(ctx); err == nil {
		o.Core.Version = v
	}

	o.Mode = "rule"
	if raw, err := db.GetSettings(ctx, "general"); err == nil {
		var s struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(raw, &s) == nil && s.Mode != "" {
			o.Mode = s.Mode
		}
	}

	if list, err := a.gateway.Containers(ctx); err == nil {
		o.Containers.Total = len(list)
		for _, c := range list {
			if c.Proxied {
				o.Containers.Proxied++
			}
			if c.State == "running" {
				o.Containers.Running++
			}
		}
	}

	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	end := now.Add(time.Hour).UnixMilli()
	outbound, _ := db.TrafficHistory(ctx, "outbound", month.UnixMilli(), end)
	for _, r := range outbound {
		s := splitOf(r)
		o.TrafficMonth.Direct += s.Direct
		o.TrafficMonth.Proxy += s.Proxy
		if r.Bucket >= day.UnixMilli() {
			o.TrafficToday.Direct += s.Direct
			o.TrafficToday.Proxy += s.Proxy
		}
	}
	containersToday, _ := db.TrafficHistory(ctx, "container", day.UnixMilli(), end)
	o.Top.Containers = topBytes(containersToday, nil, 5)
	nodesToday, _ := db.TrafficHistory(ctx, "node", day.UnixMilli(), end)
	o.Top.Nodes = topBytes(nodesToday, map[string]bool{"direct": true, "block": true}, 5)

	o.Top.Domains = []overview.DomainCount{}
	if a.dns != nil {
		st := a.dns.Stats()
		o.DNS.QueriesToday, o.DNS.BlockRate, o.DNS.CacheHitRate = st.QueriesToday, st.BlockRate, st.CacheHitRate
		for _, d := range a.dns.TopDomains(day.UnixMilli(), 5) {
			o.Top.Domains = append(o.Top.Domains, overview.DomainCount{Domain: d.Domain, Count: d.Count})
		}
	}
	return o, true
}

// splitOf 按规则命中的出站把一行流量归到直连或代理；拦截（block）不算流量。
func splitOf(r store.TrafficRow) overview.Split {
	switch r.Key {
	case "direct":
		return overview.Split{Direct: r.Up + r.Down}
	case "block", "reject":
		return overview.Split{}
	default:
		return overview.Split{Proxy: r.Up + r.Down}
	}
}

// topBytes 按键汇总上下行字节，取前 limit 名（跳过 skip 里的键）。
func topBytes(rows []store.TrafficRow, skip map[string]bool, limit int) []overview.NamedBytes {
	sum := map[string]int64{}
	for _, r := range rows {
		if !skip[r.Key] {
			sum[r.Key] += r.Up + r.Down
		}
	}
	out := make([]overview.NamedBytes, 0, len(sum))
	for k, v := range sum {
		out = append(out, overview.NamedBytes{Name: k, Bytes: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
