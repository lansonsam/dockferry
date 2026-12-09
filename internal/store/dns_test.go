package store

import (
	"context"
	"errors"
	"testing"
)

func TestDNSStoreSQLite(t *testing.T) { testDNSStore(t, openTestDB(t)) }

// testDNSStore 覆盖 DNS 四张表的仓库行为；SQLite 和 PostgreSQL（TestPostgres）跑同一份。
func testDNSStore(t *testing.T, db *DB) {
	ctx := context.Background()
	for _, table := range []string{"dns_servers", "dns_rules", "dns_records", "dns_filters"} {
		if _, err := db.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			t.Fatal(err)
		}
	}
	rev0, _ := db.DraftRevision(ctx)

	// 上游：创建、重名冲突、并发修改、删除
	list, err := db.ListDNSServers(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("empty = %v %v", list, err)
	}
	s1, rev, err := db.CreateDNSServer(ctx, NewDNSServer{Tag: "阿里", Type: "udp", Group: "domestic", Address: "223.5.5.5", Detour: "direct", Enabled: true})
	if err != nil || s1.Position != 1 || rev != rev0+1 {
		t.Fatalf("create server = %+v rev %d err %v", s1, rev, err)
	}
	s2, _, err := db.CreateDNSServer(ctx, NewDNSServer{Tag: "CF", Type: "doh", Group: "foreign", Address: "https://1.1.1.1/dns-query", Detour: "节点选择", Enabled: true})
	if err != nil || s2.Position != 2 {
		t.Fatalf("create #2 = %+v %v", s2, err)
	}
	if _, _, err := db.CreateDNSServer(ctx, NewDNSServer{Tag: "阿里", Type: "udp", Group: "domestic", Address: "1.1.1.1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup tag = %v", err)
	}
	upd := s2.writable()
	upd.Tag = "阿里"
	if _, _, err := db.UpdateDNSServer(ctx, s2.ID, s2, upd); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename to dup = %v", err)
	}
	upd.Tag, upd.Enabled = "Cloudflare", false
	s2b, _, err := db.UpdateDNSServer(ctx, s2.ID, s2, upd)
	if err != nil || s2b.Tag != "Cloudflare" || s2b.Enabled || s2b.Position != 2 {
		t.Fatalf("update = %+v %v", s2b, err)
	}
	if _, _, err := db.UpdateDNSServer(ctx, s2.ID, s2, upd); !errors.Is(err, ErrStale) {
		t.Fatalf("stale = %v", err)
	}
	if _, err := db.DeleteDNSServer(ctx, s1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteDNSServer(ctx, s1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v", err)
	}

	// 规则：创建、更新、重排
	r1, _, err := db.CreateDNSRule(ctx, NewDNSRule{MatchType: "domain_suffix", Values: []string{"cn"}, Server: "阿里", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	r2, _, err := db.CreateDNSRule(ctx, NewDNSRule{MatchType: "source_ip_cidr", Values: []string{"172.30.0.12/32"}, Server: "Cloudflare", DisableCache: true, Enabled: true})
	if err != nil || r2.Position != 2 || !r2.DisableCache || r2.Values[0] != "172.30.0.12/32" {
		t.Fatalf("rule #2 = %+v %v", r2, err)
	}
	r1u, _, err := db.UpdateDNSRule(ctx, r1.ID, r1, NewDNSRule{MatchType: "domain", Values: []string{"a.cn", "b.cn"}, Server: "阿里", Enabled: false})
	if err != nil || len(r1u.Values) != 2 || r1u.Enabled {
		t.Fatalf("rule update = %+v %v", r1u, err)
	}
	if _, _, err := db.UpdateDNSRule(ctx, r1.ID, r1, NewDNSRule{MatchType: "domain", Values: []string{"x"}, Server: "阿里"}); !errors.Is(err, ErrStale) {
		t.Fatalf("rule stale = %v", err)
	}
	if _, err := db.ReorderDNSRules(ctx, []string{r1.ID}); !errors.Is(err, ErrOrderMismatch) {
		t.Fatalf("reorder mismatch = %v", err)
	}
	if _, err := db.ReorderDNSRules(ctx, []string{r2.ID, r1.ID}); err != nil {
		t.Fatal(err)
	}
	rules, _ := db.ListDNSRules(ctx)
	if len(rules) != 2 || rules[0].ID != r2.ID || rules[1].Position != 2 {
		t.Fatalf("reordered = %+v", rules)
	}
	if _, err := db.DeleteDNSRule(ctx, r2.ID); err != nil {
		t.Fatal(err)
	}

	// 记录：唯一约束、导入跳过重复
	rec, _, err := db.CreateDNSRecord(ctx, NewDNSRecord{Domain: "nas.lan", Type: "A", Value: "192.168.50.31", TTL: 600, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CreateDNSRecord(ctx, NewDNSRecord{Domain: "nas.lan", Type: "A", Value: "192.168.50.31", TTL: 60, Enabled: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup record = %v", err)
	}
	upr := rec.writable()
	upr.TTL = 120
	if r, _, err := db.UpdateDNSRecord(ctx, rec.ID, rec, upr); err != nil || r.TTL != 120 {
		t.Fatalf("record update = %+v %v", r, err)
	}
	before, _ := db.DraftRevision(ctx)
	added, skipped, rev, err := db.ImportDNSRecords(ctx, []NewDNSRecord{
		{Domain: "nas.lan", Type: "A", Value: "192.168.50.31", TTL: 600, Enabled: true},
		{Domain: "router.lan", Type: "A", Value: "192.168.50.1", TTL: 600, Enabled: true},
		{Domain: "router.lan", Type: "A", Value: "192.168.50.1", TTL: 600, Enabled: true},
	})
	if err != nil || added != 1 || skipped != 2 || rev != before+1 {
		t.Fatalf("import = %d/%d rev %d err %v", added, skipped, rev, err)
	}
	if a, s, rev, err := db.ImportDNSRecords(ctx, []NewDNSRecord{{Domain: "router.lan", Type: "A", Value: "192.168.50.1"}}); err != nil || a != 0 || s != 1 || rev != 0 {
		t.Fatalf("noop import = %d/%d rev %d %v", a, s, rev, err)
	}
	if _, err := db.DeleteDNSRecord(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}

	// 过滤列表：不写草稿；刷新写回、地址变更清缓存、过期写回拒绝
	revBefore, _ := db.DraftRevision(ctx)
	f, err := db.CreateDNSFilter(ctx, NewDNSFilter{Name: "AdGuard", URL: "https://example.com/a.txt", Format: "adguard", Enabled: true})
	if err != nil || f.Entries != 0 || f.LastUpdated != nil {
		t.Fatalf("filter = %+v %v", f, err)
	}
	if _, err := db.CreateDNSFilter(ctx, NewDNSFilter{Name: "x", URL: "https://example.com/a.txt", Format: "hosts"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup url = %v", err)
	}
	f2, err := db.UpdateDNSFilterRefresh(ctx, f, []byte("S ads.test\n"), 1)
	if err != nil || f2.Entries != 1 || f2.LastUpdated == nil || f2.RefreshVersion != f.RefreshVersion+1 {
		t.Fatalf("refresh = %+v %v", f2, err)
	}
	if _, err := db.UpdateDNSFilterRefresh(ctx, f, []byte("S late.test\n"), 1); !errors.Is(err, ErrStale) {
		t.Fatalf("stale refresh = %v", err)
	}
	contents, err := db.EnabledDNSFilterContents(ctx)
	if err != nil || len(contents) != 1 || string(contents[0]) != "S ads.test\n" {
		t.Fatalf("contents = %q %v", contents, err)
	}
	// 只改名字不清缓存；停用后不加载
	in := f2.writable()
	in.Name, in.Enabled = "AdGuard DNS", false
	f3, err := db.UpdateDNSFilter(ctx, f2.ID, f2, in)
	if err != nil || f3.Entries != 1 || f3.Name != "AdGuard DNS" {
		t.Fatalf("rename = %+v %v", f3, err)
	}
	if contents, _ := db.EnabledDNSFilterContents(ctx); len(contents) != 0 {
		t.Fatalf("disabled still loaded: %q", contents)
	}
	in.URL = "https://example.com/b.txt"
	f4, err := db.UpdateDNSFilter(ctx, f3.ID, f3, in)
	if err != nil || f4.Entries != 0 || f4.LastUpdated != nil || f4.RefreshVersion != f3.RefreshVersion+1 {
		t.Fatalf("url change = %+v %v", f4, err)
	}
	if _, err := db.UpdateDNSFilter(ctx, f3.ID, f3, in); !errors.Is(err, ErrStale) {
		t.Fatalf("filter stale = %v", err)
	}
	if revAfter, _ := db.DraftRevision(ctx); revAfter != revBefore {
		t.Fatalf("过滤列表不应写草稿: %d → %d", revBefore, revAfter)
	}
	if err := db.DeleteDNSFilter(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteDNSFilter(ctx, f.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice = %v", err)
	}

	// 从未应用过
	if _, err := db.AppliedSource(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("applied source = %v", err)
	}
}

func TestDNSFilterCacheUpgradeFromV4(t *testing.T) {
	dir, ctx := t.TempDir(), t.Context()
	cfg := Config{Driver: SQLite}
	func() {
		saved := migrations
		defer func() { migrations = saved }()
		migrations = saved[:4]
		db, err := open(ctx, cfg, dir, true)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mustExec(t, db, `INSERT INTO dns_filters (id, name, url, format, enabled, entries, last_updated, created_at, updated_at)
			VALUES ('legacy', 'AdGuard', 'https://example.invalid/f.txt', 'adguard', 1, 58214, 42, 1, 42)`)
	}()
	db, err := open(ctx, cfg, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f, err := db.GetDNSFilter(ctx, "legacy")
	if err != nil || f.Name != "AdGuard" || f.Entries != 0 || f.LastUpdated != nil || f.RefreshVersion != 0 {
		t.Fatalf("migrated filter = %+v, %v", f, err)
	}
}
