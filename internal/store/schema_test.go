package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// verifySchema 对任意方言跑同一套检查：所有表存在、布尔/JSON/时间往返、外键级联、唯一约束、meta 种子。
// 读写代码两种数据库完全一样，这也是 schema.go 约定的验收。
func verifySchema(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	for _, query := range []string{"SELECT container_id,network_id FROM container_policies WHERE 1=0", "SELECT exclude_filter,selection_epoch FROM proxy_groups WHERE 1=0"} {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	for _, table := range Tables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
	now := NowMillis()
	subID, _ := NewID()
	nodeID, _ := NewID()
	mustExec(t, db, `INSERT INTO subscriptions (id, name, url, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		subID, "机场", "https://example.invalid/sub", now, now)
	opts, _ := json.Marshal(map[string]any{"uuid": "00000000-0000-4000-8000-000000000000", "tls": true})
	mustExec(t, db, `INSERT INTO nodes (id, position, name, protocol, server, port, options, enabled, subscription_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nodeID, 0, "香港 01", "vless", "hk.example.invalid", 443, string(opts), false, subID, now, now)

	var (
		name    string
		enabled bool
		raw     string
		tested  *int64
		created int64
	)
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT name, enabled, options, tested_at, created_at FROM nodes WHERE id = ?`), nodeID).
		Scan(&name, &enabled, &raw, &tested, &created); err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if name != "香港 01" || enabled || tested != nil || created != now || json.Unmarshal([]byte(raw), &back) != nil || back["tls"] != true {
		t.Fatalf("round trip: %q %v %s %v %d", name, enabled, raw, tested, created)
	}
	var subEnabled bool
	if err := db.QueryRowContext(ctx, db.Rebind(`SELECT enabled FROM subscriptions WHERE id = ?`), subID).Scan(&subEnabled); err != nil || !subEnabled {
		t.Fatalf("default TRUE: %v %v", subEnabled, err)
	}

	// 外键：删除订阅连带删除节点；悬空引用被拒绝。
	mustExec(t, db, `DELETE FROM subscriptions WHERE id = ?`, subID)
	var left int
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&left)
	if left != 0 {
		t.Fatalf("cascade: %d nodes left", left)
	}
	if _, err := db.ExecContext(ctx, db.Rebind(`INSERT INTO subscription_history (subscription_id, at, ok) VALUES (?, ?, ?)`), "missing", now, true); err == nil {
		t.Fatal("foreign key not enforced")
	}

	// 唯一约束和 CHECK。
	mustExec(t, db, `INSERT INTO proxy_groups (id, position, tag, type, created_at, updated_at) VALUES (?, 0, ?, ?, ?, ?)`, "g1", "代理", "selector", now, now)
	if _, err := db.ExecContext(ctx, db.Rebind(`INSERT INTO proxy_groups (id, position, tag, type, created_at, updated_at) VALUES (?, 1, ?, ?, ?, ?)`), "g2", "代理", "urltest", now, now); err == nil {
		t.Fatal("duplicate tag accepted")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO draft_state (id, updated_at) VALUES (2, 0)`); err == nil {
		t.Fatal("draft_state must have one row")
	}
	var rev int64
	if err := db.QueryRowContext(ctx, `SELECT revision FROM draft_state WHERE id = 1`).Scan(&rev); err != nil || rev != 0 {
		t.Fatalf("draft_state seed: %d %v", rev, err)
	}

	// 自增主键能取回。
	var jobID int64
	if err := db.QueryRowContext(ctx, db.Rebind(`INSERT INTO apply_jobs (status, draft_revision, started_at) VALUES (?, ?, ?) RETURNING id`), "pending", 0, now).Scan(&jobID); err != nil || jobID <= 0 {
		t.Fatalf("RETURNING id: %d %v", jobID, err)
	}

	if id, err := db.Meta(ctx, "install_id"); err != nil || len(id) != 16 {
		t.Fatalf("install_id = %q, %v", id, err)
	}
}

func mustExec(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), db.Rebind(q), args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestSQLiteSchema(t *testing.T) {
	db, err := open(context.Background(), Config{Driver: SQLite}, t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	verifySchema(t, db)
}

// install_id 等元数据只在第一次写入，重开不变。
func TestMetaStableAcrossReopen(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	var first string
	for i := 0; i < 2; i++ {
		db, err := open(ctx, Config{Driver: SQLite}, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := db.Meta(ctx, "install_id")
		db.Close()
		if i == 0 {
			first = id
		} else if id != first {
			t.Fatalf("install_id changed: %s → %s", first, id)
		}
	}
}

// 只执行过 v1 的旧库升级到最新版本，原有 meta 数据保留。
func TestUpgradeFromV1(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	saved := migrations
	migrations = saved[:1]
	db, err := open(ctx, Config{Driver: SQLite}, dir, true)
	if err != nil {
		migrations = saved
		t.Fatal(err)
	}
	id, _ := db.Meta(ctx, "install_id")
	db.Close()
	migrations = saved

	db, err = open(ctx, Config{Driver: SQLite}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if v, _ := db.SchemaVersion(ctx); v != LatestSchema() {
		t.Fatalf("schema = %d", v)
	}
	if got, _ := db.Meta(ctx, "install_id"); got != id {
		t.Fatalf("install_id lost: %q → %q", id, got)
	}
	verifySchema(t, db)
}

func TestRulesetCacheUpgradeFromV3(t *testing.T) {
	dir, ctx := t.TempDir(), t.Context()
	cfg := Config{Driver: SQLite}
	func() {
		saved := migrations
		defer func() { migrations = saved }()
		migrations = saved[:3]
		db, err := open(ctx, cfg, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mustExec(t, db, `INSERT INTO rulesets (id, tag, url, format, entries, last_updated, created_at, updated_at)
			VALUES ('legacy', 'kept', 'https://example.invalid/set.srs', 'binary', 20, 42, 1, 42)`)
	}()
	db, err := open(ctx, cfg, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rs, err := db.GetRuleset(ctx, "legacy")
	if err != nil || rs.Tag != "kept" || rs.Entries != 0 || rs.LastUpdated != nil || rs.RefreshVersion != 0 {
		t.Fatalf("unexpected migrated ruleset: %+v, %v", rs, err)
	}
}

func TestRulesetCacheUpgradeFromV6(t *testing.T) {
	dir, ctx := t.TempDir(), t.Context()
	cfg := Config{Driver: SQLite}
	const source = `{"version":1,"rules":[{"domain":"example.org"}]}`
	func() {
		saved := migrations
		defer func() { migrations = saved }()
		migrations = saved[:6]
		db, err := open(ctx, cfg, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for format, content := range map[string][]byte{"binary": {0, 1, 2}, "source": []byte(source)} {
			mustExec(t, db, `INSERT INTO rulesets
				(id, tag, url, format, entries, last_updated, created_at, updated_at, content, refresh_version)
				VALUES (?, ?, 'https://example.invalid/set', ?, 1, 42, 1, 42, ?, 3)`, format, format, format, content)
		}
	}()
	db, err := open(ctx, cfg, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cache, err := db.RulesetContentsByTags(ctx, []string{"binary", "source", "missing"})
	if err != nil || len(cache) != 1 || string(cache["source"].Content) != source || cache["source"].RefreshVersion != 3 {
		t.Fatalf("升级后应只保留源格式缓存：%v，%v", cache, err)
	}
	rs, err := db.GetRuleset(ctx, "binary")
	if err != nil || rs.Entries != 0 || rs.LastUpdated != nil || rs.RefreshVersion != 3 {
		t.Fatalf("二进制规则集的缓存状态未重置：%+v，%v", rs, err)
	}
}

func TestNewerSchemaRejected(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	db, err := open(ctx, Config{Driver: SQLite}, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, '')`, LatestSchema()+1)
	db.Close()
	if _, err := open(ctx, Config{Driver: SQLite}, dir, false); err == nil {
		t.Fatal("opening a newer schema should fail")
	}
}

func TestSQLiteFileMode(t *testing.T) {
	dir := t.TempDir()
	db, err := open(context.Background(), Config{Driver: SQLite}, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 权限由 ACL 决定")
	}
	// #8：主文件和 -wal / -shm 都必须是 0600。
	for _, name := range []string{"dockferry.db", "dockferry.db-wal", "dockferry.db-shm"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if os.IsNotExist(err) && name != "dockferry.db" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0600 {
			t.Fatalf("%s mode = %v", name, fi.Mode().Perm())
		}
	}
}

func TestExpandHasNoLeftoverTokens(t *testing.T) {
	for _, d := range []Driver{SQLite, Postgres} {
		for _, m := range migrations {
			for _, s := range m.statements(d) {
				for _, tok := range []string{"{ID}", "{BOOL}", "{JSON}", "{BLOB}"} {
					if strings.Contains(s, tok) {
						t.Fatalf("%s: token %s left in %q", d, tok, s)
					}
				}
			}
		}
	}
}

// #3：相对路径按数据目录解析并保存为绝对路径，换工作目录重启仍打开同一个库。
func TestRelativeSQLitePathIsAnchoredToDataDir(t *testing.T) {
	dir := t.TempDir()
	m, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.Install(context.Background(), &Config{Driver: SQLite, DSN: filepath.Join("sub", "panel.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	m.Close()
	saved, err := loadConfig(dir)
	want := filepath.Join(dir, "sub", "panel.db")
	if err != nil || saved.DSN != want {
		t.Fatalf("saved = %+v, %v; want %s", saved, err, want)
	}

	t.Chdir(t.TempDir()) // 换一个工作目录再启动
	m2, _ := NewManager(dir)
	defer m2.Close()
	if err := m2.OpenExisting(context.Background()); err != nil {
		t.Fatalf("reopen from another cwd: %v", err)
	}
}

// 早期保存的相对路径：按数据目录解析，并改写成绝对路径。
func TestLegacyRelativeConfigRewritten(t *testing.T) {
	dir := t.TempDir()
	if err := saveConfig(dir, Config{Driver: SQLite, DSN: "old.db"}); err != nil {
		t.Fatal(err)
	}
	db, err := open(context.Background(), Config{Driver: SQLite, DSN: filepath.Join(dir, "old.db")}, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	m, _ := NewManager(dir)
	defer m.Close()
	if err := m.OpenExisting(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(dir); c.DSN != filepath.Join(dir, "old.db") {
		t.Fatalf("not rewritten: %+v", c)
	}
}

// #4：连接已关闭或查询失败时，Ready 仍为 true 但 Healthy 为 false，不报告结构版本。
func TestInfoReportsUnhealthy(t *testing.T) {
	m, _ := NewManager(t.TempDir())
	ctx := context.Background()
	p, err := m.Install(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	if info := m.Info(ctx); !info.Ready || !info.Healthy || info.SchemaVersion != LatestSchema() || info.Error != "" {
		t.Fatalf("healthy: %+v", info)
	}
	m.DB().DB.Close() // 模拟断线
	info := m.Info(ctx)
	if !info.Ready || info.Healthy || info.SchemaVersion != 0 || info.ServerVersion != "" || info.Error == "" {
		t.Fatalf("unhealthy: %+v", info)
	}
	expired, cancel := context.WithCancel(ctx)
	cancel()
	m2, _ := NewManager(t.TempDir())
	p2, _ := m2.Install(ctx, nil)
	p2.Commit()
	defer m2.Close()
	if info := m2.Info(expired); info.Healthy || info.Error != "数据库查询超时" {
		t.Fatalf("timeout: %+v", info)
	}
}

// #5：没有 admin.json 却有 database.json，撤销这次未完成的选择。
func TestDiscardIncomplete(t *testing.T) {
	dir := t.TempDir()
	m, _ := NewManager(dir)
	if ok, err := m.DiscardIncomplete(); ok || err != nil {
		t.Fatalf("nothing to discard: %v %v", ok, err)
	}
	saveConfig(dir, Config{Driver: SQLite})
	if ok, err := m.DiscardIncomplete(); !ok || err != nil {
		t.Fatalf("discard: %v %v", ok, err)
	}
	if _, err := os.Stat(configPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("database.json still there: %v", err)
	}
}

// #6：两个独立连接池（相当于两个进程）同时打开同一个新库，迁移只执行一次且都成功。
func TestSQLiteConcurrentMigrate(t *testing.T) {
	dir := t.TempDir()
	const n = 4
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-start
			db, err := open(context.Background(), Config{Driver: SQLite}, dir, true)
			if err == nil {
				db.Close()
			}
			errs <- err
		}()
	}
	close(start)
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent open: %v", err)
		}
	}
	db, err := open(context.Background(), Config{Driver: SQLite}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows int
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM schema_migrations`).Scan(&rows)
	if rows != LatestSchema() {
		t.Fatalf("schema_migrations rows = %d", rows)
	}
	var meta int
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM meta`).Scan(&meta)
	if meta != 3 {
		t.Fatalf("meta rows = %d", meta)
	}
}
