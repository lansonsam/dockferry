package store

import (
	"context"
	"database/sql"
	"errors"
)

// ErrOrderMismatch 表示重排请求的 ID 集合与当前记录不同。
var ErrOrderMismatch = errors.New("order ids mismatch")

const (
	groupOrderLock = 0x646f636b6701
	ruleOrderLock  = 0x646f636b7201
)

// PostgreSQL 行锁无法锁住尚未插入的记录。为增删和重排使用同一事务级锁，
// 让 position 的分配和集合校验看到其他写操作已提交的结果。
func (db *DB) lockOrderWrites(ctx context.Context, tx *sql.Tx, key int64) error {
	if db.Driver() != Postgres {
		return nil // SQLite 的 BEGIN IMMEDIATE 已串行化写事务。
	}
	_, err := tx.ExecContext(ctx, db.Rebind(`SELECT pg_advisory_xact_lock(?)`), key)
	return err
}
