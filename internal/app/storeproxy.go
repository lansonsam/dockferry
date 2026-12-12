package app

import (
	"context"
	"encoding/json"
	"strings"

	"dockferry.local/core/internal/api/config"
	"dockferry.local/core/internal/api/rulesets"
	"dockferry.local/core/internal/api/snapshots"
	"dockferry.local/core/internal/api/subscriptions"
	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/store"
)

// rulesetFetch 是规则集刷新使用的远程拉取实现，生产上就是 netfetch.Fetch。
// 集成测试在同一个包里把它换成强制 AllowPrivate 的包装——验收服务跑在 loopback，
// 否则会被 SSRF 私网政策拦截。非并发替换，测试结束后必须还原。
var rulesetFetch = netfetch.Fetch

// subscriptionFetch 是订阅刷新的远程拉取实现：生产固定用 netfetch 的默认出站政策。
// 集成测试在创建 App 前替换它（验收服务跑在 loopback，需要 AllowPrivate 的替身），
// 测试进程内串行替换和还原，不存在并发读写。
var subscriptionFetch subscriptions.Fetcher = netfetch.Fetch

// nodesStore 适配 nodes.Store：数据库在完成初始化后才存在，
// 所以每次请求时才向 Manager 取当前连接。初始化向导里数据库可以更换（Commit/Rollback），
// 延迟解析保证模块始终用到最新连接。
type nodesStore struct {
	mgr *store.Manager
}

func (s nodesStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s nodesStore) ListNodes(ctx context.Context) ([]store.Node, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListNodes(ctx)
}

func (s nodesStore) GetNode(ctx context.Context, id string) (store.Node, error) {
	db, err := s.db()
	if err != nil {
		return store.Node{}, err
	}
	return db.GetNode(ctx, id)
}

func (s nodesStore) CreateNode(ctx context.Context, in store.NewNode) (store.Node, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Node{}, 0, err
	}
	return db.CreateNode(ctx, in)
}

func (s nodesStore) UpdateNode(ctx context.Context, id string, expect store.Node, in store.NewNode) (store.Node, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Node{}, 0, err
	}
	return db.UpdateNode(ctx, id, expect, in)
}

func (s nodesStore) DeleteNode(ctx context.Context, id string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.DeleteNode(ctx, id)
}

// rulesetsStore 适配 rulesets.Store，延迟解析数据库连接（同 nodesStore）。
type rulesetsStore struct {
	mgr *store.Manager
}

func (s rulesetsStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s rulesetsStore) ListRulesets(ctx context.Context) ([]store.Ruleset, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListRulesets(ctx)
}

func (s rulesetsStore) GetRuleset(ctx context.Context, id string) (store.Ruleset, error) {
	db, err := s.db()
	if err != nil {
		return store.Ruleset{}, err
	}
	return db.GetRuleset(ctx, id)
}

func (s rulesetsStore) CreateRuleset(ctx context.Context, in store.NewRuleset) (store.Ruleset, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Ruleset{}, 0, err
	}
	return db.CreateRuleset(ctx, in)
}

func (s rulesetsStore) UpdateRuleset(ctx context.Context, id string, expect store.Ruleset, in store.NewRuleset) (store.Ruleset, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Ruleset{}, 0, err
	}
	return db.UpdateRuleset(ctx, id, expect, in)
}

func (s rulesetsStore) DeleteRuleset(ctx context.Context, id string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.DeleteRuleset(ctx, id)
}

func (s rulesetsStore) UpdateRulesetRefresh(ctx context.Context, expected store.Ruleset, content []byte, entries int) (store.Ruleset, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Ruleset{}, 0, err
	}
	return db.UpdateRulesetRefresh(ctx, expected, content, entries)
}

func (s rulesetsStore) RulesetUsage(ctx context.Context) (map[string]int, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.RulesetUsage(ctx)
}

// settingsStore 适配 settings.Store，延迟解析数据库连接（同 nodesStore）。
type settingsStore struct {
	mgr *store.Manager
}

func (s settingsStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s settingsStore) GetSettings(ctx context.Context, key string) ([]byte, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.GetSettings(ctx, key)
}

func (s settingsStore) UpdateSettings(ctx context.Context, key string, defaults []byte, summary string, merge func([]byte) ([]byte, error)) ([]byte, int64, error) {
	db, err := s.db()
	if err != nil {
		return nil, 0, err
	}
	return db.UpdateSettings(ctx, key, defaults, summary, merge)
}

// groupsStore 适配 groups.Store，延迟解析同 nodesStore。
type groupsStore struct {
	mgr *store.Manager
}

func (s groupsStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s groupsStore) ListGroups(ctx context.Context) ([]store.Group, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListGroups(ctx)
}

func (s groupsStore) GetGroup(ctx context.Context, id string) (store.Group, error) {
	db, err := s.db()
	if err != nil {
		return store.Group{}, err
	}
	return db.GetGroup(ctx, id)
}

func (s groupsStore) CreateGroup(ctx context.Context, in store.NewGroup) (store.Group, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Group{}, 0, err
	}
	return db.CreateGroup(ctx, in)
}

func (s groupsStore) UpdateGroup(ctx context.Context, id string, expect store.Group, in store.NewGroup) (store.Group, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Group{}, 0, err
	}
	return db.UpdateGroup(ctx, id, expect, in)
}

func (s groupsStore) DeleteGroup(ctx context.Context, id string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.DeleteGroup(ctx, id)
}

func (s groupsStore) ReorderGroups(ctx context.Context, ids []string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.ReorderGroups(ctx, ids)
}

// rulesStore 适配 rules.Store：除了规则读写，还暴露策略组列表供 /rules/test 展开出站链。
type rulesStore struct {
	mgr *store.Manager
}

func (s rulesStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s rulesStore) ListRules(ctx context.Context) ([]store.Rule, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListRules(ctx)
}

func (s rulesStore) GetRule(ctx context.Context, id string) (store.Rule, error) {
	db, err := s.db()
	if err != nil {
		return store.Rule{}, err
	}
	return db.GetRule(ctx, id)
}

func (s rulesStore) CreateRule(ctx context.Context, in store.NewRule) (store.Rule, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Rule{}, 0, err
	}
	return db.CreateRule(ctx, in)
}

func (s rulesStore) UpdateRule(ctx context.Context, id string, expect store.Rule, in store.NewRule) (store.Rule, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Rule{}, 0, err
	}
	return db.UpdateRule(ctx, id, expect, in)
}

func (s rulesStore) DeleteRule(ctx context.Context, id string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.DeleteRule(ctx, id)
}

func (s rulesStore) ReorderRules(ctx context.Context, ids []string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.ReorderRules(ctx, ids)
}

// RulesetContentsByTags 暴露规则集缓存内容供 /rules/test 本地展开 geosite/geoip/rule_set。
func (s rulesStore) RulesetContentsByTags(ctx context.Context, tags []string) (map[string]store.RulesetCache, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.RulesetContentsByTags(ctx, tags)
}

func (s rulesStore) ListGroups(ctx context.Context) ([]store.Group, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListGroups(ctx)
}

func (s nodesStore) InsertImportedNodes(ctx context.Context, nodes []store.NewNode) (int, int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, 0, err
	}
	return db.InsertImportedNodes(ctx, nodes)
}

// subscriptionsStore 适配 subscriptions.Store，同样延迟解析数据库连接。
type subscriptionsStore struct {
	mgr *store.Manager
}

func (s subscriptionsStore) db() (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s subscriptionsStore) ListSubscriptions(ctx context.Context) ([]store.Subscription, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListSubscriptions(ctx)
}

func (s subscriptionsStore) GetSubscription(ctx context.Context, id string) (store.Subscription, error) {
	db, err := s.db()
	if err != nil {
		return store.Subscription{}, err
	}
	return db.GetSubscription(ctx, id)
}

func (s subscriptionsStore) SubscriptionHistory(ctx context.Context, id string, limit int) ([]store.SubHistoryEntry, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.SubscriptionHistory(ctx, id, limit)
}

func (s subscriptionsStore) CreateSubscription(ctx context.Context, in store.NewSubscription) (store.Subscription, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Subscription{}, 0, err
	}
	return db.CreateSubscription(ctx, in)
}

func (s subscriptionsStore) UpdateSubscription(ctx context.Context, id string, in store.NewSubscription) (store.Subscription, int64, error) {
	db, err := s.db()
	if err != nil {
		return store.Subscription{}, 0, err
	}
	return db.UpdateSubscription(ctx, id, in)
}

func (s subscriptionsStore) DeleteSubscription(ctx context.Context, id string) (int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, err
	}
	return db.DeleteSubscription(ctx, id)
}

func (s subscriptionsStore) RecordRefresh(ctx context.Context, id string, ok bool, nodeCount int, message string) error {
	db, err := s.db()
	if err != nil {
		return err
	}
	return db.RecordRefresh(ctx, id, ok, nodeCount, message)
}

func (s subscriptionsStore) ReplaceSubscriptionNodes(ctx context.Context, id string, nodes []store.NewNode, usage json.RawMessage) (int, int64, error) {
	db, err := s.db()
	if err != nil {
		return 0, 0, err
	}
	return db.ReplaceSubscriptionNodes(ctx, id, nodes, usage)
}

// configStore 适配 config.Database：同样延迟解析连接。
// config 模块直接读资源表（不经过其他 api 模块），所以给它原始连接。
type configStore struct {
	mgr *store.Manager
}

func (s configStore) Conn(ctx context.Context) (*store.DB, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (s nodesStore) UpdateNodeLatency(ctx context.Context, id string, latencyMs, testedAt int64) (bool, error) {
	db, err := s.db()
	if err != nil {
		return false, err
	}
	return db.UpdateNodeLatency(ctx, id, latencyMs, testedAt)
}

func (s nodesStore) GetSettings(ctx context.Context, key string) ([]byte, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.GetSettings(ctx, key)
}

func (s groupsStore) UpdateGroupSelected(ctx context.Context, id, member string) (bool, error) {
	db, err := s.db()
	if err != nil {
		return false, err
	}
	return db.UpdateGroupSelected(ctx, id, member)
}

func (s groupsStore) ListNodes(ctx context.Context) ([]store.Node, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.ListNodes(ctx)
}

func (s groupsStore) UpdateNodeLatency(ctx context.Context, id string, latencyMs, testedAt int64) (bool, error) {
	db, err := s.db()
	if err != nil {
		return false, err
	}
	return db.UpdateNodeLatency(ctx, id, latencyMs, testedAt)
}

func (s groupsStore) GetSettings(ctx context.Context, key string) ([]byte, error) {
	db, err := s.db()
	if err != nil {
		return nil, err
	}
	return db.GetSettings(ctx, key)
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

func (g geoRefresher) db() (*store.DB, error) {
	db := g.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db, nil
}

func (g geoRefresher) GeoRulesets(ctx context.Context) ([]store.Ruleset, error) {
	db, err := g.db()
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
	db, err := g.db()
	if err != nil {
		return nil, err
	}
	return db.RulesetContentSizes(ctx)
}

func (g geoRefresher) RefreshOne(ctx context.Context, id string) (int, error) {
	return g.mod.RefreshOne(ctx, id)
}

// trafficStore 适配 traffic 模块的 Store / Archive：每次调用时取当前连接，未初始化返回 ErrUnavailable。
type trafficStore struct{ mgr *store.Manager }

func (s trafficStore) AddTraffic(ctx context.Context, rows []store.TrafficDelta) error {
	db := s.mgr.DB()
	if db == nil {
		return store.ErrUnavailable
	}
	return db.AddTraffic(ctx, rows)
}

func (s trafficStore) PruneTraffic(ctx context.Context, before int64) (int64, error) {
	db := s.mgr.DB()
	if db == nil {
		return 0, store.ErrUnavailable
	}
	return db.PruneTraffic(ctx, before)
}

func (s trafficStore) TrafficHistory(ctx context.Context, dimension string, from, to int64) ([]store.TrafficRow, error) {
	db := s.mgr.DB()
	if db == nil {
		return nil, store.ErrUnavailable
	}
	return db.TrafficHistory(ctx, dimension, from, to)
}
