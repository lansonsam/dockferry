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

// 重启恢复核对（backend-design §5）：数据库和系统操作不是一个原子事务，
// 进程可能在应用流水线的任何一步被杀掉。启动后第一次拿到数据库连接时，
// 把所有未结束的任务标记收尾，并核对活跃配置文件与最新修订是否一致：
//   - 活跃配置 == 最新修订：系统其实是好的，任务按“中断时已接近完成”标记 failed（如实说明中断）。
//   - 不一致：状态未知，任务标 degraded，日志里明确提示人工检查。
// 注意：内核进程归属面板（本地模式），面板重启意味着内核也不在了——
// 不做“静默重放应用”，因为半成品任务的 check 输出和草稿基线可能已不可用；
// 用户在下一次 apply 时重新走完整流水线。核对结果只写日志，不伪造成功。

func (m *Module) recoverOnce(ctx context.Context, db *store.DB) {
	if m.recoverDone {
		return
	}
	m.recoverDone = true
	jobs, err := unfinishedJobs(ctx, db)
	if err != nil {
		m.logf("config", "重启恢复核对失败（读取应用任务）: %v", err)
		return
	}
	if len(jobs) == 0 {
		return
	}
	active, err := m.kernel.ActiveConfig(ctx)
	if err != nil {
		m.logf("config", "重启恢复核对：读取活跃配置失败: %v", err)
		active = nil
	}
	latest, hasLatest, err := appliedRevision(ctx, db)
	if err != nil {
		m.logf("config", "重启恢复核对失败（读取最新修订）: %v", err)
		return
	}
	activeHash := ""
	if len(active) > 0 {
		sum := sha256.Sum256(active)
		activeHash = hex.EncodeToString(sum[:])
	}
	consistent := hasLatest && activeHash != "" && activeHash == latest.SHA256

	for _, job := range jobs {
		var status, note string
		switch {
		case consistent:
			status = "failed"
			note = fmt.Sprintf("面板重启时任务中断于 %s 阶段；活跃配置与最新修订一致，系统未处于半应用状态", job.Status)
		default:
			status = "degraded"
			note = fmt.Sprintf("面板重启时任务中断于 %s 阶段，且活跃配置与最新修订不一致，状态未知，请人工检查内核", job.Status)
		}
		if job.Error != "" {
			note += "（中断前错误: " + firstLine(job.Error) + "）"
		}
		if err := setJobStatus(ctx, db, job.ID, status, note, job.ToRevision, true); err != nil {
			m.logf("config", "收尾应用任务 #%d 失败: %v", job.ID, err)
			continue
		}
		m.logf("config", "恢复核对：应用任务 #%d 标记为 %s", job.ID, status)
	}
	if !consistent {
		switch {
		case !hasLatest && len(active) > 0:
			m.logf("config", "恢复核对：存在活跃配置但没有任何已提交修订，可能上次提交失败；待应用列表的基准可能不准确")
		case hasLatest && len(active) == 0:
			m.logf("config", "恢复核对：缺少活跃配置文件（最近修订 #%d）；内核不会启动，重新应用即可恢复", latest.ID)
		case hasLatest:
			m.logf("config", "恢复核对：活跃配置与修订 #%d 的摘要不一致（活跃 sha256 %s）", latest.ID, shortHash(activeHash))
		}
	}
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12] + "…"
	}
	if h == "" {
		return "（无）"
	}
	return h
}

// discardDraft 把草稿丢弃：资源表恢复到 base_revision 对应的快照状态。
// 一个事务完成：恢复 + 清空变更 + 留一条审计记录 + base_revision 不动
// （它仍然指向最近应用的修订；没有基线时保持 NULL）。返回清掉的变更条数。
func discardDraft(ctx context.Context, db *store.DB) (int, error) {
	var dropped int
	err := inTx(ctx, db, func(tx *sql.Tx) error {
		st, err := readDraftState(ctx, db, tx)
		if err != nil {
			return err
		}
		var count int64
		if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COUNT(*) FROM draft_changes`)).Scan(&count); err != nil {
			return err
		}
		dropped = int(count)
		var source map[string]any
		if st.BaseRevision.Valid {
			rev, err := getRevision(ctx, db, tx, st.BaseRevision.Int64)
			if err != nil {
				// 基线修订丢了（理论上不会，revision 只增不删）：不猜状态，如实报错。
				return fmt.Errorf("草稿基线修订 #%d 损坏: %w", st.BaseRevision.Int64, err)
			}
			if err := json.Unmarshal([]byte(rev.Source), &source); err != nil {
				return fmt.Errorf("草稿基线修订 #%d 的快照数据损坏: %w", rev.ID, err)
			}
		}
		if source != nil {
			if err := restoreSource(ctx, db, tx, source); err != nil {
				return err
			}
		} else {
			// 从未应用过：清空全部资源表和三个配置型 settings 键。
			empty := map[string]any{"version": sourceVersion, "tables": map[string]any{}}
			if err := restoreSource(ctx, db, tx, empty); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(`DELETE FROM draft_changes`)); err != nil {
			return err
		}
		summary := fmt.Sprintf("丢弃了 %d 项草稿变更", dropped)
		if st.BaseRevision.Valid {
			summary = fmt.Sprintf("丢弃了 %d 项草稿变更，已恢复到修订 #%d 的状态", dropped, st.BaseRevision.Int64)
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(
			`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES ('config', '', 'update', ?, ?)`),
			summary, store.NowMillis()); err != nil {
			return err
		}
		// revision 前进一步：丢弃也是一次草稿写入，apply 的并发检测据此失效重试。
		if _, err := tx.ExecContext(ctx, db.Rebind(
			`UPDATE draft_state SET revision = revision + 1, updated_at = ? WHERE id = 1`), store.NowMillis()); err != nil {
			return err
		}
		return nil
	})
	return dropped, err
}
