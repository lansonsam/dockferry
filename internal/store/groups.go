package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 策略组仓库（internal/api/groups）。表结构见 schema.go 的 proxy_groups 表。
//
// 成员是字符串数组（节点名或组 tag），整体存 JSON。tag 是 sing-box 的出站名，要求唯一；
// selected 是内核状态（selector 当前选择），不是 CRUD 输入，并发复核时也不参与比较。

// Group 是 proxy_groups 表的一行。
type Group struct {
	ID            string
	Position      int
	Tag           string
	Type          string
	Members       []string
	Filter        string
	ExcludeFilter string
	TestURL       string
	IntervalSec   int
	ToleranceMs   int
	Selected      *string
	CreatedAt     int64
	UpdatedAt     int64
}

// sameWritableFields 见 Node.sameWritableFields；selected 由内核立即生效操作维护，不算冲突。
func (g Group) sameWritableFields(o Group) bool {
	return g.Tag == o.Tag && g.Type == o.Type && strings.Join(g.Members, "\x00") == strings.Join(o.Members, "\x00") &&
		g.Filter == o.Filter && g.ExcludeFilter == o.ExcludeFilter && g.TestURL == o.TestURL &&
		g.IntervalSec == o.IntervalSec && g.ToleranceMs == o.ToleranceMs
}

// NewGroup 是创建/整体替换时的写入字段；ID、Position、时间戳由仓库生成。
type NewGroup struct {
	Tag           string
	Type          string
	Members       []string
	Filter        string
	ExcludeFilter string
	TestURL       string
	IntervalSec   int
	ToleranceMs   int
}

const groupColumns = `id, position, tag, type, members, filter, exclude_filter, test_url, interval_sec, tolerance_ms, selected, created_at, updated_at`

func scanGroup(row interface{ Scan(...any) error }) (Group, error) {
	var g Group
	var selected sql.NullString
	var members string
	err := row.Scan(&g.ID, &g.Position, &g.Tag, &g.Type, &members, &g.Filter, &g.ExcludeFilter, &g.TestURL,
		&g.IntervalSec, &g.ToleranceMs, &selected, &g.CreatedAt, &g.UpdatedAt)
	if err != nil {
		return Group{}, err
	}
	g.Members = []string{}
	if err := json.Unmarshal([]byte(members), &g.Members); err != nil {
		return Group{}, fmt.Errorf("proxy_groups.members 损坏: %w", err)
	}
	if selected.Valid {
		g.Selected = &selected.String
	}
	return g, nil
}

// membersJSON 序列化成员数组；nil 归一为空数组（合同要求 [] 而不是 null）。
func membersJSON(members []string) string {
	if members == nil {
		members = []string{}
	}
	b, _ := json.Marshal(members)
	return string(b)
}

// ListGroups 按 position 返回全部策略组；空表返回空切片。
func (db *DB) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+groupColumns+` FROM proxy_groups ORDER BY position`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		g, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// GetGroup 按 ID 读单个策略组；不存在返回 ErrNotFound。
func (db *DB) GetGroup(ctx context.Context, id string) (Group, error) {
	g, err := scanGroup(db.QueryRowContext(ctx, db.Rebind(`SELECT `+groupColumns+` FROM proxy_groups WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, ErrNotFound
	}
	return g, err
}

func scanGroupTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (Group, error) {
	return scanGroup(tx.QueryRowContext(ctx, query, args...))
}

// checkDuplicateGroupTag 在事务内检查 tag 重复（exceptID 用于更新时排除自身），
// 唯一索引兜底并发写入。
func (db *DB) checkDuplicateGroupTag(ctx context.Context, tx *sql.Tx, tag, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(
		`SELECT id FROM proxy_groups WHERE tag = ? AND id <> ?`), tag, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return conflictf("已存在同名策略组「%s」", tag)
	}
}

func (db *DB) duplicateGroupTagError(err error, tag string) error {
	if !isUniqueViolation(err) {
		return err
	}
	return conflictf("已存在同名策略组「%s」", tag)
}

// CreateGroup 插入策略组：position 取当前最大值 +1，同事务推进草稿并记录变更。
func (db *DB) CreateGroup(ctx context.Context, in NewGroup) (Group, int64, error) {
	id, err := NewID()
	if err != nil {
		return Group{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, groupOrderLock); err != nil {
		return Group{}, 0, err
	}
	if err := db.checkDuplicateGroupTag(ctx, tx, in.Tag, ""); err != nil {
		return Group{}, 0, err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) + 1 FROM proxy_groups`)).Scan(&pos); err != nil {
		return Group{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO proxy_groups (id, position, tag, type, members, filter, exclude_filter, test_url, interval_sec, tolerance_ms, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, pos, in.Tag, in.Type, membersJSON(in.Members), in.Filter, in.ExcludeFilter, in.TestURL, in.IntervalSec, in.ToleranceMs, now, now); err != nil {
		return Group{}, 0, db.duplicateGroupTagError(err, in.Tag)
	}
	rev, err := db.recordDraft(ctx, tx, "group", id, "create", fmt.Sprintf("新增策略组「%s」", in.Tag))
	if err != nil {
		return Group{}, 0, err
	}
	g, err := scanGroupTx(ctx, tx, db.Rebind(`SELECT `+groupColumns+` FROM proxy_groups WHERE id = ?`), id)
	if err != nil {
		return Group{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, 0, err
	}
	return g, rev, nil
}

// UpdateGroup 整体替换用户可写字段；position、selected 保留。
// expect 是调用方读取时的版本：可写字段已被别人改过就返回 ErrStale。
func (db *DB) UpdateGroup(ctx context.Context, id string, expect Group, in NewGroup) (Group, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Group{}, 0, err
	}
	defer tx.Rollback()
	query := `SELECT ` + groupColumns + ` FROM proxy_groups WHERE id = ?`
	// SQLite 的 BEGIN IMMEDIATE 已持有写锁。PostgreSQL 必须锁住这行，直到复核和更新都完成。
	if db.Driver() == Postgres {
		query += ` FOR UPDATE`
	}
	cur, err := scanGroupTx(ctx, tx, db.Rebind(query), id)
	if errors.Is(err, sql.ErrNoRows) {
		return Group{}, 0, ErrNotFound
	}
	if err != nil {
		return Group{}, 0, err
	}
	if !cur.sameWritableFields(expect) {
		return Group{}, 0, ErrStale
	}
	if err := db.checkDuplicateGroupTag(ctx, tx, in.Tag, id); err != nil {
		return Group{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`UPDATE proxy_groups SET tag = ?, type = ?, members = ?, filter = ?, exclude_filter = ?, test_url = ?, interval_sec = ?, tolerance_ms = ?, updated_at = ?
		 WHERE id = ?`),
		in.Tag, in.Type, membersJSON(in.Members), in.Filter, in.ExcludeFilter, in.TestURL, in.IntervalSec, in.ToleranceMs, now, id); err != nil {
		return Group{}, 0, db.duplicateGroupTagError(err, in.Tag)
	}
	rev, err := db.recordDraft(ctx, tx, "group", id, "update", fmt.Sprintf("修改策略组「%s」", in.Tag))
	if err != nil {
		return Group{}, 0, err
	}
	g, err := scanGroupTx(ctx, tx, db.Rebind(`SELECT `+groupColumns+` FROM proxy_groups WHERE id = ?`), id)
	if err != nil {
		return Group{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Group{}, 0, err
	}
	return g, rev, nil
}

// UpdateGroupSelected 写入 selector 的当前选中成员。
// 与测速一样不走草稿：selected 是内核立即生效的运行状态（生成的配置把它当 default），
// 内核切换成功后才有这次写入，语义上不存在“未应用的选中”。
// 返回是否存在该组。
func (db *DB) UpdateGroupSelected(ctx context.Context, id, member string) (bool, error) {
	epoch, err := NewID()
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, db.Rebind(
		`UPDATE proxy_groups SET selected = ?, selection_epoch = ? WHERE id = ?`), member, epoch, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteGroup 删除策略组并记录草稿变更；不存在返回 ErrNotFound。
// 返回被删组的 tag（草稿摘要用）。
func (db *DB) DeleteGroup(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, groupOrderLock); err != nil {
		return 0, err
	}
	var tag string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM proxy_groups WHERE id = ? RETURNING tag`), id).Scan(&tag)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "group", id, "delete", fmt.Sprintf("删除策略组「%s」", tag))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// ReorderGroups 把全部策略组按 ids 顺序紧凑重排为 position 1..n。
// ids 必须恰好覆盖全部组且没有重复，否则整体不生效（ErrOrderMismatch）。
func (db *DB) ReorderGroups(ctx context.Context, ids []string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, groupOrderLock); err != nil {
		return 0, err
	}
	query := `SELECT id FROM proxy_groups ORDER BY id`
	// 同时与编辑操作串行，避免以相反顺序获得资源行和草稿锁。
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
			return 0, fmt.Errorf("%w: 列表与现有策略组不一致", ErrOrderMismatch)
		}
		seen[id] = true
	}
	now := NowMillis()
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE proxy_groups SET position = ?, updated_at = ? WHERE id = ?`), i+1, now, id); err != nil {
			return 0, err
		}
	}
	rev, err := db.recordDraft(ctx, tx, "group", "", "reorder", "调整策略组顺序")
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}
