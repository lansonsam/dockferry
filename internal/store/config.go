// Package store 是持久化层，支持 SQLite（默认，单文件）和 PostgreSQL。
//
// 数据库在首次初始化时选定（POST /setup/complete 的 database 字段），选择结果保存在
// <数据目录>/database.json；也可以用环境变量 DOCKFERRY_DB_DRIVER / DOCKFERRY_DB_DSN
// 固定，此时初始化向导不能再改。各接口模块将来只拿到自己那几张表的窄接口，由 app 注入。
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
)

type Driver string

const (
	SQLite   Driver = "sqlite"
	Postgres Driver = "postgres"
)

// Config 是数据库选择。SQLite 的 DSN 是文件路径：留空表示 <数据目录>/dockferry.db，
// 相对路径相对于数据目录（不是启动时的工作目录）；初始化时会保存为绝对路径。
type Config struct {
	Driver Driver `json:"driver"`
	DSN    string `json:"dsn,omitempty"`
}

var ErrInvalidConfig = errors.New("invalid database config")

func (c Config) Validate() error {
	switch c.Driver {
	case SQLite:
		if strings.ContainsAny(c.DSN, "?#") {
			return fmt.Errorf("%w: sqlite 只接受文件路径", ErrInvalidConfig)
		}
		return nil
	case Postgres:
		if c.DSN == "" {
			return fmt.Errorf("%w: postgres 需要连接串", ErrInvalidConfig)
		}
		if _, err := pgx.ParseConfig(c.DSN); err != nil {
			return fmt.Errorf("%w: postgres 连接串格式不正确", ErrInvalidConfig)
		}
		return nil
	default:
		return fmt.Errorf("%w: driver 只能是 sqlite 或 postgres", ErrInvalidConfig)
	}
}

// Describe 返回不含密码的描述，用于日志和接口。
func (c Config) Describe(dataDir string) string {
	switch c.Driver {
	case SQLite:
		return "sqlite " + c.sqlitePath(dataDir)
	case Postgres:
		if pc, err := pgx.ParseConfig(c.DSN); err == nil {
			return fmt.Sprintf("postgres %s@%s:%d/%s", pc.User, pc.Host, pc.Port, pc.Database)
		}
		return "postgres"
	}
	return string(c.Driver)
}

func (c Config) sqlitePath(dataDir string) string {
	switch {
	case c.DSN == "":
		return filepath.Join(dataDir, "dockferry.db")
	case filepath.IsAbs(c.DSN):
		return filepath.Clean(c.DSN)
	default:
		return filepath.Join(dataDir, c.DSN)
	}
}

// normalized 返回要落盘的配置：SQLite 路径解析为绝对路径，重启时不受工作目录影响。
func (c Config) normalized(dataDir string) Config {
	if c.Driver == SQLite {
		c.DSN = c.sqlitePath(dataDir)
	}
	return c
}

// configFromEnv 读取 DOCKFERRY_DB_DRIVER / DOCKFERRY_DB_DSN；未设置时返回 nil。
func configFromEnv() (*Config, error) {
	driver := os.Getenv("DOCKFERRY_DB_DRIVER")
	if driver == "" {
		if os.Getenv("DOCKFERRY_DB_DSN") != "" {
			return nil, errors.New("DOCKFERRY_DB_DSN 需要同时设置 DOCKFERRY_DB_DRIVER")
		}
		return nil, nil
	}
	c := &Config{Driver: Driver(driver), DSN: os.Getenv("DOCKFERRY_DB_DSN")}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("DOCKFERRY_DB_DRIVER/DSN: %w", err)
	}
	return c, nil
}

func configPath(dataDir string) string { return filepath.Join(dataDir, "database.json") }

func loadConfig(dataDir string) (*Config, error) {
	data, err := os.ReadFile(configPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("database.json: %w", err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("database.json: %w", err)
	}
	return &c, nil
}

// saveConfig 原子写入 database.json（0600，连接串里可能有密码）。
func saveConfig(dataDir string, c Config) error {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, ".database-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(c)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), configPath(dataDir))
}
