package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// API 令牌仓库（internal/api/tokens）。表里只有前缀和密钥哈希，明文只在创建响应里出现一次。

// APIToken 是 api_tokens 表的一行。SecretHash 只用于比较，不能输出或写日志。
type APIToken struct {
	ID         string
	Name       string
	Prefix     string
	SecretHash []byte
	Scope      string // read / write
	CreatedAt  int64
	LastUsed   *int64
}

const tokenColumns = `id, name, prefix, secret_hash, scope, created_at, last_used`

func scanToken(row interface{ Scan(...any) error }) (APIToken, error) {
	var t APIToken
	var last sql.NullInt64
	if err := row.Scan(&t.ID, &t.Name, &t.Prefix, &t.SecretHash, &t.Scope, &t.CreatedAt, &last); err != nil {
		return APIToken{}, err
	}
	if last.Valid {
		t.LastUsed = &last.Int64
	}
	return t, nil
}

// ListAPITokens 按创建时间返回全部令牌。
func (db *DB) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+tokenColumns+` FROM api_tokens ORDER BY created_at, id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CreateAPIToken 写入一条令牌；前缀重复返回 ErrConflict（调用方换前缀重试）。
// limit > 0 时在同一事务里检查数量上限，超出返回 ConflictError。
func (db *DB) CreateAPIToken(ctx context.Context, t APIToken, limit int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if limit > 0 {
		var n int
		if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COUNT(*) FROM api_tokens`)).Scan(&n); err != nil {
			return err
		}
		if n >= limit {
			return conflictf("API Token 最多 %d 个，请先吊销不用的", limit)
		}
	}
	_, err = tx.ExecContext(ctx, db.Rebind(`INSERT INTO api_tokens (`+tokenColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`),
		t.ID, t.Name, t.Prefix, t.SecretHash, t.Scope, t.CreatedAt, nil)
	if isUniqueViolation(err) {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("保存 API Token: %w", err)
	}
	return tx.Commit()
}

// APITokenByPrefix 按前缀查找令牌；不存在返回 ErrNotFound。
func (db *DB) APITokenByPrefix(ctx context.Context, prefix string) (APIToken, error) {
	t, err := scanToken(db.QueryRowContext(ctx, db.Rebind(`SELECT `+tokenColumns+` FROM api_tokens WHERE prefix = ?`), prefix))
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	return t, err
}

// DeleteAPIToken 删除令牌；不存在返回 ErrNotFound。
func (db *DB) DeleteAPIToken(ctx context.Context, id string) error {
	res, err := db.ExecContext(ctx, db.Rebind(`DELETE FROM api_tokens WHERE id = ?`), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchAPIToken 更新最近使用时间（调用方负责节流）。
func (db *DB) TouchAPIToken(ctx context.Context, id string, at int64) error {
	_, err := db.ExecContext(ctx, db.Rebind(`UPDATE api_tokens SET last_used = ? WHERE id = ?`), at, id)
	return err
}
