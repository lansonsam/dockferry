package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSetupStatusReportsDatabase(t *testing.T) {
	_, srv := newTestServer(t)
	var body struct {
		Features []string
		Database struct {
			Driver  string
			Ready   bool
			Locked  bool
			Options []string
		}
	}
	decode(t, get(t, srv.URL+"/api/v1/setup/status", ""), &body)
	if body.Features == nil || len(body.Features) != 0 || body.Database.Ready || body.Database.Driver != "" || len(body.Database.Options) != 2 {
		t.Fatalf("before setup: %+v", body.Database)
	}
	cookie := setupAdmin(t, srv.URL)
	decode(t, get(t, srv.URL+"/api/v1/setup/status", ""), &body)
	var overview struct{ Features []string }

	decode(t, get(t, srv.URL+"/api/v1/overview", cookie), &overview)
	if len(body.Features) == 0 || !slices.Equal(body.Features, overview.Features) {
		t.Fatalf("首屏能力与概览不一致 %v / %v", body.Features, overview.Features)
	}
	if !body.Database.Ready || body.Database.Driver != "sqlite" {
		t.Fatalf("after setup: %+v", body.Database)
	}
}

func TestSetupDatabaseChoiceErrors(t *testing.T) {
	_, srv := newTestServer(t)
	owner := claimSetup(t, srv.URL)
	errorCode(t, submitSetup(t, srv.URL, `{"password":"first-password","database":{"driver":"mysql"}}`, owner),
		http.StatusBadRequest, "VALIDATION_FAILED")
	errorCode(t, submitSetup(t, srv.URL, `{"password":"first-password","database":{"driver":"postgres"}}`, owner),
		http.StatusBadRequest, "VALIDATION_FAILED")
	// 端口 1 上没有 PostgreSQL：连接失败，面板保持未初始化。
	errorCode(t, submitSetup(t, srv.URL, `{"password":"first-password","database":{"driver":"postgres","dsn":"postgres://u:p@127.0.0.1:1/db?connect_timeout=2"}}`, owner),
		http.StatusBadRequest, "DATABASE_UNAVAILABLE")

	var status struct{ Initialized bool }
	decode(t, get(t, srv.URL+"/api/v1/setup/status", ""), &status)
	if status.Initialized {
		t.Fatal("failed database must not initialize the panel")
	}
	resp := submitSetup(t, srv.URL, `{"password":"first-password"}`, owner)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal("数据库失败后原浏览器应能重试")
	}
}

func TestSetupCustomSQLitePathSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "custom", "panel.db")
	p1, _ := newTestServerAt(t, dir)
	body := `{"password":"first-password","database":{"driver":"sqlite","dsn":` + jsonStr(dbPath) + `}}`
	resp := submitSetup(t, p1, body, claimSetup(t, p1))
	decode(t, resp, new(map[string]any))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setup: %d", resp.StatusCode)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("custom db not created: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "database.json"))
	if err != nil || !strings.Contains(string(data), "panel.db") {
		t.Fatalf("database.json = %s, %v", data, err)
	}

	a, err := newPanel(t, testOrigin, filepath.Join(dir, "admin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st, desc := a.Database(); !st.Ready || !strings.Contains(desc, "panel.db") {
		t.Fatalf("after restart: %+v %q", st, desc)
	}
}

func TestVersion(t *testing.T) {
	_, srv := newTestServer(t)
	for _, path := range []string{"/version", "/api/v1/version"} {
		var body struct {
			Dockferry struct {
				Version, Commit, CommitShort, GoVersion string
			}
		}
		resp := get(t, srv.URL+path, "")
		decode(t, resp, &body)
		if resp.StatusCode != http.StatusOK || body.Dockferry.Version == "" || body.Dockferry.GoVersion == "" ||
			len(body.Dockferry.CommitShort) > 8 || body.Dockferry.Commit == "" {
			t.Fatalf("%s: %d %+v", path, resp.StatusCode, body)
		}
	}
}

// newTestServerAt 在指定数据目录上启动测试服务，返回其 URL。
func newTestServerAt(t *testing.T, dir string) (string, *App) {
	t.Helper()
	a, err := newPanel(t, testOrigin, filepath.Join(dir, "admin.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return srv.URL, a
}

// /core 返回后端内核的真实状态；sing-box 未接入时为 null，重启等操作仍是 501。
func TestCoreBackend(t *testing.T) {
	_, srv := newTestServer(t)
	if resp := get(t, srv.URL+"/api/v1/core", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", resp.StatusCode)
	}
	cookie := setupAdmin(t, srv.URL)
	var body struct {
		Backend struct {
			Version, CommitShort, StartedAt string
			PID, Goroutines                 int
			MemoryBytes                     uint64
			UptimeSec                       float64
			Database                        struct {
				Driver        string
				Ready         bool
				Healthy       bool
				Description   string
				SchemaVersion int
				LatestSchema  int
			}
			History []struct{ At, Event string }
		}
		Singbox *struct{} `json:"singbox"`
	}
	resp := get(t, srv.URL+"/api/v1/core", cookie)
	decode(t, resp, &body)
	b := body.Backend
	if resp.StatusCode != http.StatusOK || b.Version == "" || b.PID <= 0 || b.Goroutines <= 0 || b.MemoryBytes == 0 || b.StartedAt == "" {
		t.Fatalf("backend: %d %+v", resp.StatusCode, b)
	}
	if d := b.Database; d.Driver != "sqlite" || !d.Ready || !d.Healthy || d.Description == "" || d.SchemaVersion != d.LatestSchema || d.SchemaVersion == 0 {
		t.Fatalf("database: %+v", d)
	}
	if len(b.History) == 0 || body.Singbox != nil {
		t.Fatalf("history %v, singbox %v", b.History, body.Singbox)
	}
	// 内核未配置（测试面板没有 sing-box）：重启如实报 503，不假成功
	errorCode(t, post(t, srv.URL+"/api/v1/core/restart", "{}", cookie), http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE")
}

// 初始化中断在“已保存 database.json、未写 admin.json”之间：启动时撤销数据库选择，可以重新初始化。
func TestIncompleteSetupDiscarded(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "database.json"), []byte(`{"driver":"sqlite"}`), 0600); err != nil {
		t.Fatal(err)
	}
	base, _ := newTestServerAt(t, dir)
	if _, err := os.Stat(filepath.Join(dir, "database.json")); !os.IsNotExist(err) {
		t.Fatalf("database.json should be discarded: %v", err)
	}
	var st struct {
		Initialized bool
		Database    struct{ Driver string }
	}
	decode(t, get(t, base+"/api/v1/setup/status", ""), &st)
	if st.Initialized || st.Database.Driver != "" {
		t.Fatalf("status = %+v", st)
	}
	setupAdmin(t, base)
}
