// Package core：内核管理 /core。
//
// “内核”包括两部分：
//   - backend：DockFerry 后端自身（版本、构建哈希、进程、内存、数据库），M1 已实现；
//   - singbox：sing-box 代理内核（本地进程模式）：版本、运行状态、geo 规则集状态。
//
// restart 用当前活跃配置重启内核；geo-update 强制刷新全部 geoip-/geosite- 规则集
// （sing-box 1.12+ 已移除 .db 地理数据库，geo 数据以 SRS 规则集形式分发，
// 内核重启后按 update_interval 自动更新，这里刷新的是面板的缓存和内容校验）。
// upgrade（下载替换内核二进制）按设计文档不做第一版——容器模式下升级=换镜像版本，
// 保留 501 占位。
//
// 依赖：Database（store.Manager）、History（logbuf）、sing-box 内核与规则集刷新（窄接口注入）。
// 事件：重启成功发布 core.state.changed，Geo 缓存更新由规则集模块发布事件。
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"dockferry.local/core/internal/buildinfo"
	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/logbuf"
	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/store"
)

// Database 是本模块需要的数据库信息。
type Database interface {
	Info(ctx context.Context) store.Info
}

// History 是本模块读取后端事件用的日志缓冲。
type History interface {
	Since(cursor uint64) ([]logbuf.Line, <-chan struct{})
}

// Logger 写面板日志（内核事件进入 /core 的 history 展示）。
type Logger interface {
	Info(source, message string)
}

// Kernel 是内核管理需要的 sing-box 能力（platform/singbox.Local 实现）；可为 nil。
type Kernel interface {
	Available() bool
	Running() bool
	Version(ctx context.Context) (string, error)
	StartedAt() time.Time
	Pid() int
	MemoryBytes() uint64
	Restart(ctx context.Context) error
}

// GeoRefresher 是 geo-update 需要的规则集操作（rulesets 模块与 store 经 app 适配注入）。
type GeoRefresher interface {
	// GeoRulesets 列出内置（geoip-/geosite-）规则集。
	GeoRulesets(ctx context.Context) ([]store.Ruleset, error)
	// RulesetContentSizes 返回各规则集缓存内容的字节数（未缓存为 0）。
	RulesetContentSizes(ctx context.Context) (map[string]int64, error)
	// RefreshOne 拉取、校验并写回一条规则集的缓存（返回规则条数）。
	RefreshOne(ctx context.Context, id string) (int, error)
}

// Events 是事件发布能力；可为 nil。
type Events interface {
	Publish(topic string, payload any)
}

const historyLimit = 20

type Module struct {
	start   time.Time
	db      Database
	history History
	logger  Logger
	kernel  Kernel
	geo     GeoRefresher
	events  Events

	verMu        sync.Mutex
	verCached    string
	verCheckedAt time.Time
}

func New(start time.Time, db Database, history History, logger Logger, kernel Kernel, geo GeoRefresher, events Events) *Module {
	return &Module{start: start, db: db, history: history, logger: logger, kernel: kernel, geo: geo, events: events}
}

func (*Module) Name() string { return "core" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/core", m.get)
	r.Handle("POST /api/v1/core/restart", m.restart)
	r.Handle("POST /api/v1/core/geo-update", m.geoUpdate)
	r.Planned("M2",
		"POST /api/v1/core/upgrade", // 升级 sing-box（下载替换二进制，第一版不做：容器模式升级=换镜像）
	)
}

type event struct {
	At    string `json:"at"`
	Event string `json:"event"`
}

type backend struct {
	buildinfo.Info
	PID         int        `json:"pid"`
	StartedAt   string     `json:"startedAt"`
	UptimeSec   float64    `json:"uptimeSec"`
	MemoryBytes uint64     `json:"memoryBytes"` // Go 运行时向系统申请的内存
	Goroutines  int        `json:"goroutines"`
	Database    store.Info `json:"database"`
	History     []event    `json:"history"` // 最近的后端事件，新的在前
}

// geoEntry 对齐 singboxSchema 的 geo 数组项。SRS 规则集没有上游“版本号”概念，
// version 用缓存刷新日期（YYYYMMDD）——展示目的是“多旧”，不是精确版本。
type geoEntry struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	UpdatedAt string `json:"updatedAt"`
	SizeBytes int64  `json:"sizeBytes"`
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"backend": backend{
			Info:        buildinfo.Get(),
			PID:         os.Getpid(),
			StartedAt:   m.start.UTC().Format(time.RFC3339),
			UptimeSec:   time.Since(m.start).Seconds(),
			MemoryBytes: mem.Sys,
			Goroutines:  runtime.NumGoroutine(),
			Database:    m.db.Info(ctx),
			History:     m.eventsHistory(),
		},
		"singbox": m.singboxInfo(ctx),
	})
}

// singboxInfo 组装内核状态；内核不可用返回 null（合同 singbox 可空——未安装是正常状态）。
func (m *Module) singboxInfo(ctx context.Context) any {
	if m.kernel == nil || !m.kernel.Available() {
		return nil
	}
	version, err := m.kernel.Version(ctx)
	if err != nil {
		version = ""
	}
	running := m.kernel.Running()
	started := m.kernel.StartedAt()
	var uptime float64
	var pid any
	if running {
		uptime = time.Since(started).Seconds()
		pid = m.kernel.Pid()
	}
	geo := []geoEntry{}
	if m.geo != nil {
		geo = m.geoList(ctx)
	}
	latest := m.latestVersion(ctx)
	if latest == "" {
		latest = version // 查询失败按当前版本报——不制造“可升级”的假提示
	}
	return map[string]any{
		"running":       running,
		"version":       version,
		"latestVersion": latest,
		"channel":       "stable",
		"uptimeSec":     uptime,
		"pid":           pid,
		"memoryBytes":   m.kernel.MemoryBytes(),
		"goroutines":    0, // 内核是外部进程，goroutine 数对面板不可知；0 表示“未知”
		"geo":           geo,
		// 内核事件和后端事件写在同一个日志缓冲里，统一放 backend.history；
		// 这里再给一份，前端合并两边后每条会出现两次。
		"history": []event{},
	}
}

// latestVersion 查 sing-box 上游最新稳定版（GitHub releases）：成功缓存一小时，
// 失败也缓存五分钟（离线/被墙环境下不该让每个 GET /core 都等满超时）。
// 展示用途 only：升级本身按设计文档不做第一版（容器模式下升级 = 换镜像版本）。
// 查询失败返回空串，调用方回退到当前版本，不伪造“已是最新”之外的信息。
func (m *Module) latestVersion(ctx context.Context) string {
	m.verMu.Lock()
	if m.verCached != "" && time.Since(m.verCheckedAt) < time.Hour {
		defer m.verMu.Unlock()
		return m.verCached
	}
	if m.verCached == "" && !m.verCheckedAt.IsZero() && time.Since(m.verCheckedAt) < 5*time.Minute {
		defer m.verMu.Unlock()
		return ""
	}
	m.verMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	res, err := netfetch.Fetch(ctx, "https://api.github.com/repos/SagerNet/sing-box/releases/latest", netfetch.Options{MaxBytes: 64 << 10})
	version := ""
	if err == nil {
		var rel struct {
			TagName string `json:"tag_name"`
		}
		if json.Unmarshal(res.Body, &rel) == nil {
			version = strings.TrimPrefix(rel.TagName, "v")
		}
	}
	m.verMu.Lock()
	m.verCached = version
	m.verCheckedAt = time.Now()
	m.verMu.Unlock()
	return version
}

// geoList 汇总 geoip-/geosite- 规则集的缓存状态。读取失败返回已收集的部分
// （geo 是展示数据，数据库抖动不该拖垮整个 /core）。
func (m *Module) geoList(ctx context.Context) []geoEntry {
	out := []geoEntry{}
	sets, err := m.geo.GeoRulesets(ctx)
	if err != nil {
		return out
	}
	sizes, err := m.geo.RulesetContentSizes(ctx)
	if err != nil {
		sizes = map[string]int64{}
	}
	for _, rs := range sets {
		entry := geoEntry{Name: rs.Tag}
		if rs.LastUpdated != nil {
			t := time.UnixMilli(*rs.LastUpdated).UTC()
			entry.Version = t.Format("20060102")
			entry.UpdatedAt = t.Format(time.RFC3339)
		}
		entry.SizeBytes = sizes[rs.ID]
		out = append(out, entry)
	}
	return out
}

// restart 用当前活跃配置重启内核。失败如实报错：内核不可用 503、
// 没应用过配置或重启失败 502/409（错误文本里带内核的原因）。
func (m *Module) restart(w http.ResponseWriter, r *http.Request) {
	// 内核重启要等就绪探测
	httpx.ExtendDeadline(w, time.Minute)
	if m.kernel == nil || !m.kernel.Available() {
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", "未找到 sing-box 内核（请安装 sing-box 并加入 PATH，或设置 DOCKFERRY_SINGBOX）")
		return
	}
	if err := m.kernel.Restart(r.Context()); err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "RESTART_FAILED", "重启内核失败："+err.Error())
		return
	}
	m.logf("内核已重启")
	if m.events != nil {
		m.events.Publish(eventbus.CoreStateChanged, map[string]any{"state": "restarted"})
	}
	httpx.WriteOK(w)
}

// geoUpdate 刷新全部 geoip-/geosite- 面板缓存：逐条下载并用内核校验。
// 部分失败不是成功：只要有失败就按 502 返回明细，已成功的条目留在缓存里（如实反馈）。
// 活跃远程规则集由 sing-box 自己按配置维护。
func (m *Module) geoUpdate(w http.ResponseWriter, r *http.Request) {
	// 逐条下载 + 内核校验，串行执行
	httpx.ExtendDeadline(w, 5*time.Minute)
	if m.geo == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
		return
	}
	sets, err := m.geo.GeoRulesets(r.Context())
	if err != nil {
		if errors.Is(err, store.ErrUnavailable) {
			httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取规则集失败")
		return
	}
	if len(sets) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "还没有 geoip-/geosite- 规则集，请先在规则集页面添加")
		return
	}
	// 刷新串行执行：每条都是一次真实下载 + 内核校验，并行只会放大对上游的压力。
	failed := []string{}
	refreshed := 0
	for _, rs := range sets {
		if _, err := m.geo.RefreshOne(r.Context(), rs.ID); err != nil {
			failed = append(failed, fmt.Sprintf("「%s」（%s）", rs.Tag, firstLine(err.Error())))
			continue
		}
		refreshed++
	}
	if len(failed) > 0 {
		msg := fmt.Sprintf(" geo 规则集刷新失败（%d/%d 成功）：%s", refreshed, len(sets), strings.Join(failed, "、"))
		m.logf(msg)
		httpx.WriteError(w, http.StatusBadGateway, "REFRESH_FAILED", strings.TrimSpace(msg))
		return
	}
	m.logf(fmt.Sprintf("Geo 规则集面板缓存已刷新（%d 个）；内核的远程规则集按其配置独立更新", refreshed))
	// 响应合同是整个 core 对象。
	m.get(w, r)
}

// eventsHistory 取日志缓冲里后端（source=core）的最近事件。
func (m *Module) eventsHistory() []event {
	lines, _ := m.history.Since(0)
	out := []event{}
	for i := len(lines) - 1; i >= 0 && len(out) < historyLimit; i-- {
		if l := lines[i]; l.Source == "core" {
			out = append(out, event{At: time.UnixMilli(l.Time).UTC().Format(time.RFC3339), Event: l.Message})
		}
	}
	return out
}

func (m *Module) logf(msg string) {
	if m.logger != nil {
		m.logger.Info("core", msg)
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
