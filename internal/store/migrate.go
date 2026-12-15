package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"dockferry.local/core/internal/buildinfo"
)

// migration 是一个版本的建表语句。两种方言共用同一份 SQL 时只填 SQL（可用 schema.go 的占位符）；
// 不兼容时分别填 SQLite / Postgres。只追加，不修改已发布的迁移。
type migration struct {
	Version  int
	SQL      []string
	SQLite   []string
	Postgres []string
}

var migrations = []migration{
	{
		Version: 1,
		SQL: []string{
			// 通用键值表：安装 ID、初始化时间、创建时的版本等。
			`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		},
	},
	{Version: 2, SQL: schemaV2},
	{Version: 3, SQL: schemaV3},
	{Version: 4, SQL: []string{
		`ALTER TABLE rulesets ADD COLUMN content {BLOB}`,
		`ALTER TABLE rulesets ADD COLUMN refresh_version BIGINT NOT NULL DEFAULT 0`,
		// 旧刷新只记录元数据，不能证明有可用的缓存内容。
		`UPDATE rulesets SET entries = 0, last_updated = NULL`,
	}},
	// v5：容器在代理网络里的固定地址。路由规则按来源 IP 匹配容器，地址必须稳定；
	// 容器被 compose 重建（ID 变化）后按名字找回同一个地址重新接入。
	{Version: 5, SQL: []string{
		`ALTER TABLE container_policies ADD COLUMN ip TEXT NOT NULL DEFAULT ''`,
	}},
	// v6：过滤列表缓存解析后的拦截域名（DNS 前端加载用）和并发校验版本，做法同 v4。
	{Version: 6, SQL: []string{
		`ALTER TABLE dns_filters ADD COLUMN content {BLOB}`,
		`ALTER TABLE dns_filters ADD COLUMN refresh_version BIGINT NOT NULL DEFAULT 0`,
		// 旧数据没有缓存内容，条数和刷新时间不能证明前端有可用的列表。
		`UPDATE dns_filters SET entries = 0, last_updated = NULL`,
	}},
	// v7：binary 规则集的缓存从原始 .srs 二进制改为反编译后的源 JSON——缓存的唯一用途是
	// /rules/test 本地展开 geosite/geoip/rule_set，面板不重实现二进制格式。
	// 旧缓存是二进制，预演无法展开；清空后下次刷新写回 JSON。source 格式本来就是 JSON，不受影响。
	// sing-box 运行时不读面板缓存（远程规则集由内核自行下载），清空不影响已应用的配置。
	{Version: 7, SQL: []string{
		`UPDATE rulesets SET content = NULL, entries = 0, last_updated = NULL WHERE format = 'binary'`,
	}},
	// 旧接管记录不能授权销毁同名实例。旧策略组默认不排除节点。
	{Version: 8, SQL: []string{
		`ALTER TABLE container_policies ADD COLUMN container_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE container_policies ADD COLUMN network_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE proxy_groups ADD COLUMN exclude_filter TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE proxy_groups ADD COLUMN selection_epoch TEXT NOT NULL DEFAULT ''`,
	}},
}

func (m migration) statements(d Driver) []string {
	src := m.SQL
	switch {
	case d == SQLite && m.SQLite != nil:
		src = m.SQLite
	case d == Postgres && m.Postgres != nil:
		src = m.Postgres
	}
	out := make([]string, len(src))
	for i, s := range src {
		out[i] = expand(d, s)
	}
	return out
}

// LatestSchema 是本程序支持的最高结构版本。
func LatestSchema() int { return migrations[len(migrations)-1].Version }

// SchemaVersion 返回已执行的最高迁移版本。
func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&v)
	return v, err
}

// 多个 DockFerry 实例连同一个 PostgreSQL 时，用事务级咨询锁串行化迁移。
const pgMigrateLock = 0x646f636b666572 // "dockfer"

// migrate 按版本顺序执行未执行过的迁移，每个版本一个事务；可重复调用，也可并发调用。
func (db *DB) migrate(ctx context.Context) error {
	if err := db.ensureMigrationsTable(ctx); err != nil {
		return err
	}
	current, err := db.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	if current > LatestSchema() {
		return fmt.Errorf("数据库结构版本 %d 比本程序支持的 %d 新，请升级 DockFerry", current, LatestSchema())
	}
	for _, m := range migrations {
		if m.Version <= current {
			continue
		}
		if err := db.apply(ctx, m); err != nil {
			return err
		}
	}
	return db.seedMeta(ctx)
}

// ensureMigrationsTable 建版本表。PostgreSQL 上并发的 CREATE TABLE IF NOT EXISTS 也可能撞上系统目录唯一约束，所以同样加锁。
func (db *DB) ensureMigrationsTable(ctx context.Context) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if db.driver == Postgres {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(pgMigrateLock)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) apply(ctx context.Context, m migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 串行化：PostgreSQL 用咨询锁；SQLite 的事务以 BEGIN IMMEDIATE 开始（见 db.go 的 _txlock），已持有写锁。
	if db.driver == Postgres {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(pgMigrateLock)); err != nil {
			return err
		}
	}
	// 拿到锁后再确认一次，别的实例可能刚执行完这个版本。
	var n int
	if err := tx.QueryRowContext(ctx, db.Rebind(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`), m.Version).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for i, stmt := range m.statements(db.driver) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("迁移 %d 第 %d 条: %w", m.Version, i+1, err)
		}
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`),
		m.Version, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// seedMeta 写入只在第一次初始化时确定的元数据。
//
// 三个键在同一个事务里按固定顺序写入，要么全部来自同一次初始化，要么都不写。
// 已存在的键不覆盖；如果只缺其中几个（例如旧版本只写过 install_id），只补缺的那几个。
func (db *DB) seedMeta(ctx context.Context) error {
	id, err := NewID()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, kv := range [][2]string{
		{"install_id", id},
		{"created_at", strconv.FormatInt(NowMillis(), 10)},
		{"created_version", buildinfo.Version},
	} {
		if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`), kv[0], kv[1]); err != nil {
			return fmt.Errorf("写入 meta: %w", err)
		}
	}
	return tx.Commit()
}

// Meta 读取 meta 表的一个键；不存在时返回 ""。
func (db *DB) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := db.QueryRowContext(ctx, db.Rebind(`SELECT value FROM meta WHERE key = ?`), key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// NewID 生成业务表的 TEXT 主键：16 位小写十六进制（64 位随机）。
func NewID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// NowMillis 是写入时间列的统一取值：UTC 毫秒时间戳。
func NowMillis() int64 { return time.Now().UnixMilli() }
