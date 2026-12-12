// Package setup：首次运行向导。
// 阶段：status / complete（密码 + 数据库选择）为 M1；check、network 为 M3；完整向导为 v1.1。
// 依赖：Admin（session.Store）、Database（store.Manager）、Logger、Gateway（容器分流编排，可为 nil）。
//
// status.panelOnly：宿主机支持容器分流（Linux + Docker socket）时为 false，前端走完整向导：
// 先用 complete 创建管理员（同时登录），之后的环境检查、网络、节点、DNS、容器都走登录后的普通接口。
// 所以 check / network 仍要求登录，不需要在初始化前开放任何探测宿主机或改动 Docker 的接口。
package setup

import (
	"context"
	"errors"
	"net/http"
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
	Setup(w http.ResponseWriter, r *http.Request, password string) error
}

// Database 是本模块需要的数据库能力。
type Database interface {
	Status() store.Status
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
	features func() []string
	version  string
	admin    Admin
	db       Database
	log      Logger
	gw       Gateway
	kernel   Kernel
	ports    Ports
	secure   bool
	lease    setupLease
	mu       sync.Mutex // 串行化初始化：数据库和密码要么都生效，要么都不生效
}

func New(version string, admin Admin, db Database, log Logger, gw Gateway, kernel Kernel, ports Ports, secure bool, features func() []string) *Module {
	return &Module{version: version, admin: admin, db: db, log: log, gw: gw, kernel: kernel, ports: ports, secure: secure, features: features}
}

func (*Module) Name() string { return "setup" }

func (m *Module) Mount(r *httpx.Router) {
	r.Public("GET /api/v1/setup/status", m.status)
	// 首次运行还没有管理员会话，claim 和 complete 用独立的短期凭证绑定浏览器。
	r.Public("POST /api/v1/setup/claim", m.claim)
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

func (m *Module) status(w http.ResponseWriter, _ *http.Request) {
	initialized := m.admin.Initialized()
	features := []string{}
	if initialized && m.features != nil {
		features = m.features()
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"initialized": initialized, "hasPassword": initialized, "version": m.version, "panelOnly": m.gw == nil || m.gw.Supported() != nil,
		"database": m.db.Status(), "features": features,
	})
}

// complete 请求体：{password, database?: {driver: "sqlite"|"postgres", dsn?}}。
// 不传 database 时使用环境变量指定的数据库，否则默认 SQLite。
func (m *Module) complete(w http.ResponseWriter, r *http.Request) {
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
	if err := m.admin.Setup(w, r, input.Password); err != nil {
		pending.Rollback()
		session.WriteError(w, err)
		return
	}
	m.lease = setupLease{}
	m.setLeaseCookie(w, "", -1)
	m.log.Info("core", "管理员初始化完成，数据库："+string(m.db.Status().Driver))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "nodesAdded": 0, "containersJoined": 0, "snapshotId": nil})
}
