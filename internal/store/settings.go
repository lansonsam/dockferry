package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// 设置仓库（internal/api/settings 等）：settings 表每个 key 一行 JSON 文档，
// 常规设置在 key=general。store 不理解文档内容——形状由 API 模块按前端合同校验。
//
// 草稿语义：写 settings 走 recordDraft（resource=settings），与其他资源一致。

// ErrSettingsMissing：key 还没有任何行（从未保存过）。
var ErrSettingsMissing = errors.New("settings key not present")

// GetSettings 读取某个 key 的 JSON 文档；没有该行返回 ErrSettingsMissing。
func (db *DB) GetSettings(ctx context.Context, key string) ([]byte, error) {
	var value string
	err := db.QueryRowContext(ctx, db.Rebind(`SELECT value FROM settings WHERE key = ?`), key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSettingsMissing
	}
	if err != nil {
		return nil, err
	}
	return []byte(value), nil
}

// UpdateSettings 锁定设置行后合并和校验，并在同一事务中写入草稿。
func (db *DB) UpdateSettings(ctx context.Context, key string, defaults []byte, summary string, merge func([]byte) ([]byte, error)) ([]byte, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	// 首次写入也先建立共享的锁定点，避免两个请求各自基于默认值写回。
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING`), key, string(defaults), now); err != nil {
		return nil, 0, err
	}
	query := `SELECT value FROM settings WHERE key = ?`
	if db.Driver() == Postgres {
		query += ` FOR UPDATE`
	}
	var current string
	if err := tx.QueryRowContext(ctx, db.Rebind(query), key).Scan(&current); err != nil {
		return nil, 0, err
	}
	value, err := merge([]byte(current))
	if err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE settings SET value = ?, updated_at = ? WHERE key = ?`), string(value), now, key); err != nil {
		return nil, 0, fmt.Errorf("保存设置: %w", err)
	}
	rev, err := db.recordDraft(ctx, tx, "settings", key, "update", summary)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	return value, rev, nil
}

// PutSettings 直接写入运维设置（如 access），不进草稿：这类设置不参与 sing-box 配置生成，
// 保存即生效，也不会被丢弃草稿或快照恢复覆盖。草稿类 key 必须走 UpdateSettings。
func (db *DB) PutSettings(ctx context.Context, key string, value []byte) error {
	_, err := db.ExecContext(ctx, db.Rebind(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`),
		key, string(value), NowMillis())
	if err != nil {
		return fmt.Errorf("保存设置: %w", err)
	}
	return nil
}
