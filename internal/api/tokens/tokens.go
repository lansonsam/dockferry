// Package tokens：API Token（read / write 两种范围），供脚本和 Home Assistant 等调用。
//
// 阶段：M6。
// 依赖：Store（api_tokens 表，只存前缀和 SHA-256 哈希）、Logger
// 事件：无
//
// 令牌格式：dft_<12 位十六进制前缀>_<43 位 base64url 密钥>（前缀 6 字节、密钥 32 字节随机）。
// 库里存 "dft_<前缀>" 和整串令牌的 SHA-256；令牌本身是高熵随机数，不需要慢哈希。
// 明文只在创建响应里出现一次，列表、日志、错误信息都只出现前缀。
//
// 本模块同时实现 httpx.TokenVerifier，由 app 注入 Router：
//   - read 只允许 GET / HEAD（含 WebSocket 握手），write 允许全部方法；
//   - 令牌管理、访问控制、改密码、会话管理是 SessionOnly 路由，任何令牌都 403，
//     避免令牌给自己续命 / 新建更高权限的令牌、把管理员锁在外面或接管管理员账号；
//   - last_used 每个令牌每分钟最多写一次库。
package tokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力，由 internal/store 实现。
type Store interface {
	ListAPITokens(ctx context.Context) ([]store.APIToken, error)
	CreateAPIToken(ctx context.Context, t store.APIToken, limit int) error
	APITokenByPrefix(ctx context.Context, prefix string) (store.APIToken, error)
	DeleteAPIToken(ctx context.Context, id string) error
	TouchAPIToken(ctx context.Context, id string, at int64) error
}

type Logger interface{ Info(source, message string) }

const (
	tokenHead   = "dft_"
	prefixBytes = 6
	secretBytes = 32
	prefixLen   = len(tokenHead) + prefixBytes*2 // "dft_" + 12 位十六进制
	tokenLen    = prefixLen + 1 + 43             // + "_" + base64url(32 字节)
	maxTokens   = 50
	maxNameLen  = 64
	touchEvery  = time.Minute
)

type Module struct {
	store Store
	log   Logger
	now   func() time.Time

	mu      sync.Mutex
	touched map[string]time.Time // id → 上次写 last_used 的时间
}

func New(st Store, logger Logger) *Module {
	return &Module{store: st, log: logger, now: time.Now, touched: map[string]time.Time{}}
}

func (*Module) Name() string { return "tokens" }

func (m *Module) Mount(r *httpx.Router) {
	r.SessionOnly("GET /api/v1/auth/tokens", m.list)
	r.SessionOnly("POST /api/v1/auth/tokens", m.create)
	r.SessionOnly("DELETE /api/v1/auth/tokens/{id}", m.revoke)
}

// view 是 tokenSchema 的形状；时间为 RFC3339，从未使用为 null。
type view struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Prefix    string  `json:"prefix"`
	CreatedAt string  `json:"createdAt"`
	LastUsed  *string `json:"lastUsed"`
	Scope     string  `json:"scope"`
}

func toView(t store.APIToken) view {
	v := view{ID: t.ID, Name: t.Name, Prefix: t.Prefix, Scope: t.Scope, CreatedAt: iso(t.CreatedAt)}
	if t.LastUsed != nil {
		s := iso(*t.LastUsed)
		v.LastUsed = &s
	}
	return v
}

func iso(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	list, err := m.store.ListAPITokens(r.Context())
	if !writeStoreError(w, err) {
		return
	}
	out := make([]view, 0, len(list))
	for _, t := range list {
		out = append(out, toView(t))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if !httpx.ReadJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maxNameLen || !utf8.ValidString(in.Name) {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token 名称不能为空，且不超过 64 个字符")
		return
	}
	if in.Scope != string(httpx.ScopeRead) && in.Scope != string(httpx.ScopeWrite) {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token 范围只能是 read 或 write")
		return
	}
	id, err := store.NewID()
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "生成 Token 失败")
		return
	}
	// 前缀碰撞概率极低（48 位），撞上唯一约束就换一个重试。
	for range 3 {
		token, prefix, err := generate()
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "生成 Token 失败")
			return
		}
		t := store.APIToken{ID: id, Name: in.Name, Prefix: prefix, SecretHash: hashOf(token), Scope: in.Scope, CreatedAt: m.now().UnixMilli()}
		err = m.store.CreateAPIToken(r.Context(), t, maxTokens)
		if errors.Is(err, store.ErrConflict) && !isMessage(err) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		scope := "只读"
		if in.Scope == string(httpx.ScopeWrite) {
			scope = "读写"
		}
		m.log.Info("core", "已创建 API Token「"+in.Name+"」（"+scope+"，前缀 "+prefix+"）")
		httpx.WriteJSON(w, http.StatusOK, struct {
			view
			Secret string `json:"secret"`
		}{toView(t), token})
		return
	}
	httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "生成 Token 失败，请重试")
}

// isMessage 区分“数量上限”这类带说明的冲突和前缀碰撞（裸 ErrConflict）。
func isMessage(err error) bool {
	_, ok := errors.AsType[*store.ConflictError](err)
	return ok
}

func (m *Module) revoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := m.store.DeleteAPIToken(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "Token 不存在或已吊销")
		return
	}
	if !writeStoreError(w, err) {
		return
	}
	m.mu.Lock()
	delete(m.touched, id)
	m.mu.Unlock()
	m.log.Info("core", "已吊销一个 API Token")
	httpx.WriteOK(w)
}

// VerifyToken 实现 httpx.TokenVerifier：按前缀查行，再恒定时间比较整串哈希。
// 每次都查库，吊销立即生效；查库失败按无效处理，日志里只有错误，不含令牌。
func (m *Module) VerifyToken(r *http.Request, token string) (httpx.TokenScope, bool) {
	if len(token) != tokenLen || !strings.HasPrefix(token, tokenHead) || token[prefixLen] != '_' {
		return "", false
	}
	t, err := m.store.APITokenByPrefix(r.Context(), token[:prefixLen])
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrUnavailable) {
			log.Printf("api token lookup: %v", err)
		}
		return "", false
	}
	if subtle.ConstantTimeCompare(hashOf(token), t.SecretHash) != 1 {
		return "", false
	}
	m.touch(r.Context(), t.ID)
	return httpx.TokenScope(t.Scope), true
}

// touch 节流写 last_used：同一个令牌每分钟最多写一次库。写失败不影响本次请求。
func (m *Module) touch(ctx context.Context, id string) {
	now := m.now()
	m.mu.Lock()
	last, ok := m.touched[id]
	if ok && now.Sub(last) < touchEvery {
		m.mu.Unlock()
		return
	}
	m.touched[id] = now
	m.mu.Unlock()
	if err := m.store.TouchAPIToken(ctx, id, now.UnixMilli()); err != nil {
		log.Printf("api token touch: %v", err)
	}
}

func generate() (token, prefix string, err error) {
	p := make([]byte, prefixBytes)
	s := make([]byte, secretBytes)
	if _, err = rand.Read(p); err != nil {
		return "", "", err
	}
	if _, err = rand.Read(s); err != nil {
		return "", "", err
	}
	prefix = tokenHead + hex.EncodeToString(p)
	return prefix + "_" + base64.RawURLEncoding.EncodeToString(s), prefix, nil
}

func hashOf(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func writeStoreError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	case isMessage(err):
		httpx.WriteError(w, http.StatusConflict, "TOKEN_LIMIT", err.Error())
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "Token 操作失败")
	}
	return false
}
