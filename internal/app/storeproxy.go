package app

import (
	"context"
	"encoding/json"
	"strings"

	"dockferry.local/core/internal/api/config"
	"dockferry.local/core/internal/api/rulesets"
	"dockferry.local/core/internal/api/snapshots"
	"dockferry.local/core/internal/store"
)

// resourceStore 统一适配资源模块，调用方仍只接收各自定义的窄接口。
// 初始化可能提交或撤销数据库选择，因此每次操作都要从 Manager 重新取连接。
type resourceStore struct{ mgr *store.Manager }

func currentDB(mgr *store.Manager) (*store.DB, error) {
	db := mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func execDB(mgr *store.Manager, fn func(*store.DB) error) error {
	db, err := currentDB(mgr)
	if err != nil {
		return err
	}
	return fn(db)
}

func withDB[T any](mgr *store.Manager, fn func(*store.DB) (T, error)) (T, error) {
	db, err := currentDB(mgr)
	if err != nil {
		var zero T
		return zero, err
	}
	return fn(db)
}

func withRevision[T any](mgr *store.Manager, fn func(*store.DB) (T, int64, error)) (T, int64, error) {
	db, err := currentDB(mgr)
	if err != nil {
		var zero T
		return zero, 0, err
	}
	return fn(db)
}

func (s resourceStore) ListNodes(ctx context.Context) ([]store.Node, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.Node, error) { return db.ListNodes(ctx) })
}

func (s resourceStore) GetNode(ctx context.Context, id string) (store.Node, error) {
	return withDB(s.mgr, func(db *store.DB) (store.Node, error) { return db.GetNode(ctx, id) })
}

func (s resourceStore) CreateNode(ctx context.Context, in store.NewNode) (store.Node, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Node, int64, error) { return db.CreateNode(ctx, in) })
}

func (s resourceStore) UpdateNode(ctx context.Context, id string, expect store.Node, in store.NewNode) (store.Node, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Node, int64, error) { return db.UpdateNode(ctx, id, expect, in) })
}

func (s resourceStore) DeleteNode(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteNode(ctx, id) })
}

func (s resourceStore) ListRulesets(ctx context.Context) ([]store.Ruleset, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.Ruleset, error) { return db.ListRulesets(ctx) })
}

func (s resourceStore) GetRuleset(ctx context.Context, id string) (store.Ruleset, error) {
	return withDB(s.mgr, func(db *store.DB) (store.Ruleset, error) { return db.GetRuleset(ctx, id) })
}

func (s resourceStore) CreateRuleset(ctx context.Context, in store.NewRuleset) (store.Ruleset, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Ruleset, int64, error) { return db.CreateRuleset(ctx, in) })
}

func (s resourceStore) UpdateRuleset(ctx context.Context, id string, expect store.Ruleset, in store.NewRuleset) (store.Ruleset, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Ruleset, int64, error) { return db.UpdateRuleset(ctx, id, expect, in) })
}

func (s resourceStore) DeleteRuleset(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteRuleset(ctx, id) })
}

func (s resourceStore) UpdateRulesetRefresh(ctx context.Context, expected store.Ruleset, content []byte, entries int) (store.Ruleset, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Ruleset, int64, error) {
		return db.UpdateRulesetRefresh(ctx, expected, content, entries)
	})
}

func (s resourceStore) RulesetUsage(ctx context.Context) (map[string]int, error) {
	return withDB(s.mgr, func(db *store.DB) (map[string]int, error) { return db.RulesetUsage(ctx) })
}

func (s resourceStore) GetSettings(ctx context.Context, key string) ([]byte, error) {
	return withDB(s.mgr, func(db *store.DB) ([]byte, error) { return db.GetSettings(ctx, key) })
}

func (s resourceStore) UpdateSettings(ctx context.Context, key string, defaults []byte, summary string, merge func([]byte) ([]byte, error)) ([]byte, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) ([]byte, int64, error) {
		return db.UpdateSettings(ctx, key, defaults, summary, merge)
	})
}

func (s resourceStore) ListGroups(ctx context.Context) ([]store.Group, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.Group, error) { return db.ListGroups(ctx) })
}

func (s resourceStore) GetGroup(ctx context.Context, id string) (store.Group, error) {
	return withDB(s.mgr, func(db *store.DB) (store.Group, error) { return db.GetGroup(ctx, id) })
}

func (s resourceStore) CreateGroup(ctx context.Context, in store.NewGroup) (store.Group, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Group, int64, error) { return db.CreateGroup(ctx, in) })
}

func (s resourceStore) UpdateGroup(ctx context.Context, id string, expect store.Group, in store.NewGroup) (store.Group, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Group, int64, error) { return db.UpdateGroup(ctx, id, expect, in) })
}

func (s resourceStore) DeleteGroup(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteGroup(ctx, id) })
}

func (s resourceStore) ReorderGroups(ctx context.Context, ids []string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.ReorderGroups(ctx, ids) })
}

func (s resourceStore) ListRules(ctx context.Context) ([]store.Rule, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.Rule, error) { return db.ListRules(ctx) })
}

func (s resourceStore) GetRule(ctx context.Context, id string) (store.Rule, error) {
	return withDB(s.mgr, func(db *store.DB) (store.Rule, error) { return db.GetRule(ctx, id) })
}

func (s resourceStore) CreateRule(ctx context.Context, in store.NewRule) (store.Rule, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Rule, int64, error) { return db.CreateRule(ctx, in) })
}

func (s resourceStore) UpdateRule(ctx context.Context, id string, expect store.Rule, in store.NewRule) (store.Rule, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Rule, int64, error) { return db.UpdateRule(ctx, id, expect, in) })
}

func (s resourceStore) DeleteRule(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteRule(ctx, id) })
}

func (s resourceStore) ReorderRules(ctx context.Context, ids []string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.ReorderRules(ctx, ids) })
}

// RulesetContentsByTags 暴露规则集缓存内容供 /rules/test 本地展开 geosite/geoip/rule_set。
func (s resourceStore) RulesetContentsByTags(ctx context.Context, tags []string) (map[string]store.RulesetCache, error) {
	return withDB(s.mgr, func(db *store.DB) (map[string]store.RulesetCache, error) { return db.RulesetContentsByTags(ctx, tags) })
}

func (s resourceStore) InsertImportedNodes(ctx context.Context, nodes []store.NewNode) (int, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (int, int64, error) { return db.InsertImportedNodes(ctx, nodes) })
}

func (s resourceStore) ListSubscriptions(ctx context.Context) ([]store.Subscription, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.Subscription, error) { return db.ListSubscriptions(ctx) })
}

func (s resourceStore) GetSubscription(ctx context.Context, id string) (store.Subscription, error) {
	return withDB(s.mgr, func(db *store.DB) (store.Subscription, error) { return db.GetSubscription(ctx, id) })
}

func (s resourceStore) SubscriptionHistory(ctx context.Context, id string, limit int) ([]store.SubHistoryEntry, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.SubHistoryEntry, error) { return db.SubscriptionHistory(ctx, id, limit) })
}

func (s resourceStore) CreateSubscription(ctx context.Context, in store.NewSubscription) (store.Subscription, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Subscription, int64, error) { return db.CreateSubscription(ctx, in) })
}

func (s resourceStore) UpdateSubscription(ctx context.Context, id string, in store.NewSubscription) (store.Subscription, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Subscription, int64, error) { return db.UpdateSubscription(ctx, id, in) })
}

func (s resourceStore) DeleteSubscription(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteSubscription(ctx, id) })
}

func (s resourceStore) RecordRefresh(ctx context.Context, id string, ok bool, nodeCount int, message string) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.RecordRefresh(ctx, id, ok, nodeCount, message) })
}

func (s resourceStore) ReplaceSubscriptionNodes(ctx context.Context, id string, nodes []store.NewNode, usage json.RawMessage) (int, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (int, int64, error) { return db.ReplaceSubscriptionNodes(ctx, id, nodes, usage) })
}

// configStore 适配 config.Database：同样延迟解析连接。
// config 模块直接读资源表（不经过其他 api 模块），所以给它原始连接。
type configStore struct {
	mgr *store.Manager
}

func (s configStore) Conn(ctx context.Context) (*store.DB, error) {
	return currentDB(s.mgr)
}

func (s resourceStore) UpdateNodeLatency(ctx context.Context, id string, latencyMs, testedAt int64) (bool, error) {
	return withDB(s.mgr, func(db *store.DB) (bool, error) { return db.UpdateNodeLatency(ctx, id, latencyMs, testedAt) })
}

func (s resourceStore) UpdateGroupSelected(ctx context.Context, id, member string) (bool, error) {
	return withDB(s.mgr, func(db *store.DB) (bool, error) { return db.UpdateGroupSelected(ctx, id, member) })
}

// configApplier 适配 snapshots.Applier：类型跨模块转换（snapshots.SnapshotMeta 与
// config.ManualSnapshot 同构），编排逻辑都在 config 模块里。
type configApplier struct {
	mod *config.Module
}

func (a configApplier) CreateSnapshot(ctx context.Context, reason string) (snapshots.SnapshotMeta, []string, error) {
	snap, genErrs, err := a.mod.CreateSnapshot(ctx, reason)
	if err != nil {
		return snapshots.SnapshotMeta{}, nil, err
	}
	return snapshots.SnapshotMeta{ID: snap.ID, SizeBytes: snap.SizeBytes, Changes: snap.Changes, CreatedAt: snap.CreatedAt}, genErrs, nil
}

func (a configApplier) ApplySnapshot(ctx context.Context, sourceJSON []byte, reason string) (int64, error) {
	return a.mod.ApplySnapshot(ctx, sourceJSON, reason)
}

// geoRefresher 适配 core.GeoRefresher：列表和缓存大小直接查库，
// 刷新复用 rulesets 模块的编排（fetchAndValidate + writeBack 只有一份实现）。
type geoRefresher struct {
	mgr *store.Manager
	mod *rulesets.Module
}

func (g geoRefresher) GeoRulesets(ctx context.Context) ([]store.Ruleset, error) {
	db, err := currentDB(g.mgr)
	if err != nil {
		return nil, err
	}
	all, err := db.ListRulesets(ctx)
	if err != nil {
		return nil, err
	}
	// geo 数据库以 SRS 规则集形式分发：binary 格式且 geoip-/geosite- 前缀的才算。
	out := []store.Ruleset{}
	for _, rs := range all {
		if rs.Format != "binary" {
			continue
		}
		if strings.HasPrefix(rs.Tag, "geoip-") || strings.HasPrefix(rs.Tag, "geosite-") {
			out = append(out, rs)
		}
	}
	return out, nil
}

func (g geoRefresher) RulesetContentSizes(ctx context.Context) (map[string]int64, error) {
	return withDB(g.mgr, func(db *store.DB) (map[string]int64, error) { return db.RulesetContentSizes(ctx) })
}

func (g geoRefresher) RefreshOne(ctx context.Context, id string) (int, error) {
	return g.mod.RefreshOne(ctx, id)
}

// trafficStore 适配 traffic 模块的 Store / Archive：每次调用时取当前连接，未初始化返回 ErrUnavailable。
type trafficStore struct{ mgr *store.Manager }

func (s trafficStore) AddTraffic(ctx context.Context, rows []store.TrafficDelta) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.AddTraffic(ctx, rows) })
}

func (s trafficStore) PruneTraffic(ctx context.Context, before int64) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.PruneTraffic(ctx, before) })
}

func (s trafficStore) TrafficHistory(ctx context.Context, dimension string, from, to int64) ([]store.TrafficRow, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.TrafficRow, error) { return db.TrafficHistory(ctx, dimension, from, to) })
}

func (s resourceStore) ImportWizardSubscription(ctx context.Context, in store.NewSubscription, nodes []store.NewNode, usage json.RawMessage) (store.Subscription, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.Subscription, int64, error) {
		return db.ImportWizardSubscription(ctx, in, nodes, usage)
	})
}
