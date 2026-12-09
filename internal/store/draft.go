package store

import (
	"context"
	"database/sql"
	"fmt"
)

// 草稿机制（docs/backend-design.md §5）：资源表本身就是草稿工作区。
// 每次写草稿在同一个事务里做两件事：
//  1. draft_state.revision 加一——它是唯一的并发冲突检测计数器；
//  2. draft_changes 追加一条人类可读记录——/config/pending 展示用。
// 两件事要么都发生要么都不发生，所以 revision 数和变更记录永远一致。
//
// recordDraft 必须在持有写事务时调用（SQLite 是 BEGIN IMMEDIATE，全库串行；
// PostgreSQL 靠对单行 draft_state 的 UPDATE 行锁串行化），返回新的 revision。

// DraftChange 是 /config/pending 展示的一条变更。
type DraftChange struct {
	ID         int64  `json:"id"`
	Resource   string `json:"resource"`
	ResourceID string `json:"resourceId"`
	Action     string `json:"action"` // create / update / delete / reorder
	Summary    string `json:"summary"`
	At         int64  `json:"at"` // 毫秒时间戳
}

// recordDraft 在 tx 内推进草稿版本并记录变更，返回新 revision。
func (db *DB) recordDraft(ctx context.Context, tx *sql.Tx, resource, resourceID, action, summary string) (int64, error) {
	now := NowMillis()
	var rev int64
	if err := tx.QueryRowContext(ctx, db.Rebind(
		`UPDATE draft_state SET revision = revision + 1, updated_at = ? WHERE id = 1 RETURNING revision`,
	), now).Scan(&rev); err != nil {
		return 0, fmt.Errorf("推进草稿版本: %w", err)
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES (?, ?, ?, ?, ?)`,
	), resource, resourceID, action, summary, now); err != nil {
		return 0, fmt.Errorf("记录草稿变更: %w", err)
	}
	return rev, nil
}

// DraftRevision 返回当前草稿计数；config/pending 用它做并发检测。
func (db *DB) DraftRevision(ctx context.Context) (int64, error) {
	var rev int64
	err := db.QueryRowContext(ctx, db.Rebind(`SELECT revision FROM draft_state WHERE id = 1`)).Scan(&rev)
	return rev, err
}

// DraftChanges 按时间正序返回全部未应用的变更记录。
func (db *DB) DraftChanges(ctx context.Context) ([]DraftChange, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(
		`SELECT id, resource, resource_id, action, summary, at FROM draft_changes ORDER BY id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DraftChange{}
	for rows.Next() {
		var c DraftChange
		if err := rows.Scan(&c.ID, &c.Resource, &c.ResourceID, &c.Action, &c.Summary, &c.At); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
