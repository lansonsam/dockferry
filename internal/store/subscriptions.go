package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// 订阅仓库（internal/api/subscriptions）。表结构见 schema.go 的 subscriptions /
// subscription_history 表；订阅名下的节点在 nodes 表，靠 subscription_id 外键级联。
//
// 订阅名应用级唯一（事务内检查）：它是用户在策略组之外辨认节点来源的标识。
// usage 是远端 subscription-userinfo 的原始数据（毫秒时间戳），展示层的格式化在 API 做。

// Subscription 是 subscriptions 表的一行。
type Subscription struct {
	ID              string
	Name            string
	URL             string
	Enabled         bool
	AutoUpdateHours int
	IncludeFilter   string
	ExcludeFilter   string
	RenameRules     string
	Usage           json.RawMessage // nil = 远端从未提供流量信息
	NodeCount       int
	LastUpdated     *int64
	CreatedAt       int64
	UpdatedAt       int64
}

// NewSubscription 是创建/整体替换时的写入字段；ID、流量信息和统计由系统维护。
type NewSubscription struct {
	Name            string
	URL             string
	Enabled         bool
	AutoUpdateHours int
	IncludeFilter   string
	ExcludeFilter   string
	RenameRules     string
}

// SubHistoryEntry 是一次刷新的结果记录（含失败）。
type SubHistoryEntry struct {
	At        int64
	Ok        bool
	NodeCount int
	Message   string
}

// historyKeep 是每个订阅保留的刷新记录条数；太长的历史没有界面位置展示。
const historyKeep = 20

const subscriptionColumns = `id, name, url, enabled, auto_update_hours, include_filter, exclude_filter,
	rename_rules, usage, node_count, last_updated, created_at, updated_at`

func scanSubscription(row interface{ Scan(...any) error }) (Subscription, error) {
	var s Subscription
	var usage sql.NullString
	var lastUpdated sql.NullInt64
	err := row.Scan(&s.ID, &s.Name, &s.URL, &s.Enabled, &s.AutoUpdateHours,
		&s.IncludeFilter, &s.ExcludeFilter, &s.RenameRules, &usage, &s.NodeCount,
		&lastUpdated, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return Subscription{}, err
	}
	if usage.Valid {
		s.Usage = json.RawMessage(usage.String)
	}
	if lastUpdated.Valid {
		s.LastUpdated = &lastUpdated.Int64
	}
	return s, nil
}

// ListSubscriptions 按创建顺序返回全部订阅；空表返回空切片。
func (db *DB) ListSubscriptions(ctx context.Context) ([]Subscription, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+subscriptionColumns+` FROM subscriptions ORDER BY created_at, id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Subscription{}
	for rows.Next() {
		s, err := scanSubscription(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetSubscription 按 ID 读单个订阅；不存在返回 ErrNotFound。
func (db *DB) GetSubscription(ctx context.Context, id string) (Subscription, error) {
	s, err := scanSubscription(db.QueryRowContext(ctx, db.Rebind(
		`SELECT `+subscriptionColumns+` FROM subscriptions WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Subscription{}, ErrNotFound
	}
	return s, err
}

// SubscriptionHistory 按时间倒序返回刷新记录（最多 limit 条）；无记录返回空切片。
func (db *DB) SubscriptionHistory(ctx context.Context, id string, limit int) ([]SubHistoryEntry, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(
		`SELECT at, ok, node_count, message FROM subscription_history
		 WHERE subscription_id = ? ORDER BY at DESC, id DESC LIMIT ?`), id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SubHistoryEntry{}
	for rows.Next() {
		var h SubHistoryEntry
		if err := rows.Scan(&h.At, &h.Ok, &h.NodeCount, &h.Message); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// checkDuplicateSubName 在事务内检查订阅重名（exceptID 用于更新时排除自身）。
func (db *DB) checkDuplicateSubName(ctx context.Context, tx *sql.Tx, name, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(
		`SELECT id FROM subscriptions WHERE name = ? AND id <> ?`), name, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return conflictf("已存在同名订阅「%s」", name)
	}
}

func scanSubTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (Subscription, error) {
	return scanSubscription(tx.QueryRowContext(ctx, query, args...))
}

// CreateSubscription 插入订阅并记录草稿变更，返回新订阅和草稿 revision。
func (db *DB) CreateSubscription(ctx context.Context, in NewSubscription) (Subscription, int64, error) {
	id, err := NewID()
	if err != nil {
		return Subscription{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Subscription{}, 0, err
	}
	defer tx.Rollback()
	if err := db.checkDuplicateSubName(ctx, tx, in.Name, ""); err != nil {
		return Subscription{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO subscriptions (id, name, url, enabled, auto_update_hours, include_filter, exclude_filter, rename_rules, node_count, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`),
		id, in.Name, in.URL, in.Enabled, in.AutoUpdateHours, in.IncludeFilter, in.ExcludeFilter, in.RenameRules, now, now); err != nil {
		return Subscription{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "subscription", id, "create", fmt.Sprintf("新增订阅「%s」", in.Name))
	if err != nil {
		return Subscription{}, 0, err
	}
	s, err := scanSubTx(ctx, tx, db.Rebind(`SELECT `+subscriptionColumns+` FROM subscriptions WHERE id = ?`), id)
	if err != nil {
		return Subscription{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Subscription{}, 0, err
	}
	return s, rev, nil
}

// UpdateSubscription 整体替换用户可编辑字段；流量信息、节点统计和刷新时间保留。
// 不存在返回 ErrNotFound；改名为已占用名字返回 ErrConflict。
func (db *DB) UpdateSubscription(ctx context.Context, id string, in NewSubscription) (Subscription, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Subscription{}, 0, err
	}
	defer tx.Rollback()
	var exists string
	err = tx.QueryRowContext(ctx, db.Rebind(`SELECT id FROM subscriptions WHERE id = ?`), id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return Subscription{}, 0, ErrNotFound
	}
	if err != nil {
		return Subscription{}, 0, err
	}
	if err := db.checkDuplicateSubName(ctx, tx, in.Name, id); err != nil {
		return Subscription{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`UPDATE subscriptions SET name = ?, url = ?, enabled = ?, auto_update_hours = ?, include_filter = ?, exclude_filter = ?, rename_rules = ?, updated_at = ?
		 WHERE id = ?`),
		in.Name, in.URL, in.Enabled, in.AutoUpdateHours, in.IncludeFilter, in.ExcludeFilter, in.RenameRules, now, id); err != nil {
		return Subscription{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "subscription", id, "update", fmt.Sprintf("修改订阅「%s」", in.Name))
	if err != nil {
		return Subscription{}, 0, err
	}
	s, err := scanSubTx(ctx, tx, db.Rebind(`SELECT `+subscriptionColumns+` FROM subscriptions WHERE id = ?`), id)
	if err != nil {
		return Subscription{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Subscription{}, 0, err
	}
	return s, rev, nil
}

// DeleteSubscription 删除订阅并记录草稿变更；节点和刷新历史靠外键级联删除。
// 不存在返回 ErrNotFound。
func (db *DB) DeleteSubscription(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM subscriptions WHERE id = ? RETURNING name`), id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "subscription", id, "delete", fmt.Sprintf("删除订阅「%s」", name))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// pruneHistory 只保留最近 historyKeep 条刷新记录。
func (db *DB) pruneHistory(ctx context.Context, tx *sql.Tx, subscriptionID string) error {
	_, err := tx.ExecContext(ctx, db.Rebind(
		`DELETE FROM subscription_history WHERE subscription_id = ? AND id NOT IN (
			SELECT id FROM subscription_history WHERE subscription_id = ? ORDER BY at DESC, id DESC LIMIT ?)`),
		subscriptionID, subscriptionID, historyKeep)
	return err
}

// RecordRefresh 写一条刷新记录（用于失败路径：远端拉取或解析失败时不改任何节点，
// 也不动草稿——配置没有变化）。成功路径走 ReplaceSubscriptionNodes 的同事务写入。
func (db *DB) RecordRefresh(ctx context.Context, id string, ok bool, nodeCount int, message string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO subscription_history (subscription_id, at, ok, node_count, message) VALUES (?, ?, ?, ?, ?)`),
		id, NowMillis(), ok, nodeCount, message); err != nil {
		return err
	}
	if err := db.pruneHistory(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ReplaceSubscriptionNodes 一次刷新的事务化写入：删旧节点、插新节点、更新订阅元数据、
// 写刷新历史、记录一次草稿，要么全部成功要么全部回滚。
//
// 节点 ID 保留规则：名字和服务器都与旧节点一致的保留原 ID——策略组按名字引用节点，
// 但将来按 ID 的引用也不应因刷新而失效；其余节点分配新 ID。
// 与其它订阅或手动节点重名的节点跳过（不报错）：手动节点是用户明确创建的，刷新不能覆盖它。
// 返回实际插入的节点数和草稿 revision；订阅不存在返回 ErrNotFound。
func (db *DB) ReplaceSubscriptionNodes(ctx context.Context, id string, nodes []NewNode, usage json.RawMessage) (int, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	count, rev, err := db.replaceNodesTx(ctx, tx, id, nodes, usage)
	if err != nil {
		return 0, 0, err
	}
	return count, rev, tx.Commit()
}

// ImportWizardSubscription 在一次事务内绑定唯一向导来源并替换节点，换源失败保留原数据。
// 绑定由服务端独立生成，既不信任客户端传回的 ID，也不按名称接管已有订阅。
func (db *DB) ImportWizardSubscription(ctx context.Context, in NewSubscription, nodes []NewNode, usage json.RawMessage) (Subscription, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Subscription{}, 0, err
	}
	defer tx.Rollback()
	id, err := NewID()
	if err != nil {
		return Subscription{}, 0, err
	}
	if _, err = tx.ExecContext(ctx, db.Rebind("INSERT INTO meta (key,value) VALUES (?,?) ON CONFLICT (key) DO NOTHING"), "wizard_subscription_id", id); err != nil {
		return Subscription{}, 0, err
	}
	if err = tx.QueryRowContext(ctx, db.Rebind("SELECT value FROM meta WHERE key = ?"), "wizard_subscription_id").Scan(&id); err != nil {
		return Subscription{}, 0, err
	}
	if err = db.checkDuplicateSubName(ctx, tx, in.Name, id); err != nil {
		return Subscription{}, 0, err
	}
	now := NowMillis()
	if _, err = tx.ExecContext(ctx, db.Rebind(`INSERT INTO subscriptions (id,name,url,enabled,auto_update_hours,include_filter,exclude_filter,rename_rules,node_count,created_at,updated_at)
 VALUES (?,?,?,?,?,?,?,?,0,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,url=excluded.url,enabled=excluded.enabled,updated_at=excluded.updated_at`), id, in.Name, in.URL, true, 24, "", "", "", now, now); err != nil {
		return Subscription{}, 0, err
	}
	count, rev, err := db.replaceNodesTx(ctx, tx, id, nodes, usage)
	if err != nil {
		return Subscription{}, 0, err
	}
	if count == 0 {
		return Subscription{}, 0, ErrConflict
	}
	return Subscription{ID: id, NodeCount: count}, rev, tx.Commit()
}

func (db *DB) replaceNodesTx(ctx context.Context, tx *sql.Tx, id string, nodes []NewNode, usage json.RawMessage) (int, int64, error) {
	now := NowMillis()
	var name string
	err := tx.QueryRowContext(ctx, db.Rebind("SELECT name FROM subscriptions WHERE id = ?"), id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, ErrNotFound
	}
	if err != nil {
		return 0, 0, err
	}

	// 删除前记住旧节点的 (名称, 服务器) → ID，用于刷新后保留可复用的 ID。
	type nodeKey struct{ name, server string }
	kept := map[nodeKey]string{}
	rows, err := tx.QueryContext(ctx, db.Rebind(`SELECT id, name, server FROM nodes WHERE subscription_id = ?`), id)
	if err != nil {
		return 0, 0, err
	}
	for rows.Next() {
		var nid, nname, nserver string
		if err := rows.Scan(&nid, &nname, &nserver); err != nil {
			rows.Close()
			return 0, 0, err
		}
		kept[nodeKey{nname, nserver}] = nid
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`DELETE FROM nodes WHERE subscription_id = ?`), id); err != nil {
		return 0, 0, err
	}

	// 其余节点（手动、其它订阅）占用的名字不能让位：PostgreSQL 里约束冲突会中止整个
	// 事务，无法用“插入失败就跳过”实现，只能在写入前按当前快照避开；并发创建撞名时
	// 唯一索引兜底，整次刷新失败（下一次刷新会重试）。
	taken := map[string]bool{}
	takenRows, err := tx.QueryContext(ctx, db.Rebind(`SELECT name FROM nodes`))
	if err != nil {
		return 0, 0, err
	}
	for takenRows.Next() {
		var n string
		if err := takenRows.Scan(&n); err != nil {
			takenRows.Close()
			return 0, 0, err
		}
		taken[n] = true
	}
	takenRows.Close()
	if err := takenRows.Err(); err != nil {
		return 0, 0, err
	}

	var maxPos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) FROM nodes`)).Scan(&maxPos); err != nil {
		return 0, 0, err
	}
	inserted := 0
	for _, n := range nodes {
		if len(n.Options) == 0 {
			n.Options = json.RawMessage(`{}`)
		}
		if taken[n.Name] {
			continue
		}
		nid, ok := kept[nodeKey{n.Name, n.Server}]
		if !ok {
			nid, err = NewID()
			if err != nil {
				return 0, 0, err
			}
		}
		maxPos++
		if _, err := tx.ExecContext(ctx, db.Rebind(
			`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, subscription_id, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			nid, maxPos, n.Name, n.Protocol, n.Server, n.Port, n.Region, string(n.Options), n.Enabled,
			id, now, now); err != nil {
			return 0, 0, db.duplicateNameError(err, n.Name)
		}
		taken[n.Name] = true
		inserted++
	}

	var usageVal any
	if len(usage) > 0 {
		usageVal = string(usage)
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`UPDATE subscriptions SET usage = ?, node_count = ?, last_updated = ?, updated_at = ? WHERE id = ?`),
		usageVal, inserted, now, now, id); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO subscription_history (subscription_id, at, ok, node_count, message) VALUES (?, ?, ?, ?, ?)`),
		id, now, true, inserted, fmt.Sprintf("更新成功，%d 个节点", inserted)); err != nil {
		return 0, 0, err
	}
	if err := db.pruneHistory(ctx, tx, id); err != nil {
		return 0, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "subscription", id, "update", fmt.Sprintf("订阅「%s」更新：%d 个节点", name, inserted))
	if err != nil {
		return 0, 0, err
	}
	return inserted, rev, nil
}

// InsertImportedNodes 批量插入节点（粘贴导入）：与现有节点或批次内部重名的跳过，
// 其余一次性写入并记录一次草稿。返回实际插入数和草稿 revision（无插入时 revision 为 0）。
// 带订阅归属时会在事务内校验订阅存在，不存在返回 ErrNotFound。
func (db *DB) InsertImportedNodes(ctx context.Context, nodes []NewNode) (int, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	checkedSubs := map[string]bool{}
	takenRows, err := tx.QueryContext(ctx, db.Rebind(`SELECT name FROM nodes`))
	if err != nil {
		return 0, 0, err
	}
	taken := map[string]bool{}
	for takenRows.Next() {
		var n string
		if err := takenRows.Scan(&n); err != nil {
			takenRows.Close()
			return 0, 0, err
		}
		taken[n] = true
	}
	takenRows.Close()
	if err := takenRows.Err(); err != nil {
		return 0, 0, err
	}
	var maxPos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) FROM nodes`)).Scan(&maxPos); err != nil {
		return 0, 0, err
	}
	inserted := 0
	for _, n := range nodes {
		if len(n.Options) == 0 {
			n.Options = json.RawMessage(`{}`)
		}
		if taken[n.Name] {
			continue
		}
		if n.SubscriptionID != nil && !checkedSubs[*n.SubscriptionID] {
			var exists string
			err := tx.QueryRowContext(ctx, db.Rebind(`SELECT id FROM subscriptions WHERE id = ?`), *n.SubscriptionID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return 0, 0, ErrNotFound
			}
			if err != nil {
				return 0, 0, err
			}
			checkedSubs[*n.SubscriptionID] = true
		}
		nid, err := NewID()
		if err != nil {
			return 0, 0, err
		}
		maxPos++
		if _, err := tx.ExecContext(ctx, db.Rebind(
			`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, subscription_id, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			nid, maxPos, n.Name, n.Protocol, n.Server, n.Port, n.Region, string(n.Options), n.Enabled,
			nullString(n.SubscriptionID), now, now); err != nil {
			return 0, 0, db.duplicateNameError(err, n.Name)
		}
		taken[n.Name] = true
		inserted++
	}
	var rev int64
	if inserted > 0 {
		rev, err = db.recordDraft(ctx, tx, "node", "", "create", fmt.Sprintf("导入 %d 个节点", inserted))
		if err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return inserted, rev, nil
}
