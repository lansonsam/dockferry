package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func sampleSubscription() NewSubscription {
	return NewSubscription{
		Name: "机场A", URL: "https://sub.example.com/token",
		Enabled: true, AutoUpdateHours: 24,
		IncludeFilter: "", ExcludeFilter: "", RenameRules: "",
	}
}

func TestSubscriptionCRUDAndDraft(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	list, err := db.ListSubscriptions(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}

	s1, rev1, err := db.CreateSubscription(ctx, sampleSubscription())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rev1 != 1 || s1.NodeCount != 0 || s1.LastUpdated != nil || len(s1.Usage) != 0 || !s1.Enabled {
		t.Fatalf("created = %+v rev %d", s1, rev1)
	}

	// 重名冲突
	if _, _, err := db.CreateSubscription(ctx, sampleSubscription()); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate create = %v, want ErrConflict", err)
	}

	// 更新：可编辑字段整体替换，统计字段保留
	updated := sampleSubscription()
	updated.Name = "机场B"
	updated.Enabled = false
	updated.AutoUpdateHours = 12
	updated.IncludeFilter = "香港"
	u, rev2, err := db.UpdateSubscription(ctx, s1.ID, updated)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if rev2 != 2 || u.Name != "机场B" || u.Enabled || u.AutoUpdateHours != 12 || u.IncludeFilter != "香港" {
		t.Fatalf("updated = %+v rev %d", u, rev2)
	}
	if _, _, err := db.UpdateSubscription(ctx, "missing", updated); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing = %v, want ErrNotFound", err)
	}

	// 改名撞已有订阅名：建第二个订阅再撞
	s2in := sampleSubscription()
	s2in.Name = "机场C"
	s2, _, err := db.CreateSubscription(ctx, s2in)
	if err != nil {
		t.Fatalf("create #2: %v", err)
	}
	if _, _, err := db.UpdateSubscription(ctx, s2.ID, updated); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename conflict = %v, want ErrConflict", err)
	}

	// 删除：第一次成功，第二次 ErrNotFound
	if _, err := db.DeleteSubscription(ctx, s2.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := db.DeleteSubscription(ctx, s2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v, want ErrNotFound", err)
	}

	// 草稿：create/update/create/delete 共 4 次变更（冲突不算）
	rev, err := db.DraftRevision(ctx)
	if err != nil || rev != 4 {
		t.Fatalf("draft revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(ctx)
	if err != nil || len(changes) != 4 {
		t.Fatalf("draft changes = %d, %v", len(changes), err)
	}
	for _, c := range changes {
		if c.Resource != "subscription" {
			t.Fatalf("change resource = %q", c.Resource)
		}
	}
}

func TestReplaceSubscriptionNodesKeepsIDs(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	sub, _, err := db.CreateSubscription(ctx, sampleSubscription())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	mkNode := func(name, server string) NewNode {
		return NewNode{
			Name: name, Protocol: "trojan", Server: server, Port: 443, Region: "",
			Options: json.RawMessage(`{"password":"pw"}`), Enabled: true,
		}
	}

	// 第一次刷新：插入 2 个节点，记录 usage 和历史
	usage := json.RawMessage(`{"upload":1,"download":2,"total":3,"expire":1735689600000}`)
	count, rev, err := db.ReplaceSubscriptionNodes(ctx, sub.ID, []NewNode{mkNode("节点甲", "a.example.com"), mkNode("节点乙", "b.example.com")}, usage)
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if count != 2 {
		t.Fatalf("count = %d", count)
	}
	after, err := db.GetSubscription(ctx, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NodeCount != 2 || after.LastUpdated == nil || string(after.Usage) != string(usage) {
		t.Fatalf("sub after refresh = %+v", after)
	}
	nodes, err := db.ListNodes(ctx)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	idsBefore := map[string]string{}
	for _, n := range nodes {
		idsBefore[n.Name] = n.ID
		if n.SubscriptionID == nil || *n.SubscriptionID != sub.ID {
			t.Fatalf("node subscription binding missing: %+v", n)
		}
	}
	history, err := db.SubscriptionHistory(ctx, sub.ID, 20)
	if err != nil || len(history) != 1 || !history[0].Ok || history[0].NodeCount != 2 {
		t.Fatalf("history = %+v, %v", history, err)
	}

	// 第二次刷新：「节点甲」同名同服务器保留 ID，「节点乙」换服务器拿新 ID，「节点丙」新增
	count, rev2, err := db.ReplaceSubscriptionNodes(ctx, sub.ID, []NewNode{
		mkNode("节点甲", "a.example.com"), mkNode("节点乙", "b2.example.com"), mkNode("节点丙", "c.example.com"),
	}, usage)
	if err != nil || count != 3 {
		t.Fatalf("replace #2: count %d err %v", count, err)
	}
	if rev2 <= rev {
		t.Fatalf("revision did not advance: %d -> %d", rev, rev2)
	}
	nodes, err = db.ListNodes(ctx)
	if err != nil || len(nodes) != 3 {
		t.Fatalf("nodes after #2 = %d", len(nodes))
	}
	for _, n := range nodes {
		switch n.Name {
		case "节点甲":
			if n.ID != idsBefore["节点甲"] {
				t.Fatalf("same name+server should keep id")
			}
		case "节点乙":
			if n.ID == idsBefore["节点乙"] {
				t.Fatalf("changed server should get a new id")
			}
		}
	}

	// 与手动节点重名的订阅节点被跳过，不报错也不覆盖手动节点
	manual := sampleNode()
	manual.Name = "节点甲"
	manualNode, _, err := db.CreateNode(ctx, manual)
	if err == nil {
		// 名称被订阅节点占用，本来就该冲突——先删掉订阅节点再建手动节点来制造场景
		t.Fatalf("manual create should conflict: %+v", manualNode)
	}
	// 换一个不与订阅冲突的名字建手动节点，然后让订阅刷出同名节点
	manual.Name = "手动独占"
	if _, _, err := db.CreateNode(ctx, manual); err != nil {
		t.Fatalf("manual create: %v", err)
	}
	count, _, err = db.ReplaceSubscriptionNodes(ctx, sub.ID, []NewNode{
		mkNode("手动独占", "x.example.com"), mkNode("节点丙", "c.example.com"),
	}, usage)
	if err != nil {
		t.Fatalf("replace with conflict: %v", err)
	}
	if count != 1 {
		t.Fatalf("conflicting node should be skipped: count %d", count)
	}
	// 手动节点内容未被覆盖
	got, err := db.GetNode(ctx, manualNodeOrNil(t, db, "手动独占"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Server == "x.example.com" {
		t.Fatal("manual node was overwritten by refresh")
	}

	// 失败的预检：订阅不存在
	if _, _, err := db.ReplaceSubscriptionNodes(ctx, "missing", nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replace missing = %v, want ErrNotFound", err)
	}
}

func manualNodeOrNil(t *testing.T, db *DB, name string) string {
	t.Helper()
	nodes, err := db.ListNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.Name == name {
			return n.ID
		}
	}
	t.Fatalf("node %q not found", name)
	return ""
}

func TestRecordRefreshAndHistoryPrune(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	sub, _, err := db.CreateSubscription(ctx, sampleSubscription())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// 失败路径：写历史但不推进草稿
	revBefore, _ := db.DraftRevision(ctx)
	if err := db.RecordRefresh(ctx, sub.ID, false, 0, "远程返回 404"); err != nil {
		t.Fatalf("record: %v", err)
	}
	revAfter, _ := db.DraftRevision(ctx)
	if revAfter != revBefore {
		t.Fatalf("failed refresh must not touch the draft: %d -> %d", revBefore, revAfter)
	}
	history, err := db.SubscriptionHistory(ctx, sub.ID, 20)
	if err != nil || len(history) != 1 || history[0].Ok || history[0].Message != "远程返回 404" {
		t.Fatalf("history = %+v", history)
	}

	// 写 25 条后只留最近 20 条
	for i := 0; i < 24; i++ {
		if err := db.RecordRefresh(ctx, sub.ID, true, i, "ok"); err != nil {
			t.Fatalf("record #%d: %v", i, err)
		}
	}
	history, err = db.SubscriptionHistory(ctx, sub.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != historyKeep {
		t.Fatalf("history len = %d, want %d", len(history), historyKeep)
	}
	// 倒序：最新在前
	if history[0].NodeCount != 23 || history[len(history)-1].NodeCount != 4 {
		t.Fatalf("history order/content wrong: first %+v last %+v", history[0], history[len(history)-1])
	}
}

func TestInsertImportedNodes(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	// 已有节点占用一个名字
	if _, _, err := db.CreateNode(ctx, sampleNode()); err != nil {
		t.Fatalf("seed: %v", err)
	}
	dup := sampleNode() // 与现有节点重名
	other := sampleNode()
	other.Name = "日本 01"
	batchDup := sampleNode()
	batchDup.Name = "新加坡 01"
	batchDup2 := sampleNode()
	batchDup2.Name = "新加坡 01" // 批次内部重名

	inserted, rev, err := db.InsertImportedNodes(ctx, []NewNode{dup, other, batchDup, batchDup2})
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if inserted != 2 {
		t.Fatalf("inserted = %d, want 2（重名两条跳过）", inserted)
	}
	if rev == 0 {
		t.Fatal("revision should advance on successful import")
	}
	nodes, err := db.ListNodes(ctx)
	if err != nil || len(nodes) != 3 {
		t.Fatalf("nodes = %d", len(nodes))
	}

	// 全部跳过：不写草稿
	revBefore, _ := db.DraftRevision(ctx)
	inserted, rev2, err := db.InsertImportedNodes(ctx, []NewNode{dup})
	if err != nil || inserted != 0 {
		t.Fatalf("inserted = %d err %v", inserted, err)
	}
	revAfter, _ := db.DraftRevision(ctx)
	if rev2 != 0 || revAfter != revBefore {
		t.Fatalf("no-op import touched the draft: rev2 %d, %d -> %d", rev2, revBefore, revAfter)
	}

	// 订阅归属校验：不存在的订阅整体失败
	subID := "no-such-sub"
	bound := sampleNode()
	bound.Name = "德国 01"
	bound.SubscriptionID = &subID
	if _, _, err := db.InsertImportedNodes(ctx, []NewNode{bound}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("insert with missing subscription = %v, want ErrNotFound", err)
	}
	nodes, err = db.ListNodes(ctx)
	if err != nil || len(nodes) != 3 {
		t.Fatalf("failed import leaked nodes: %d", len(nodes))
	}
}
