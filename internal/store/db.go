package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"modernc.org/sqlite" // driver "sqlite"，纯 Go，无需 cgo
	sqlite3 "modernc.org/sqlite/lib"
)

// DB 包装 *sql.DB，记住方言，供各模块写 SQL 时转换占位符。
type DB struct {
	*sql.DB
	driver Driver
	desc   string
}

func (db *DB) Driver() Driver { return db.driver }

// Describe 返回不含密码的连接描述。
func (db *DB) Describe() string { return db.desc }

// Rebind 把 SQL 里的 ? 占位符换成当前方言的写法（postgres 用 $1, $2…）。
// 不处理字符串字面量里的 ?，SQL 里请只用参数传值。
func (db *DB) Rebind(query string) string {
	if db.driver != Postgres {
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ServerVersion 返回数据库版本字符串。
func (db *DB) ServerVersion(ctx context.Context) (string, error) {
	q := "SELECT sqlite_version()"
	if db.driver == Postgres {
		q = "SHOW server_version"
	}
	var v string
	err := db.QueryRowContext(ctx, q).Scan(&v)
	return v, err
}

// PostgreSQL 最低版本（server_version_num）：需要 IDENTITY 列、ON CONFLICT 和 JSONB。
const minPostgres = 120000

// open 打开数据库、检查连接参数并执行迁移。
func open(ctx context.Context, c Config, dataDir string, createSQLite bool) (*DB, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	var sqlDB *sql.DB
	switch c.Driver {
	case SQLite:
		path := c.sqlitePath(dataDir)
		mode := "rw"
		if createSQLite {
			mode = "rwc"
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return nil, err
			}
			// 先以 0600 建空文件：SQLite 之后创建的 -wal / -shm 会沿用主文件的权限。
			f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
			if err != nil {
				return nil, fmt.Errorf("创建 SQLite 数据库文件: %w", err)
			}
			f.Close()
		} else if _, err := os.Stat(path); err != nil {
			// mode=rw 打开不存在的文件只会在第一次查询时报错，这里提前给出明确原因。
			return nil, fmt.Errorf("SQLite 数据库文件不存在或不可访问: %w", err)
		}
		// 外键、WAL、NORMAL 同步（WAL 下安全且更快）和忙等待；路径做 URL 转义以支持空格和中文。
		// busy_timeout 必须最先设置，否则切换 WAL 时遇到别的进程持锁会直接报 SQLITE_BUSY。
		// _txlock=immediate：事务一开始就拿写锁，多个进程同时迁移时后来者会等待，而不是读到旧版本后撞车。
		dsn := "file:" + (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath() + "?mode=" + mode +
			"&_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
		var err error
		if sqlDB, err = sql.Open("sqlite", dsn); err != nil {
			return nil, err
		}
		sqlDB.SetMaxOpenConns(1) // SQLite 单写者，串行化避免 SQLITE_BUSY
	case Postgres:
		pc, err := pgx.ParseConfig(c.DSN)
		if err != nil {
			return nil, fmt.Errorf("%w: postgres 连接串格式不正确", ErrInvalidConfig)
		}
		if pc.RuntimeParams["application_name"] == "" {
			pc.RuntimeParams["application_name"] = "dockferry"
		}
		if pc.ConnectTimeout == 0 {
			pc.ConnectTimeout = 10 * time.Second
		}
		sqlDB = stdlib.OpenDB(*pc)
		sqlDB.SetMaxOpenConns(10)
		sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	}
	db := &DB{DB: sqlDB, driver: c.Driver, desc: c.Describe(dataDir)}
	if err := db.ping(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("连接数据库失败: %w", err)
	}
	if err := db.check(ctx, c, dataDir); err != nil {
		db.Close()
		return nil, err
	}
	if err := db.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("数据库迁移失败: %w", err)
	}
	return db, nil
}

// ping 确认可连接。SQLite 建立连接时要切换 WAL，这一步遇到别的进程持锁时会跳过 busy_timeout
// 直接返回 SQLITE_BUSY，所以在打开阶段对 BUSY 短暂重试（最多 5 秒，且不超过 ctx）。
func (db *DB) ping(ctx context.Context) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := db.PingContext(ctx)
		var se *sqlite.Error
		if err == nil || db.driver != SQLite || !errors.As(err, &se) || se.Code()&0xff != sqlite3.SQLITE_BUSY || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// restrictSQLiteFiles 把数据库文件及 -wal / -shm 收紧为 0600：里面有订阅地址和节点密钥。
// 设置失败或设置后仍对组/其他用户开放时拒绝启动（例如挂载的文件系统不支持权限）。
// Windows 的权限由 ACL 决定，chmod 只影响只读属性，这里跳过，由数据目录所在位置的 ACL 负责。
func restrictSQLiteFiles(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0600); err != nil {
			if errors.Is(err, os.ErrNotExist) && p != path {
				continue
			}
			return fmt.Errorf("无法把 %s 权限设为 0600: %w", p, err)
		}
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if fi.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("%s 权限为 %v，无法限制为仅当前用户可读写；请把数据目录放在支持权限的本地文件系统", p, fi.Mode().Perm())
		}
	}
	return nil
}

// check 确认连接参数真的生效，避免在不满足要求的库上建表。
func (db *DB) check(ctx context.Context, c Config, dataDir string) error {
	switch db.driver {
	case SQLite:
		var fk int
		if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
			return fmt.Errorf("SQLite 外键约束未启用 (%v)", err)
		}
		var journal string
		if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil {
			return err
		}
		if !strings.EqualFold(journal, "wal") {
			// 网络文件系统等不支持 WAL 时会退回其他模式；共享内存不可靠，不在这种位置上运行。
			return fmt.Errorf("SQLite 无法启用 WAL（当前 %s），请把数据目录放在本地磁盘", journal)
		}
		if err := restrictSQLiteFiles(c.sqlitePath(dataDir)); err != nil {
			return err
		}
	case Postgres:
		var num int
		if err := db.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&num); err != nil {
			return err
		}
		if num < minPostgres {
			return fmt.Errorf("PostgreSQL 版本过低（%d），至少需要 12", num)
		}
	}
	return nil
}
