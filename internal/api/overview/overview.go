// Package overview：仪表盘概览 GET /overview。
// 阶段：网关就绪（Linux + Docker，数据库已初始化）时返回网关形状（gatewayOverviewSchema），
// 否则返回面板形状 {panel:{version,uptimeSec}, features}——不用 0 伪装网关概览；
// features 列出已真实接入的功能模块，前端按它逐个放开页面。
// 依赖：Gateway（网关概览的数据来源，由 app 聚合内核 / 容器 / 流量 / DNS；可为 nil）。
package overview

import (
	"context"
	"net/http"
	"time"

	"dockferry.local/core/internal/httpx"
)

// Gateway 提供网关概览；ok=false 表示网关不可用（非 Linux、Docker 不通、未初始化），回落到面板形状。
type Gateway interface {
	Overview(ctx context.Context) (GatewayOverview, bool)
}

// GatewayOverview 对应 web/schemas/system.ts 的 gatewayOverviewSchema。
type GatewayOverview struct {
	Core struct {
		Running   bool    `json:"running"`
		Version   string  `json:"version"`
		UptimeSec float64 `json:"uptimeSec"`
	} `json:"core"`
	Mode       string `json:"mode"`
	Containers struct {
		Proxied int `json:"proxied"`
		Total   int `json:"total"`
		Running int `json:"running"`
	} `json:"containers"`
	TrafficToday      Split `json:"trafficToday"`
	TrafficMonth      Split `json:"trafficMonth"`
	ActiveConnections int   `json:"activeConnections"`
	DNS               struct {
		QueriesToday int64   `json:"queriesToday"`
		BlockRate    float64 `json:"blockRate"`
		CacheHitRate float64 `json:"cacheHitRate"`
	} `json:"dns"`
	Top struct {
		Containers []NamedBytes  `json:"containers"`
		Domains    []DomainCount `json:"domains"`
		Nodes      []NamedBytes  `json:"nodes"`
	} `json:"top"`
}

// Split 是直连 / 代理的字节数。
type Split struct {
	Direct int64 `json:"direct"`
	Proxy  int64 `json:"proxy"`
}

type NamedBytes struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type DomainCount struct {
	Domain string `json:"domain"`
	Count  int    `json:"count"`
}

type Module struct {
	version string
	start   time.Time
	dynamic func() []string // 依赖运行环境的功能（例如 containers 只在 Linux + Docker 可用时出现）
	gw      Gateway
}

func New(version string, start time.Time, dynamic func() []string, gw Gateway) *Module {
	return &Module{version: version, start: start, dynamic: dynamic, gw: gw}
}

func (*Module) Name() string { return "overview" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/overview", m.get)
}

// Features 是已接入的功能模块（与 web/components/layout/nav.ts 的 PATH_FEATURE 对应）：
// proxies = 节点 / 订阅 / 策略组 / 路由规则 / 规则集（含测速、出口检测），
// settings = 常规设置，config = 配置草稿 / 校验 / 应用 / 快照，
// security = 安全页里的 API Token 与访问控制，backup = 备份与恢复页（导出 / 导入，快照属于 config）。
// monitor = 实时连接、流量统计（/monitor/logs 属于面板页，本来就可用）。
// dns = 上游 / 分流规则 / 本地记录 / 过滤 / 查询日志 / 缓存。
var Features = []string{"proxies", "settings", "config", "monitor", "security", "backup", "dns"}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	if m.gw != nil {
		if o, ok := m.gw.Overview(r.Context()); ok {
			httpx.WriteJSON(w, http.StatusOK, o)
			return
		}
	}
	features := m.Features()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"panel":    map[string]any{"version": m.version, "uptimeSec": time.Since(m.start).Seconds()},
		"features": features,
	})
}

// Features 只读取模块能力，首屏导航不需要等待完整的网关统计。
func (m *Module) Features() []string {
	features := append([]string{}, Features...)
	if m.dynamic != nil {
		features = append(features, m.dynamic()...)
	}
	return features
}
