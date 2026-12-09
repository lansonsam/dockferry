package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// DNS 仓库（internal/api/dns/*）。表结构见 schema.go 的 dns_* 表，迁移 v5 给 dns_filters 加缓存列。
//
// 草稿语义：上游、分流规则、本地记录是配置型资源，写入时同事务 recordDraft（应用后生效）；
// 过滤列表是 DNS 前端的运行时数据，增删改和刷新都不写草稿（立即生效），也不进配置快照。

const (
	dnsServerOrderLock = 0x646f636b6401
	dnsRuleOrderLock   = 0x646f636b6402
)

// —— 上游服务器 ——

// DNSServer 是 dns_servers 的一行。
type DNSServer struct {
	ID        string
	Position  int
	Tag       string
	Type      string // udp / tcp / doh / dot / doq / dhcp
	Group     string // domestic / foreign / bootstrap
	Address   string
	Detour    string
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// NewDNSServer 是创建/整体替换时的可写字段。
type NewDNSServer struct {
	Tag, Type, Group, Address, Detour string
	Enabled                           bool
}

func (s DNSServer) writable() NewDNSServer {
	return NewDNSServer{Tag: s.Tag, Type: s.Type, Group: s.Group, Address: s.Address, Detour: s.Detour, Enabled: s.Enabled}
}

const dnsServerColumns = `id, position, tag, type, server_group, address, detour, enabled, created_at, updated_at`

func scanDNSServer(row interface{ Scan(...any) error }) (DNSServer, error) {
	var s DNSServer
	err := row.Scan(&s.ID, &s.Position, &s.Tag, &s.Type, &s.Group, &s.Address, &s.Detour, &s.Enabled, &s.CreatedAt, &s.UpdatedAt)
	return s, err
}

// ListDNSServers 按 position 返回全部上游；空表返回空切片。
func (db *DB) ListDNSServers(ctx context.Context) ([]DNSServer, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+dnsServerColumns+` FROM dns_servers ORDER BY position`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DNSServer{}
	for rows.Next() {
		s, err := scanDNSServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetDNSServer 按 ID 读；不存在返回 ErrNotFound。
func (db *DB) GetDNSServer(ctx context.Context, id string) (DNSServer, error) {
	s, err := scanDNSServer(db.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsServerColumns+` FROM dns_servers WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSServer{}, ErrNotFound
	}
	return s, err
}

func (db *DB) checkDNSServerTag(ctx context.Context, tx *sql.Tx, tag, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(`SELECT id FROM dns_servers WHERE tag = ? AND id <> ?`), tag, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return conflictf("已存在同名 DNS 上游「%s」", tag)
}

func (db *DB) dnsUniqueError(err error, msg string, args ...any) error {
	if isUniqueViolation(err) {
		return conflictf(msg, args...)
	}
	return err
}

// CreateDNSServer 插入上游（position 追加到末尾），同事务记录草稿。
func (db *DB) CreateDNSServer(ctx context.Context, in NewDNSServer) (DNSServer, int64, error) {
	id, err := NewID()
	if err != nil {
		return DNSServer{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSServer{}, 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, dnsServerOrderLock); err != nil {
		return DNSServer{}, 0, err
	}
	if err := db.checkDNSServerTag(ctx, tx, in.Tag, ""); err != nil {
		return DNSServer{}, 0, err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) + 1 FROM dns_servers`)).Scan(&pos); err != nil {
		return DNSServer{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO dns_servers (`+dnsServerColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, pos, in.Tag, in.Type, in.Group, in.Address, in.Detour, in.Enabled, now, now); err != nil {
		return DNSServer{}, 0, db.dnsUniqueError(err, "已存在同名 DNS 上游「%s」", in.Tag)
	}
	rev, err := db.recordDraft(ctx, tx, "dns_server", id, "create", fmt.Sprintf("新增 DNS 上游「%s」", in.Tag))
	if err != nil {
		return DNSServer{}, 0, err
	}
	s, err := scanDNSServer(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsServerColumns+` FROM dns_servers WHERE id = ?`), id))
	if err != nil {
		return DNSServer{}, 0, err
	}
	return s, rev, tx.Commit()
}

// UpdateDNSServer 整体替换可写字段；expect 的可写字段与库里不同返回 ErrStale。
func (db *DB) UpdateDNSServer(ctx context.Context, id string, expect DNSServer, in NewDNSServer) (DNSServer, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSServer{}, 0, err
	}
	defer tx.Rollback()
	cur, err := scanDNSServer(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsServerColumns+` FROM dns_servers WHERE id = ?`+db.forUpdate()), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSServer{}, 0, ErrNotFound
	}
	if err != nil {
		return DNSServer{}, 0, err
	}
	if cur.writable() != expect.writable() {
		return DNSServer{}, 0, ErrStale
	}
	if err := db.checkDNSServerTag(ctx, tx, in.Tag, id); err != nil {
		return DNSServer{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE dns_servers SET tag = ?, type = ?, server_group = ?, address = ?, detour = ?, enabled = ?, updated_at = ? WHERE id = ?`),
		in.Tag, in.Type, in.Group, in.Address, in.Detour, in.Enabled, NowMillis(), id); err != nil {
		return DNSServer{}, 0, db.dnsUniqueError(err, "已存在同名 DNS 上游「%s」", in.Tag)
	}
	rev, err := db.recordDraft(ctx, tx, "dns_server", id, "update", fmt.Sprintf("修改 DNS 上游「%s」", in.Tag))
	if err != nil {
		return DNSServer{}, 0, err
	}
	s, err := scanDNSServer(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsServerColumns+` FROM dns_servers WHERE id = ?`), id))
	if err != nil {
		return DNSServer{}, 0, err
	}
	return s, rev, tx.Commit()
}

// DeleteDNSServer 删除上游并记录草稿；引用它的规则由配置生成阶段报错提示。
func (db *DB) DeleteDNSServer(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, dnsServerOrderLock); err != nil {
		return 0, err
	}
	var tag string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM dns_servers WHERE id = ? RETURNING tag`), id).Scan(&tag)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "dns_server", id, "delete", fmt.Sprintf("删除 DNS 上游「%s」", tag))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

func (db *DB) forUpdate() string {
	if db.Driver() == Postgres {
		return ` FOR UPDATE`
	}
	return ""
}

// —— 分流规则 ——

// DNSRule 是 dns_rules 的一行。
type DNSRule struct {
	ID           string
	Position     int
	MatchType    string
	Values       []string
	Server       string
	DisableCache bool
	Enabled      bool
	CreatedAt    int64
	UpdatedAt    int64
}

// NewDNSRule 是可写字段。
type NewDNSRule struct {
	MatchType    string
	Values       []string
	Server       string
	DisableCache bool
	Enabled      bool
}

func (r DNSRule) sameWritable(o DNSRule) bool {
	return r.MatchType == o.MatchType && strings.Join(r.Values, "\x00") == strings.Join(o.Values, "\x00") &&
		r.Server == o.Server && r.DisableCache == o.DisableCache && r.Enabled == o.Enabled
}

const dnsRuleColumns = `id, position, match_type, match_values, server, disable_cache, enabled, created_at, updated_at`

func scanDNSRule(row interface{ Scan(...any) error }) (DNSRule, error) {
	var r DNSRule
	var values string
	if err := row.Scan(&r.ID, &r.Position, &r.MatchType, &values, &r.Server, &r.DisableCache, &r.Enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return DNSRule{}, err
	}
	r.Values = []string{}
	if err := json.Unmarshal([]byte(values), &r.Values); err != nil {
		return DNSRule{}, fmt.Errorf("dns_rules.match_values 损坏: %w", err)
	}
	if r.Values == nil {
		r.Values = []string{}
	}
	return r, nil
}

func dnsRuleSummary(in NewDNSRule) string {
	first := ""
	if len(in.Values) > 0 {
		first = in.Values[0]
		if len([]rune(first)) > 40 {
			first = string([]rune(first)[:40]) + "…"
		}
	}
	return fmt.Sprintf("%s: %s → %s", in.MatchType, first, in.Server)
}

// ListDNSRules 按 position 返回全部规则。
func (db *DB) ListDNSRules(ctx context.Context) ([]DNSRule, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+dnsRuleColumns+` FROM dns_rules ORDER BY position`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DNSRule{}
	for rows.Next() {
		r, err := scanDNSRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetDNSRule 按 ID 读；不存在返回 ErrNotFound。
func (db *DB) GetDNSRule(ctx context.Context, id string) (DNSRule, error) {
	r, err := scanDNSRule(db.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRuleColumns+` FROM dns_rules WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSRule{}, ErrNotFound
	}
	return r, err
}

// CreateDNSRule 追加规则到末尾并记录草稿。
func (db *DB) CreateDNSRule(ctx context.Context, in NewDNSRule) (DNSRule, int64, error) {
	id, err := NewID()
	if err != nil {
		return DNSRule{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSRule{}, 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, dnsRuleOrderLock); err != nil {
		return DNSRule{}, 0, err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COALESCE(MAX(position), 0) + 1 FROM dns_rules`)).Scan(&pos); err != nil {
		return DNSRule{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO dns_rules (`+dnsRuleColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		id, pos, in.MatchType, valuesJSON(in.Values), in.Server, in.DisableCache, in.Enabled, now, now); err != nil {
		return DNSRule{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "dns_rule", id, "create", "新增 DNS 规则「"+dnsRuleSummary(in)+"」")
	if err != nil {
		return DNSRule{}, 0, err
	}
	r, err := scanDNSRule(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRuleColumns+` FROM dns_rules WHERE id = ?`), id))
	if err != nil {
		return DNSRule{}, 0, err
	}
	return r, rev, tx.Commit()
}

// UpdateDNSRule 整体替换可写字段（position 保留）；并发修改返回 ErrStale。
func (db *DB) UpdateDNSRule(ctx context.Context, id string, expect DNSRule, in NewDNSRule) (DNSRule, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSRule{}, 0, err
	}
	defer tx.Rollback()
	cur, err := scanDNSRule(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRuleColumns+` FROM dns_rules WHERE id = ?`+db.forUpdate()), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSRule{}, 0, ErrNotFound
	}
	if err != nil {
		return DNSRule{}, 0, err
	}
	if !cur.sameWritable(expect) {
		return DNSRule{}, 0, ErrStale
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE dns_rules SET match_type = ?, match_values = ?, server = ?, disable_cache = ?, enabled = ?, updated_at = ? WHERE id = ?`),
		in.MatchType, valuesJSON(in.Values), in.Server, in.DisableCache, in.Enabled, NowMillis(), id); err != nil {
		return DNSRule{}, 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "dns_rule", id, "update", "修改 DNS 规则「"+dnsRuleSummary(in)+"」")
	if err != nil {
		return DNSRule{}, 0, err
	}
	r, err := scanDNSRule(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRuleColumns+` FROM dns_rules WHERE id = ?`), id))
	if err != nil {
		return DNSRule{}, 0, err
	}
	return r, rev, tx.Commit()
}

// DeleteDNSRule 删除规则并记录草稿。
func (db *DB) DeleteDNSRule(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, dnsRuleOrderLock); err != nil {
		return 0, err
	}
	var in NewDNSRule
	var values string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM dns_rules WHERE id = ? RETURNING match_type, match_values, server`), id).Scan(&in.MatchType, &values, &in.Server)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	_ = json.Unmarshal([]byte(values), &in.Values)
	rev, err := db.recordDraft(ctx, tx, "dns_rule", id, "delete", "删除 DNS 规则「"+dnsRuleSummary(in)+"」")
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// ReorderDNSRules 同 ReorderRules：ids 必须恰好覆盖全部 DNS 规则，紧凑重排为 1..n。
func (db *DB) ReorderDNSRules(ctx context.Context, ids []string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := db.lockOrderWrites(ctx, tx, dnsRuleOrderLock); err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, db.Rebind(`SELECT id FROM dns_rules ORDER BY id`+db.forUpdate()))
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
		if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE dns_rules SET position = ?, updated_at = ? WHERE id = ?`), i+1, now, id); err != nil {
			return 0, err
		}
	}
	rev, err := db.recordDraft(ctx, tx, "dns_rule", "", "reorder", "调整 DNS 规则顺序")
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// —— 本地记录 ——

// DNSRecord 是 dns_records 的一行。
type DNSRecord struct {
	ID        string
	Domain    string
	Type      string
	Value     string
	TTL       int
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// NewDNSRecord 是可写字段。
type NewDNSRecord struct {
	Domain, Type, Value string
	TTL                 int
	Enabled             bool
}

func (r DNSRecord) writable() NewDNSRecord {
	return NewDNSRecord{Domain: r.Domain, Type: r.Type, Value: r.Value, TTL: r.TTL, Enabled: r.Enabled}
}

const dnsRecordColumns = `id, domain, type, value, ttl, enabled, created_at, updated_at`

func scanDNSRecord(row interface{ Scan(...any) error }) (DNSRecord, error) {
	var r DNSRecord
	err := row.Scan(&r.ID, &r.Domain, &r.Type, &r.Value, &r.TTL, &r.Enabled, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

const dupRecordMsg = "已存在相同的本地记录「%s %s %s」"

// ListDNSRecords 按创建时间返回全部记录（与配置快照的排序一致）。
func (db *DB) ListDNSRecords(ctx context.Context) ([]DNSRecord, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+dnsRecordColumns+` FROM dns_records ORDER BY created_at, id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DNSRecord{}
	for rows.Next() {
		r, err := scanDNSRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetDNSRecord 按 ID 读；不存在返回 ErrNotFound。
func (db *DB) GetDNSRecord(ctx context.Context, id string) (DNSRecord, error) {
	r, err := scanDNSRecord(db.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRecordColumns+` FROM dns_records WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSRecord{}, ErrNotFound
	}
	return r, err
}

func (db *DB) checkDNSRecordDup(ctx context.Context, tx *sql.Tx, in NewDNSRecord, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(`SELECT id FROM dns_records WHERE domain = ? AND type = ? AND value = ? AND id <> ?`),
		in.Domain, in.Type, in.Value, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return conflictf(dupRecordMsg, in.Domain, in.Type, in.Value)
}

// CreateDNSRecord 插入记录并记录草稿；(domain, type, value) 重复返回冲突。
func (db *DB) CreateDNSRecord(ctx context.Context, in NewDNSRecord) (DNSRecord, int64, error) {
	id, err := NewID()
	if err != nil {
		return DNSRecord{}, 0, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSRecord{}, 0, err
	}
	defer tx.Rollback()
	if err := db.checkDNSRecordDup(ctx, tx, in, ""); err != nil {
		return DNSRecord{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO dns_records (`+dnsRecordColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
		id, in.Domain, in.Type, in.Value, in.TTL, in.Enabled, now, now); err != nil {
		return DNSRecord{}, 0, db.dnsUniqueError(err, dupRecordMsg, in.Domain, in.Type, in.Value)
	}
	rev, err := db.recordDraft(ctx, tx, "dns_record", id, "create", fmt.Sprintf("新增本地记录「%s %s」", in.Domain, in.Type))
	if err != nil {
		return DNSRecord{}, 0, err
	}
	r, err := scanDNSRecord(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRecordColumns+` FROM dns_records WHERE id = ?`), id))
	if err != nil {
		return DNSRecord{}, 0, err
	}
	return r, rev, tx.Commit()
}

// UpdateDNSRecord 整体替换可写字段；并发修改返回 ErrStale。
func (db *DB) UpdateDNSRecord(ctx context.Context, id string, expect DNSRecord, in NewDNSRecord) (DNSRecord, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSRecord{}, 0, err
	}
	defer tx.Rollback()
	cur, err := scanDNSRecord(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRecordColumns+` FROM dns_records WHERE id = ?`+db.forUpdate()), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSRecord{}, 0, ErrNotFound
	}
	if err != nil {
		return DNSRecord{}, 0, err
	}
	if cur.writable() != expect.writable() {
		return DNSRecord{}, 0, ErrStale
	}
	if err := db.checkDNSRecordDup(ctx, tx, in, id); err != nil {
		return DNSRecord{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`UPDATE dns_records SET domain = ?, type = ?, value = ?, ttl = ?, enabled = ?, updated_at = ? WHERE id = ?`),
		in.Domain, in.Type, in.Value, in.TTL, in.Enabled, NowMillis(), id); err != nil {
		return DNSRecord{}, 0, db.dnsUniqueError(err, dupRecordMsg, in.Domain, in.Type, in.Value)
	}
	rev, err := db.recordDraft(ctx, tx, "dns_record", id, "update", fmt.Sprintf("修改本地记录「%s %s」", in.Domain, in.Type))
	if err != nil {
		return DNSRecord{}, 0, err
	}
	r, err := scanDNSRecord(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsRecordColumns+` FROM dns_records WHERE id = ?`), id))
	if err != nil {
		return DNSRecord{}, 0, err
	}
	return r, rev, tx.Commit()
}

// DeleteDNSRecord 删除记录并记录草稿。
func (db *DB) DeleteDNSRecord(ctx context.Context, id string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var domain, typ string
	err = tx.QueryRowContext(ctx, db.Rebind(`DELETE FROM dns_records WHERE id = ? RETURNING domain, type`), id).Scan(&domain, &typ)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	rev, err := db.recordDraft(ctx, tx, "dns_record", id, "delete", fmt.Sprintf("删除本地记录「%s %s」", domain, typ))
	if err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// ImportDNSRecords 在一个事务里批量插入：与已有记录或本批前面条目 (domain, type, value) 相同的跳过。
// 至少插入一条时记录一条草稿变更；rev 为 0 表示没有改动。
func (db *DB) ImportDNSRecords(ctx context.Context, items []NewDNSRecord) (added, skipped int, rev int64, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, db.Rebind(`SELECT domain, type, value FROM dns_records`))
	if err != nil {
		return 0, 0, 0, err
	}
	have := map[string]bool{}
	for rows.Next() {
		var d, t, v string
		if err := rows.Scan(&d, &t, &v); err != nil {
			rows.Close()
			return 0, 0, 0, err
		}
		have[d+"\x00"+t+"\x00"+v] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, 0, err
	}
	rows.Close()
	now := NowMillis()
	for _, in := range items {
		key := in.Domain + "\x00" + in.Type + "\x00" + in.Value
		if have[key] {
			skipped++
			continue
		}
		have[key] = true
		id, err := NewID()
		if err != nil {
			return 0, 0, 0, err
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO dns_records (`+dnsRecordColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
			id, in.Domain, in.Type, in.Value, in.TTL, in.Enabled, now, now); err != nil {
			return 0, 0, 0, err
		}
		added++
	}
	if added == 0 {
		return 0, skipped, 0, nil
	}
	rev, err = db.recordDraft(ctx, tx, "dns_record", "", "create", fmt.Sprintf("从 hosts 导入 %d 条本地记录", added))
	if err != nil {
		return 0, 0, 0, err
	}
	return added, skipped, rev, tx.Commit()
}

// —— 过滤列表（运行时数据，不写草稿） ——

// DNSFilter 是 dns_filters 的一行（不含缓存内容）。
type DNSFilter struct {
	ID             string
	Name           string
	URL            string
	Format         string // adguard / hosts
	Enabled        bool
	Entries        int
	LastUpdated    *int64
	CreatedAt      int64
	UpdatedAt      int64
	RefreshVersion int64 // 地址/格式变更或刷新写回后递增，过期的下载结果不能写回
}

// NewDNSFilter 是可写字段。
type NewDNSFilter struct {
	Name, URL, Format string
	Enabled           bool
}

func (f DNSFilter) writable() NewDNSFilter {
	return NewDNSFilter{Name: f.Name, URL: f.URL, Format: f.Format, Enabled: f.Enabled}
}

const dnsFilterColumns = `id, name, url, format, enabled, entries, last_updated, created_at, updated_at, refresh_version`

const dupFilterMsg = "已存在相同地址的过滤列表"

func scanDNSFilter(row interface{ Scan(...any) error }) (DNSFilter, error) {
	var f DNSFilter
	var last sql.NullInt64
	err := row.Scan(&f.ID, &f.Name, &f.URL, &f.Format, &f.Enabled, &f.Entries, &last, &f.CreatedAt, &f.UpdatedAt, &f.RefreshVersion)
	if err != nil {
		return DNSFilter{}, err
	}
	if last.Valid {
		f.LastUpdated = &last.Int64
	}
	return f, nil
}

// ListDNSFilters 按创建时间返回全部过滤列表。
func (db *DB) ListDNSFilters(ctx context.Context) ([]DNSFilter, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT `+dnsFilterColumns+` FROM dns_filters ORDER BY created_at, id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DNSFilter{}
	for rows.Next() {
		f, err := scanDNSFilter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetDNSFilter 按 ID 读；不存在返回 ErrNotFound。
func (db *DB) GetDNSFilter(ctx context.Context, id string) (DNSFilter, error) {
	f, err := scanDNSFilter(db.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsFilterColumns+` FROM dns_filters WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSFilter{}, ErrNotFound
	}
	return f, err
}

func (db *DB) checkDNSFilterURL(ctx context.Context, tx *sql.Tx, url, exceptID string) error {
	var existing string
	err := tx.QueryRowContext(ctx, db.Rebind(`SELECT id FROM dns_filters WHERE url = ? AND id <> ?`), url, exceptID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return conflictf(dupFilterMsg)
}

// CreateDNSFilter 插入过滤列表（entries 0、从未刷新）。
func (db *DB) CreateDNSFilter(ctx context.Context, in NewDNSFilter) (DNSFilter, error) {
	id, err := NewID()
	if err != nil {
		return DNSFilter{}, err
	}
	now := NowMillis()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSFilter{}, err
	}
	defer tx.Rollback()
	if err := db.checkDNSFilterURL(ctx, tx, in.URL, ""); err != nil {
		return DNSFilter{}, err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO dns_filters (id, name, url, format, enabled, entries, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 0, ?, ?)`),
		id, in.Name, in.URL, in.Format, in.Enabled, now, now); err != nil {
		return DNSFilter{}, db.dnsUniqueError(err, dupFilterMsg)
	}
	f, err := scanDNSFilter(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsFilterColumns+` FROM dns_filters WHERE id = ?`), id))
	if err != nil {
		return DNSFilter{}, err
	}
	return f, tx.Commit()
}

// UpdateDNSFilter 整体替换可写字段；地址或格式变化时清空缓存内容和刷新状态
// （旧内容不再对应这个列表）并递增 refresh_version。并发修改返回 ErrStale。
func (db *DB) UpdateDNSFilter(ctx context.Context, id string, expect DNSFilter, in NewDNSFilter) (DNSFilter, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return DNSFilter{}, err
	}
	defer tx.Rollback()
	cur, err := scanDNSFilter(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsFilterColumns+` FROM dns_filters WHERE id = ?`+db.forUpdate()), id))
	if errors.Is(err, sql.ErrNoRows) {
		return DNSFilter{}, ErrNotFound
	}
	if err != nil {
		return DNSFilter{}, err
	}
	if cur.writable() != expect.writable() {
		return DNSFilter{}, ErrStale
	}
	if err := db.checkDNSFilterURL(ctx, tx, in.URL, id); err != nil {
		return DNSFilter{}, err
	}
	now := NowMillis()
	if in.URL != cur.URL || in.Format != cur.Format {
		_, err = tx.ExecContext(ctx, db.Rebind(`UPDATE dns_filters SET name = ?, url = ?, format = ?, enabled = ?, entries = 0, last_updated = NULL,
			content = NULL, refresh_version = refresh_version + 1, updated_at = ? WHERE id = ?`), in.Name, in.URL, in.Format, in.Enabled, now, id)
	} else {
		_, err = tx.ExecContext(ctx, db.Rebind(`UPDATE dns_filters SET name = ?, enabled = ?, updated_at = ? WHERE id = ?`), in.Name, in.Enabled, now, id)
	}
	if err != nil {
		return DNSFilter{}, db.dnsUniqueError(err, dupFilterMsg)
	}
	f, err := scanDNSFilter(tx.QueryRowContext(ctx, db.Rebind(`SELECT `+dnsFilterColumns+` FROM dns_filters WHERE id = ?`), id))
	if err != nil {
		return DNSFilter{}, err
	}
	return f, tx.Commit()
}

// DeleteDNSFilter 删除过滤列表。
func (db *DB) DeleteDNSFilter(ctx context.Context, id string) error {
	res, err := db.ExecContext(ctx, db.Rebind(`DELETE FROM dns_filters WHERE id = ?`), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateDNSFilterRefresh 写回刷新结果（规范化内容、条数、时间）。
// expected.RefreshVersion 与库里不同（期间改了地址/格式或已被另一次刷新写回）返回 ErrStale。
func (db *DB) UpdateDNSFilterRefresh(ctx context.Context, expected DNSFilter, content []byte, entries int) (DNSFilter, error) {
	now := NowMillis()
	f, err := scanDNSFilter(db.QueryRowContext(ctx, db.Rebind(`
		UPDATE dns_filters SET content = ?, entries = ?, last_updated = ?, updated_at = ?, refresh_version = refresh_version + 1
		WHERE id = ? AND refresh_version = ? RETURNING `+dnsFilterColumns),
		content, entries, now, now, expected.ID, expected.RefreshVersion))
	if errors.Is(err, sql.ErrNoRows) {
		if _, gerr := db.GetDNSFilter(ctx, expected.ID); errors.Is(gerr, ErrNotFound) {
			return DNSFilter{}, ErrNotFound
		}
		return DNSFilter{}, ErrStale
	}
	return f, err
}

// EnabledDNSFilterContents 返回已启用且刷新过的过滤列表的规范化内容（DNS 前端加载用）。
func (db *DB) EnabledDNSFilterContents(ctx context.Context) ([][]byte, error) {
	rows, err := db.QueryContext(ctx, db.Rebind(`SELECT content FROM dns_filters WHERE enabled = ? AND content IS NOT NULL ORDER BY created_at, id`), true)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]byte{}
	for rows.Next() {
		var c []byte
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// —— 已应用的配置 ——

// AppliedSource 返回草稿基线修订（最近一次成功应用）的资源导出原文；从未应用过返回 ErrNotFound。
func (db *DB) AppliedSource(ctx context.Context) ([]byte, error) {
	var source string
	err := db.QueryRowContext(ctx, db.Rebind(
		`SELECT source FROM config_revisions WHERE id = (SELECT base_revision FROM draft_state WHERE id = 1)`)).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return []byte(source), nil
}
