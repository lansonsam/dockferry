package config

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"dockferry.local/core/internal/store"
)

// 数据访问：config 模块直接读资源表（不 import 其他 api 模块——M2 并行开发期间
// 它们的仓库函数不存在，表结构在 schema.go 固定）。全部读取在同一个事务里做，
// 生成配置用的输入永远是一致性快照。

// draftState 是 draft_state 单行表的读数。
type draftState struct {
	Revision     int64
	BaseRevision sql.NullInt64
}

func readDraftState(ctx context.Context, db *store.DB, tx *sql.Tx) (draftState, error) {
	var st draftState
	err := tx.QueryRowContext(ctx, db.Rebind(
		`SELECT revision, base_revision FROM draft_state WHERE id = 1`)).Scan(&st.Revision, &st.BaseRevision)
	return st, err
}

// readInput 在 tx 里读出配置生成需要的全部输入。
func readInput(ctx context.Context, db *store.DB, tx *sql.Tx, kp kernelParams) (Input, error) {
	in := Input{ClashAPI: kp.ClashAPI, Fetch: kp.Fetch, DNSInbound: kp.DNSInbound}
	var err error
	if in.Nodes, err = scanRows(ctx, db, tx, "nodes"); err != nil {
		return in, err
	}
	if in.Groups, err = scanRows(ctx, db, tx, "proxy_groups"); err != nil {
		return in, err
	}
	if in.Rules, err = scanRows(ctx, db, tx, "rules"); err != nil {
		return in, err
	}
	if in.Rulesets, err = scanRows(ctx, db, tx, "rulesets"); err != nil {
		return in, err
	}
	if in.DNSServers, err = scanRows(ctx, db, tx, "dns_servers"); err != nil {
		return in, err
	}
	if in.DNSRules, err = scanRows(ctx, db, tx, "dns_rules"); err != nil {
		return in, err
	}
	if in.DNSRecords, err = scanRows(ctx, db, tx, "dns_records"); err != nil {
		return in, err
	}
	if in.Containers, err = scanRows(ctx, db, tx, "container_policies"); err != nil {
		return in, err
	}
	in.General = readSettings(ctx, db, tx, "general")
	in.DNSConfig = readSettings(ctx, db, tx, "dns")
	in.Override = parseOverride(readSettings(ctx, db, tx, "override"))
	return in, nil
}

func parseOverride(m map[string]any) overrideState {
	if m == nil {
		return overrideState{}
	}
	return overrideState{Enabled: boolOr(m, "enabled", false), JSON: strOr(m, "json", "")}
}

// inTx 在只读事务里执行 fn（BEGIN 默认级别，SQLite WAL / PG 快照都保证一致性）。
func inTx(ctx context.Context, db *store.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// generateFromDB 读一致性快照并生成配置；返回错误列表时 errs 非空。
func generateFromDB(ctx context.Context, db *store.DB, kp kernelParams) (pretty, compact []byte, draftRev int64, errs []string, err error) {
	err = inTx(ctx, db, func(tx *sql.Tx) error {
		st, err := readDraftState(ctx, db, tx)
		if err != nil {
			return err
		}
		draftRev = st.Revision
		in, err := readInput(ctx, db, tx, kp)
		if err != nil {
			return err
		}
		pretty, compact, errs = Generate(in)
		return nil
	})
	return pretty, compact, draftRev, errs, err
}

// appliedRevision 从草稿基线定位已应用配置，兼容 auto 标志尚未写入的旧修订。
func appliedRevision(ctx context.Context, db *store.DB) (rev revisionRow, ok bool, err error) {
	err = db.QueryRowContext(ctx, db.Rebind(
		`SELECT id, source, config, sha256, changes, reason, auto, check_output, created_at
		 FROM config_revisions WHERE id = (SELECT base_revision FROM draft_state WHERE id = 1)`)).Scan(
		&rev.ID, &rev.Source, &rev.Config, &rev.SHA256, &rev.Changes, &rev.Reason, &rev.Auto, &rev.CheckOutput, &rev.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return rev, false, nil
	}
	if err != nil {
		return rev, false, err
	}
	return rev, true, nil
}

// revisionRow 是 config_revisions 的一行。
type revisionRow struct {
	ID          int64
	Source      string
	Config      string
	SHA256      string
	Changes     int64
	Reason      string
	Auto        bool
	CheckOutput string
	CreatedAt   int64
}

// getRevision 按 id 读一条 revision。
func getRevision(ctx context.Context, db *store.DB, tx *sql.Tx, id int64) (revisionRow, error) {
	var rev revisionRow
	q := `SELECT id, source, config, sha256, changes, reason, auto, check_output, created_at FROM config_revisions WHERE id = ?`
	var row *sql.Row
	if tx != nil {
		row = tx.QueryRowContext(ctx, db.Rebind(q), id)
	} else {
		row = db.QueryRowContext(ctx, db.Rebind(q), id)
	}
	err := row.Scan(&rev.ID, &rev.Source, &rev.Config, &rev.SHA256, &rev.Changes, &rev.Reason, &rev.Auto, &rev.CheckOutput, &rev.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return rev, fmt.Errorf("配置修订 #%d 不存在", id)
	}
	return rev, err
}

// insertJob 创建一条 apply_jobs 记录，返回 id。
func insertJob(ctx context.Context, db *store.DB, draftRev int64, fromRevision sql.NullInt64) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, db.Rebind(
		`INSERT INTO apply_jobs (status, draft_revision, from_revision, started_at) VALUES ('pending', ?, ?, ?) RETURNING id`),
		draftRev, fromRevision, store.NowMillis()).Scan(&id)
	return id, err
}

// setJobStatus 推进任务状态；errorText 为空表示进行中/成功。
func setJobStatus(ctx context.Context, db *store.DB, id int64, status, errorText string, toRevision sql.NullInt64, finished bool) error {
	q := `UPDATE apply_jobs SET status = ?, error = ?, to_revision = ? WHERE id = ?`
	if finished {
		q = `UPDATE apply_jobs SET status = ?, error = ?, to_revision = ?, finished_at = ? WHERE id = ?`
		_, err := db.ExecContext(ctx, db.Rebind(q), status, errorText, toRevision, store.NowMillis(), id)
		return err
	}
	_, err := db.ExecContext(ctx, db.Rebind(q), status, errorText, toRevision, id)
	return err
}

// unfinishedJob 是重启恢复时要核对的任务。
type unfinishedJob struct {
	ID           int64
	Status       string
	ToRevision   sql.NullInt64
	FromRevision sql.NullInt64
	Error        string
}

// unfinishedJobs 返回所有未结束的应用任务（按时间正序）。
func unfinishedJobs(ctx context.Context, db *store.DB) ([]unfinishedJob, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(
		`SELECT id, status, to_revision, from_revision, error FROM apply_jobs WHERE finished_at IS NULL ORDER BY id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []unfinishedJob{}
	for rows.Next() {
		var j unfinishedJob
		if err := rows.Scan(&j.ID, &j.Status, &j.ToRevision, &j.FromRevision, &j.Error); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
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
