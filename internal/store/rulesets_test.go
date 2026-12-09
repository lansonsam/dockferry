package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func sampleRuleset() NewRuleset {
	return NewRuleset{
		Tag:                 "geosite-cn",
		URL:                 "https://example.com/geosite-cn.srs",
		Format:              "binary",
		UpdateIntervalHours: 24,
		Detour:              "节点选择",
	}
}

func TestRulesetCRUDAndDraft(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	// 空表是空切片而不是 null
	list, err := db.ListRulesets(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}

	r1, rev1, err := db.CreateRuleset(ctx, sampleRuleset())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rev1 != 1 || r1.Builtin || r1.Entries != 0 || r1.LastUpdated != nil {
		t.Fatalf("created = %+v rev %d", r1, rev1)
	}

	// tag 唯一：创建冲突
	dup := sampleRuleset()
	dup.URL = "https://other.example.com/x.srs"
	if _, _, err := db.CreateRuleset(ctx, dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate create = %v, want ErrConflict", err)
	}

	// 更新：改 URL 和间隔，entries/lastUpdated/builtin 不受输入影响
	upd := sampleRuleset()
	upd.URL = "https://example.com/v2/geosite-cn.srs"
	upd.UpdateIntervalHours = 12
	u, rev2, err := db.UpdateRuleset(ctx, r1.ID, r1, upd)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if rev2 != 2 || u.URL != upd.URL || u.UpdateIntervalHours != 12 || u.Builtin || u.Entries != 0 {
		t.Fatalf("updated = %+v rev %d", u, rev2)
	}

	// 改名（tag）冲突：用最新状态 u 当 expect，改成别人已占用的 tag 算冲突
	other := sampleRuleset()
	other.Tag = "geoip-cn"
	r2, _, err := db.CreateRuleset(ctx, other)
	if err != nil {
		t.Fatalf("create #2: %v", err)
	}
	clash := upd
	clash.Tag = "geoip-cn"
	if _, _, err := db.UpdateRuleset(ctx, r1.ID, u, clash); !errors.Is(err, ErrConflict) {
		t.Fatalf("tag clash = %v, want ErrConflict", err)
	}
	_ = r2

	// 并发编辑：读取时的旧版本（r1，URL 还没改）写回必须 ErrStale
	stale := sampleRuleset()
	stale.Detour = "其他"
	if _, _, err := db.UpdateRuleset(ctx, r1.ID, r1, stale); !errors.Is(err, ErrStale) {
		t.Fatalf("stale update = %v, want ErrStale", err)
	}

	// 更新/读取不存在
	if _, _, err := db.UpdateRuleset(ctx, "missing", Ruleset{}, upd); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing = %v, want ErrNotFound", err)
	}
	if _, err := db.GetRuleset(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing = %v, want ErrNotFound", err)
	}

	// 刷新写回：entries 和 last_updated 更新，tag 等字段保留
	content := []byte("fixture data")
	if _, _, err := db.UpdateRulesetRefresh(ctx, r1, content, 1); !errors.Is(err, ErrStale) {
		t.Fatalf("refresh from original URL = %v, want ErrStale", err)
	}
	rs, rev3, err := db.UpdateRulesetRefresh(ctx, u, content, 112384)
	if err != nil {
		t.Fatalf("refresh writeback: %v", err)
	}
	if rev3 != 4 || rs.Entries != 112384 || rs.LastUpdated == nil || rs.Tag != "geosite-cn" || rs.URL != upd.URL {
		t.Fatalf("refreshed = %+v rev %d", rs, rev3)
	}
	if _, _, err := db.UpdateRulesetRefresh(ctx, u, content, 1); !errors.Is(err, ErrStale) {
		t.Fatalf("older refresh version = %v, want ErrStale", err)
	}
	if _, _, err := db.UpdateRulesetRefresh(ctx, Ruleset{ID: "missing"}, content, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refresh missing = %v, want ErrNotFound", err)
	}

	// 删除：第一次成功，第二次 ErrNotFound
	if rev, err := db.DeleteRuleset(ctx, r1.ID); err != nil || rev != 5 {
		t.Fatalf("delete: %v rev %d", err, rev)
	}
	if _, err := db.DeleteRuleset(ctx, r1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v, want ErrNotFound", err)
	}

	// 草稿：5 次变更（create、create、update、refresh-update、delete），resource 是 ruleset
	rev, err := db.DraftRevision(ctx)
	if err != nil || rev != 5 {
		t.Fatalf("revision = %d, %v", rev, err)
	}
	changes, err := db.DraftChanges(ctx)
	if err != nil || len(changes) != 5 {
		t.Fatalf("changes = %v, %v", changes, err)
	}
	for i, c := range changes {
		if c.Resource != "ruleset" || c.Summary == "" {
			t.Fatalf("change %d = %+v", i, c)
		}
	}
	if changes[3].Action != "update" || changes[4].Action != "delete" {
		t.Fatalf("actions = %+v", changes)
	}
}

// 失败的写入（tag 冲突）不推进草稿版本。
func TestRulesetConflictLeavesDraftUntouched(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if _, _, err := db.CreateRuleset(ctx, sampleRuleset()); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, _, err := db.CreateRuleset(ctx, sampleRuleset()); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup = %v", err)
	}
	rev, _ := db.DraftRevision(ctx)
	changes, _ := db.DraftChanges(ctx)
	if rev != 1 || len(changes) != 1 {
		t.Fatalf("rev = %d changes = %d, want 1/1", rev, len(changes))
	}
}

func TestRulesetUsage(t *testing.T) {
	testRulesetUsage(t, openTestDB(t))
}

func testRulesetUsage(t *testing.T, db *DB) {
	ctx := t.Context()
	insertRule := func(id, kind, matchValues, conditions string) {
		t.Helper()
		mustExec(t, db,
			`INSERT INTO rules (id, position, type, match_values, conditions, outbound, created_at, updated_at)
			 VALUES (?, 1, ?, ?, ?, 'direct', 1, 1)`, id, kind, matchValues, conditions)
	}
	insertRule("usage1", "rule_set", `["usage-cn"]`, `[]`)
	insertRule("usage2", "logical", `[]`, `[{"type":"rule_set","values":["usage-cn","usage-ip"]},{"type":"rule_set","values":["usage-cn"]},{"type":"domain","values":["usage-cn"]}]`)
	insertRule("usage3", "domain", `["usage-cn"]`, `[]`)
	insertRule("usage4", "rule_set", `["usage-cn-extra"]`, `[]`)
	mustExec(t, db, `INSERT INTO dns_rules (id, position, match_type, match_values, server, created_at, updated_at)
		VALUES ('usage-dns', 1, 'rule_set', '["usage-cn"]', 'dns', 1, 1)`)
	counts, err := db.RulesetUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts["usage-cn"] != 3 || counts["usage-ip"] != 1 || counts["usage-cn-extra"] != 1 {
		t.Fatalf("unexpected usage counts: %v", counts)
	}
}

func TestSettingsSaveAndGet(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	if _, err := db.GetSettings(ctx, "general"); !errors.Is(err, ErrSettingsMissing) {
		t.Fatalf("missing key = %v, want ErrSettingsMissing", err)
	}
	doc := []byte(`{"mode":"rule","mixedPort":7890}`)
	_, rev1, err := db.UpdateSettings(ctx, "general", []byte(`{}`), "更新常规设置", func([]byte) ([]byte, error) {
		return doc, nil
	})
	if err != nil || rev1 != 1 {
		t.Fatalf("save: rev %d, %v", rev1, err)
	}
	got, err := db.GetSettings(ctx, "general")
	if err != nil || string(got) != string(doc) {
		t.Fatalf("get = %s, %v", got, err)
	}
	// 覆盖写同一个 key，草稿继续推进
	doc2 := []byte(`{"mode":"global","mixedPort":7890}`)
	_, rev2, err := db.UpdateSettings(ctx, "general", []byte(`{}`), "更新常规设置", func([]byte) ([]byte, error) {
		return doc2, nil
	})
	if err != nil || rev2 != 2 {
		t.Fatalf("save #2: rev %d, %v", rev2, err)
	}
	got, _ = db.GetSettings(ctx, "general")
	if string(got) != string(doc2) {
		t.Fatalf("after overwrite = %s", got)
	}
	changes, _ := db.DraftChanges(ctx)
	if len(changes) != 2 || changes[0].Resource != "settings" || changes[0].ResourceID != "general" {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestSettingsConcurrentUpdates(t *testing.T) {
	testSettingsConcurrentUpdates(t, openTestDB(t))
}

func testSettingsConcurrentUpdates(t *testing.T, db *DB) {
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan error, 2)
	for key, value := range map[string]int{"mixedPort": 8900, "delayTimeoutMs": 6000} {
		go func() {
			<-start
			_, _, err := db.UpdateSettings(ctx, "concurrent-general", []byte(`{}`), "更新常规设置", func(current []byte) ([]byte, error) {
				var fields map[string]int
				if err := json.Unmarshal(current, &fields); err != nil {
					return nil, err
				}
				fields[key] = value
				return json.Marshal(fields)
			})
			results <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	saved, err := db.GetSettings(ctx, "concurrent-general")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]int
	if err := json.Unmarshal(saved, &fields); err != nil || fields["mixedPort"] != 8900 || fields["delayTimeoutMs"] != 6000 {
		t.Fatalf("concurrent fields not both persisted: %s, %v", saved, err)
	}
}
