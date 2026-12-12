package app

import (
	"context"

	"dockferry.local/core/internal/store"
)

// M6 运维模块（tokens / access / backup）的存储适配，延迟解析连接同 resourceStore。
// 单独成文件，避免和 storeproxy.go 的其他改动冲突。

func (s resourceStore) PutSettings(ctx context.Context, key string, value []byte) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.PutSettings(ctx, key, value) })
}

// tokensStore 适配 tokens.Store。
type tokensStore struct {
	mgr *store.Manager
}

func (s tokensStore) ListAPITokens(ctx context.Context) ([]store.APIToken, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.APIToken, error) { return db.ListAPITokens(ctx) })
}

func (s tokensStore) CreateAPIToken(ctx context.Context, t store.APIToken, limit int) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.CreateAPIToken(ctx, t, limit) })
}

func (s tokensStore) APITokenByPrefix(ctx context.Context, prefix string) (store.APIToken, error) {
	return withDB(s.mgr, func(db *store.DB) (store.APIToken, error) { return db.APITokenByPrefix(ctx, prefix) })
}

func (s tokensStore) DeleteAPIToken(ctx context.Context, id string) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.DeleteAPIToken(ctx, id) })
}

func (s tokensStore) TouchAPIToken(ctx context.Context, id string, at int64) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.TouchAPIToken(ctx, id, at) })
}

// backupStore 适配 backup.Store。
type backupStore struct {
	mgr *store.Manager
}

func (s backupStore) ExportBackup(ctx context.Context, keys []string) (store.BackupData, error) {
	return withDB(s.mgr, func(db *store.DB) (store.BackupData, error) { return db.ExportBackup(ctx, keys) })
}

func (s backupStore) ImportBackup(ctx context.Context, in store.BackupImport) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.ImportBackup(ctx, in) })
}
