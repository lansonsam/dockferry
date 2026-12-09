package config

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// 应用流水线（docs/backend-design.md §5）：串行执行（模块内互斥锁）：
// 锁定草稿修订 → 生成候选 → sing-box check → 记录应用任务 → 原子替换活跃配置 →
// 重启内核并确认可用 → 提交 config_revisions 并清除草稿。
// 校验或重载失败保留草稿；重载失败、或重载后提交修订失败（含并发草稿写入），都用旧配置回滚并验证，
// 回滚也失败标记 degraded。
// 数据库和系统操作不是一个原子事务：服务重启后按未结束任务核对活跃版本（见 recover.go）。

// applyResult 是 /config/apply 的响应（对齐 web/schemas/system.ts applyResultSchema）。
type applyResult struct {
	OK         bool    `json:"ok"`
	SnapshotID *string `json:"snapshotId"`
	Check      struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	} `json:"check"`
	DurationMs int64 `json:"durationMs"`
}

func newApplyResult() applyResult {
	r := applyResult{}
	r.Check.Output = ""
	return r
}

// Apply 执行完整流水线（串行）。返回结果总是 200 级响应（业务失败在 ok/check 里表达）；
// err 非空表示系统级错误（数据库不可用等），由调用方映射成 5xx。
func (m *Module) Apply(ctx context.Context, reason string) (applyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.database.Conn(ctx)
	if err != nil {
		return newApplyResult(), err
	}
	return m.applyLocked(ctx, db, reason, nil)
}

// applyLocked 是流水线本体，调用方必须持有 m.mu。
func (m *Module) applyLocked(ctx context.Context, db *store.DB, reason string, snapshot map[string]any) (applyResult, error) {
	res := newApplyResult()
	start := time.Now()

	m.recoverOnce(ctx, db)

	fail := func(output string) (applyResult, error) {
		res.DurationMs = time.Since(start).Milliseconds()
		res.Check.Output = output
		m.publish(eventbus.ConfigApplyFailed, map[string]any{"error": firstLine(output)})
		return res, nil
	}

	// 1. 锁定草稿修订并生成候选（同一个一致性快照事务）。
	compact, draftRev, genErrs, err := m.generateCandidate(ctx, db, snapshot)
	if err != nil {
		return res, fmt.Errorf("读取草稿: %w", err)
	}
	if len(genErrs) > 0 {
		return fail("生成配置失败：\n" + joinLines(genErrs))
	}

	// 草稿基线：最近一次应用的 revision（apply_jobs.from_revision）。
	baseRev, err := baseRevision(ctx, db)
	if err != nil {
		return res, fmt.Errorf("读取草稿基线: %w", err)
	}

	// 2. 记录应用任务。
	jobID, err := insertJob(ctx, db, draftRev, baseRev)
	if err != nil {
		return res, fmt.Errorf("记录应用任务: %w", err)
	}
	finishJob := func(status, errText string, toRev sql.NullInt64) {
		if err := setJobStatus(ctx, db, jobID, status, errText, toRev, true); err != nil {
			m.logf("config", "更新应用任务 #%d 状态失败: %v", jobID, err)
		}
	}
	if err := setJobStatus(ctx, db, jobID, "checking", "", baseRev, false); err != nil {
		m.logf("config", "更新应用任务 #%d 状态失败: %v", jobID, err)
	}

	// 3. sing-box check。内核不可用 / 校验失败都保留草稿。
	checkOut, checkErr := m.kernel.Check(ctx, compact)
	if checkErr != nil {
		var text string
		switch {
		case errors.Is(checkErr, errKernelUnavailable) || errors.Is(checkErr, singbox.ErrUnavailable):
			text = unavailableMessage
		case checkOut != "":
			text = checkOut
		default:
			text = checkErr.Error()
		}
		finishJob("failed", firstLine(text), sql.NullInt64{})
		return fail("sing-box check 校验未通过：\n" + text)
	}

	// 4. 替换活跃配置并重启内核。
	if err := setJobStatus(ctx, db, jobID, "swapping", "", baseRev, false); err != nil {
		m.logf("config", "更新应用任务 #%d 状态失败: %v", jobID, err)
	}
	oldConfig, err := m.kernel.ActiveConfig(ctx)
	if err != nil {
		m.logf("config", "读取旧配置失败（回滚将不可用）: %v", err)
	}
	// 重载前再核对一次草稿修订：check 期间若有新草稿写入，直接放弃，不碰内核。
	// 这只缩小窗口；重载与提交之间的并发写入由 5c 的回滚兜底。
	if curRev, err := currentDraftRevision(ctx, db); err != nil {
		finishJob("failed", "读取草稿修订失败: "+firstLine(err.Error()), sql.NullInt64{})
		return res, fmt.Errorf("读取草稿修订: %w", err)
	} else if curRev != draftRev {
		finishJob("failed", "应用期间草稿被修改，未重载内核", sql.NullInt64{})
		return fail("应用期间草稿被修改，内核未改动；请重新检查待应用列表后再试")
	}
	if err := setJobStatus(ctx, db, jobID, "reloading", "", baseRev, false); err != nil {
		m.logf("config", "更新应用任务 #%d 状态失败: %v", jobID, err)
	}
	applyErr := m.kernel.Apply(ctx, compact)
	if applyErr != nil {
		// 5a. 重载失败：用旧配置回滚并验证内核恢复。
		summary := firstLine(applyErr.Error())
		note, ok := m.rollback(ctx, oldConfig, "重载失败")
		if ok {
			finishJob("failed", "重载失败已回滚: "+summary, sql.NullInt64{})
			return fail("内核加载新配置失败，已回滚到上一版本：\n" + applyErr.Error())
		}
		finishJob("degraded", note+": "+summary, sql.NullInt64{})
		return fail("内核加载新配置失败，且无法恢复旧配置（系统处于降级状态，请检查内核）：\n" + applyErr.Error())
	}

	// 5b. 成功：提交 config_revisions 并清除草稿（同一事务）。
	sum := sha256.Sum256(compact)
	var revID, changes int64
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
	if err != nil {
		// 5c. 内核已在跑新配置但修订没落库：回滚内核，让“活跃配置 == 最新修订”继续成立，
		// 否则 pending 的基线和重启恢复核对都会失真。回滚失败才标 degraded。
		reason := "提交修订失败"
		if errors.Is(err, errDraftConflict) {
			reason = "应用期间草稿被修改"
		}
		note, ok := m.rollback(ctx, oldConfig, reason)
		if ok {
			finishJob("failed", reason+"，内核已回滚: "+firstLine(err.Error()), sql.NullInt64{})
		} else {
			finishJob("degraded", note+": "+firstLine(err.Error()), sql.NullInt64{})
		}
		switch {
		case ok && errors.Is(err, errDraftConflict):
			return fail("应用期间草稿被修改，结果未提交，内核已回滚到上一版本；请重新检查待应用列表后再试")
		case ok:
			m.publish(eventbus.ConfigApplyFailed, map[string]any{"error": "提交修订失败，内核已回滚"})
			return res, fmt.Errorf("提交配置修订（内核已回滚）: %w", err)
		case errors.Is(err, errDraftConflict):
			return fail("应用期间草稿被修改，结果未提交，且无法恢复旧配置（系统处于降级状态，请检查内核）")
		default:
			m.publish(eventbus.ConfigApplyFailed, map[string]any{"error": "提交修订失败且无法回滚"})
			return res, fmt.Errorf("提交配置修订（内核无法回滚，处于降级状态）: %w", err)
		}
	}

	finishJob("succeeded", "", sql.NullInt64{Int64: revID, Valid: true})
	id := fmt.Sprintf("%d", revID)
	res.OK = true
	res.SnapshotID = &id
	res.Check.OK = true
	res.Check.Output = checkOut
	res.DurationMs = time.Since(start).Milliseconds()
	m.publish(eventbus.ConfigApplied, map[string]any{"revision": revID})
	m.logf("config", "配置已应用（修订 #%d，%d 项变更）", revID, changes)
	return res, nil
}

var errDraftConflict = errors.New("draft changed during apply")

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

// rollback 用旧配置重载内核。失败时返回写进 apply_jobs 的降级说明并记日志。
func (m *Module) rollback(ctx context.Context, oldConfig []byte, cause string) (note string, ok bool) {
	if len(oldConfig) == 0 {
		note = cause + "且无法回滚（这是首次应用，没有旧配置可回滚）"
	} else if err := m.kernel.Apply(context.WithoutCancel(ctx), oldConfig); err != nil {
		note = cause + "且无法回滚（回滚错误: " + firstLine(err.Error()) + "）"
	} else {
		return "", true
	}
	m.logf("config", "内核进入降级状态：%s", note)
	return note, false
}

func currentDraftRevision(ctx context.Context, db *store.DB) (int64, error) {
	var rev int64
	err := db.QueryRowContext(ctx, db.Rebind(`SELECT revision FROM draft_state WHERE id = 1`)).Scan(&rev)
	return rev, err
}

// baseRevision 读 draft_state.base_revision 作为本次任务的 from_revision。
func baseRevision(ctx context.Context, db *store.DB) (sql.NullInt64, error) {
	var base sql.NullInt64
	err := db.QueryRowContext(ctx, db.Rebind(
		`SELECT base_revision FROM draft_state WHERE id = 1`)).Scan(&base)
	return base, err
}

func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' {
			return s[:i]
		}
	}
	return s
}

func joinLines(lines []string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "\n"
		}
		out += "· " + l
	}
	return out
}
