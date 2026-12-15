package setup

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"time"

	"dockferry.local/core/internal/httpx"
)

const leaseTTL = 15 * time.Minute
const leaseCookie = "dockferry_setup"

// 仅保存摘要。状态查询、预取和健康检查都不能占用初始化名额。
// 与提交共用 Module.mu，避免安装数据库期间发生所有权切换。
type setupLease struct {
	digest  [sha256.Size]byte
	expires time.Time
}

func (l setupLease) authorize(w http.ResponseWriter, r *http.Request, now time.Time) bool {
	if !now.Before(l.expires) {
		httpx.WriteError(w, http.StatusForbidden, "SETUP_TOKEN_REQUIRED", "初始化凭证缺失或已过期，请刷新页面重新开始")
		return false
	}
	if l.matches(r, now) {
		return true
	}
	httpx.WriteError(w, http.StatusLocked, "SETUP_IN_PROGRESS", "当前正在初始化，禁止访问")
	return false
}

func (m *Module) setLeaseCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: leaseCookie, Value: value, Path: "/api/v1", MaxAge: maxAge, HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteStrictMode})
}

func (l setupLease) matches(r *http.Request, now time.Time) bool {
	if !now.Before(l.expires) {
		return false
	}
	c, err := r.Cookie(leaseCookie)
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(c.Value))
	return subtle.ConstantTimeCompare(digest[:], l.digest[:]) == 1
}

func (m *Module) issue(w http.ResponseWriter, now time.Time) {
	var raw [32]byte
	rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	m.lease = setupLease{digest: sha256.Sum256([]byte(token)), expires: now.Add(leaseTTL)}
	m.setLeaseCookie(w, token, int(leaseTTL/time.Second))
}

func (m *Module) release(w http.ResponseWriter) {
	m.lease = setupLease{}
	m.setLeaseCookie(w, "", -1)
}

func (m *Module) claim(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if now.Before(m.lease.expires) {
		if !m.lease.authorize(w, r, now) {
			return
		}
		c, _ := r.Cookie(leaseCookie)
		m.lease.expires = now.Add(leaseTTL)
		m.setLeaseCookie(w, c.Value, int(leaseTTL/time.Second))
	} else if !m.admin.Initialized() {
		m.issue(w, now)
	}
	m.writeStatus(w, r)
}

// AllowWizard 只接受 ServeMux 已匹配的方法和路由。新增页面、管理接口、WebSocket 默认不放行。
func (m *Module) AllowWizard(r *http.Request) bool {
	if !wizardPatterns[r.Pattern] {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.admin.SetupPending() && m.lease.matches(r, time.Now())
}

// wizardPatterns 是向导放行的路由模板集合（与 AllowWizard 同源；组装层的提交边界也用它判断）。
var wizardPatterns = map[string]bool{
	"POST /api/v1/setup/check": true, "POST /api/v1/setup/network": true,
	"GET /api/v1/containers": true, "PUT /api/v1/containers/{id}/proxy": true,
	"GET /api/v1/nodes": true, "POST /api/v1/nodes/import": true,
	"POST /api/v1/setup/subscription": true,
	"GET /api/v1/groups":              true, "POST /api/v1/groups": true, "GET /api/v1/rules": true, "POST /api/v1/rules": true,
	"GET /api/v1/rulesets": true, "POST /api/v1/rulesets": true, "POST /api/v1/rulesets/{id}/refresh": true,
	"GET /api/v1/dns/servers": true, "POST /api/v1/dns/servers": true, "GET /api/v1/dns/rules": true, "POST /api/v1/dns/rules": true,
	"GET /api/v1/dns/config": true, "PATCH /api/v1/dns/config": true, "GET /api/v1/dns/filters": true, "POST /api/v1/dns/filters": true, "POST /api/v1/dns/filters/{id}/refresh": true,
	"GET /api/v1/config/pending": true, "POST /api/v1/config/apply": true,
}

// Allows 报告某个路由模板是否在向导白名单内（供 internal/app 的提交边界门闸使用）。
func (m *Module) Allows(pattern string) bool { return wizardPatterns[pattern] }
