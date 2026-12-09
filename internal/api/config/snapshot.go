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

// 手动快照（POST /snapshots）的编排：snapshots 模块不能 import 本包，
// 由它声明同签名的窄接口、internal/app 把 *Module 注入过去。
//
// 与应用流水线的关系：手动快照只读不写内核，但必须和 apply/discard 串行
// （同一把 m.mu）——否则恢复中的资源表可能被读到一半，生成出残缺快照。

// ManualSnapshot 是创建成功的手动快照元数据（snapshotSchema 的字段来源）。
type ManualSnapshot struct {
	ID        int64
	SizeBytes int64
	Changes   int64
	CreatedAt int64
}

// CreateSnapshot 对当前草稿生成一份手动快照（auto=false 的 config_revisions 行）。
// 生成失败（引用校验）时 genErrs 非空、不落任何数据，调用方按用户输入类错误处理。
func (m *Module) CreateSnapshot(ctx context.Context, reason string) (snap ManualSnapshot, genErrs []string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.database.Conn(ctx)
	if err != nil {
		return snap, nil, err
	}
	m.recoverOnce(ctx, db)

	var compact, sourceJSON []byte
	var changes int64
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		st, err := readDraftState(ctx, db, tx)
		if err != nil {
			return err
		}
		_ = st // 手动快照不动草稿计数；一致性靠同一个事务保证
		in, err := readInput(ctx, db, tx, m.kernelParams())
		if err != nil {
			return err
		}
		_, compact, genErrs = Generate(in)
		if len(genErrs) > 0 {
			return nil // 用户输入类问题，出事务后返回，不落数据
		}
		source, err := exportSource(ctx, db, tx)
		if err != nil {
			return err
		}
		sourceJSON, err = json.Marshal(source)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, db.Rebind(`SELECT COUNT(*) FROM draft_changes`)).Scan(&changes)
	})
	if err != nil {
		return snap, nil, fmt.Errorf("读取草稿: %w", err)
	}
	if len(genErrs) > 0 {
		return snap, genErrs, nil
	}
	sum := sha256.Sum256(compact)
	now := store.NowMillis()
	err = db.QueryRowContext(ctx, db.Rebind(
		`INSERT INTO config_revisions (source, config, sha256, size_bytes, changes, reason, auto, check_output, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, '', ?) RETURNING id`),
		string(sourceJSON), string(compact), hex.EncodeToString(sum[:]), len(compact),
		changes, reason, false, now).Scan(&snap.ID)
	if err != nil {
		return snap, nil, fmt.Errorf("写入快照: %w", err)
	}
	snap.SizeBytes = int64(len(compact))
	snap.Changes = changes
	snap.CreatedAt = now
	return snap, nil, nil
}
