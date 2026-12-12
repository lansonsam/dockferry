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
	c, err := r.Cookie(leaseCookie)
	if err == nil {
		digest := sha256.Sum256([]byte(c.Value))
		if subtle.ConstantTimeCompare(digest[:], l.digest[:]) == 1 {
			return true
		}
	}
	httpx.WriteError(w, http.StatusLocked, "SETUP_IN_PROGRESS", "当前正在初始化，禁止访问")
	return false
}

func (m *Module) setLeaseCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: leaseCookie, Value: value, Path: "/api/v1/setup", MaxAge: maxAge, HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteStrictMode})
}

func (m *Module) claim(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.admin.Initialized() {
		now := time.Now()
		var token string
		if now.Before(m.lease.expires) {
			if !m.lease.authorize(w, r, now) {
				return
			}
			c, _ := r.Cookie(leaseCookie)
			token = c.Value
		} else {
			var raw [32]byte
			rand.Read(raw[:])
			token = hex.EncodeToString(raw[:])
		}
		m.lease = setupLease{digest: sha256.Sum256([]byte(token)), expires: now.Add(leaseTTL)}
		m.setLeaseCookie(w, token, int(leaseTTL/time.Second))
	}
	m.status(w, r)
}
