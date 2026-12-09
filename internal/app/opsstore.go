package app

import (
	"context"

	"dockferry.local/core/internal/store"
)

// M6 运维模块（tokens / access / backup）的存储适配，延迟解析连接同 nodesStore。
// 单独成文件，避免和 storeproxy.go 的其他改动冲突。

func (s settingsStore) PutSettings(ctx context.Context, key string, value []byte) error {
	db, err := s.db()
	if err != nil {
		return err
	}
	return db.PutSettings(ctx, key, value)
}

// tokensStore 适配 tokens.Store。
type tokensStore struct {
	mgr *store.Manager
}

func (s tokensStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s tokensStore) ListAPITokens(ctx context.Context) ([]store.APIToken, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListAPITokens(ctx)
}

func (s tokensStore) CreateAPIToken(ctx context.Context, t store.APIToken, limit int) error {
	db, err := s.db()
	if err != nil {
		return err
	}
	return db.CreateAPIToken(ctx, t, limit)
}

func (s tokensStore) APITokenByPrefix(ctx context.Context, prefix string) (store.APIToken, error) {
	db, err := s.db()
	if err != nil {
		return store.APIToken{}, err
	}
	return db.APITokenByPrefix(ctx, prefix)
}

func (s tokensStore) DeleteAPIToken(ctx context.Context, id string) error {
	db, err := s.db()
	if err != nil {
		return err
	}
	return db.DeleteAPIToken(ctx, id)
}

func (s tokensStore) TouchAPIToken(ctx context.Context, id string, at int64) error {
	db, err := s.db()
	if err != nil {
		return err
	}
	return db.TouchAPIToken(ctx, id, at)
}

// backupStore 适配 backup.Store。
type backupStore struct {
	mgr *store.Manager
}

func (s backupStore) ExportBackup(ctx context.Context, keys []string) (store.BackupData, error) {
	db := s.mgr.DB()
	if db == nil {
		return store.BackupData{}, store.ErrUnavailable
	}
	return db.ExportBackup(ctx, keys)
}

func (s backupStore) ImportBackup(ctx context.Context, in store.BackupImport) (int64, error) {
	db := s.mgr.DB()
	if db == nil {
		return 0, store.ErrUnavailable
	}
	return db.ImportBackup(ctx, in)
}
