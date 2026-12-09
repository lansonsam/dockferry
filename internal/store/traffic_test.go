package store

import (
	"context"
	"testing"
)

func TestTrafficUpsertSQLite(t *testing.T) { testTrafficUpsert(t, openTestDB(t)) }

// testTrafficUpsert 覆盖累加、范围查询和保留清理；SQLite 与 PostgreSQL 共用。
func testTrafficUpsert(t *testing.T, db *DB) {
	ctx := context.Background()
	const h = int64(3600_000)
	base := int64(1_700_000_000_000) / h * h
	if _, err := db.ExecContext(ctx, `DELETE FROM traffic_stats`); err != nil {
		t.Fatal(err)
	}
	first := []TrafficDelta{
		{Bucket: base, Dimension: "container", Key: "jellyfin", Up: 10, Down: 100},
		{Bucket: base, Dimension: "node", Key: "香港 01", Up: 10, Down: 100},
		{Bucket: base - 400*24*h, Dimension: "container", Key: "old", Up: 1, Down: 1},
	}
	if err := db.AddTraffic(ctx, first); err != nil {
		t.Fatal(err)
	}
	// 同一 (bucket, dimension, key) 再写一次：累加，不覆盖。
	if err := db.AddTraffic(ctx, []TrafficDelta{
		{Bucket: base, Dimension: "container", Key: "jellyfin", Up: 5, Down: 50},
		{Bucket: base + h, Dimension: "container", Key: "jellyfin", Up: 1, Down: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTraffic(ctx, []TrafficDelta{{Bucket: base, Dimension: "container", Key: "x", Up: -1}}); err == nil {
		t.Fatal("负增量应被拒绝")
	}
	rows, err := db.TrafficHistory(ctx, "container", base, base+2*h)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Key != "jellyfin" || rows[0].Up != 15 || rows[0].Down != 150 || rows[1].Bucket != base+h {
		t.Fatalf("rows = %+v", rows)
	}
	empty, err := db.TrafficHistory(ctx, "outbound", base, base+h)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty = %#v, %v（应为非 nil 空切片）", empty, err)
	}
	n, err := db.PruneTraffic(ctx, base-24*h)
	if err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
}
