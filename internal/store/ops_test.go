package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"
)

func TestAPITokensSQLite(t *testing.T) { testAPITokens(t, openTestDB(t)) }

func TestBackupRoundTripSQLite(t *testing.T) { testBackupRoundTrip(t, openTestDB(t)) }

func testAPITokens(t *testing.T, db *DB) {
	ctx := context.Background()
	id, _ := NewID()
	sum := sha256.Sum256([]byte("dft_x"))
	tok := APIToken{ID: id, Name: "脚本", Prefix: "dft_" + id[:12], SecretHash: sum[:], Scope: "read", CreatedAt: NowMillis()}
	if err := db.CreateAPIToken(ctx, tok, 0); err != nil {
		t.Fatal(err)
	}
	dup := tok
	dup.ID, _ = NewID()
	if err := db.CreateAPIToken(ctx, dup, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate prefix: %v", err)
	}
	got, err := db.APITokenByPrefix(ctx, tok.Prefix)
	if err != nil || !bytes.Equal(got.SecretHash, sum[:]) || got.LastUsed != nil || got.Scope != "read" {
		t.Fatalf("by prefix: %+v %v", got, err)
	}
	if err := db.TouchAPIToken(ctx, id, 1234); err != nil {
		t.Fatal(err)
	}
	if got, _ = db.APITokenByPrefix(ctx, tok.Prefix); got.LastUsed == nil || *got.LastUsed != 1234 {
		t.Fatalf("touch: %+v", got)
	}
	list, err := db.ListAPITokens(ctx)
	if err != nil || len(list) == 0 {
		t.Fatalf("list: %v %v", list, err)
	}
	other := tok
	other.ID, _ = NewID()
	other.Prefix = "dft_" + other.ID[:12]
	if err := db.CreateAPIToken(ctx, other, len(list)); !errors.Is(err, ErrConflict) {
		t.Fatalf("limit: %v", err)
	}
	for _, x := range []string{id} {
		if err := db.DeleteAPIToken(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DeleteAPIToken(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if _, err := db.APITokenByPrefix(ctx, tok.Prefix); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

// roundTrip 模拟 HTTP 导出再导入：JSON 序列化后用 UseNumber 解回。
func roundTrip(t *testing.T, tables map[string][]BackupRow) map[string][]BackupRow {
	t.Helper()
	raw, err := json.Marshal(tables)
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var out map[string][]BackupRow
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func testBackupRoundTrip(t *testing.T, db *DB) {
	ctx := context.Background()
	sub, _, err := db.CreateSubscription(ctx, NewSubscription{Name: "备份订阅", URL: "https://sub.example.com/t", Enabled: true, AutoUpdateHours: 12})
	if err != nil {
		t.Fatal(err)
	}
	n := sampleNode()
	n.Name = "备份节点"
	n.SubscriptionID = &sub.ID
	if _, _, err := db.CreateNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	g := sampleGroup()
	g.Tag = "备份组"
	if _, _, err := db.CreateGroup(ctx, g); err != nil {
		t.Fatal(err)
	}
	rs := sampleRuleset()
	rs.Tag = "backup-ruleset"
	created, _, err := db.CreateRuleset(ctx, rs)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE rulesets SET content = ? WHERE id = ?`, []byte{0, 1, 2, 255}, created.ID)
	if err := db.PutSettings(ctx, "access", []byte(`{"enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.PutSettings(ctx, "general", []byte(`{"mode":"rule"}`)); err != nil {
		t.Fatal(err)
	}

	before, err := db.ExportBackup(ctx, []string{"general", "dns"})
	if err != nil {
		t.Fatal(err)
	}
	if before.SchemaVersion != LatestSchema() {
		t.Fatalf("schema version %d", before.SchemaVersion)
	}
	if _, ok := before.Settings["access"]; ok {
		t.Fatal("access must not be exported unless requested")
	}
	var node BackupRow
	for _, r := range before.Tables["nodes"] {
		if r["name"] == "备份节点" {
			node = r
		}
	}
	if node == nil || node["enabled"] != true {
		t.Fatalf("node row: %v", node)
	}
	if _, ok := node["options"].(map[string]any); !ok {
		t.Fatalf("options not parsed: %T", node["options"])
	}

	// 清空后导入：资源与导入前一致，草稿版本推进。
	rev0, _ := db.DraftRevision(ctx)
	mustExec(t, db, `DELETE FROM nodes`)
	mustExec(t, db, `DELETE FROM proxy_groups`)
	mustExec(t, db, `DELETE FROM rulesets`)
	mustExec(t, db, `DELETE FROM subscriptions`)
	var prepared bool
	rev, err := db.ImportBackup(ctx, BackupImport{
		Tables: roundTrip(t, before.Tables), Settings: before.Settings, Summary: "测试导入",
		Prepare: func(existing map[string][]BackupRow) error {
			prepared = len(existing["nodes"]) == 0
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !prepared || rev != rev0+1 {
		t.Fatalf("prepared=%v rev=%d rev0=%d", prepared, rev, rev0)
	}
	after, err := db.ExportBackup(ctx, []string{"general", "dns"})
	if err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, after.Tables) != mustJSON(t, before.Tables) || mustJSON(t, after.Settings) != mustJSON(t, before.Settings) {
		t.Fatalf("round trip mismatch\nbefore %s\nafter  %s", mustJSON(t, before.Tables), mustJSON(t, after.Tables))
	}
	if raw, err := db.GetSettings(ctx, "access"); err != nil || !sameJSON(raw, `{"enabled":false}`) {
		t.Fatalf("access touched by import: %s %v", raw, err)
	}

	// 失败整体回滚：前面的行合法，后面一行有问题。
	bad := []func(map[string][]BackupRow){
		func(m map[string][]BackupRow) {
			m["nodes"] = append(m["nodes"], BackupRow{"id": "x; DROP TABLE nodes", "evil col": 1})
		},
		func(m map[string][]BackupRow) { m["nodes"][0]["enabled"] = "yes" },
		func(m map[string][]BackupRow) {
			dup := BackupRow{}
			for k, v := range m["nodes"][0] {
				dup[k] = v
			}
			dup["id"] = "dup-node"
			m["nodes"] = append(m["nodes"], dup) // 重名
		},
		func(m map[string][]BackupRow) { m["api_tokens"] = []BackupRow{} },
	}
	for i, mutate := range bad {
		tables := roundTrip(t, before.Tables)
		tables["proxy_groups"] = []BackupRow{} // 这一步若生效，组会被清空
		mutate(tables)
		_, err := db.ImportBackup(ctx, BackupImport{Tables: tables, Summary: "坏数据"})
		if _, ok := errors.AsType[*InvalidError](err); !ok {
			t.Fatalf("case %d: want InvalidError, got %v", i, err)
		}
		now, _ := db.ExportBackup(ctx, []string{"general", "dns"})
		if mustJSON(t, now.Tables) != mustJSON(t, before.Tables) {
			t.Fatalf("case %d: import not rolled back", i)
		}
		if r, _ := db.DraftRevision(ctx); r != rev {
			t.Fatalf("case %d: draft revision moved to %d", i, r)
		}
	}
}
