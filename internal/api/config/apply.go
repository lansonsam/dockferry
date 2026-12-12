package config

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/store"
)

// 应用流水线（docs/backend-design.md §5）：串行执行（模块内互斥锁）：
// 锁定草稿修订 → 生成候选 → 记录应用任务 → sing-box check → 原子替换活跃配置 →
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
	checkOut, valid := m.validateConfig(ctx, compact)
	if !valid {
		finishJob("failed", firstLine(checkOut), sql.NullInt64{})
		return fail("sing-box check 校验未通过：\n" + checkOut)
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
	revID, changes, err := commitRevision(ctx, db, compact, draftRev, snapshot, reason, checkOut)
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
