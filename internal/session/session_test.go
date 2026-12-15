package session

import (
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestRateLimitWindowExpires(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "admin.json"), false)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/", nil)
	if err := s.Setup(httptest.NewRecorder(), req, "first-password"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxFailures; i++ {
		if err := s.Login(httptest.NewRecorder(), req, "wrong"); !errors.Is(err, ErrWrongPassword) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if err := s.Login(httptest.NewRecorder(), req, "first-password"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("while limited: %v, want ErrRateLimited", err)
	}
	// 直接让窗口过期，不真的等一分钟。
	s.mu.Lock()
	s.retryAt = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if err := s.Login(httptest.NewRecorder(), req, "first-password"); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

func TestPendingSetupSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.json")
	reopen := func() *Store {
		s, err := Open(path, false)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	req := httptest.NewRequest("POST", "/", nil)
	s := reopen()
	if err := s.CreateAdmin(httptest.NewRecorder(), req, "first-password", true); err != nil {
		t.Fatal(err)
	}
	s = reopen()
	if !s.SetupPending() || s.Login(httptest.NewRecorder(), req, "first-password") == nil {
		t.Fatal("重启后未限制登录")
	}
	if err := s.VerifySetup("wrong"); !errors.Is(err, ErrWrongPassword) {
		t.Fatal("恢复向导未校验原密码")
	}
	if err := s.VerifySetup("first-password"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishSetup(httptest.NewRecorder(), req); err != nil {
		t.Fatal(err)
	}
	s = reopen()
	if s.SetupPending() || s.Login(httptest.NewRecorder(), req, "first-password") != nil {
		t.Fatal("完成状态未持久化")
	}
}
