package store

import (
	"context"
	"fmt"
)

// TrafficDelta 是一次归档要累加到 traffic_stats 的增量：同一 (Bucket, Dimension, Key) 只累加不覆盖。
// Bucket 是整点小时的毫秒时间戳（UTC 对齐）。
type TrafficDelta struct {
	Bucket    int64
	Dimension string // container / node / outbound
	Key       string
	Up        int64
	Down      int64
}

// TrafficRow 是按小时汇总的一行历史流量。
type TrafficRow = TrafficDelta

// TrafficDimensions 是 traffic_stats.dimension 允许的取值（和表上的 CHECK 约束一致）。
var TrafficDimensions = []string{"container", "node", "outbound"}

// AddTraffic 在一个事务里把增量累加到 traffic_stats。
// ON CONFLICT ... DO UPDATE 在 SQLite（3.24+）和 PostgreSQL 写法一致。
func (db *DB) AddTraffic(ctx context.Context, rows []TrafficDelta) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, db.Rebind(`INSERT INTO traffic_stats (bucket, dimension, key, up, down) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (bucket, dimension, key) DO UPDATE SET up = traffic_stats.up + excluded.up, down = traffic_stats.down + excluded.down`))
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if r.Up < 0 || r.Down < 0 {
			return fmt.Errorf("流量增量不能为负: %+v", r)
		}
		if _, err := stmt.ExecContext(ctx, r.Bucket, r.Dimension, r.Key, r.Up, r.Down); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TrafficHistory 读取某个维度在 [from, to) 内的小时汇总，按 bucket、key 排序。
func (db *DB) TrafficHistory(ctx context.Context, dimension string, from, to int64) ([]TrafficRow, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT bucket, key, up, down FROM traffic_stats
		WHERE dimension = ? AND bucket >= ? AND bucket < ? ORDER BY bucket, key`), dimension, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrafficRow{}
	for rows.Next() {
		r := TrafficRow{Dimension: dimension}
		if err := rows.Scan(&r.Bucket, &r.Key, &r.Up, &r.Down); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneTraffic 删除 bucket 早于 before（毫秒）的历史，返回删除行数。
func (db *DB) PruneTraffic(ctx context.Context, before int64) (int64, error) {
	res, err := db.ExecContext(ctx, db.Rebind(`DELETE FROM traffic_stats WHERE bucket < ?`), before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
