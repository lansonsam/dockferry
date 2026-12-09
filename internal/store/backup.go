package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// 备份仓库（internal/api/backup）：按表导出资源行、在一个事务里整体替换导入。
// store 只负责“表 ↔ 行”的通用转换和列白名单；哪些字段要脱敏、脱敏后的密钥如何保留
// 由 api/backup 决定（通过 Prepare 回调在同一事务里完成）。
//
// 行格式与 config_revisions.source 一致：键是列名，JSON 列已解析，布尔列是 true/false，
// 时间是毫秒时间戳，rulesets.content 是 {"base64": "..."}。

// BackupTables 是备份覆盖的资源表；顺序即导入时的插入顺序（父表在前）。
// subscription_history 是运行记录，不备份（删除订阅时级联清除）。
var BackupTables = []string{
	"subscriptions", "nodes", "proxy_groups", "rules", "rulesets",
	"dns_servers", "dns_rules", "dns_records", "dns_filters",
	"container_policies",
}

var backupBool = map[string][]string{
	"subscriptions":      {"enabled"},
	"nodes":              {"enabled"},
	"rules":              {"enabled", "invert"},
	"rulesets":           {"builtin"},
	"dns_servers":        {"enabled"},
	"dns_rules":          {"enabled", "disable_cache"},
	"dns_records":        {"enabled"},
	"dns_filters":        {"enabled"},
	"container_policies": {"proxied"},
}

var backupJSON = map[string][]string{
	"subscriptions": {"usage"},
	"nodes":         {"options"},
	"proxy_groups":  {"members"},
	"rules":         {"match_values", "conditions"},
	"dns_rules":     {"match_values"},
}

var backupOrder = map[string]string{
	"subscriptions": "created_at, id", "nodes": "position, id", "proxy_groups": "position, id",
	"rules": "position, id", "rulesets": "created_at, id", "dns_servers": "position, id",
	"dns_rules": "position, id", "dns_records": "created_at, id", "dns_filters": "created_at, id",
	"container_policies": "name",
}

// BackupRow 是一张表的一行（列名 → 值）。
type BackupRow = map[string]any

// BackupData 是导出的原始数据（未脱敏）。
type BackupData struct {
	SchemaVersion int
	Tables        map[string][]BackupRow
	Settings      map[string]json.RawMessage // 只含存在的 key
}

// InvalidError 表示导入数据本身有问题，Error() 直接面向用户（不含字段值）。
type InvalidError struct{ Message string }

func (e *InvalidError) Error() string { return e.Message }

func invalidf(format string, args ...any) error {
	return &InvalidError{Message: fmt.Sprintf(format, args...)}
}

// ExportBackup 在一个只读事务里导出全部备份表和指定的 settings key。
func (db *DB) ExportBackup(ctx context.Context, settingsKeys []string) (BackupData, error) {
	out := BackupData{Tables: map[string][]BackupRow{}, Settings: map[string]json.RawMessage{}}
	v, err := db.SchemaVersion(ctx)
	if err != nil {
		return out, err
	}
	out.SchemaVersion = v
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: db.Driver() == Postgres})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	for _, t := range BackupTables {
		rows, err := db.backupRows(ctx, tx, t)
		if err != nil {
			return out, err
		}
		out.Tables[t] = rows
	}
	for _, key := range settingsKeys {
		var raw string
		err := tx.QueryRowContext(ctx, db.Rebind(`SELECT value FROM settings WHERE key = ?`), key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("读取 settings.%s: %w", key, err)
		}
		if !json.Valid([]byte(raw)) {
			return out, fmt.Errorf("settings.%s 不是合法 JSON", key)
		}
		out.Settings[key] = json.RawMessage(raw)
	}
	return out, tx.Commit()
}

func (db *DB) backupRows(ctx context.Context, tx *sql.Tx, table string) ([]BackupRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+table+` ORDER BY `+backupOrder[table])
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []BackupRow{}
	for rows.Next() {
		cells := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := BackupRow{}
		for i, c := range cols {
			v, err := exportCell(table, c, cells[i])
			if err != nil {
				return nil, err
			}
			row[c] = v
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func exportCell(table, col string, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if table == "rulesets" && col == "content" {
		if b, ok := v.([]byte); ok {
			return map[string]string{"base64": base64.StdEncoding.EncodeToString(b)}, nil
		}
	}
	if b, ok := v.([]byte); ok {
		v = string(b)
	}
	if slices.Contains(backupBool[table], col) {
		switch t := v.(type) {
		case int64:
			return t != 0, nil
		case bool:
			return t, nil
		}
		return nil, fmt.Errorf("%s.%s 不是布尔值", table, col)
	}
	if slices.Contains(backupJSON[table], col) {
		if s, ok := v.(string); ok {
			var parsed any
			if err := json.Unmarshal([]byte(s), &parsed); err != nil {
				return nil, fmt.Errorf("%s.%s 不是合法 JSON", table, col)
			}
			return parsed, nil
		}
	}
	return v, nil
}

// BackupImport 描述一次导入：Tables 里出现的表整体替换，Settings 里出现的 key 覆盖；
// 其余表和 key 保持不变。
type BackupImport struct {
	Tables   map[string][]BackupRow
	Settings map[string]json.RawMessage
	Summary  string // 草稿变更说明
	// Prepare 在事务内、删除旧数据之前调用；existing 是将被替换的表的当前内容。
	// 用于把脱敏备份里为空的密钥换回库里的原值。返回错误则整体回滚。
	Prepare func(existing map[string][]BackupRow) error
}

// ImportBackup 在一个写事务里替换资源表、写设置并记录草稿，返回新的草稿 revision。
// 任一行写入失败整体回滚；列名按表的真实列做白名单，不拼接未知列。
func (db *DB) ImportBackup(ctx context.Context, in BackupImport) (int64, error) {
	for t := range in.Tables {
		if !slices.Contains(BackupTables, t) {
			return 0, invalidf("备份里有不支持的表 %q", t)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	columns := map[string][]string{}
	existing := map[string][]BackupRow{}
	for _, t := range BackupTables {
		if _, ok := in.Tables[t]; !ok {
			continue
		}
		cols, err := tableColumns(ctx, tx, t)
		if err != nil {
			return 0, err
		}
		columns[t] = cols
		if existing[t], err = db.backupRows(ctx, tx, t); err != nil {
			return 0, err
		}
	}
	if in.Prepare != nil {
		if err := in.Prepare(existing); err != nil {
			return 0, err
		}
	}
	for i := len(BackupTables) - 1; i >= 0; i-- {
		t := BackupTables[i]
		if _, ok := in.Tables[t]; !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+t); err != nil {
			return 0, fmt.Errorf("清空 %s: %w", t, err)
		}
	}
	for _, t := range BackupTables {
		for i, row := range in.Tables[t] {
			if err := db.importRow(ctx, tx, t, columns[t], i+1, row); err != nil {
				return 0, err
			}
		}
	}
	for key, value := range in.Settings {
		if !json.Valid(value) {
			return 0, invalidf("备份里的设置 %s 不是合法 JSON", key)
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`),
			key, string(value), NowMillis()); err != nil {
			return 0, fmt.Errorf("写入 settings.%s: %w", key, err)
		}
	}
	rev, err := db.recordDraft(ctx, tx, "backup", "", "update", in.Summary)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return rev, nil
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+table+` WHERE 1 = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return rows.Columns()
}

func (db *DB) importRow(ctx context.Context, tx *sql.Tx, table string, allowed []string, n int, row BackupRow) error {
	cols := make([]string, 0, len(row))
	for c := range row {
		if !slices.Contains(allowed, c) {
			return invalidf("备份里 %s 第 %d 行有未知字段 %q", table, n, c)
		}
		cols = append(cols, c)
	}
	if len(cols) == 0 {
		return invalidf("备份里 %s 第 %d 行是空的", table, n)
	}
	slices.Sort(cols)
	args := make([]any, len(cols))
	for i, c := range cols {
		v, err := importCell(table, c, row[c])
		if err != nil {
			return invalidf("备份里 %s 第 %d 行字段 %s %s", table, n, c, err.Error())
		}
		args[i] = v
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
	stmt := `INSERT INTO ` + table + ` (` + strings.Join(cols, ", ") + `) VALUES (` + marks + `)`
	if _, err := tx.ExecContext(ctx, db.Rebind(stmt), args...); err != nil {
		// 驱动错误可能带约束名，但不含字段值；仍只给用户一句概括，原因留在错误链里。
		return &InvalidError{Message: fmt.Sprintf("备份里 %s 第 %d 行无法写入（字段缺失、类型不对或与其他行重复）", table, n)}
	}
	return nil
}

// importCell 校验并转换导入值的类型；err 文本拼在“字段 x”后面。
func importCell(table, col string, v any) (any, error) {
	if num, ok := v.(json.Number); ok {
		if i, err := num.Int64(); err == nil {
			v = i
		} else if f, err := num.Float64(); err == nil {
			v = f
		} else {
			return nil, errors.New("不是合法数字")
		}
	}
	if v == nil {
		return nil, nil
	}
	if table == "rulesets" && col == "content" {
		m, ok := v.(map[string]any)
		s, isString := m["base64"].(string)
		if !ok || len(m) != 1 || !isString {
			return nil, errors.New(`应为 {"base64": "..."}`)
		}
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, errors.New("不是合法的 base64")
		}
		return b, nil
	}
	if slices.Contains(backupBool[table], col) {
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, errors.New("应为布尔值")
	}
	if slices.Contains(backupJSON[table], col) {
		switch v.(type) {
		case map[string]any, []any:
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, errors.New("无法序列化")
			}
			return string(raw), nil
		}
		return nil, errors.New("应为 JSON 对象或数组")
	}
	switch v.(type) {
	case string, int64, float64:
		return v, nil
	}
	return nil, errors.New("类型不正确")
}
