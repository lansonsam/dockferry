// Package setup：首次运行向导。
// 阶段：status / complete（密码 + 数据库选择）为 M1；check、network 为 M3；完整向导为 v1.1。
// 依赖：Admin（session.Store）、Database（store.Manager）、Logger、Gateway（容器分流编排，可为 nil）。
//
// status.panelOnly：宿主机支持容器分流（Linux + Docker socket）时为 false，前端走完整向导：
// 创建管理员后用受限的向导凭证执行配置，最终提交成功后才签发面板会话。
package setup

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"dockferry.local/core/internal/gateway"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/session"
	"dockferry.local/core/internal/store"
)

// Admin 是本模块需要的管理员能力。
type Admin interface {
	Initialized() bool
	SetupPending() bool
	CreateAdmin(w http.ResponseWriter, r *http.Request, password string, pending bool) error
	VerifySetup(password string) error
	FinishSetup(w http.ResponseWriter, r *http.Request) error
}

// Database 是本模块需要的数据库能力。
type Database interface {
	Status() store.Status
	SetupReady(context.Context, string) (bool, error)
	Install(ctx context.Context, choice *store.Config) (*store.Pending, error)
}

type Logger interface{ Info(source, message string) }

// Gateway 是环境检查和创建代理网络需要的编排能力（internal/gateway 实现）。
type Gateway interface {
	Supported() error
	Check(ctx context.Context, kernelAvailable bool, kernelVersion string) []gateway.EnvCheck
	UpdateNetwork(ctx context.Context, in gateway.NetworkInput) (gateway.NetworkView, error)
}

// Ports 检查 sing-box 要监听的端口有没有被占用（环境检查用，由 internal/app 实现；可为 nil）。
type Ports interface {
	Check(ctx context.Context) []gateway.EnvCheck
}

// Kernel 提供 sing-box 是否可用及版本（环境检查用）。
type Kernel interface {
	Available() bool
	Version(ctx context.Context) (string, error)
}

type Module struct {
	CompletionGate sync.Locker
	features       func() []string
	version        string
	admin          Admin
	db             Database
	log            Logger
	gw             Gateway
	kernel         Kernel
	ports          Ports
	secure         bool
	lease          setupLease
	mu             sync.Mutex // 串行化初始化：数据库和密码要么都生效，要么都不生效
}

func New(version string, admin Admin, db Database, log Logger, gw Gateway, kernel Kernel, ports Ports, secure bool, features func() []string) *Module {
	return &Module{version: version, admin: admin, db: db, log: log, gw: gw, kernel: kernel, ports: ports, secure: secure, features: features}
}

func (*Module) Name() string { return "setup" }

func (m *Module) Mount(r *httpx.Router) {
	r.Public("GET /api/v1/setup/status", m.status)
	// 首次运行还没有管理员会话，claim 和 complete 用独立的短期凭证绑定浏览器。
	r.Public("POST /api/v1/setup/claim", m.claim)
	// 管理员创建、凭据恢复和最终提交由初始化凭证保护，此前没有正式会话。
	r.Public("POST /api/v1/setup/admin", m.createAdmin)
	r.Public("POST /api/v1/setup/complete", m.complete)
	r.Handle("POST /api/v1/setup/check", m.check)     // 环境检查：Docker socket、nftables、TPROXY、sing-box、转发、Tailscale、子网
	r.Handle("POST /api/v1/setup/network", m.network) // 一键创建代理网络
}

func (m *Module) check(w http.ResponseWriter, r *http.Request) {
	ok, ver := false, ""
	if m.kernel != nil && m.kernel.Available() {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		v, err := m.kernel.Version(ctx)
		cancel()
		ok, ver = err == nil, v
	}
	if m.gw == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "GATEWAY_UNAVAILABLE", "容器分流未启用")
		return
	}
	checks := m.gw.Check(r.Context(), ok, ver)
	if m.ports != nil && m.gw.Supported() == nil {
		checks = append(checks, m.ports.Check(r.Context())...)
	}
	httpx.WriteJSON(w, http.StatusOK, checks)
}

func (m *Module) network(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string `json:"name"`
		Subnet  string `json:"subnet"`
		Gateway string `json:"gateway"`
	}
	if !httpx.ReadJSON(w, r, &body) {
		return
	}
	if m.gw == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "GATEWAY_UNAVAILABLE", "容器分流未启用")
		return
	}
	if body.Name == "" || body.Subnet == "" || body.Gateway == "" {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请填写网络名、子网和网关")
		return
	}
	v, err := m.gw.UpdateNetwork(r.Context(), gateway.NetworkInput{Name: body.Name, Driver: "bridge", Subnet: body.Subnet, Gateway: body.Gateway, GwPriority: gateway.DefaultNetwork().GwPriority})
	if err != nil {
		writeGatewayErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func writeGatewayErr(w http.ResponseWriter, err error) {
	var ge *gateway.Error
	msg := err.Error()
	if errors.As(err, &ge) {
		msg = ge.Msg
	}
	switch {
	case errors.Is(err, gateway.ErrUnsupported):
		httpx.WriteError(w, http.StatusServiceUnavailable, "GATEWAY_UNAVAILABLE", msg)
	case errors.Is(err, gateway.ErrInvalid):
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", msg)
	case errors.Is(err, gateway.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", msg)
	default:
		httpx.WriteError(w, http.StatusBadGateway, "DOCKER_FAILED", "Docker 操作失败："+msg)
	}
}

func (m *Module) status(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writeStatus(w, r)
}

func (m *Module) writeStatus(w http.ResponseWriter, r *http.Request) {
	pending := m.admin.SetupPending()
	initialized := m.admin.Initialized() && !pending
	features := []string{}
	if initialized && m.features != nil {
		features = m.features()
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"initialized": initialized, "hasPassword": m.admin.Initialized(), "setupAuthorized": pending && m.lease.matches(r, time.Now()), "version": m.version, "panelOnly": !pending && (m.gw == nil || m.gw.Supported() != nil),
		"database": m.db.Status(), "features": features,
	})
}

// createAdmin 请求体：{password, database?: {driver: "sqlite"|"postgres", dsn?}}。
// 不传 database 时使用环境变量指定的数据库，否则默认 SQLite。
func (m *Module) createAdmin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string        `json:"password"`
		Database *store.Config `json:"database"`
	}
	if !httpx.ReadJSON(w, r, &input) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.admin.SetupPending() {
		// 过期或重启后必须验证原密码。不能重新安装数据库或覆盖原管理员。
		now := time.Now()
		if now.Before(m.lease.expires) && !m.lease.authorize(w, r, now) {
			return
		}
		if err := m.admin.VerifySetup(input.Password); err != nil {
			session.WriteError(w, err)
			return
		}
		m.issue(w, now)
		httpx.WriteJSON(w, 200, map[string]bool{"ok": true, "initialized": false})
		return
	}
	if m.admin.Initialized() {
		session.WriteError(w, session.ErrAlreadyInitialized)
		return
	}
	if !m.lease.authorize(w, r, time.Now()) {
		return
	}
	if err := session.ValidateNew(input.Password); err != nil {
		session.WriteError(w, err)
		return
	}
	if input.Database != nil {
		if err := input.Database.Validate(); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
			return
		}
	}

	pending, err := m.db.Install(ctx, input.Database)
	if errors.Is(err, store.ErrLocked) {
		httpx.WriteError(w, http.StatusConflict, "DATABASE_LOCKED", "数据库已由环境变量指定，不能在向导中修改")
		return
	}
	if err != nil {
		m.log.Info("core", "初始化失败：数据库不可用")
		httpx.WriteError(w, http.StatusBadRequest, "DATABASE_UNAVAILABLE", err.Error())
		return
	}
	if ctx.Err() != nil {
		pending.Rollback()
		httpx.WriteError(w, http.StatusBadRequest, "DATABASE_UNAVAILABLE", "数据库初始化超时或请求已取消")
		return
	}
	if err := pending.Commit(); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "STORAGE_ERROR", "无法保存数据库配置")
		return
	}
	pendingWizard := m.gw != nil && m.gw.Supported() == nil
	if err := m.admin.CreateAdmin(w, r, input.Password, pendingWizard); err != nil {
		pending.Rollback()
		session.WriteError(w, err)
		return
	}
	if pendingWizard {
		m.issue(w, time.Now())
	} else {
		m.release(w)
	}
	m.log.Info("core", "管理员已创建，数据库："+string(m.db.Status().Driver))
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true, "initialized": !pendingWizard})
}

func (m *Module) complete(w http.ResponseWriter, r *http.Request) {
	var input struct {
		SnapshotID string `json:"snapshotId"`
	}
	if !httpx.ReadJSON(w, r, &input) {
		return
	}
	// 先读完请求并检查租约，避免慢客户端或未授权请求独占提交边界。
	m.mu.Lock()
	pending := m.admin.SetupPending()
	allowed := pending && m.lease.authorize(w, r, time.Now())
	m.mu.Unlock()
	if !pending {
		session.WriteError(w, session.ErrNotInitialized)
		return
	}
	if !allowed {
		return
	}
	if m.CompletionGate != nil {
		m.CompletionGate.Lock()
		defer m.CompletionGate.Unlock()
	}
	if r.Context().Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.admin.SetupPending() {
		session.WriteError(w, session.ErrNotInitialized)
		return
	}
	if !m.lease.authorize(w, r, time.Now()) {
		return
	}
	id, err := strconv.ParseInt(input.SnapshotID, 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteError(w, 409, "SETUP_NOT_READY", "请先成功应用网关配置")
		return
	}
	ready, err := m.db.SetupReady(r.Context(), input.SnapshotID)
	if err != nil {
		httpx.WriteError(w, 500, "STORAGE_ERROR", "无法确认配置应用状态")
		return
	}
	if !ready {
		httpx.WriteError(w, 409, "SETUP_NOT_READY", "配置尚未成功应用或仍有未应用的改动")
		return
	}
	if err := m.admin.FinishSetup(w, r); err != nil {
		session.WriteError(w, err)
		return
	}
	m.release(w)
	m.log.Info("core", "网关初始化完成")
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true, "initialized": true})
}
