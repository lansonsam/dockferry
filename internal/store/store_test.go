package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestValidate(t *testing.T) {
	for _, c := range []Config{
		{Driver: "mysql"},
		{Driver: Postgres},
		{Driver: Postgres, DSN: "::not a dsn::"},
		{Driver: SQLite, DSN: "x.db?mode=memory"},
	} {
		if err := c.Validate(); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("Validate(%+v) = %v, want ErrInvalidConfig", c, err)
		}
	}
	for _, c := range []Config{
		{Driver: SQLite},
		{Driver: Postgres, DSN: "postgres://u:p@localhost:5432/db?sslmode=disable"},
		{Driver: Postgres, DSN: "host=localhost user=u dbname=db"},
	} {
		if err := c.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v", c, err)
		}
	}
}

func TestDescribeHidesPassword(t *testing.T) {
	c := Config{Driver: Postgres, DSN: "postgres://admin:s3cret@db.lan:5433/dockferry"}
	if got := c.Describe(""); got != "postgres admin@db.lan:5433/dockferry" {
		t.Fatalf("Describe = %q", got)
	}
}

func TestRebind(t *testing.T) {
	pg := &DB{driver: Postgres}
	if got := pg.Rebind("a = ? AND b = ?"); got != "a = $1 AND b = $2" {
		t.Fatalf("postgres: %q", got)
	}
	lite := &DB{driver: SQLite}
	if got := lite.Rebind("a = ?"); got != "a = ?" {
		t.Fatalf("sqlite: %q", got)
	}
}

// 路径带空格和中文（例如 D:\all in one\数据）也要能打开；迁移可重复执行。
func TestSQLiteOpenAndMigrateTwice(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "all in one", "数据")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		db, err := open(ctx, Config{Driver: SQLite}, dir, i == 0)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		v, err := db.SchemaVersion(ctx)
		if err != nil || v != LatestSchema() {
			t.Fatalf("schema version = %d, %v", v, err)
		}
		if _, err := db.ServerVersion(ctx); err != nil {
			t.Fatalf("ServerVersion: %v", err)
		}
		db.Close()
	}
	if _, err := os.Stat(filepath.Join(dir, "dockferry.db")); err != nil {
		t.Fatalf("db file: %v", err)
	}
}

func TestManagerInstallCommitRollback(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	p, err := m.Install(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.DB() != nil {
		t.Fatal("Install must not activate before Commit")
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	if m.DB() == nil || m.Status().Driver != SQLite {
		t.Fatalf("after commit: %+v", m.Status())
	}
	p.Rollback()
	if m.DB() != nil {
		t.Fatal("rollback should deactivate")
	}
	if _, err := os.Stat(configPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database.json should be removed: %v", err)
	}
}

// v0.1.0 的数据目录只有 admin.json：启动时沿用 SQLite 并补写 database.json。
func TestOpenExistingLegacy(t *testing.T) {
	dir := t.TempDir()
	m, _ := NewManager(dir)
	if err := m.OpenExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	c, err := loadConfig(dir)
	if err != nil || c == nil || c.Driver != SQLite {
		t.Fatalf("database.json = %+v, %v", c, err)
	}
}

func TestOpenExistingMissingSQLite(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Driver: SQLite}
	if err := saveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	m := &Manager{dataDir: dir}
	defer m.Close()

	if err := m.OpenExisting(context.Background()); err == nil {
		t.Fatal("opening an existing database should fail when its file is missing")
	}
	if m.Status().Ready {
		t.Fatal("missing database should not be ready")
	}
	if _, err := os.Stat(cfg.sqlitePath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SQLite file should remain missing: %v", err)
	}
}

func TestEnvLocksDriver(t *testing.T) {
	t.Setenv("DOCKFERRY_DB_DRIVER", "sqlite")
	t.Setenv("DOCKFERRY_DB_DSN", filepath.Join(t.TempDir(), "env.db"))
	m, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := m.Locked(); !ok || d != SQLite {
		t.Fatalf("Locked = %v %v", d, ok)
	}
	if _, err := m.Install(context.Background(), &Config{Driver: Postgres, DSN: "postgres://x@y/z"}); !errors.Is(err, ErrLocked) {
		t.Fatalf("Install with choice = %v, want ErrLocked", err)
	}

	t.Setenv("DOCKFERRY_DB_DRIVER", "")
	t.Setenv("DOCKFERRY_DB_DSN", "postgres://x@y/z")
	if _, err := NewManager(t.TempDir()); err == nil {
		t.Fatal("DSN without driver should fail")
	}
}

// 设置 DOCKFERRY_TEST_PG_DSN 时，对真实 PostgreSQL 跑与 SQLite 相同的检查。
// 测试在临时 schema 里进行，结束后删除，不影响库里已有的表。
func TestPostgres(t *testing.T) {
	dsn := os.Getenv("DOCKFERRY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("DOCKFERRY_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	id, _ := NewID()
	schema := "dockferry_test_" + id
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`)
	cfg := Config{Driver: Postgres, DSN: withSearchPath(dsn, schema)}

	// 两个实例同时启动迁移，咨询锁保证只执行一次。
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			db, err := open(ctx, cfg, "", false)
			if err == nil {
				db.Close()
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent open: %v", err)
		}
	}

	db, err := open(ctx, cfg, "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if v, err := db.SchemaVersion(ctx); err != nil || v != LatestSchema() {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	ver, err := db.ServerVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("postgres %s, schema %s", ver, schema)
	verifySchema(t, db)
	t.Run("ConcurrentNodeUpdate", func(t *testing.T) {
		testPostgresConcurrentNodeUpdate(t, db)
	})
	t.Run("RulesetUsage", func(t *testing.T) { testRulesetUsage(t, db) })
	t.Run("ConcurrentSettings", func(t *testing.T) { testSettingsConcurrentUpdates(t, db) })
	t.Run("ConcurrentOrderedCreates", func(t *testing.T) { testPostgresConcurrentOrderedCreates(t, db) })
	t.Run("ContainerPolicies", func(t *testing.T) { testContainerPolicies(t, db) })
	t.Run("APITokens", func(t *testing.T) { testAPITokens(t, db) })
	t.Run("BackupRoundTrip", func(t *testing.T) { testBackupRoundTrip(t, db) })
	t.Run("TrafficUpsert", func(t *testing.T) { testTrafficUpsert(t, db) })
	t.Run("DNS", func(t *testing.T) { testDNSStore(t, db) })
}

func withSearchPath(dsn, schema string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err == nil {
			q := u.Query()
			q.Set("search_path", schema)
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	return dsn + " search_path=" + schema
}
