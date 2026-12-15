// Package session 管理唯一管理员的密码凭据和内存会话。
// 它只返回错误值，不写 HTTP 错误响应；状态码映射见 HTTPError。
package session

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/httpx"
)

const (
	CookieName  = "dockferry_session"
	MaxAge      = 7 * 24 * time.Hour // 会话有效期（Cookie Max-Age）
	iterations  = 600_000
	maxPassword = 256 // bytes
	maxSessions = 64
	MaxFailures = 5 // 默认的连续输错次数，达到后锁定一分钟；可由访问控制设置（SetLoginRateLimit）调整
)

var (
	ErrAlreadyInitialized = errors.New("already initialized")
	ErrNotInitialized     = errors.New("not initialized")
	ErrWeakPassword       = errors.New("weak password")
	ErrWrongPassword      = errors.New("wrong password")
	ErrRateLimited        = errors.New("rate limited")
	ErrStorage            = errors.New("storage error")
	ErrUnauthorized       = errors.New("unauthorized")
	ErrCurrentSession     = errors.New("current session")
	ErrNotFound           = errors.New("session not found")
)

// HTTPError 把本包的错误映射为状态码、错误码和中文提示。
func HTTPError(err error) (status int, code, message string) {
	switch {
	case errors.Is(err, ErrAlreadyInitialized):
		return http.StatusConflict, "ALREADY_INITIALIZED", "面板已经初始化，请在安全设置中修改密码"
	case errors.Is(err, ErrNotInitialized):
		return http.StatusConflict, "NOT_INITIALIZED", "请先完成初始化向导"
	case errors.Is(err, ErrWeakPassword):
		return http.StatusBadRequest, "VALIDATION_FAILED", "密码至少 8 个字符，且不超过 256 字节"
	case errors.Is(err, ErrWrongPassword):
		return http.StatusUnauthorized, "INVALID_PASSWORD", "密码错误"
	case errors.Is(err, ErrRateLimited):
		return http.StatusTooManyRequests, "RATE_LIMITED", "尝试次数过多，请稍后再试"
	case errors.Is(err, ErrUnauthorized):
		return http.StatusUnauthorized, "UNAUTHORIZED", "请先登录"
	case errors.Is(err, ErrCurrentSession):
		return http.StatusBadRequest, "VALIDATION_FAILED", "不能踢出当前会话"
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, "NOT_FOUND", "会话不存在"
	default:
		return http.StatusInternalServerError, "STORAGE_ERROR", "无法保存管理员凭据"
	}
}

// WriteError 写出 err 对应的错误响应；限流时附带 Retry-After。
func WriteError(w http.ResponseWriter, err error) {
	status, code, message := HTTPError(err)
	if errors.Is(err, ErrRateLimited) {
		w.Header().Set("Retry-After", "60")
	}
	httpx.WriteError(w, status, code, message)
}

type credential struct {
	// 和密码一起原子保存。旧版凭据缺少此字段，按已完成处理。
	Pending bool   `json:"setupPending,omitempty"`
	Version int    `json:"version"`
	Salt    []byte `json:"salt"`
	Hash    []byte `json:"hash"`
}

func newCredential(password string) (*credential, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	hash, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	return &credential{Version: 1, Salt: salt, Hash: hash}, err
}

func (c *credential) matches(password string) bool {
	if len(password) == 0 || len(password) > maxPassword {
		return false
	}
	hash, err := pbkdf2.Key(sha256.New, password, c.Salt, iterations, sha256.Size)
	return err == nil && subtle.ConstantTimeCompare(hash, c.Hash) == 1
}

func loadCredential(path string) (*credential, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c credential
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if c.Version != 1 || len(c.Salt) != 16 || len(c.Hash) != sha256.Size {
		return nil, fmt.Errorf("invalid administrator credential file")
	}
	return &c, nil
}

func saveCredential(path string, c *credential) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".admin-*") // 0600 on supported platforms
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(c)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// ValidateNew 校验新密码长度。
func ValidateNew(password string) error {
	if utf8.RuneCountInString(password) < 8 || len(password) > maxPassword {
		return ErrWeakPassword
	}
	return nil
}

// Info 是会话列表里的一项（GET /auth/sessions）。
type Info struct {
	ID        string    `json:"id"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"userAgent"`
	CreatedAt time.Time `json:"createdAt"`
	LastSeen  time.Time `json:"lastSeen"`
	Current   bool      `json:"current"`
}

type Store struct {
	path   string
	secure bool

	mu       sync.Mutex
	password *credential
	sessions map[string]*Info
	failed   int
	limit    int // 连续输错多少次后锁定一分钟，0 表示 MaxFailures
	retryAt  time.Time
}

// Open 读取 path 处的管理员凭据（不存在表示未初始化）。secure 为 true 时 Cookie 带 Secure。
func Open(path string, secure bool) (*Store, error) {
	cred, err := loadCredential(path)
	if err != nil {
		return nil, err
	}
	return &Store{path: path, secure: secure, password: cred, sessions: make(map[string]*Info)}, nil
}

// SetLoginRateLimit 设置登录失败限流：连续输错 n 次后锁定一分钟（n<=0 恢复默认）。
// 由 access 模块在读取 / 保存访问控制设置时调用。
func (s *Store) SetLoginRateLimit(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit = n
}

func (s *Store) Initialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.password != nil
}

// Key 返回请求 Cookie 对应的会话键（令牌的哈希），没有时为空。
func Key(r *http.Request) string {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return ""
	}
	return tokenKey(c.Value)
}

func tokenKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Caller holds s.mu.
func (s *Store) at(key string, now time.Time) *Info {
	v := s.sessions[key]
	if v != nil && !now.Before(v.CreatedAt.Add(MaxAge)) {
		delete(s.sessions, key)
		return nil
	}
	return v
}

// Authenticate 实现 httpx.Guard：会话有效时刷新 LastSeen。
func (s *Store) Authenticate(r *http.Request) bool {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.at(Key(r), now)
	if v != nil {
		v.LastSeen = now
	}
	return v != nil
}

// KeyValid 供长连接定期确认会话仍有效。
func (s *Store) KeyValid(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at(key, time.Now()) != nil
}

func (s *Store) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.secure,
	})
}

// Caller holds s.mu.
func (s *Store) start(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	delete(s.sessions, Key(r))
	var oldest string
	for key := range s.sessions {
		if v := s.at(key, now); v != nil && (oldest == "" || v.CreatedAt.Before(s.sessions[oldest].CreatedAt)) {
			oldest = key
		}
	}
	if len(s.sessions) >= maxSessions {
		delete(s.sessions, oldest)
	}
	token := rand.Text()
	s.sessions[tokenKey(token)] = &Info{
		ID: rand.Text(), IP: httpx.PeerIP(r), UserAgent: r.UserAgent(), CreatedAt: now, LastSeen: now,
	}
	s.setCookie(w, token, int(MaxAge/time.Second))
}

// Caller holds s.mu.
func (s *Store) setPassword(password string, pending bool) error {
	cred, err := newCredential(password)
	if err == nil {
		cred.Pending = pending
		err = saveCredential(s.path, cred)
	}
	if err != nil {
		log.Printf("save administrator: %v", err)
		return ErrStorage
	}
	s.password = cred
	return nil
}

// Caller holds s.mu. 只有一个管理员，所以限流是全局的。
func (s *Store) check(password string) error {
	now := time.Now()
	if now.Before(s.retryAt) {
		return ErrRateLimited
	}
	if !s.retryAt.IsZero() {
		s.failed, s.retryAt = 0, time.Time{}
	}
	if !s.password.matches(password) {
		s.failed++
		limit := s.limit
		if limit <= 0 {
			limit = MaxFailures
		}
		if s.failed >= limit {
			s.retryAt = now.Add(time.Minute)
		}
		return ErrWrongPassword
	}
	s.failed = 0
	return nil
}

// Setup 首次设置管理员密码并签发会话；并发调用只有一个成功。
func (s *Store) Setup(w http.ResponseWriter, r *http.Request, password string) error {
	return s.CreateAdmin(w, r, password, false)
}

// CreateAdmin 在网关向导完成前不签发面板会话。Initialized 仍表示有凭据，重启必须打开原数据库。
func (s *Store) CreateAdmin(w http.ResponseWriter, r *http.Request, password string, pending bool) error {
	if err := ValidateNew(password); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password != nil {
		return ErrAlreadyInitialized
	}
	if err := s.setPassword(password, pending); err != nil {
		return err
	}
	if !pending {
		s.start(w, r)
	}
	return nil
}

func (s *Store) SetupPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.password != nil && s.password.Pending
}

func (s *Store) VerifySetup(password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password == nil || !s.password.Pending {
		return ErrNotInitialized
	}
	return s.check(password)
}

func (s *Store) FinishSetup(w http.ResponseWriter, r *http.Request) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password == nil || !s.password.Pending {
		return ErrNotInitialized
	}
	c := *s.password
	c.Pending = false
	if err := saveCredential(s.path, &c); err != nil {
		return ErrStorage
	}
	s.password = &c
	s.start(w, r)
	return nil
}

func (s *Store) Login(w http.ResponseWriter, r *http.Request, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.password == nil || s.password.Pending {
		return ErrNotInitialized
	}
	if err := s.check(password); err != nil {
		return err
	}
	s.start(w, r)
	return nil
}

// Logout 清除 Cookie；返回是否真的结束了一个有效会话。
func (s *Store) Logout(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	key := Key(r)
	ended := s.at(key, time.Now()) != nil
	if ended {
		delete(s.sessions, key)
	}
	s.mu.Unlock()
	s.setCookie(w, "", -1)
	return ended
}

// ChangePassword 修改密码并踢掉除当前会话外的所有会话。
func (s *Store) ChangePassword(r *http.Request, current, next string) error {
	if err := ValidateNew(next); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Key(r)
	if s.at(key, time.Now()) == nil {
		return ErrUnauthorized
	}
	if err := s.check(current); err != nil {
		return err
	}
	if err := s.setPassword(next, false); err != nil {
		return err
	}
	for k := range s.sessions {
		if k != key {
			delete(s.sessions, k)
		}
	}
	return nil
}

func (s *Store) List(r *http.Request) []Info {
	key, now := Key(r), time.Now()
	s.mu.Lock()
	list := make([]Info, 0, len(s.sessions))
	for k := range s.sessions {
		if live := s.at(k, now); live != nil {
			v := *live
			v.Current = k == key
			list = append(list, v)
		}
	}
	s.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
	return list
}

// Revoke 撤销 ID 为 id 的其他会话。
func (s *Store) Revoke(r *http.Request, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, now := Key(r), time.Now()
	if s.at(key, now) == nil {
		return ErrUnauthorized
	}
	for k := range s.sessions {
		if v := s.at(k, now); v != nil && v.ID == id {
			if k == key {
				return ErrCurrentSession
			}
			delete(s.sessions, k)
			return nil
		}
	}
	return ErrNotFound
}
