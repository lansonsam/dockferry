package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := open(context.Background(), Config{Driver: SQLite}, t.TempDir(), true)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func testPostgresConcurrentNodeUpdate(t *testing.T, db *DB) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	input := sampleNode()
	input.Name = "并发测试节点"
	node, _, err := db.CreateNode(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var writerPID int
	if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	const newName = "并发写入后的名称"
	if _, err := tx.ExecContext(ctx, db.Rebind("UPDATE nodes SET name = ? WHERE id = ?"), newName, node.ID); err != nil {
		t.Fatal(err)
	}

	// 让另一个连接尝试用旧记录写回，等它确实被第一笔事务阻塞后再提交。
	input.Enabled = false
	result := make(chan error, 1)
	go func() {
		_, _, err := db.UpdateNode(ctx, node.ID, node, input)
		result <- err
	}()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		query := "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid)))"
		if err := db.QueryRowContext(ctx, db.Rebind(query), writerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("update finished before the first transaction committed: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrStale) {
			t.Fatalf("expected a stale update, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	saved, err := db.GetNode(ctx, node.ID)
	if err != nil || saved.Name != newName || !saved.Enabled {
		t.Fatalf("concurrent rename or enabled state was overwritten: %v", err)
	}
}

func sampleNode() NewNode {
	return NewNode{
		Name:     "香港 01",
		Protocol: "vless",
		Server:   "hk.example.com",
		Port:     443,
		Region:   "HK",
		Options:  []byte(`{"uuid":"00000000-0000-4000-8000-000000000000","tls":true}`),
		Enabled:  true,
	}
}

func TestNodeCRUDAndDraft(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	// 空表是空切片而不是 null
	list, err := db.ListNodes(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}

	n1, rev1, err := db.CreateNode(ctx, sampleNode())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if n1.Position != 1 || rev1 != 1 || !n1.Enabled || n1.SubscriptionID != nil {
		t.Fatalf("created node = %+v rev %d", n1, rev1)
	}
	if n1.LatencyMs != nil || n1.TestedAt != nil {
		t.Fatalf("fresh node should have no latency: %+v", n1)
	}

	// 第二个节点排在后面，草稿版本单调递增
	n2in := sampleNode()
	n2in.Name = "日本 01"
	n2, rev2, err := db.CreateNode(ctx, n2in)
	if err != nil || n2.Position != 2 || rev2 != 2 {
		t.Fatalf("create #2: %v pos %d rev %d", err, n2.Position, rev2)
	}

	// 重名（创建）冲突
	dup := sampleNode()
	dup.Server = "other.example.com"
	if _, _, err := db.CreateNode(ctx, dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate create = %v, want ErrConflict", err)
	}
	// 重名（改名）冲突；改成自己的名字不算冲突
	bad := sampleNode()
	bad.Name = "日本 01"
	if _, _, err := db.UpdateNode(ctx, n1.ID, n1, bad); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate rename = %v, want ErrConflict", err)
	}
	renamed := sampleNode()
	renamed.Name = "香港 02"
	renamed.Port = 8443
	renamed.Enabled = false
	u, rev3, err := db.UpdateNode(ctx, n1.ID, n1, renamed)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if rev3 != 3 || u.Name != "香港 02" || u.Port != 8443 || u.Enabled || u.Position != 1 {
		t.Fatalf("updated = %+v rev %d", u, rev3)
	}

	// 并发编辑：拿着更新前的 expect 再写一次，必须 ErrStale 而不是覆盖别人的修改
	staleIn := sampleNode()
	staleIn.Enabled = true
	if _, _, err := db.UpdateNode(ctx, n1.ID, n1, staleIn); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update = %v, want ErrStale", err)
	}

	// 更新不存在的节点
	if _, _, err := db.UpdateNode(ctx, "missing", Node{}, sampleNode()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing = %v, want ErrNotFound", err)
	}
	if _, err := db.GetNode(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing = %v, want ErrNotFound", err)
	}

	// 删除：第一次成功，第二次 ErrNotFound
	if rev, err := db.DeleteNode(ctx, n1.ID); err != nil || rev != 4 {
		t.Fatalf("delete: %v rev %d", err, rev)
	}
	if _, err := db.DeleteNode(ctx, n1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v, want ErrNotFound", err)
	}

	// 草稿记录与 revision 一致：4 次变更，按时间正序
	rev, err := db.DraftRevision(ctx)
	if err != nil || rev != 4 {
		t.Fatalf("draft revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(ctx)
	if err != nil || len(changes) != 4 {
		t.Fatalf("draft changes = %+v, %v", changes, err)
	}
	wantActions := []string{"create", "create", "update", "delete"}
	for i, c := range changes {
		if c.Action != wantActions[i] || c.Resource != "node" || c.Summary == "" || c.At == 0 {
			t.Fatalf("change %d = %+v", i, c)
		}
	}
	if changes[3].ResourceID != n1.ID {
		t.Fatalf("delete change id = %q, want %q", changes[3].ResourceID, n1.ID)
	}

	// 删除后列表只剩一个
	list, err = db.ListNodes(ctx)
	if err != nil || len(list) != 1 || list[0].ID != n2.ID {
		t.Fatalf("list after delete = %+v, %v", list, err)
	}
}

// 失败的写入（重名冲突）不能推进草稿版本，也不能留下变更记录。
func TestNodeConflictLeavesDraftUntouched(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if _, _, err := db.CreateNode(ctx, sampleNode()); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := db.CreateNode(ctx, sampleNode()); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup = %v", err)
	}
	rev, _ := db.DraftRevision(ctx)
	changes, _ := db.DraftChanges(ctx)
	if rev != 1 || len(changes) != 1 {
		t.Fatalf("rev = %d changes = %d, want 1/1", rev, len(changes))
	}
}

// 订阅节点随订阅删除（外键级联），手动节点不受影响。
func TestNodesCascadeWithSubscription(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	mustExec(t, db, `INSERT INTO subscriptions (id, name, url, created_at, updated_at) VALUES ('sub1', '订阅', 'https://example.com/s', 1, 1)`)
	subID := "sub1"
	in := sampleNode()
	in.SubscriptionID = &subID
	if _, _, err := db.CreateNode(ctx, in); err != nil {
		t.Fatalf("create sub node: %v", err)
	}
	if _, _, err := db.CreateNode(ctx, sampleNode()); !errors.Is(err, ErrConflict) {
		t.Fatalf("same-name manual node must conflict even across subscription: %v", err)
	}
	in.Name = "手动节点"
	in.SubscriptionID = nil
	manual, _, err := db.CreateNode(ctx, in)
	if err != nil {
		t.Fatalf("create manual node: %v", err)
	}
	mustExec(t, db, `DELETE FROM subscriptions WHERE id = 'sub1'`)
	list, err := db.ListNodes(ctx)
	if err != nil || len(list) != 1 || list[0].ID != manual.ID {
		t.Fatalf("after cascade: %+v, %v", list, err)
	}
}
