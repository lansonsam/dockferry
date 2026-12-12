package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// 规则集仓库（internal/api/rulesets）。表结构见 schema.go 的 rulesets 表。
//
// tag 要求唯一（应用级，同一事务内检查）：它会变成 sing-box 规则集引用的 tag。
// builtin 标志目前恒为 false（内置规则集是后续版本的事），列保留是为了合同字段。
// entries / last_updated 由刷新流程写，CRUD 输入不涉及。

// Ruleset 是 rulesets 表的一行。
type Ruleset struct {
	ID                  string
	Tag                 string
	URL                 string
	Format              string // source / binary
	UpdateIntervalHours int
	Detour              string
	Builtin             bool
	Entries             int
	LastUpdated         *int64 // nil = 从未成功刷新
	CreatedAt           int64
	UpdatedAt           int64
	RefreshVersion      int64 // 拉取配置或缓存更新后递增，旧下载结果不得写回
}

// sameWritableFields 比较并发编辑时用户可写的字段；
// entries/last_updated 由刷新写，不算用户冲突。
func (rs Ruleset) sameWritableFields(o Ruleset) bool {
	return rs.Tag == o.Tag && rs.URL == o.URL && rs.Format == o.Format &&
		rs.UpdateIntervalHours == o.UpdateIntervalHours && rs.Detour == o.Detour
}

// NewRuleset 是创建/整体替换时的写入字段；ID、时间戳、entries 由仓库/刷新维护。
type NewRuleset struct {
	Tag                 string
	URL                 string
	Format              string
	UpdateIntervalHours int
	Detour              string
}

const rulesetColumns = `id, tag, url, format, update_interval_hours, detour, builtin, entries, last_updated, created_at, updated_at, refresh_version`

func scanRuleset(row interface{ Scan(...any) error }) (Ruleset, error) {
	var rs Ruleset
	var lastUpdated sql.NullInt64
	err := row.Scan(&rs.ID, &rs.Tag, &rs.URL, &rs.Format, &rs.UpdateIntervalHours, &rs.Detour,
		&rs.Builtin, &rs.Entries, &lastUpdated, &rs.CreatedAt, &rs.UpdatedAt, &rs.RefreshVersion)
	if err != nil {
		return Ruleset{}, err
	}
	if lastUpdated.Valid {
		rs.LastUpdated = &lastUpdated.Int64
	}
	return rs, nil
}

// ListRulesets 返回全部规则集（按 tag 排序，输出稳定）；空表返回空切片。
func (db *DB) ListRulesets(ctx context.Context) ([]Ruleset, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+rulesetColumns+` FROM rulesets ORDER BY tag`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ruleset{}
	for rows.Next() {
		rs, err := scanRuleset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rs)
	}
	return out, rows.Err()
}

// GetRuleset 按 ID 读单个规则集；不存在返回 ErrNotFound。
func (db *DB) GetRuleset(ctx context.Context, id string) (Ruleset, error) {
	rs, err := scanRuleset(db.QueryRowContext(ctx, db.Rebind(`SELECT `+rulesetColumns+` FROM rulesets WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Ruleset{}, ErrNotFound
	}
	return rs, err
}

// RulesetUsage 按规则计数。逻辑规则重复引用同一标签只计一次。
func (db *DB) RulesetUsage(ctx context.Context) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`
		SELECT type, match_values, conditions FROM rules WHERE type IN (?, ?)
		UNION ALL
		SELECT match_type, match_values, NULL FROM dns_rules WHERE match_type = ?`),
		"rule_set", "logical", "rule_set")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var kind, values string
		var conditions sql.NullString
		if err := rows.Scan(&kind, &values, &conditions); err != nil {
			return nil, err
		}
		seen := make(map[string]bool)
		if kind == "logical" {
			var list []struct {
				Type   string   `json:"type"`
				Values []string `json:"values"`
			}
			if err := json.Unmarshal([]byte(conditions.String), &list); err != nil {
				return nil, err
			}
			for _, condition := range list {
				if condition.Type == "rule_set" {
					for _, tag := range condition.Values {
						seen[tag] = true
					}
				}
			}
		} else {
			var tags []string
			if err := json.Unmarshal([]byte(values), &tags); err != nil {
				return nil, err
			}
			for _, tag := range tags {
				seen[tag] = true
			}
		}
		for tag := range seen {
			counts[tag]++
		}
	}
	return counts, rows.Err()
}

func (db *DB) checkDuplicateRulesetTag(ctx context.Context, tx *sql.Tx, tag, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(
		`SELECT id FROM rulesets WHERE tag = ? AND id <> ?`), tag, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return conflictf("已存在同标签规则集「%s」", tag)
	}
}

func (db *DB) duplicateRulesetTagError(err error, tag string) error {
	if !isUniqueViolation(err) {
		return err
	}
	return conflictf("已存在同标签规则集「%s」", tag)
}

func scanRulesetTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (Ruleset, error) {
	return scanRuleset(tx.QueryRowContext(ctx, query, args...))
}

// CreateRuleset 插入规则集并在同一事务里记录草稿；builtin 一律 false，entries 从 0 开始。
func (db *DB) CreateRuleset(ctx context.Context, in NewRuleset) (Ruleset, int64, error) {
	id, err := NewID()
	if err != nil {
		return Ruleset{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Ruleset{}, 0, err
	}
	defer tx.Rollback()
	if err := db.checkDuplicateRulesetTag(ctx, tx, in.Tag, ""); err != nil {
		return Ruleset{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO rulesets (id, tag, url, format, update_interval_hours, detour, builtin, entries, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, FALSE, 0, ?, ?)`),
		id, in.Tag, in.URL, in.Format, in.UpdateIntervalHours, in.Detour, now, now); err != nil {
		return Ruleset{}, 0, db.duplicateRulesetTagError(err, in.Tag)
	}
	rev, err := db.recordDraft(ctx, tx, "ruleset", id, "create", fmt.Sprintf("新增规则集「%s」", in.Tag))
	if err != nil {
		return Ruleset{}, 0, err
	}
	rs, err := scanRulesetTx(ctx, tx, db.Rebind(`SELECT `+rulesetColumns+` FROM rulesets WHERE id = ?`), id)
	if err != nil {
		return Ruleset{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Ruleset{}, 0, err
	}
	return rs, rev, nil
}

// UpdateRuleset 整体替换可写字段。下载参数变化时旧缓存失效。
// expect 语义同 UpdateNode：可写字段已被别人改动就返回 ErrStale。
func (db *DB) UpdateRuleset(ctx context.Context, id string, expect Ruleset, in NewRuleset) (Ruleset, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Ruleset{}, 0, err
	}
	defer tx.Rollback()
	query := `SELECT ` + rulesetColumns + ` FROM rulesets WHERE id = ?`
	// SQLite 的 BEGIN IMMEDIATE 已持有写锁。PostgreSQL 必须锁住该行直到复核和更新完成。
	if db.Driver() == Postgres {
		query += ` FOR UPDATE`
	}
	cur, err := scanRulesetTx(ctx, tx, db.Rebind(query), id)
	if errors.Is(err, sql.ErrNoRows) {
		return Ruleset{}, 0, ErrNotFound
	}
	if err != nil {
		return Ruleset{}, 0, err
	}
	if !cur.sameWritableFields(expect) {
		return Ruleset{}, 0, ErrStale
	}
	if err := db.checkDuplicateRulesetTag(ctx, tx, in.Tag, id); err != nil {
		return Ruleset{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`UPDATE rulesets SET tag = ?, url = ?, format = ?, update_interval_hours = ?, detour = ?, updated_at = ?
		 WHERE id = ?`),
		in.Tag, in.URL, in.Format, in.UpdateIntervalHours, in.Detour, now, id); err != nil {
		return Ruleset{}, 0, db.duplicateRulesetTagError(err, in.Tag)
	}
	if cur.URL != in.URL || cur.Format != in.Format || cur.Detour != in.Detour {
		if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE rulesets SET content = NULL, entries = 0, last_updated = NULL,
			refresh_version = refresh_version + 1 WHERE id = ?`), id); err != nil {
			return Ruleset{}, 0, err
		}
	}
	rev, err := db.recordDraft(ctx, tx, "ruleset", id, "update", fmt.Sprintf("修改规则集「%s」", in.Tag))
	if err != nil {
		return Ruleset{}, 0, err
	}
	rs, err := scanRulesetTx(ctx, tx, db.Rebind(`SELECT `+rulesetColumns+` FROM rulesets WHERE id = ?`), id)
	if err != nil {
		return Ruleset{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Ruleset{}, 0, err
	}
	return rs, rev, nil
}

// DeleteRuleset 删除规则集并记录草稿变更；不存在返回 ErrNotFound。
func (db *DB) DeleteRuleset(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var tag string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM rulesets WHERE id = ? RETURNING tag`), id).Scan(&tag)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "ruleset", id, "delete", fmt.Sprintf("删除规则集「%s」", tag))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// RulesetContentSizes 返回每条规则集的缓存内容字节数（未缓存为 0），
// 供 /core 的 geo 状态展示。字节数函数因方言而异：SQLite 的 length() 对 BLOB 返回字节数，
// PostgreSQL 的 length() 不接受 bytea，必须用 octet_length()。
func (db *DB) RulesetContentSizes(ctx context.Context) (map[string]int64, error) {
	sizeExpr := "LENGTH(content)"
	if db.Driver() == Postgres {
		sizeExpr = "octet_length(content)"
	}
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT id, COALESCE(`+sizeExpr+`, 0) FROM rulesets`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var size int64
		if err := rows.Scan(&id, &size); err != nil {
			return nil, err
		}
		out[id] = size
	}
	return out, rows.Err()
}

// RulesetCache 是一条规则集的缓存内容快照，供 /rules/test 本地展开。
type RulesetCache struct {
	Content        []byte
	RefreshVersion int64
}

// RulesetContentsByTags 按 tag 批量读取规则集的缓存内容；只返回有内容的行
// （未缓存或不存在规则的 tag 不在结果里，调用方按无法展开处理）。
func (db *DB) RulesetContentsByTags(ctx context.Context, tags []string) (map[string]RulesetCache, error) {
	out := map[string]RulesetCache{}
	if len(tags) == 0 {
		return out, nil
	}
	// 占位符按个数展开；tag 数量很少（geo 两三个加用户自定义），一条 IN 查询足够。
	marks := "?"
	for range tags[1:] {
		marks += ",?"
	}
	args := make([]any, len(tags))
	for i, tag := range tags {
		args[i] = tag
	}
	rows, err := db.QueryContext(ctx, db.Rebind(
		`SELECT tag, content, refresh_version FROM rulesets WHERE tag IN (`+marks+`) AND content IS NOT NULL`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		var cache RulesetCache
		if err := rows.Scan(&tag, &cache.Content, &cache.RefreshVersion); err != nil {
			return nil, err
		}
		out[tag] = cache
	}
	return out, rows.Err()
}

// UpdateRulesetRefresh 原子保存校验后的内容、刷新元数据和草稿记录。
func (db *DB) UpdateRulesetRefresh(ctx context.Context, expected Ruleset, content []byte, entries int) (Ruleset, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Ruleset{}, 0, err
	}
	defer tx.Rollback()
	rs, err := scanRulesetTx(ctx, tx, db.Rebind(`
		UPDATE rulesets SET content = ?, entries = ?, last_updated = ?, updated_at = ?, refresh_version = refresh_version + 1
		WHERE id = ? AND refresh_version = ? RETURNING `+rulesetColumns),
		content, entries, now, now, expected.ID, expected.RefreshVersion)
	if errors.Is(err, sql.ErrNoRows) {
		var currentVersion int64
		err = tx.QueryRowContext(ctx, db.Rebind(`SELECT refresh_version FROM rulesets WHERE id = ?`), expected.ID).Scan(&currentVersion)
		if errors.Is(err, sql.ErrNoRows) {
			return Ruleset{}, 0, ErrNotFound
		}
		if err != nil {
			return Ruleset{}, 0, err
		}
		return Ruleset{}, 0, ErrStale
	}
	if err != nil {
		return Ruleset{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "ruleset", rs.ID, "update", fmt.Sprintf("缓存规则集「%s」（%d 条）", rs.Tag, entries))
	if err != nil {
		return Ruleset{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Ruleset{}, 0, err
	}
	return rs, rev, nil
}
