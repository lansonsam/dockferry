package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// 节点仓库（internal/api/nodes）。表结构见 schema.go 的 nodes 表。
//
// 分层约定：store 不知道协议细节，公共字段（名称/地址/端口/地区/启用）单列，
// 协议专属字段原样存放在 Options 里——是否合法由 api/nodes 按协议校验后写入。
// 节点名要求唯一（应用级，同一事务内检查）：它会变成 sing-box 的出站 tag，
// 策略组也按名字引用节点。

// Node 是 nodes 表的一行。LatencyMs / TestedAt 由测速写，不在 CRUD 输入里。
type Node struct {
	ID             string
	Position       int
	Name           string
	Protocol       string
	Server         string
	Port           int
	Region         string
	Options        json.RawMessage // 协议字段（含密钥）；输出、日志里不能未经脱敏使用
	Enabled        bool
	SubscriptionID *string
	LatencyMs      *int64 // nil = 未测；-1 = 超时
	TestedAt       *int64
	CreatedAt      int64
	UpdatedAt      int64
}

// sameWritableFields 比较并发编辑时用户可写的字段：任何一处不同都说明
// 有人在我们读取之后改过这条记录，不能拿旧数据整体覆盖回去。
// 系统字段（latency、tested_at、updated_at）不参与——测速结果更新不算冲突。
func (n Node) sameWritableFields(o Node) bool {
	return n.Name == o.Name && n.Protocol == o.Protocol && n.Server == o.Server &&
		n.Port == o.Port && n.Region == o.Region && string(n.Options) == string(o.Options) &&
		n.Enabled == o.Enabled
}

// NewNode 是创建/整体替换时的写入字段；ID、Position、时间戳由仓库生成。
type NewNode struct {
	Name           string
	Protocol       string
	Server         string
	Port           int
	Region         string
	Options        json.RawMessage
	Enabled        bool
	SubscriptionID *string
}

const nodeColumns = `id, position, name, protocol, server, port, region, options, enabled,
	subscription_id, latency_ms, tested_at, created_at, updated_at`

func scanNode(row interface{ Scan(...any) error }) (Node, error) {
	var n Node
	var latency, testedAt sql.NullInt64
	var subIDStr sql.NullString
	// Go 1.26 的 json.RawMessage（jsontext.Value）不支持直接 Scan，先按文本读出再转换；
	// TEXT（SQLite）和 JSONB（PostgreSQL）两种方言都能扫进 string。
	var options string
	err := row.Scan(&n.ID, &n.Position, &n.Name, &n.Protocol, &n.Server, &n.Port, &n.Region,
		&options, &n.Enabled, &subIDStr, &latency, &testedAt, &n.CreatedAt, &n.UpdatedAt)
	if err != nil {
		return Node{}, err
	}
	n.Options = json.RawMessage(options)
	if subIDStr.Valid {
		n.SubscriptionID = &subIDStr.String
	}
	if latency.Valid {
		n.LatencyMs = &latency.Int64
	}
	if testedAt.Valid {
		n.TestedAt = &testedAt.Int64
	}
	return n, nil
}

// ListNodes 按 position 返回全部节点；空表返回空切片（合同要求 [] 而不是 null）。
func (db *DB) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+nodeColumns+` FROM nodes ORDER BY position`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// GetNode 按 ID 读单个节点；不存在返回 ErrNotFound。
func (db *DB) GetNode(ctx context.Context, id string) (Node, error) {
	n, err := scanNode(db.QueryRowContext(ctx, db.Rebind(`SELECT `+nodeColumns+` FROM nodes WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, ErrNotFound
	}
	return n, err
}

func nullString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// checkDuplicateNodeName 在事务内检查重名（exceptID 用于更新时排除自身），
// 给出中文错误；唯一索引 nodes_unique_name 兜底并发和批量写入。
func (db *DB) checkDuplicateNodeName(ctx context.Context, tx *sql.Tx, name, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(
		`SELECT id FROM nodes WHERE name = ? AND id <> ?`), name, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return conflictf("已存在同名节点「%s」", name)
	}
}

// duplicateNameError 把唯一索引冲突转成中文错误；覆盖 SQLite 和 PostgreSQL 两种驱动。
func (db *DB) duplicateNameError(err error, name string) error {
	if !isUniqueViolation(err) {
		return err
	}
	return conflictf("已存在同名节点「%s」", name)
}

// scanNodeTx 在事务里按 ID 回读刚写入的行：写入和回读要么都成功要么都失败，
// 不会出现“已持久化却向调用方报错”的半完成状态。
func scanNodeTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (Node, error) {
	return scanNode(tx.QueryRowContext(ctx, query, args...))
}

// CreateNode 插入节点：position 取当前最大值 +1，在同一个事务里推进草稿版本并记录变更。
// 返回新节点和新的草稿 revision（用于事件负载）。
func (db *DB) CreateNode(ctx context.Context, in NewNode) (Node, int64, error) {
	id, err := NewID()
	if err != nil {
		return Node{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Node{}, 0, err
	}
	defer tx.Rollback()
	if err := db.checkDuplicateNodeName(ctx, tx, in.Name, ""); err != nil {
		return Node{}, 0, err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) + 1 FROM nodes`)).Scan(&pos); err != nil {
		return Node{}, 0, err
	}
	if len(in.Options) == 0 {
		in.Options = json.RawMessage(`{}`)
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, subscription_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, pos, in.Name, in.Protocol, in.Server, in.Port, in.Region, string(in.Options), in.Enabled,
		nullString(in.SubscriptionID), now, now); err != nil {
		return Node{}, 0, db.duplicateNameError(err, in.Name)
	}
	rev, err := db.recordDraft(ctx, tx, "node", id, "create", fmt.Sprintf("新增节点「%s」", in.Name))
	if err != nil {
		return Node{}, 0, err
	}
	n, err := scanNodeTx(ctx, tx, db.Rebind(`SELECT `+nodeColumns+` FROM nodes WHERE id = ?`), id)
	if err != nil {
		return Node{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Node{}, 0, err
	}
	return n, rev, nil
}

// ErrStale 表示读取之后记录已被其它请求修改（并发编辑），调用方应该重新读取。
var ErrStale = errors.New("resource changed since read")

// UpdateNode 整体替换公共字段和 options；position、subscription_id、测速结果保留。
// expect 是调用方读取时的版本：事务里发现可写字段已被改动就返回 ErrStale 而不是覆盖。
// 不存在返回 ErrNotFound；改名为已占用名字返回 ErrConflict。
func (db *DB) UpdateNode(ctx context.Context, id string, expect Node, in NewNode) (Node, int64, error) {
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Node{}, 0, err
	}
	defer tx.Rollback()
	query := `SELECT ` + nodeColumns + ` FROM nodes WHERE id = ?`
	// SQLite 的 BEGIN IMMEDIATE 已持有写锁。PostgreSQL 必须锁住节点，直到复核和更新都完成。
	if db.Driver() == Postgres {
		query += ` FOR UPDATE`
	}
	cur, err := scanNodeTx(ctx, tx, db.Rebind(query), id)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, 0, ErrNotFound
	}
	if err != nil {
		return Node{}, 0, err
	}
	if !cur.sameWritableFields(expect) {
		return Node{}, 0, ErrStale
	}
	if err := db.checkDuplicateNodeName(ctx, tx, in.Name, id); err != nil {
		return Node{}, 0, err
	}
	if len(in.Options) == 0 {
		in.Options = json.RawMessage(`{}`)
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(
		`UPDATE nodes SET name = ?, protocol = ?, server = ?, port = ?, region = ?, options = ?, enabled = ?, updated_at = ?
		 WHERE id = ?`),
		in.Name, in.Protocol, in.Server, in.Port, in.Region, string(in.Options), in.Enabled, now, id); err != nil {
		return Node{}, 0, db.duplicateNameError(err, in.Name)
	}
	rev, err := db.recordDraft(ctx, tx, "node", id, "update", fmt.Sprintf("修改节点「%s」", in.Name))
	if err != nil {
		return Node{}, 0, err
	}
	n, err := scanNodeTx(ctx, tx, db.Rebind(`SELECT `+nodeColumns+` FROM nodes WHERE id = ?`), id)
	if err != nil {
		return Node{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Node{}, 0, err
	}
	return n, rev, nil
}

// UpdateNodeLatency 写入一次测速结果（latency -1 表示超时）和测速时间。
// 不测速的列一行 UPDATE 直写：这是系统维护的展示数据，不参与草稿（不影响生成的配置），
// 也不需要并发复核——两次测速交错时后写覆盖先写，哪个先无所谓。
// 返回是否存在该节点（不存在的 ID 静默忽略，调用方按接口语义决定报错与否）。
func (db *DB) UpdateNodeLatency(ctx context.Context, id string, latencyMs int64, testedAt int64) (bool, error) {
	res, err := db.ExecContext(ctx, db.Rebind(
		`UPDATE nodes SET latency_ms = ?, tested_at = ? WHERE id = ?`), latencyMs, testedAt, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteNode 删除节点并记录草稿变更；不存在返回 ErrNotFound。
func (db *DB) DeleteNode(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM nodes WHERE id = ? RETURNING name`), id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "node", id, "delete", fmt.Sprintf("删除节点「%s」", name))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}
