package store

import (
	"context"
	"testing"
)

// SetupReady 只接受当前成功应用、且没有遗留草稿的修订；最近一条 apply_jobs 必须是
// succeeded 且 to_revision 等于目标修订——后续的降级 / 失败 / 进行中任务不能被历史成功掩盖。
func TestSetupReadyRejectsDegradedAndInFlight(t *testing.T) {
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
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	db := m.DB()

	// 准备一条已成功的修订 #1 及其 apply_jobs 记录，并把草稿基线指向它
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, db.Rebind(q), args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO config_revisions (id, source, config, sha256, size_bytes, changes, reason, created_at) VALUES (1, '{}', '{}', 'abc', 2, 1, 'apply', 1)`)
	mustExec("UPDATE draft_state SET base_revision = 1 WHERE id = 1")
	if ready, err := m.SetupReady(ctx, "1"); err != nil || ready {
		t.Fatal("无任务不应就绪", err)
	}
	mustExec("INSERT INTO config_revisions (id,source,config,sha256,size_bytes,changes,reason,created_at) VALUES (2,'{}','{}','def',2,1,'apply',1)")
	mustExec("INSERT INTO apply_jobs (id,status,draft_revision,to_revision,started_at,finished_at) VALUES (0,'succeeded',1,2,1,2)")
	if ready, err := m.SetupReady(ctx, "1"); err != nil || ready {
		t.Fatal("错误修订不应就绪", err)
	}
	mustExec(`INSERT INTO apply_jobs (id, status, draft_revision, to_revision, started_at, finished_at) VALUES (1, 'succeeded', 1, 1, 1, 2)`)
	mustExec(`UPDATE draft_state SET base_revision = 1 WHERE id = 1`)

	ready, err := m.SetupReady(ctx, "1")
	if err != nil || !ready {
		t.Fatalf("成功修订应就绪: ready=%v err=%v", ready, err)
	}

	// 之后又有一次降级任务（回滚失败），to_revision 为空：不能再接受旧修订完成初始化
	mustExec(`INSERT INTO apply_jobs (id, status, draft_revision, started_at, finished_at, error) VALUES (2, 'degraded', 2, 2, 3, 'rollback failed')`)
	if ready, err := m.SetupReady(ctx, "1"); err != nil || ready {
		t.Fatalf("降级任务后不应就绪: ready=%v err=%v", ready, err)
	}

	// 进行中任务（未结束）同样拒绝
	mustExec(`INSERT INTO apply_jobs (id, status, draft_revision, started_at) VALUES (3, 'reloading', 3, 4)`)
	if ready, err := m.SetupReady(ctx, "1"); err != nil || ready {
		t.Fatalf("进行中任务时不应就绪: ready=%v err=%v", ready, err)
	}

	// 换成新的成功任务（to_revision = 1）后恢复就绪
	mustExec(`INSERT INTO apply_jobs (id, status, draft_revision, to_revision, started_at, finished_at) VALUES (4, 'succeeded', 4, 1, 5, 6)`)
	if ready, err := m.SetupReady(ctx, "1"); err != nil || !ready {
		t.Fatalf("新的成功任务后应就绪: ready=%v err=%v", ready, err)
	}

	// 失败任务也拒绝
	mustExec(`INSERT INTO apply_jobs (id, status, draft_revision, started_at, finished_at, error) VALUES (5, 'failed', 5, 7, 8, 'check failed')`)
	if ready, err := m.SetupReady(ctx, "1"); err != nil || ready {
		t.Fatalf("失败任务后不应就绪: ready=%v err=%v", ready, err)
	}
}
