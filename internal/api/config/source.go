package config

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"dockferry.local/core/internal/store"
)

// 资源导出格式（config_revisions.source，M6 的 backup/export 复用）：
//
//	{
//	  "version": 1,
//	  "tables": {
//	    "subscriptions":      [ {列名: 值, ...}, ... ],
//	    "subscription_history": [...],
//	    "nodes": [...], "proxy_groups": [...], "rules": [...], "rulesets": [...],
//	    "dns_servers": [...], "dns_rules": [...], "dns_records": [...],
//	    "settings": { "general": {...}, "dns": {...}, "override": {...} }
//	  }
//	}
//
// 约定：行内键就是数据库列名（snake_case）；JSON 列已解析为结构；布尔列是 true/false；
// 时间列是毫秒时间戳。settings 只包含参与配置生成的三个键（general/dns/override），
// access/autojoin 等运维设置不属于配置快照，不会被 discard 或恢复覆盖。
const sourceVersion = 1

// snapshotTables 是导出/恢复覆盖的资源表（settings 单列处理，不在这里）。
// 顺序即恢复时的插入顺序（父表在前）。
// dns_filters 不在其中：过滤列表是 DNS 前端的运行时数据（立即生效、不写草稿），缓存内容可能有几 MB，
// 不该随每次应用存一份，丢弃草稿或恢复快照也不该把它倒回去。旧快照里的 dns_filters 段恢复时忽略。
var snapshotTables = []string{
	"subscriptions", "subscription_history", "nodes",
	"proxy_groups", "rules", "rulesets",
	"dns_servers", "dns_rules", "dns_records",
}

// jsonColumns 记录各表中存放 JSON 的列：扫描时从文本解析，恢复时重新序列化。
var jsonColumns = map[string]map[string]bool{
	"subscriptions": {"usage": true, "rename_rules": false},
	"nodes":         {"options": true},
	"proxy_groups":  {"members": true},
	"rules":         {"match_values": true, "conditions": true},
	"dns_rules":     {"match_values": true},
}

// boolColumns 记录布尔列：SQLite 读出来是 0/1 整数，导出统一转成 true/false，
// 恢复时 PostgreSQL 也需要真正的布尔值而不是整数。
var boolColumns = map[string]map[string]bool{
	"subscriptions":        {"enabled": true},
	"nodes":                {"enabled": true},
	"rules":                {"enabled": true, "invert": true},
	"rulesets":             {"builtin": true},
	"dns_servers":          {"enabled": true},
	"dns_rules":            {"enabled": true, "disable_cache": true},
	"dns_records":          {"enabled": true},
	"dns_filters":          {"enabled": true},
	"subscription_history": {"ok": true},
	"container_policies":   {"proxied": true},
}

// orderedTables 各表读取时的排序列；无序列表按主键。
var orderColumns = map[string]string{
	"nodes": "position", "proxy_groups": "position", "rules": "position",
	"dns_servers": "position", "dns_rules": "position",
	"subscription_history": "id",
	"subscriptions":        "created_at", "rulesets": "created_at",
	"dns_records": "created_at", "dns_filters": "created_at",
	"container_policies": "name",
}

// scanRows 把一张表的全部行读成 Row 列表（tx 内调用，保证一致性快照）。
func scanRows(ctx context.Context, db *store.DB, tx *sql.Tx, table string) ([]Row, error) {
	order := orderColumns[table]
	if order == "" {
		order = "rowid"
	}
	query := `SELECT * FROM ` + table + ` ORDER BY ` + order
	if order == "rowid" && db.Driver() == store.Postgres {
		query = `SELECT * FROM ` + table
	}
	rows, err := tx.QueryContext(ctx, db.Rebind(query))
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for rows.Next() {
		cells := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := Row{}
		for i, c := range cols {
			row[c] = cellValue(table, c, cells[i])
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// cellValue 把驱动返回的值规范化：[]byte→string、SQLite 布尔 0/1→bool、JSON 列解析为结构。
func cellValue(table, col string, v any) any {
	if v == nil {
		return nil
	}
	if b, ok := v.([]byte); ok {
		if table == "rulesets" && col == "content" {
			return map[string]string{"base64": base64.StdEncoding.EncodeToString(b)}
		}
		v = string(b)
	}
	if boolColumns[table][col] {
		switch t := v.(type) {
		case int64:
			return t != 0
		case float64:
			return t != 0
		case string:
			return t == "1" || t == "true"
		}
		return v
	}
	if jsonColumns[table][col] {
		if s, ok := v.(string); ok && s != "" {
			var parsed any
			if err := json.Unmarshal([]byte(s), &parsed); err == nil {
				return parsed
			}
			// 历史坏数据不解析，保留原文（生成端 optMap 有同样的容错）。
		}
		return v
	}
	return v
}

// readSettings 读 settings 表里的一个键并解析 JSON；不存在/损坏返回 nil。
func readSettings(ctx context.Context, db *store.DB, tx *sql.Tx, key string) map[string]any {
	var raw string
	err := tx.QueryRowContext(ctx, db.Rebind(`SELECT value FROM settings WHERE key = ?`), key).Scan(&raw)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

// exportSource 在一个事务里导出全部资源表（快照/草稿基线用）。
func exportSource(ctx context.Context, db *store.DB, tx *sql.Tx) (map[string]any, error) {
	tables := map[string]any{}
	for _, t := range snapshotTables {
		rows, err := scanRows(ctx, db, tx, t)
		if err != nil {
			return nil, err
		}
		tables[t] = rows
	}
	settings := map[string]any{}
	for _, key := range []string{"general", "dns", "override"} {
		if v := readSettings(ctx, db, tx, key); v != nil {
			settings[key] = v
		}
	}
	tables["settings"] = settings
	return map[string]any{"version": sourceVersion, "tables": tables}, nil
}

// restoreSource 在一个事务里把资源表恢复成 source 快照的状态：
// 先按依赖反序清空子表，再按快照逐行插入。settings 只覆盖快照里出现的键；
// 快照里没有 settings 段时（version 0 兼容）三个配置键全部删除。
func restoreSource(ctx context.Context, db *store.DB, tx *sql.Tx, source map[string]any) error {
	tables, _ := source["tables"].(map[string]any)
	if tables == nil {
		return fmt.Errorf("快照数据缺少 tables 段")
	}
	// 反序删除（子表在前，subscription_history 先于 subscriptions）。
	for i := len(snapshotTables) - 1; i >= 0; i-- {
		if _, err := tx.ExecContext(ctx, db.Rebind(`DELETE FROM `+snapshotTables[i])); err != nil {
			return fmt.Errorf("清空 %s: %w", snapshotTables[i], err)
		}
	}
	for _, t := range snapshotTables {
		arr, _ := tables[t].([]any)
		for _, item := range arr {
			row, _ := item.(map[string]any)
			if row == nil {
				continue
			}
			if err := insertRow(ctx, db, tx, t, row); err != nil {
				return err
			}
		}
	}
	// settings：删除三个配置键，再插入快照里存在的值。
	for _, key := range []string{"general", "dns", "override"} {
		if _, err := tx.ExecContext(ctx, db.Rebind(`DELETE FROM settings WHERE key = ?`), key); err != nil {
			return fmt.Errorf("清空 settings.%s: %w", key, err)
		}
	}
	if settings, ok := tables["settings"].(map[string]any); ok {
		for key, value := range settings {
			raw, err := json.Marshal(value)
			if err != nil {
				return fmt.Errorf("序列化 settings.%s: %w", key, err)
			}
			if _, err := tx.ExecContext(ctx, db.Rebind(
				`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)`), key, string(raw), store.NowMillis()); err != nil {
				return fmt.Errorf("恢复 settings.%s: %w", key, err)
			}
		}
	}
	return nil
}

// insertRow 按行内的列名拼 INSERT；值原样绑定（JSON 列先序列化，布尔保持 bool——
// SQLite 驱动和 pgx 都能正确处理 bool 参数）。
func insertRow(ctx context.Context, db *store.DB, tx *sql.Tx, table string, row map[string]any) error {
	cols := make([]string, 0, len(row))
	for c := range row {
		cols = append(cols, c)
	}
	// 列顺序无所谓但保持确定性，错误信息稳定。
	for i := 0; i < len(cols); i++ {
		for j := i + 1; j < len(cols); j++ {
			if cols[j] < cols[i] {
				cols[i], cols[j] = cols[j], cols[i]
			}
		}
	}
	args := make([]any, len(cols))
	marks := ""
	for i, c := range cols {
		if i > 0 {
			marks += ", "
		}
		marks += "?"
		v := row[c]
		if table == "rulesets" && c == "content" && v != nil {
			switch content := v.(type) {
			case map[string]any:
				encoded, ok := content["base64"].(string)
				if !ok {
					return fmt.Errorf("规则集缓存缺少 base64 内容")
				}
				decoded, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil {
					return fmt.Errorf("解码规则集缓存: %w", err)
				}
				v = decoded
			case string:
				// 旧快照可能直接存储了规则集文本。
				v = []byte(content)
			default:
				return fmt.Errorf("规则集缓存格式无效")
			}
		}
		if jsonColumns[table][c] && v != nil {
			if _, isString := v.(string); !isString {
				raw, err := json.Marshal(v)
				if err != nil {
					return fmt.Errorf("序列化 %s.%s: %w", table, c, err)
				}
				v = string(raw)
			}
		}
		args[i] = v
	}
	stmt := `INSERT INTO ` + table + ` (` + joinComma(cols) + `) VALUES (` + marks + `)`
	if _, err := tx.ExecContext(ctx, db.Rebind(stmt), args...); err != nil {
		return fmt.Errorf("恢复 %s: %w", table, err)
	}
	return nil
}

func joinComma(cols []string) string {
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += ", "
		}
		out += c
	}
	return out
}
