package tokens

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

type fakeStore struct {
	mu      sync.Mutex
	tok     store.APIToken
	touches []int64
}

func (f *fakeStore) ListAPITokens(context.Context) ([]store.APIToken, error)   { return nil, nil }
func (f *fakeStore) CreateAPIToken(context.Context, store.APIToken, int) error { return nil }
func (f *fakeStore) DeleteAPIToken(context.Context, string) error              { return nil }
func (f *fakeStore) APITokenByPrefix(_ context.Context, p string) (store.APIToken, error) {
	if p != f.tok.Prefix {
		return store.APIToken{}, store.ErrNotFound
	}
	return f.tok, nil
}
func (f *fakeStore) TouchAPIToken(_ context.Context, _ string, at int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touches = append(f.touches, at)
	return nil
}

type nopLog struct{}

func (nopLog) Info(string, string) {}

func TestVerifyAndLastUsedThrottle(t *testing.T) {
	token, prefix, err := generate()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != tokenLen || token[:prefixLen] != prefix {
		t.Fatalf("token %d chars, prefix %q", len(token), prefix)
	}
	fs := &fakeStore{tok: store.APIToken{ID: "t1", Prefix: prefix, SecretHash: hashOf(token), Scope: "read"}}
	m := New(fs, nopLog{})
	clock := time.Unix(1_700_000_000, 0)
	m.now = func() time.Time { return clock }
	req := httptest.NewRequest("GET", "/", nil)

	if scope, ok := m.VerifyToken(req, token); !ok || scope != httpx.ScopeRead {
		t.Fatalf("valid token rejected: %v %v", scope, ok)
	}
	// 同一前缀、不同密钥：哈希不一致必须拒绝。
	forged := []byte(token)
	forged[len(forged)-1] ^= 1
	for _, bad := range []string{string(forged), prefix, "dft_", token + "x", "Bearer " + token} {
		if _, ok := m.VerifyToken(req, bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
	for range 5 {
		m.VerifyToken(req, token)
	}
	clock = clock.Add(59 * time.Second)
	m.VerifyToken(req, token)
	if len(fs.touches) != 1 {
		t.Fatalf("touches within a minute = %d, want 1", len(fs.touches))
	}
	clock = clock.Add(2 * time.Second)
	m.VerifyToken(req, token)
	if len(fs.touches) != 2 || fs.touches[1] != clock.UnixMilli() {
		t.Fatalf("touches after a minute = %v", fs.touches)
	}
}
