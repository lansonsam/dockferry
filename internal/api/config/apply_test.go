package config

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"

	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// —— 测试替身 ——

// fakeKernel 实现 config.Kernel：行为由字段开关控制，记录调用历史。
type fakeKernel struct {
	checkErr    error
	checkOutput string
	applyErr    error
	applyErrN   map[int]error // 第 n 次 Apply（1 起）返回指定错误
	available   bool
	clash       string
	onApply     func(n int) // 第 n 次 Apply 时回调（在锁外），用来模拟并发草稿写入

	mu          sync.Mutex
	applyCalls  [][]byte
	checkCalls  int
	writtenConf []byte
}

func newFakeKernel() *fakeKernel {
	return &fakeKernel{available: true, clash: "127.0.0.1:9090", applyErrN: map[int]error{}}
}

func (k *fakeKernel) Available() bool { return k.available }

func (k *fakeKernel) Check(ctx context.Context, config []byte) (string, error) {
	k.mu.Lock()
	k.checkCalls++
	k.mu.Unlock()
	if k.checkErr != nil {
		return k.checkOutput, k.checkErr
	}
	if k.checkOutput != "" {
		return k.checkOutput, nil
	}
	return "check ok", nil
}

func (k *fakeKernel) Apply(ctx context.Context, config []byte) error {
	k.mu.Lock()
	k.applyCalls = append(k.applyCalls, append([]byte{}, config...))
	n := len(k.applyCalls)
	hook := k.onApply
	k.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.applyErrN[n]; err != nil {
		return err
	}
	if k.applyErr != nil {
		return k.applyErr
	}
	k.writtenConf = append([]byte{}, config...)
	return nil
}

func (k *fakeKernel) ActiveConfig(ctx context.Context) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]byte{}, k.writtenConf...), nil
}

func (k *fakeKernel) ClashAPIAddr() string { return k.clash }
func (k *fakeKernel) FetchProxy() (string, string) {
	return "127.0.0.1:19091", "test-fetch-token-0000000000000000"
}

func (k *fakeKernel) numApplies() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.applyCalls)
}

// staticDB 是固定连接的 Database 实现（测试直连，不走 Manager 的延迟解析）。
type staticDB struct{ db *store.DB }

func (s staticDB) Conn(ctx context.Context) (*store.DB, error) { return s.db, nil }

type captureEvents struct {
	mu     sync.Mutex
	events []string
}

func (c *captureEvents) Publish(topic string, payload any) {
	c.mu.Lock()
	c.events = append(c.events, topic)
	c.mu.Unlock()
}

func (c *captureEvents) has(topic string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.events {
		if e == topic {
			return true
		}
	}
	return false
}

// testDB 在临时目录建一个迁移完成的 SQLite 库。
func testDB(t *testing.T) *store.DB {
	t.Helper()
	dir := t.TempDir()
	mgr, err := store.NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := mgr.Install(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	db := mgr.DB()
	if db == nil {
		t.Fatal("no db after commit")
	}
	t.Cleanup(mgr.Close)
	return db
}

func newModule(db *store.DB, k *fakeKernel) (*Module, *captureEvents) {
	ev := &captureEvents{}
	return New(staticDB{db}, k, ev, nil), ev
}

// seedMinimum 插入一份能通过引用校验的最小配置：「节点选择」组 + 一个节点。
func seedMinimum(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		if _, err := db.ExecContext(ctx, db.Rebind(q), args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	now := store.NowMillis()
	exec(`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, created_at, updated_at)
		VALUES ('n1', 1, '香港 01', 'shadowsocks', 'hk.example.com', 443, '', '{"method":"aes-256-gcm","password":"s"}', TRUE, ?, ?)`, now, now)
	exec(`INSERT INTO proxy_groups (id, position, tag, type, members, filter, test_url, interval_sec, tolerance_ms, created_at, updated_at)
		VALUES ('g1', 1, '节点选择', 'selector', '["香港 01"]', '', 'https://www.gstatic.com/generate_204', 300, 50, ?, ?)`, now, now)
	exec(`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES ('node', 'n1', 'create', '新增节点「香港 01」', ?)`, now)
	exec(`UPDATE draft_state SET revision = 1 WHERE id = 1`)
}

// —— 流水线测试 ——

func TestApplySuccessFlow(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	m, ev := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试应用")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.OK || res.SnapshotID == nil || !res.Check.OK {
		t.Fatalf("res = %+v", res)
	}
	if res.Check.Output != "check ok" {
		t.Fatalf("check output = %q", res.Check.Output)
	}
	// config_revisions 有一条，sha256 与活跃配置一致
	var count int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM config_revisions`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("revisions = %d", count)
	}
	var sha, cfg string
	if err := db.QueryRowContext(context.Background(), `SELECT sha256, config FROM config_revisions`).Scan(&sha, &cfg); err != nil {
		t.Fatal(err)
	}
	if string(k.writtenConf) != cfg {
		t.Fatalf("written config mismatch:\n%s\n%s", k.writtenConf, cfg)
	}
	// 草稿被清除，base_revision 更新
	var changes int64
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM draft_changes`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if changes != 0 {
		t.Fatalf("draft changes = %d after apply", changes)
	}
	var base sql.NullInt64
	if err := db.QueryRowContext(context.Background(), `SELECT base_revision FROM draft_state WHERE id = 1`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if !base.Valid || fmt.Sprintf("%d", base.Int64) != *res.SnapshotID {
		t.Fatalf("base_revision = %v, snapshot = %v", base, res.SnapshotID)
	}
	// apply_jobs 以 succeeded 结束
	var status string
	if err := db.QueryRowContext(context.Background(), `SELECT status FROM apply_jobs`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" {
		t.Fatalf("job status = %s", status)
	}
	// 事件
	if !ev.has("config.applied") {
		t.Fatalf("events = %v", ev.events)
	}
	// revision 字段：changes = 1（种子草稿变更）
	var ch int64
	if err := db.QueryRowContext(context.Background(), `SELECT changes FROM config_revisions`).Scan(&ch); err != nil || ch != 1 {
		t.Fatalf("revision changes = %d", ch)
	}
}

func TestApplyCheckFailureKeepsDraft(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	k.checkErr = fmt.Errorf("check failed")
	k.checkOutput = "FATAL outbound[0]: bad tag"
	m, ev := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试应用")
	if err != nil {
		t.Fatalf("apply err: %v", err)
	}
	if res.OK || res.SnapshotID != nil || res.Check.OK {
		t.Fatalf("res = %+v", res)
	}
	if !strings.Contains(res.Check.Output, "bad tag") {
		t.Fatalf("output = %q", res.Check.Output)
	}
	// 草稿保留
	var changes int64
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM draft_changes`).Scan(&changes)
	if changes != 1 {
		t.Fatalf("draft changes = %d, want 1 (kept)", changes)
	}
	// 没有新修订；任务 failed；发布了失败事件
	var revs int
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM config_revisions`).Scan(&revs)
	if revs != 0 {
		t.Fatalf("revisions = %d", revs)
	}
	var status string
	db.QueryRowContext(context.Background(), `SELECT status FROM apply_jobs`).Scan(&status)
	if status != "failed" {
		t.Fatalf("job = %s", status)
	}
	if !ev.has("config.apply.failed") {
		t.Fatalf("events = %v", ev.events)
	}
	// 内核从未被 Apply
	if k.numApplies() != 0 {
		t.Fatal("kernel.Apply called despite check failure")
	}
}

func TestApplyKernelUnavailable(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	k.available = false
	k.checkErr = singbox.ErrUnavailable
	m, _ := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("apply succeeded without kernel")
	}
	if !strings.Contains(res.Check.Output, "sing-box") {
		t.Fatalf("output = %q", res.Check.Output)
	}
}

func TestApplyGenerationErrorKeepsDraft(t *testing.T) {
	db := testDB(t)
	// 引用悬空：组里引用不存在的成员，且没有「节点选择」组
	ctx := context.Background()
	now := store.NowMillis()
	db.ExecContext(ctx, `INSERT INTO proxy_groups (id, position, tag, type, members, filter, test_url, interval_sec, tolerance_ms, created_at, updated_at)
		VALUES ('g1', 1, '坏组', 'selector', '["幽灵"]', '', 'u', 300, 50, ?, ?)`, now, now)
	k := newFakeKernel()
	m, _ := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("apply succeeded with dangling refs")
	}
	if !strings.Contains(res.Check.Output, "幽灵") || !strings.Contains(res.Check.Output, "节点选择") {
		t.Fatalf("output = %q", res.Check.Output)
	}
	// check 都没跑（生成阶段就拦下了）
	if k.numApplies() != 0 {
		t.Fatal("kernel touched despite generation failure")
	}
}

func TestApplyReloadFailureRollback(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	// 先制造一个旧配置（模拟之前成功过）
	k.writtenConf = []byte(`{"old":true}`)
	// 第一次 Apply（新配置）失败，第二次（回滚）成功
	k.applyErrN[1] = fmt.Errorf("process exited")
	m, _ := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("apply succeeded despite reload failure")
	}
	if !strings.Contains(res.Check.Output, "回滚") {
		t.Fatalf("output = %q", res.Check.Output)
	}
	// Apply 被调用了两次：新配置 + 旧配置回滚
	if k.numApplies() != 2 {
		t.Fatalf("apply calls = %d, want 2", k.numApplies())
	}
	if string(k.applyCalls[1]) != `{"old":true}` {
		t.Fatalf("rollback config = %s", k.applyCalls[1])
	}
	// 草稿保留，任务 failed
	var changes int64
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM draft_changes`).Scan(&changes)
	if changes != 1 {
		t.Fatalf("draft = %d", changes)
	}
	var status string
	db.QueryRowContext(context.Background(), `SELECT status FROM apply_jobs`).Scan(&status)
	if status != "failed" {
		t.Fatalf("job = %s", status)
	}
}

func TestApplyReloadAndRollbackFailureDegraded(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	k.writtenConf = []byte(`{"old":true}`)
	k.applyErr = fmt.Errorf("kernel dead") // 每次都失败：新配置和回滚都失败
	m, _ := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("apply succeeded")
	}
	if !strings.Contains(res.Check.Output, "降级") {
		t.Fatalf("output = %q", res.Check.Output)
	}
	var status string
	db.QueryRowContext(context.Background(), `SELECT status FROM apply_jobs`).Scan(&status)
	if status != "degraded" {
		t.Fatalf("job = %s, want degraded", status)
	}
}

// bumpDraft 模拟其他模块在 apply 期间写入草稿（不拿 config 模块的锁）。
func bumpDraft(t *testing.T, db *store.DB) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), `UPDATE draft_state SET revision = revision + 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
}

// 重载成功后提交时发现草稿被并发修改：内核必须回滚到旧配置，草稿和修订都不动。
func TestApplyDraftConflictAfterReloadRollsBack(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	k.writtenConf = []byte(`{"old":true}`)
	k.onApply = func(n int) {
		if n == 1 {
			bumpDraft(t, db)
		}
	}
	m, ev := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Check.Output, "已回滚") {
		t.Fatalf("res = %+v", res)
	}
	if k.numApplies() != 2 || string(k.applyCalls[1]) != `{"old":true}` {
		t.Fatalf("apply calls = %d, rollback = %s", k.numApplies(), k.applyCalls[len(k.applyCalls)-1])
	}
	if string(k.writtenConf) != `{"old":true}` {
		t.Fatalf("active config = %s, want old", k.writtenConf)
	}
	var revs, changes int
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM config_revisions`).Scan(&revs)
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM draft_changes`).Scan(&changes)
	if revs != 0 || changes != 1 {
		t.Fatalf("revisions = %d, draft changes = %d", revs, changes)
	}
	var status string
	db.QueryRowContext(context.Background(), `SELECT status FROM apply_jobs`).Scan(&status)
	if status != "failed" {
		t.Fatalf("job = %s, want failed", status)
	}
	if !ev.has("config.apply.failed") {
		t.Fatalf("events = %v", ev.events)
	}
}

// 首次应用（没有旧配置）遇到提交冲突：无法回滚，任务标 degraded，不报成功。
func TestApplyDraftConflictWithoutOldConfigDegraded(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	k.onApply = func(n int) { bumpDraft(t, db) }
	m, _ := newModule(db, k)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Check.Output, "降级") {
		t.Fatalf("res = %+v", res)
	}
	var status string
	db.QueryRowContext(context.Background(), `SELECT status FROM apply_jobs`).Scan(&status)
	if status != "degraded" {
		t.Fatalf("job = %s, want degraded", status)
	}
}

// check 期间草稿被修改：重载前就放弃，内核完全不被触碰。
func TestApplyDraftChangedBeforeReloadSkipsKernel(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := &checkHookKernel{fakeKernel: newFakeKernel(), onCheck: func() { bumpDraft(t, db) }}
	m := New(staticDB{db}, k, &captureEvents{}, nil)

	res, err := m.Apply(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Check.Output, "内核未改动") {
		t.Fatalf("res = %+v", res)
	}
	if k.numApplies() != 0 {
		t.Fatalf("kernel applies = %d, want 0", k.numApplies())
	}
}

type checkHookKernel struct {
	*fakeKernel
	onCheck func()
}

func (k *checkHookKernel) Check(ctx context.Context, config []byte) (string, error) {
	k.onCheck()
	return k.fakeKernel.Check(ctx, config)
}

func TestApplyConcurrentSerialized(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	m, _ := newModule(db, k)

	const n = 5
	results := make(chan bool, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := m.Apply(context.Background(), "并发测试")
			results <- err == nil && res.OK
		}()
	}
	wg.Wait()
	close(results)
	okCount := 0
	for ok := range results {
		if ok {
			okCount++
		}
	}
	// 串行执行下所有 apply 都成功（没有数据损坏）；内核调用数 == n（每次一次 Apply）
	if okCount != n {
		t.Fatalf("ok = %d/%d", okCount, n)
	}
	if k.numApplies() != n {
		t.Fatalf("kernel applies = %d, want %d", k.numApplies(), n)
	}
	var revs int
	db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM config_revisions`).Scan(&revs)
	if revs != n {
		t.Fatalf("revisions = %d, want %d", revs, n)
	}
}

func TestRecoveryMarksInterruptedJobs(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	ctx := context.Background()
	// 手工插一个未结束的任务（模拟进程在 swapping 阶段被杀）
	if _, err := db.ExecContext(ctx,
		`INSERT INTO apply_jobs (status, draft_revision, started_at) VALUES ('swapping', 1, ?)`, store.NowMillis()); err != nil {
		t.Fatal(err)
	}
	k := newFakeKernel()
	m, _ := newModule(db, k)
	// 触发恢复核对（通过任意一次流水线调用；这里直接调 recoverOnce 更接近真实路径）
	m.recoverOnce(ctx, db)

	var status, errText string
	var finished sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT status, error, finished_at FROM apply_jobs`).Scan(&status, &errText, &finished); err != nil {
		t.Fatal(err)
	}
	if !finished.Valid {
		t.Fatal("job still unfinished after recovery")
	}
	// 活跃配置为空且没有修订 → 不一致 → degraded
	if status != "degraded" {
		t.Fatalf("status = %s, want degraded", status)
	}
	// 第二次调用不再重复处理
	m.recoverOnce(ctx, db)
	var count int
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM apply_jobs WHERE finished_at IS NULL`).Scan(&count)
	if count != 0 {
		t.Fatalf("unfinished = %d", count)
	}
}

func TestRecoveryConsistentActiveConfig(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	m, _ := newModule(db, k)
	ctx := context.Background()

	// 先成功应用一次
	res, err := m.Apply(ctx, "第一次")
	if err != nil || !res.OK {
		t.Fatalf("first apply: %v %+v", err, res)
	}
	// 伪造一个中断的任务 + 活跃配置与最新修订一致
	if _, err := db.ExecContext(ctx,
		`INSERT INTO apply_jobs (status, draft_revision, started_at) VALUES ('reloading', 2, ?)`, store.NowMillis()); err != nil {
		t.Fatal(err)
	}
	m2 := New(staticDB{db}, k, nil, nil) // 新模块实例 = 模拟重启
	m2.recoverOnce(ctx, db)
	var status string
	if err := db.QueryRowContext(ctx,
		`SELECT status FROM apply_jobs WHERE status != 'succeeded' ORDER BY id DESC LIMIT 1`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "failed" {
		t.Fatalf("status = %s, want failed (consistent)", status)
	}
}

func TestDiscardDraftRestoresBaseline(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	m, _ := newModule(db, k)
	ctx := context.Background()

	// 应用一次（基线：一个节点一个组）
	if res, err := m.Apply(ctx, "基线"); err != nil || !res.OK {
		t.Fatalf("apply baseline: %v %+v", err, res)
	}
	// 修改资源表：删掉节点、加一条草稿
	if _, err := db.ExecContext(ctx, `DELETE FROM nodes`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES ('node', 'n1', 'delete', '删除节点「香港 01」', ?)`, store.NowMillis()); err != nil {
		t.Fatal(err)
	}
	// 丢弃：节点应该回来
	dropped, err := discardDraft(ctx, db)
	if err != nil {
		t.Fatalf("discard: %v", err)
	}
	if dropped != 1 {
		t.Fatalf("dropped = %d", dropped)
	}
	var nodes int
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&nodes)
	if nodes != 1 {
		t.Fatalf("nodes after discard = %d, want 1", nodes)
	}
	var name string
	db.QueryRowContext(ctx, `SELECT name FROM nodes`).Scan(&name)
	if name != "香港 01" {
		t.Fatalf("restored node = %q", name)
	}
	// 审计行留下
	var summary string
	db.QueryRowContext(ctx, `SELECT summary FROM draft_changes`).Scan(&summary)
	if !strings.Contains(summary, "丢弃") {
		t.Fatalf("audit = %q", summary)
	}
}

func TestDiscardDraftRestoresRulesetCache(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	m, _ := newModule(db, newFakeKernel())
	ctx := t.Context()
	content := []byte{0x00, 0xff, 0xfe}
	_, err := db.ExecContext(ctx, `INSERT INTO rulesets
		(id, tag, url, format, created_at, updated_at, content, refresh_version)
		VALUES ('rs', 'cached', 'https://example.invalid/cache', 'binary', 1, 1, ?, 7)`, content)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := m.Apply(ctx, "基线"); err != nil || !res.OK {
		t.Fatalf("apply baseline: %v %+v", err, res)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM rulesets`); err != nil {
		t.Fatal(err)
	}
	if _, err := discardDraft(ctx, db); err != nil {
		t.Fatal(err)
	}
	var got []byte
	var storageType string
	var version int64
	err = db.QueryRowContext(ctx, `SELECT content, typeof(content), refresh_version FROM rulesets WHERE id = 'rs'`).Scan(&got, &storageType, &version)
	if err != nil || string(got) != string(content) || storageType != "blob" || version != 7 {
		t.Fatalf("restored cache = %x (%s), version = %d, err = %v", got, storageType, version, err)
	}
}

func TestDiscardWithoutBaselineClearsTables(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	ctx := context.Background()
	// 从未应用过：discard 清空资源表
	if _, err := discardDraft(ctx, db); err != nil {
		t.Fatal(err)
	}
	var nodes, groups int
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&nodes)
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM proxy_groups`).Scan(&groups)
	if nodes != 0 || groups != 0 {
		t.Fatalf("tables not cleared: nodes %d groups %d", nodes, groups)
	}
}

func TestApplySnapshotRestoresAndApplies(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	m, _ := newModule(db, k)
	ctx := context.Background()

	// 应用基线
	res, err := m.Apply(ctx, "基线")
	if err != nil || !res.OK {
		t.Fatalf("apply: %v %+v", err, res)
	}
	// 拿到基线的 source
	var source string
	if err := db.QueryRowContext(ctx, `SELECT source FROM config_revisions ORDER BY id DESC LIMIT 1`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	// 改掉资源表
	if _, err := db.ExecContext(ctx, `DELETE FROM nodes`); err != nil {
		t.Fatal(err)
	}
	// 快照恢复：节点回来、应用成功
	revID, err := m.ApplySnapshot(ctx, []byte(source), "恢复快照测试")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if revID == 0 {
		t.Fatal("no revision id")
	}
	var nodes int
	db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes`).Scan(&nodes)
	if nodes != 1 {
		t.Fatalf("nodes = %d after restore", nodes)
	}
	var reason string
	db.QueryRowContext(ctx, `SELECT reason FROM config_revisions WHERE id = ?`, revID).Scan(&reason)
	if reason != "恢复快照测试" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestApplyAtomicJobFailure(t *testing.T) {
	db := testDB(t)
	seedMinimum(t, db)
	k := newFakeKernel()
	k.writtenConf = []byte("{}")
	m, ev := newModule(db, k)
	if _, err := db.Exec("CREATE TRIGGER fail_success BEFORE UPDATE ON apply_jobs WHEN NEW.status='succeeded' BEGIN SELECT RAISE(ABORT, 'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if res, err := m.Apply(context.Background(), "测试"); err == nil || res.OK || ev.has("config.applied") {
		t.Fatal("终态写入失败却成功")
	}
	if string(k.writtenConf) != "{}" || k.numApplies() != 2 {
		t.Fatal("内核未回滚")
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM config_revisions").Scan(&n); err != nil || n != 0 {
		t.Fatal("修订未回滚", err)
	}
	if _, err := db.Exec("DROP TRIGGER fail_success"); err != nil {
		t.Fatal(err)
	}
	if res, err := m.Apply(context.Background(), "重试"); err != nil || !res.OK || !ev.has("config.applied") {
		t.Fatal("重试未通知", err)
	}
}
