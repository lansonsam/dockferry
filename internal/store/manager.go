package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Manager 负责选择和持有数据库连接：
//   - 启动时：已初始化就按 环境变量 > database.json > 旧版默认 SQLite 打开；
//   - 初始化时：Install 先连通并迁移，再由调用方 Commit 落盘或 Rollback 撤销。
type Manager struct {
	dataDir string
	env     *Config

	mu  sync.RWMutex
	db  *DB
	cfg *Config
}

func NewManager(dataDir string) (*Manager, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	env, err := configFromEnv()
	if err != nil {
		return nil, err
	}
	return &Manager{dataDir: abs, env: env}, nil
}

// Locked 表示数据库由环境变量固定，初始化向导不能选择。
func (m *Manager) Locked() (Driver, bool) {
	if m.env != nil {
		return m.env.Driver, true
	}
	return "", false
}

// OpenExisting 在已初始化的面板启动时调用。打开失败直接报错，不会静默换库或重建。
func (m *Manager) OpenExisting(ctx context.Context) error {
	cfg := m.env
	if cfg == nil {
		saved, err := loadConfig(m.dataDir)
		if err != nil {
			return err
		}
		cfg = saved
	}
	legacy := cfg == nil
	if legacy {
		// v0.1.0 初始化的面板没有 database.json：沿用默认 SQLite 并补写配置。
		cfg = &Config{Driver: SQLite}
	}
	// 早期保存的 SQLite 相对路径按数据目录解析，并改写为绝对路径（环境变量的配置不落盘）。
	rewrite := legacy || (m.env == nil && cfg.normalized(m.dataDir) != *cfg)
	norm := cfg.normalized(m.dataDir)
	cfg = &norm
	db, err := open(ctx, *cfg, m.dataDir, legacy)
	if err != nil {
		return err
	}
	if rewrite {
		if err := saveConfig(m.dataDir, *cfg); err != nil {
			db.Close()
			return fmt.Errorf("保存 database.json: %w", err)
		}
	}
	m.mu.Lock()
	m.db, m.cfg = db, cfg
	m.mu.Unlock()
	return nil
}

var ErrLocked = errors.New("database fixed by environment")

// Pending 是已连通并迁移、但尚未生效的数据库选择。
type Pending struct {
	m   *Manager
	db  *DB
	cfg Config
}

// Install 按选择（nil 表示环境变量或默认 SQLite）连接并迁移，不改变当前状态。
func (m *Manager) Install(ctx context.Context, choice *Config) (*Pending, error) {
	cfg := Config{Driver: SQLite}
	switch {
	case m.env != nil && choice != nil:
		return nil, ErrLocked
	case m.env != nil:
		cfg = *m.env
	case choice != nil:
		cfg = *choice
	}
	cfg = cfg.normalized(m.dataDir)
	db, err := open(ctx, cfg, m.dataDir, true)
	if err != nil {
		return nil, err
	}
	return &Pending{m: m, db: db, cfg: cfg}, nil
}

// DiscardIncomplete 在“管理员未初始化”时启动调用：如果留有 database.json，说明上次初始化
// 在保存数据库选择之后、保存管理员密码之前中断了。策略是撤销这次选择（删除 database.json），
// 让向导重新选择；已经建好的表保留，下次迁移可重复执行。返回是否撤销了。
func (m *Manager) DiscardIncomplete() (bool, error) {
	if m.env != nil {
		return false, nil
	}
	err := os.Remove(configPath(m.dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Commit 写入 database.json（环境变量固定时不写）并让连接生效。
func (p *Pending) Commit() error {
	if p.m.env == nil {
		if err := saveConfig(p.m.dataDir, p.cfg); err != nil {
			p.db.Close()
			return err
		}
	}
	p.m.mu.Lock()
	old := p.m.db
	p.m.db, p.m.cfg = p.db, &p.cfg
	p.m.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return nil
}

// Rollback 撤销 Commit（或丢弃未提交的连接）：删除 database.json 并关闭连接。
// 已在数据库里建好的表保留，下次初始化迁移可重复执行。
func (p *Pending) Rollback() {
	p.m.mu.Lock()
	if p.m.db == p.db {
		p.m.db, p.m.cfg = nil, nil
		if p.m.env == nil {
			_ = os.Remove(configPath(p.m.dataDir))
		}
	}
	p.m.mu.Unlock()
	p.db.Close()
}

// DB 返回当前数据库；未初始化时为 nil。
func (m *Manager) DB() *DB {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.db
}

// Status 用于 /setup/status 和启动日志，不含连接串。
type Status struct {
	Driver  Driver   `json:"driver"` // 当前或将使用的驱动；未初始化且未固定时为空
	Locked  bool     `json:"locked"` // 由环境变量固定
	Ready   bool     `json:"ready"`
	Options []Driver `json:"options"`
}

func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := Status{Options: []Driver{SQLite, Postgres}, Ready: m.db != nil}
	switch {
	case m.cfg != nil:
		s.Driver = m.cfg.Driver
	case m.env != nil:
		s.Driver = m.env.Driver
	}
	s.Locked = m.env != nil
	return s
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db != nil {
		m.db.Close()
		m.db = nil
	}
}

// Info 是给界面看的数据库信息，不含密码。
//
// Ready 只表示已初始化并持有连接；Healthy 才表示刚才实际查询成功。
// 两者分开，数据库断线或超时时界面显示“连接异常”，而不是“已连接 / 待升级”。
type Info struct {
	Driver        Driver `json:"driver"` // 未初始化且未固定时为空
	Ready         bool   `json:"ready"`
	Healthy       bool   `json:"healthy"`
	Error         string `json:"error"`         // 不健康时的原因，已脱敏（不含连接串）
	Description   string `json:"description"`   // 例如 "sqlite D:\data\dockferry.db"
	ServerVersion string `json:"serverVersion"` // SQLite 库版本或 PostgreSQL 服务端版本；不健康时为空
	SchemaVersion int    `json:"schemaVersion"` // 已执行的迁移版本；不健康时为 0
	LatestSchema  int    `json:"latestSchema"`
}

func (m *Manager) Info(ctx context.Context) Info {
	st := m.Status()
	info := Info{Driver: st.Driver, Ready: st.Ready, LatestSchema: LatestSchema()}
	db := m.DB()
	if db == nil {
		return info
	}
	info.Description = db.Describe()
	ver, err := db.ServerVersion(ctx)
	if err == nil {
		info.SchemaVersion, err = db.SchemaVersion(ctx)
	}
	if err != nil {
		info.SchemaVersion = 0
		info.Error = "数据库查询失败"
		if ctx.Err() != nil {
			info.Error = "数据库查询超时"
		}
		return info
	}
	info.Healthy, info.ServerVersion = true, ver
	return info
}

// SetupReady 只接受当前成功应用、且没有遗留草稿的配置修订。
// 同时核对最近一条 apply_jobs：必须是 succeeded 且 to_revision 等于目标修订——
// 后续的 degraded / failed / 进行中任务都不能被「历史上某次成功」掩盖，否则回滚失败导致降级后
// 仍可用旧修订完成初始化。
func (m *Manager) SetupReady(ctx context.Context, snapshot string) (bool, error) {
	db := m.DB()
	if db == nil {
		return false, ErrUnavailable
	}
	var count int
	err := db.QueryRowContext(ctx, db.Rebind(`SELECT COUNT(*) FROM draft_state d JOIN config_revisions c ON c.id = d.base_revision
 WHERE d.id = 1 AND c.id = ? AND NOT EXISTS (SELECT 1 FROM draft_changes)
 AND EXISTS (SELECT 1 FROM apply_jobs j WHERE j.id = (SELECT MAX(id) FROM apply_jobs)
   AND j.status = 'succeeded' AND j.to_revision = c.id)`), snapshot).Scan(&count)
	return count == 1, err
}
