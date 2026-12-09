package store

import (
	"context"
	"errors"
	"testing"
)

func sampleRule() NewRule {
	return NewRule{
		Type:        "domain_suffix",
		Values:      []string{"google.com", "youtube.com"},
		LogicalMode: "and",
		Conditions:  []RuleCondition{},
		Invert:      false,
		Outbound:    "节点选择",
		Note:        "",
		Enabled:     true,
	}
}

func sampleLogicalRule() NewRule {
	return NewRule{
		Type:        "logical",
		Values:      []string{},
		LogicalMode: "and",
		Conditions: []RuleCondition{
			{Type: "source_ip_cidr", Values: []string{"172.30.0.0/24"}},
			{Type: "domain_suffix", Values: []string{"netflix.com"}},
		},
		Invert:   false,
		Outbound: "流媒体",
		Note:     "容器走奈飞",
		Enabled:  true,
	}
}

func TestRuleCRUDAndDraft(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	list, err := db.ListRules(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}

	r1, rev1, err := db.CreateRule(ctx, sampleRule())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if r1.Position != 1 || rev1 != 1 || len(r1.Values) != 2 || !r1.Enabled {
		t.Fatalf("created rule = %+v rev %d", r1, rev1)
	}

	r2, rev2, err := db.CreateRule(ctx, sampleLogicalRule())
	if err != nil || r2.Position != 2 || rev2 != 2 {
		t.Fatalf("create #2: %v pos %d rev %d", err, r2.Position, rev2)
	}
	if len(r2.Conditions) != 2 || len(r2.Conditions[1].Values) != 1 {
		t.Fatalf("conditions = %+v", r2.Conditions)
	}

	// 更新：禁用 + 改出站；values/conditions 内容变化会推翻 expect 比较
	updated := sampleRule()
	updated.Enabled = false
	updated.Outbound = "direct"
	u, rev3, err := db.UpdateRule(ctx, r1.ID, r1, updated)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if rev3 != 3 || u.Enabled || u.Outbound != "direct" || u.Position != 1 {
		t.Fatalf("updated = %+v rev %d", u, rev3)
	}
	if _, _, err := db.UpdateRule(ctx, r1.ID, r1, sampleRule()); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update = %v, want ErrStale", err)
	}

	// 不存在
	if _, _, err := db.UpdateRule(ctx, "missing", Rule{}, sampleRule()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing = %v, want ErrNotFound", err)
	}
	if _, err := db.GetRule(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing = %v, want ErrNotFound", err)
	}

	// 规则没有唯一性约束：内容完全相同的第二条是合法的
	if _, _, err := db.CreateRule(ctx, sampleRule()); err != nil {
		t.Fatalf("duplicate content create must succeed: %v", err)
	}

	// 删除两次
	if rev, err := db.DeleteRule(ctx, r1.ID); err != nil || rev != 5 {
		t.Fatalf("delete: %v rev %d", err, rev)
	}
	if _, err := db.DeleteRule(ctx, r1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v, want ErrNotFound", err)
	}

	rev, err := db.DraftRevision(ctx)
	if err != nil || rev != 5 {
		t.Fatalf("draft revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(ctx)
	if err != nil || len(changes) != 5 {
		t.Fatalf("draft changes = %+v, %v", changes, err)
	}
	for i, c := range changes {
		if c.Resource != "rule" || c.Summary == "" {
			t.Fatalf("change %d = %+v", i, c)
		}
	}
	// 摘要不能把整串匹配值塞进去（可能很长）：类型和出站即可
	if changes[0].Summary != "新增规则「domain_suffix → 节点选择」" {
		t.Fatalf("summary = %q", changes[0].Summary)
	}

	list, err = db.ListRules(ctx)
	if err != nil || len(list) != 2 || list[0].ID != r2.ID {
		t.Fatalf("list after delete = %+v, %v", list, err)
	}
}

func TestReorderRules(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	r1, _, err := db.CreateRule(ctx, sampleRule())
	if err != nil {
		t.Fatal(err)
	}
	r2, _, err := db.CreateRule(ctx, sampleLogicalRule())
	if err != nil {
		t.Fatal(err)
	}
	in3 := sampleRule()
	in3.Type = "ip_cidr"
	in3.Values = []string{"1.0.0.0/8"}
	r3, _, err := db.CreateRule(ctx, in3)
	if err != nil {
		t.Fatal(err)
	}
	revBefore, _ := db.DraftRevision(ctx)

	rev, err := db.ReorderRules(ctx, []string{r3.ID, r2.ID, r1.ID})
	if err != nil || rev != revBefore+1 {
		t.Fatalf("reorder: %v rev %d", err, rev)
	}
	list, err := db.ListRules(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %v", err)
	}
	want := []string{r3.ID, r2.ID, r1.ID}
	for i, r := range list {
		if r.ID != want[i] || r.Position != i+1 {
			t.Fatalf("position %d = %+v", i, r)
		}
	}

	for _, ids := range [][]string{
		{r1.ID, r2.ID},
		{r1.ID, r2.ID, r3.ID, "extra"},
		{r1.ID, r1.ID, r3.ID},
		nil,
	} {
		if _, err := db.ReorderRules(ctx, ids); !errors.Is(err, ErrOrderMismatch) {
			t.Fatalf("reorder %v = %v, want ErrOrderMismatch", ids, err)
		}
	}
	rev, _ = db.DraftRevision(ctx)
	if rev != revBefore+1 {
		t.Fatalf("draft advanced on rejected reorder: rev %d", rev)
	}
	changes, _ := db.DraftChanges(ctx)
	if last := changes[len(changes)-1]; last.Action != "reorder" || last.Resource != "rule" {
		t.Fatalf("last change = %+v", last)
	}
}

// 数组字段归一化：nil values/conditions 存取后是空数组；condition 里的 nil values 同样。
func TestRuleArraysNormalization(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	in := sampleLogicalRule()
	in.Conditions[1].Values = nil
	r, _, err := db.CreateRule(ctx, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if r.Values == nil || len(r.Values) != 0 {
		t.Fatalf("values = %v", r.Values)
	}
	if r.Conditions[1].Values == nil {
		t.Fatalf("condition values = %v", r.Conditions[1].Values)
	}
	got, err := db.GetRule(ctx, r.ID)
	if err != nil || got.Conditions[1].Values == nil {
		t.Fatalf("get = %+v, %v", got, err)
	}
}
