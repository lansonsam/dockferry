package store

import (
	"context"
	"database/sql"
	"errors"
)

// 容器分流策略（internal/api/containers、internal/api/network）：按容器名记，
// 容器列表本身实时读 Docker。proxied = 已加入代理网络；outbound = "rule"（跟随路由规则）、
// "direct" 或策略组 tag；ip = 在代理网络里的固定地址。
//
// 草稿语义：加入 / 移出网络是立即生效的操作（Docker 侧），但“容器走指定出站”要写进 sing-box
// 配置（按来源 IP 的路由规则），所以影响生成配置的变化同时记一条草稿，由用户应用。

type ContainerPolicy struct {
	ContainerID, NetworkID string
	Name                   string
	Proxied                bool
	Outbound               string
	IP                     string
	UpdatedAt              int64
}

// routes 表示这条策略会不会在生成的配置里产生一条路由规则。
func (p ContainerPolicy) routes() bool {
	return p.Proxied && p.IP != "" && p.Outbound != "" && p.Outbound != "rule"
}

func (db *DB) ListContainerPolicies(ctx context.Context) ([]ContainerPolicy, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, proxied, outbound, ip, container_id, network_id, updated_at FROM container_policies ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContainerPolicy{}
	for rows.Next() {
		var p ContainerPolicy
		if err := rows.Scan(&p.Name, &p.Proxied, &p.Outbound, &p.IP, &p.ContainerID, &p.NetworkID, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (db *DB) GetContainerPolicy(ctx context.Context, name string) (ContainerPolicy, error) {
	var p ContainerPolicy
	err := db.QueryRowContext(ctx, db.Rebind(`SELECT name, proxied, outbound, ip, container_id, network_id, updated_at FROM container_policies WHERE name = ?`), name).
		Scan(&p.Name, &p.Proxied, &p.Outbound, &p.IP, &p.ContainerID, &p.NetworkID, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ContainerPolicy{}, ErrNotFound
	}
	return p, err
}

// SaveContainerPolicy 写入策略；生成配置会因此变化时同一事务记草稿，返回草稿修订号（没记草稿为 0）。
func (db *DB) SaveContainerPolicy(ctx context.Context, p ContainerPolicy, summary string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var old ContainerPolicy
	err = tx.QueryRowContext(ctx, db.Rebind(`SELECT name, proxied, outbound, ip, container_id, network_id, updated_at FROM container_policies WHERE name = ?`), p.Name).
		Scan(&old.Name, &old.Proxied, &old.Outbound, &old.IP, &old.ContainerID, &old.NetworkID, &old.UpdatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	p.UpdatedAt = NowMillis()
	if _, err := tx.ExecContext(ctx, db.Rebind(`INSERT INTO container_policies (name, proxied, outbound, ip, container_id, network_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET proxied = excluded.proxied, outbound = excluded.outbound, ip = excluded.ip, container_id=excluded.container_id, network_id=excluded.network_id, updated_at = excluded.updated_at`),
		p.Name, p.Proxied, p.Outbound, p.IP, p.ContainerID, p.NetworkID, p.UpdatedAt); err != nil {
		return 0, err
	}
	var rev int64
	if p.routes() != old.routes() || (p.routes() && (p.Outbound != old.Outbound || p.IP != old.IP)) {
		if rev, err = db.recordDraft(ctx, tx, "containers", p.Name, "update", summary); err != nil {
			return 0, err
		}
	}
	return rev, tx.Commit()
}

// PutSetting 直接写一个运行时设置（网络、自动加入）——这些是立即生效的状态，不进草稿。
func (db *DB) PutSetting(ctx context.Context, key string, value []byte) error {
	_, err := db.ExecContext(ctx, db.Rebind(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`), key, string(value), NowMillis())
	return err
}
