package config

import (
	"context"
	"fmt"

	"dockferry.local/core/internal/store"
)

// 手动应用与快照恢复均在一致的数据库视图中生成候选配置。
func (m *Module) generateCandidate(ctx context.Context, db *store.DB, snapshot map[string]any) ([]byte, int64, []string, error) {
	if snapshot == nil {
		_, compact, revision, errs, err := generateFromDB(ctx, db, m.kernelParams())
		return compact, revision, errs, err
	}
	// 在事务内读取经数据库规范化的快照数据。退出时撤销暂存，原草稿仅在应用成功后才替换。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	defer tx.Rollback()
	state, err := readDraftState(ctx, db, tx)
	if err != nil {
		return nil, 0, nil, err
	}
	if err := restoreSource(ctx, db, tx, snapshot); err != nil {
		return nil, 0, nil, fmt.Errorf("恢复快照数据: %w", err)
	}
	in, err := readInput(ctx, db, tx, m.kernelParams())
	if err != nil {
		return nil, 0, nil, err
	}
	_, compact, errs := Generate(in)
	return compact, state.Revision, errs, tx.Rollback()
}
