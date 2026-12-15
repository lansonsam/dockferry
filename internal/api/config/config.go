// Package config：配置草稿与应用：查看待应用 diff、应用、丢弃、当前生效配置、手写覆盖、校验任意 JSON。
// 应用流程：锁定草稿 → 生成 → sing-box check → 原子替换 → 重载 → 提交，失败回滚。
//
// 阶段：M2。依赖：store（草稿/修订/应用任务）、platform/singbox（生成、check、重载）。
// 事件：发布 config.applied / config.apply.failed。
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// 内核不可用时的统一用户可见说明。
const unavailableMessage = "未找到 sing-box 内核，无法校验和应用配置。\n请安装 sing-box 并把它加入 PATH，或设置 DOCKFERRY_SINGBOX 指向可执行文件。"

// errKernelUnavailable 在本模块内部标记内核缺失（singbox.ErrUnavailable 经 errors.Is 也能命中，
// 但 narrow 接口允许替身内核直接返回这个哨兵）。
var errKernelUnavailable = errors.New("kernel unavailable")

// Database 是本模块需要的持久化能力：数据库在初始化后才存在，每次请求时解析。
type Database interface {
	Conn(ctx context.Context) (*store.DB, error)
}

// Kernel 是应用流水线依赖的内核能力（platform/singbox.Local 实现）。
// 比共享契约里的 Kernel 接口多出 ActiveConfig / ClashAPIAddr：流水线回滚需要读旧配置，
// 生成配置要把 Clash API 地址写进 experimental 段。
type Kernel interface {
	Available() bool
	Check(ctx context.Context, config []byte) (output string, err error)
	Apply(ctx context.Context, config []byte) error
	// ActiveConfig 读当前活跃配置原文；从未应用过时返回 nil, nil。
	ActiveConfig(ctx context.Context) ([]byte, error)
	// ClashAPIAddr 返回写进配置的 Clash API 地址。
	ClashAPIAddr() string
	// FetchProxy 返回面板经指定出站下载用的回环入站地址和密码（见 generate.go buildFetch）。
	FetchProxy() (addr, password string)
}

// Events 是事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

// Logger 写面板日志（logbuf 兼容）；可选。
type Logger interface {
	Info(source, message string)
}

type Module struct {
	database Database
	kernel   Kernel
	events   Events
	logger   Logger

	dnsInbound string // sing-box dns-in 监听地址（DNS 前端的转发目标），见 SetDNSInbound

	mu          sync.Mutex // 应用流水线串行执行（discard / 快照恢复也走这把锁）
	recoverDone bool       // 恢复核对只做一次（拿到数据库后的第一个请求里）
}

// New 组装 config 模块。kernel 为 nil 时所有内核相关操作按“内核不可用”处理。
func New(db Database, kernel Kernel, events Events, logger Logger) *Module {
	return &Module{database: db, kernel: kernel, events: events, logger: logger}
}

// SetDNSInbound 设置生成配置里 dns-in 的监听地址（启动配置 dns_inbound，由 internal/app 注入）。
// 不设置时用 dnsfront.DefaultUpstream。
func (m *Module) SetDNSInbound(addr string) *Module {
	m.dnsInbound = addr
	return m
}

func (*Module) Name() string { return "config" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/config/pending", m.getPending)
	r.Handle("DELETE /api/v1/config/pending", m.discardPending)
	r.Handle("POST /api/v1/config/apply", m.apply)
	r.Handle("GET /api/v1/config/current", m.current)
	r.Handle("GET /api/v1/config/override", m.getOverride)
	r.Handle("PUT /api/v1/config/override", m.putOverride)
	r.Handle("POST /api/v1/config/check", m.check)
}

// kernelParams 是生成器需要的内核侧参数（Clash API 地址、下载入站）。
type kernelParams struct {
	ClashAPI   string
	Fetch      FetchInbound
	DNSInbound string
}

func (m *Module) kernelParams() kernelParams {
	if m.kernel == nil {
		return kernelParams{ClashAPI: "127.0.0.1:9090", DNSInbound: m.dnsInbound}
	}
	addr, password := m.kernel.FetchProxy()
	return kernelParams{ClashAPI: m.kernel.ClashAPIAddr(), Fetch: FetchInbound{Addr: addr, Password: password}, DNSInbound: m.dnsInbound}
}

func (m *Module) publish(topic string, payload any) {
	if m.events != nil {
		m.events.Publish(topic, payload)
	}
}

func (m *Module) logf(source, format string, args ...any) {
	if m.logger != nil {
		m.logger.Info(source, fmt.Sprintf(format, args...))
	}
}

// ApplySnapshot 使用快照生成候选，应用成功后再替换资源表
// （backend-design §5“快照恢复走同一条校验和应用路径”）。
// 这是给 snapshots 模块复用的稳定入口：它不 import 本包，而是在自己的包里声明
// 签名相同的窄接口（Applier），由 internal/app 注入。
//
// sourceJSON 是 config_revisions.source 原文；reason 进入新修订的 reason 列。
// 返回新修订 id；失败时错误是中文说明（校验失败、回滚、降级都在错误文本里）。
func (m *Module) ApplySnapshot(ctx context.Context, sourceJSON []byte, reason string) (int64, error) {
	var source map[string]any
	if err := json.Unmarshal(sourceJSON, &source); err != nil || source == nil {
		return 0, errors.New("快照数据不是合法 JSON")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	db, err := m.database.Conn(ctx)
	if err != nil {
		return 0, err
	}
	res, err := m.applyLocked(ctx, db, reason, source)
	if err != nil {
		return 0, err
	}
	if !res.OK {
		return 0, errors.New(res.Check.Output)
	}
	return strconv.ParseInt(*res.SnapshotID, 10, 64)
}

// SelectionGate 让组装层把面板选择与内核配置替换串行化，避免重载覆盖在途选择。
func (m *Module) SelectionGate() sync.Locker { return &m.mu }
