package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func sampleGroup() NewGroup {
	return NewGroup{
		Tag:         "节点选择",
		Type:        "selector",
		Members:     []string{"香港 01", "日本 01"},
		Filter:      "",
		TestURL:     "https://www.gstatic.com/generate_204",
		IntervalSec: 300,
		ToleranceMs: 50,
	}
}

func testPostgresConcurrentOrderedCreates(t *testing.T, db *DB) {
	const count = 6
	type createResult struct {
		groupPosition int
		rulePosition  int
		err           error
	}
	start := make(chan struct{})
	done := make(chan createResult, count)
	for i := range count {
		go func() {
			<-start
			group := sampleGroup()
			group.Tag = fmt.Sprintf("test-order-group-%d", i)
			g, _, err := db.CreateGroup(t.Context(), group)
			if err != nil {
				done <- createResult{err: err}
				return
			}
			r, _, err := db.CreateRule(t.Context(), sampleRule())
			done <- createResult{groupPosition: g.Position, rulePosition: r.Position, err: err}
		}()
	}
	close(start)
	groups, rules := map[int]bool{}, map[int]bool{}
	for range count {
		result := <-done
		if result.err != nil {
			t.Error(result.err)
			continue
		}
		if groups[result.groupPosition] || rules[result.rulePosition] {
			t.Errorf("position reused: group=%d, rule=%d", result.groupPosition, result.rulePosition)
		}
		groups[result.groupPosition] = true
		rules[result.rulePosition] = true
	}
}

func TestGroupCRUDAndDraft(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	// 空表是空切片而不是 null
	list, err := db.ListGroups(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}

	g1, rev1, err := db.CreateGroup(ctx, sampleGroup())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if g1.Position != 1 || rev1 != 1 || len(g1.Members) != 2 || g1.Selected != nil {
		t.Fatalf("created group = %+v rev %d", g1, rev1)
	}

	// 重名（创建）冲突
	if _, _, err := db.CreateGroup(ctx, sampleGroup()); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate create = %v, want ErrConflict", err)
	}

	// 第二个组
	g2in := sampleGroup()
	g2in.Tag = "流媒体"
	g2in.Type = "urltest"
	g2, rev2, err := db.CreateGroup(ctx, g2in)
	if err != nil || g2.Position != 2 || rev2 != 2 {
		t.Fatalf("create #2: %v pos %d rev %d", err, g2.Position, rev2)
	}

	// 重名（改名）冲突；改成自己的 tag 不算冲突
	bad := sampleGroup()
	bad.Tag = "流媒体"
	if _, _, err := db.UpdateGroup(ctx, g1.ID, g1, bad); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate rename = %v, want ErrConflict", err)
	}
	renamed := sampleGroup()
	renamed.Tag = "自动选择"
	renamed.Type = "urltest"
	renamed.IntervalSec = 600
	u, rev3, err := db.UpdateGroup(ctx, g1.ID, g1, renamed)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if rev3 != 3 || u.Tag != "自动选择" || u.IntervalSec != 600 || u.Position != 1 {
		t.Fatalf("updated = %+v rev %d", u, rev3)
	}

	// 并发编辑：拿着更新前的 expect 再写一次，必须 ErrStale
	if _, _, err := db.UpdateGroup(ctx, g1.ID, g1, sampleGroup()); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update = %v, want ErrStale", err)
	}

	// 更新/读取不存在
	if _, _, err := db.UpdateGroup(ctx, "missing", Group{}, sampleGroup()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing = %v, want ErrNotFound", err)
	}
	if _, err := db.GetGroup(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing = %v, want ErrNotFound", err)
	}

	// 删除两次
	if rev, err := db.DeleteGroup(ctx, g1.ID); err != nil || rev != 4 {
		t.Fatalf("delete: %v rev %d", err, rev)
	}
	if _, err := db.DeleteGroup(ctx, g1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v, want ErrNotFound", err)
	}

	// 草稿记录 4 条，resource 是 group
	rev, err := db.DraftRevision(ctx)
	if err != nil || rev != 4 {
		t.Fatalf("draft revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(ctx)
	if err != nil || len(changes) != 4 {
		t.Fatalf("draft changes = %+v, %v", changes, err)
	}
	for i, c := range changes {
		if c.Resource != "group" || c.Summary == "" {
			t.Fatalf("change %d = %+v", i, c)
		}
	}
	if changes[0].Summary != "新增策略组「节点选择」" {
		t.Fatalf("summary = %q", changes[0].Summary)
	}

	list, err = db.ListGroups(ctx)
	if err != nil || len(list) != 1 || list[0].ID != g2.ID {
		t.Fatalf("list after delete = %+v, %v", list, err)
	}
}

// 重排：原子紧凑化 1..n；ids 和现有集合不一致（多/少/重复）整体不生效、不改草稿。
func TestReorderGroups(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	in := sampleGroup()
	g1, _, err := db.CreateGroup(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Tag = "流媒体"
	g2, _, err := db.CreateGroup(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Tag = "备用"
	g3, _, err := db.CreateGroup(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	revBefore, _ := db.DraftRevision(ctx)

	// 反转顺序重排
	rev, err := db.ReorderGroups(ctx, []string{g3.ID, g2.ID, g1.ID})
	if err != nil || rev != revBefore+1 {
		t.Fatalf("reorder: %v rev %d", err, rev)
	}
	list, err := db.ListGroups(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %v", err)
	}
	want := []string{g3.ID, g2.ID, g1.ID}
	for i, g := range list {
		if g.ID != want[i] || g.Position != i+1 {
			t.Fatalf("position %d = %+v", i, g)
		}
	}

	// 集合不一致：少了、多了、重复都整体拒绝，position 和草稿都不动
	for _, ids := range [][]string{
		{g1.ID, g2.ID},
		{g1.ID, g2.ID, g3.ID, "extra"},
		{g1.ID, g2.ID, g2.ID},
		{g1.ID, g2.ID, "unknown"},
		nil,
	} {
		if _, err := db.ReorderGroups(ctx, ids); !errors.Is(err, ErrOrderMismatch) {
			t.Fatalf("reorder %v = %v, want ErrOrderMismatch", ids, err)
		}
	}
	list, _ = db.ListGroups(ctx)
	for i, g := range list {
		if g.ID != want[i] {
			t.Fatalf("positions changed after rejected reorder: %+v", list)
		}
	}
	rev, _ = db.DraftRevision(ctx)
	if rev != revBefore+1 {
		t.Fatalf("draft advanced on rejected reorder: rev %d", rev)
	}
	changes, _ := db.DraftChanges(ctx)
	last := changes[len(changes)-1]
	if last.Action != "reorder" || last.Resource != "group" {
		t.Fatalf("last change = %+v", last)
	}
}

// nil members 归一化为空数组存取，读出来还是空数组而不是 nil。
func TestGroupMembersNormalization(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	in := sampleGroup()
	in.Members = nil
	g, _, err := db.CreateGroup(ctx, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if g.Members == nil || len(g.Members) != 0 {
		t.Fatalf("members = %v", g.Members)
	}
	got, err := db.GetGroup(ctx, g.ID)
	if err != nil || got.Members == nil {
		t.Fatalf("get members = %v, %v", got.Members, err)
	}
}

func TestV8IdentityAndGroupOptions(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	pol := ContainerPolicy{Name: "app", ContainerID: "cid", NetworkID: "nid", Proxied: true, Outbound: "rule"}
	if _, err := db.SaveContainerPolicy(ctx, pol, "接管"); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetContainerPolicy(ctx, "app")
	if err != nil || got.ContainerID != "cid" || got.NetworkID != "nid" {
		t.Fatal(got, err)
	}
	g := sampleGroup()
	g.ExcludeFilter = "高倍率"
	item, _, err := db.CreateGroup(ctx, g)
	if err != nil || item.ExcludeFilter != g.ExcludeFilter {
		t.Fatal(err)
	}
	for _, m := range g.Members {
		if ok, err := db.UpdateGroupSelected(ctx, item.ID, m); err != nil || !ok {
			t.Fatal(err)
		}
	}
	var epoch string
	if err := db.QueryRowContext(ctx, db.Rebind("SELECT selection_epoch FROM proxy_groups WHERE id=?"), item.ID).Scan(&epoch); err != nil || epoch == "" {
		t.Fatal("未更新选择代次", err)
	}
}
