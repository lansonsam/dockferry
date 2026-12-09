// Package auth：登录、登出、当前用户、改密码、会话列表与撤销。
// 阶段：M1（已实现）。依赖：*session.Store、Logger、Events（发布 SessionRevoked）。
// Token 和访问控制分别在 api/tokens、api/access。
package auth

import (
	"errors"
	"net/http"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/session"
)

type Logger interface{ Info(source, message string) }

type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	store  *session.Store
	log    Logger
	events Events
}

func New(store *session.Store, log Logger, events Events) *Module {
	return &Module{store: store, log: log, events: events}
}

func (*Module) Name() string { return "auth" }

func (m *Module) Mount(r *httpx.Router) {
	r.Public("POST /api/v1/auth/login", m.login)
	r.Public("POST /api/v1/auth/logout", m.logout)
	r.Handle("GET /api/v1/auth/me", m.me)
	// 改密码和会话管理只允许浏览器会话：API Token 不能接管管理员账号或踢掉管理员。
	r.SessionOnly("POST /api/v1/auth/password", m.changePassword)
	r.SessionOnly("GET /api/v1/auth/sessions", m.listSessions)
	r.SessionOnly("DELETE /api/v1/auth/sessions/{id}", m.revokeSession)
}

func (m *Module) login(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if !httpx.ReadJSON(w, r, &input) {
		return
	}
	if err := m.store.Login(w, r, input.Password); err != nil {
		session.WriteError(w, err)
		return
	}
	m.log.Info("core", "管理员已登录")
	httpx.WriteOK(w)
}

func (m *Module) logout(w http.ResponseWriter, r *http.Request) {
	if m.store.Logout(w, r) {
		m.revoked("管理员已退出登录")
	}
	httpx.WriteOK(w)
}

func (m *Module) me(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"username": "admin", "mustChangePassword": false})
}

func (m *Module) changePassword(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if !httpx.ReadJSON(w, r, &input) {
		return
	}
	if err := m.store.ChangePassword(r, input.Current, input.Next); err != nil {
		if errors.Is(err, session.ErrWrongPassword) {
			// 已登录时输错旧密码不是 401，否则前端会误判为掉线。
			httpx.WriteError(w, http.StatusBadRequest, "INVALID_PASSWORD", "密码错误")
			return
		}
		session.WriteError(w, err)
		return
	}
	m.revoked("管理员密码已修改")
	httpx.WriteOK(w)
}

func (m *Module) listSessions(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, m.store.List(r))
}

func (m *Module) revokeSession(w http.ResponseWriter, r *http.Request) {
	if err := m.store.Revoke(r, r.PathValue("id")); err != nil {
		session.WriteError(w, err)
		return
	}
	m.revoked("管理员已撤销一个会话")
	httpx.WriteOK(w)
}

// revoked 记日志并广播：日志会唤醒 /ws/logs 重新校验会话，事件供其他长连接使用。
func (m *Module) revoked(message string) {
	m.log.Info("core", message)
	m.events.Publish(eventbus.SessionRevoked, nil)
}
