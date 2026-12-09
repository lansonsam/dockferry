package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 路由规则仓库（internal/api/rules）。表结构见 schema.go 的 rules 表。
//
// 命中数是运行时统计，不入库；API 响应里固定 0。规则没有唯一性要求（内容可以重复），
// 顺序就是生效顺序，position 紧凑化只由重排接口做。

// Rule 是 rules 表的一行。Values / LogicalMode / Conditions 的含义按 Type：
// logical 类型用 logical_mode + conditions，其余类型用 values（values 至少一个由 API 层保证）。
type Rule struct {
	ID          string
	Position    int
	Type        string
	Values      []string
	LogicalMode string
	Conditions  []RuleCondition
	Invert      bool
	Outbound    string
	Note        string
	Enabled     bool
	CreatedAt   int64
	UpdatedAt   int64
}

// RuleCondition 是 logical 规则的一个条件（web/schemas/rule.ts conditionSchema）。
type RuleCondition struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
}

func (r Rule) sameWritableFields(o Rule) bool {
	return r.Type == o.Type && strings.Join(r.Values, "\x00") == strings.Join(o.Values, "\x00") &&
		r.LogicalMode == o.LogicalMode && equalConditions(r.Conditions, o.Conditions) &&
		r.Invert == o.Invert && r.Outbound == o.Outbound && r.Note == o.Note && r.Enabled == o.Enabled
}

func equalConditions(a, b []RuleCondition) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || strings.Join(a[i].Values, "\x00") != strings.Join(b[i].Values, "\x00") {
			return false
		}
	}
	return true
}

// NewRule 是创建/整体替换时的写入字段；ID、Position、时间戳由仓库生成。
type NewRule struct {
	Type        string
	Values      []string
	LogicalMode string
	Conditions  []RuleCondition
	Invert      bool
	Outbound    string
	Note        string
	Enabled     bool
}

const ruleColumns = `id, position, type, match_values, logical_mode, conditions, invert, outbound, note, enabled, created_at, updated_at`

func scanRule(row interface{ Scan(...any) error }) (Rule, error) {
	var r Rule
	var values, conditions string
	err := row.Scan(&r.ID, &r.Position, &r.Type, &values, &r.LogicalMode, &conditions,
		&r.Invert, &r.Outbound, &r.Note, &r.Enabled, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return Rule{}, err
	}
	r.Values = []string{}
	if err := json.Unmarshal([]byte(values), &r.Values); err != nil {
		return Rule{}, fmt.Errorf("rules.match_values 损坏: %w", err)
	}
	r.Conditions = []RuleCondition{}
	if err := json.Unmarshal([]byte(conditions), &r.Conditions); err != nil {
		return Rule{}, fmt.Errorf("rules.conditions 损坏: %w", err)
	}
	// 条件里的 values 也不能是 null，否则响应合同被破坏
	for i := range r.Conditions {
		if r.Conditions[i].Values == nil {
			r.Conditions[i].Values = []string{}
		}
	}
	return r, nil
}

func valuesJSON(values []string) string {
	if values == nil {
		values = []string{}
	}
	b, _ := json.Marshal(values)
	return string(b)
}

func conditionsJSON(conditions []RuleCondition) string {
	if conditions == nil {
		conditions = []RuleCondition{}
	}
	for i := range conditions {
		if conditions[i].Values == nil {
			conditions[i].Values = []string{}
		}
	}
	b, _ := json.Marshal(conditions)
	return string(b)
}

// ListRules 按 position 返回全部规则；空表返回空切片。
func (db *DB) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+ruleColumns+` FROM rules ORDER BY position`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRule 按 ID 读单条规则；不存在返回 ErrNotFound。
func (db *DB) GetRule(ctx context.Context, id string) (Rule, error) {
	r, err := scanRule(db.QueryRowContext(ctx, db.Rebind(`SELECT `+ruleColumns+` FROM rules WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, ErrNotFound
	}
	return r, err
}

func scanRuleTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (Rule, error) {
	return scanRule(tx.QueryRowContext(ctx, query, args...))
}

// CreateRule 插入规则：position 取当前最大值 +1，同事务推进草稿并记录变更。
func (db *DB) CreateRule(ctx context.Context, in NewRule) (Rule, int64, error) {
	id, err := NewID()
	if err != nil {
		return Rule{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Rule{}, 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, ruleOrderLock); err != nil {
		return Rule{}, 0, err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) + 1 FROM rules`)).Scan(&pos); err != nil {
		return Rule{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO rules (id, position, type, match_values, logical_mode, conditions, invert, outbound, note, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, pos, in.Type, valuesJSON(in.Values), in.LogicalMode, conditionsJSON(in.Conditions),
		in.Invert, in.Outbound, in.Note, in.Enabled, now, now); err != nil {
		return Rule{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "rule", id, "create", fmt.Sprintf("新增规则「%s」", ruleSummary(in.Type, in.Outbound)))
	if err != nil {
		return Rule{}, 0, err
	}
	r, err := scanRuleTx(ctx, tx, db.Rebind(`SELECT `+ruleColumns+` FROM rules WHERE id = ?`), id)
	if err != nil {
		return Rule{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Rule{}, 0, err
	}
	return r, rev, nil
}

// ruleSummary 用类型和出站概括规则，避免把可能的超长匹配值写进草稿摘要。
func ruleSummary(ruleType, outbound string) string {
	return ruleType + " → " + outbound
}

// UpdateRule 整体替换用户可写字段；position 保留。
// expect 是调用方读取时的版本：可写字段已被别人改过就返回 ErrStale。
func (db *DB) UpdateRule(ctx context.Context, id string, expect Rule, in NewRule) (Rule, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Rule{}, 0, err
	}
	defer tx.Rollback()
	query := `SELECT ` + ruleColumns + ` FROM rules WHERE id = ?`
	if db.Driver() == Postgres {
		query += ` FOR UPDATE`
	}
	cur, err := scanRuleTx(ctx, tx, db.Rebind(query), id)
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, 0, ErrNotFound
	}
	if err != nil {
		return Rule{}, 0, err
	}
	if !cur.sameWritableFields(expect) {
		return Rule{}, 0, ErrStale
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`UPDATE rules SET type = ?, match_values = ?, logical_mode = ?, conditions = ?, invert = ?, outbound = ?, note = ?, enabled = ?, updated_at = ?
		 WHERE id = ?`),
		in.Type, valuesJSON(in.Values), in.LogicalMode, conditionsJSON(in.Conditions),
		in.Invert, in.Outbound, in.Note, in.Enabled, now, id); err != nil {
		return Rule{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "rule", id, "update", fmt.Sprintf("修改规则「%s」", ruleSummary(in.Type, in.Outbound)))
	if err != nil {
		return Rule{}, 0, err
	}
	r, err := scanRuleTx(ctx, tx, db.Rebind(`SELECT `+ruleColumns+` FROM rules WHERE id = ?`), id)
	if err != nil {
		return Rule{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Rule{}, 0, err
	}
	return r, rev, nil
}

// DeleteRule 删除规则并记录草稿变更；不存在返回 ErrNotFound。
func (db *DB) DeleteRule(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, ruleOrderLock); err != nil {
		return 0, err
	}
	var ruleType, outbound string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM rules WHERE id = ? RETURNING type, outbound`), id).Scan(&ruleType, &outbound)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "rule", id, "delete", fmt.Sprintf("删除规则「%s」", ruleSummary(ruleType, outbound)))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// ReorderRules 同 ReorderGroups：ids 必须恰好覆盖全部规则，紧凑重排为 1..n。
func (db *DB) ReorderRules(ctx context.Context, ids []string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, ruleOrderLock); err != nil {
		return 0, err
	}
	query := `SELECT id FROM rules ORDER BY id`
	// 行锁理由同 ReorderGroups
	if db.Driver() == Postgres {
		query += ` FOR UPDATE`
	}
	rows, err := tx.QueryContext(ctx, db.Rebind(query))
	if err != nil {
		return 0, err
	}
	current := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		current[id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(ids) != len(current) {
		return 0, fmt.Errorf("%w: 数量不一致", ErrOrderMismatch)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !current[id] || seen[id] {
			return 0, fmt.Errorf("%w: 列表与现有规则不一致", ErrOrderMismatch)
		}
		seen[id] = true
	}
	now := NowMillis()
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE rules SET position = ?, updated_at = ? WHERE id = ?`), i+1, now, id); err != nil {
			return 0, err
		}
	}
	rev, err := db.recordDraft(ctx, tx, "rule", "", "reorder", "调整规则顺序")
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}
