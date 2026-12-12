package config

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"dockferry.local/core/internal/store"
)

// commitRevision 只负责数据库事务。内核已重载，任何错误都必须交回应用流程触发回滚。
func commitRevision(ctx context.Context, db *store.DB, compact []byte, draftRev int64, snapshot map[string]any, reason, checkOut string) (revID, changes int64, err error) {
	sum := sha256.Sum256(compact)
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		// 用条件 UPDATE 锁住目标草稿修订；并发写入发生后整个提交必须回滚。
		nextRev := draftRev
		if snapshot != nil {
			nextRev++
		}
		result, err := tx.ExecContext(ctx, db.Rebind(
			`UPDATE draft_state SET revision = ? WHERE id = 1 AND revision = ?`), nextRev, draftRev)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return errDraftConflict
		}
		if snapshot != nil {
			if err := restoreSource(ctx, db, tx, snapshot); err != nil {
				return fmt.Errorf("恢复快照数据: %w", err)
			}
			changes = 1
		} else if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_changes`).Scan(&changes); err != nil {
			return fmt.Errorf("统计草稿变更: %w", err)
		}
		source, err := exportSource(ctx, db, tx)
		if err != nil {
			return err
		}
		sourceJSON, err := json.Marshal(source)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, db.Rebind(
			`INSERT INTO config_revisions (source, config, sha256, size_bytes, changes, reason, auto, check_output, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`),
			string(sourceJSON), string(compact), hex.EncodeToString(sum[:]), len(compact),
			changes, reason, true, checkOut, store.NowMillis()).Scan(&revID); err != nil {
			return fmt.Errorf("写入配置修订: %w", err)
		}
		// 清除草稿，基线指向刚提交的修订。
		if _, err := tx.ExecContext(ctx, db.Rebind(`DELETE FROM draft_changes`)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(
			`UPDATE draft_state SET base_revision = ?, updated_at = ? WHERE id = 1`), revID, store.NowMillis()); err != nil {
			return err
		}
		return nil
	})
	return revID, changes, err
}
