// Package subscriptions：订阅：增删改查、手动刷新；刷新由 Go 拉取远端（netfetch 出站政策），
// 应用 include/exclude/重命名规则后整批替换该订阅的节点。
//
// 阶段：M2，已实现。
// 依赖：store（订阅、节点、草稿）、远程拉取器（可注入替身）。
// 事件：刷新成功发布 config.draft.changed 和 subscription.refreshed。
package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/store"
)

// Fetcher 是远程拉取能力的窄接口：默认接 netfetch.Fetch，测试注入替身。
// 签名与 netfetch.Fetch 一致，接线时直接赋值，不需要适配器。
type Fetcher func(ctx context.Context, rawURL string, opts netfetch.Options) (*netfetch.Result, error)

// Store 是本模块需要的持久化能力。
type Store interface {
	ImportWizardSubscription(context.Context, store.NewSubscription, []store.NewNode, json.RawMessage) (store.Subscription, int64, error)
	ListSubscriptions(ctx context.Context) ([]store.Subscription, error)
	GetSubscription(ctx context.Context, id string) (store.Subscription, error)
	SubscriptionHistory(ctx context.Context, id string, limit int) ([]store.SubHistoryEntry, error)
	CreateSubscription(ctx context.Context, in store.NewSubscription) (store.Subscription, int64, error)
	UpdateSubscription(ctx context.Context, id string, in store.NewSubscription) (store.Subscription, int64, error)
	DeleteSubscription(ctx context.Context, id string) (int64, error)
	RecordRefresh(ctx context.Context, id string, ok bool, nodeCount int, message string) error
	ReplaceSubscriptionNodes(ctx context.Context, id string, nodes []store.NewNode, usage json.RawMessage) (int, int64, error)
}

// Events 是本模块需要的事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	WizardAllowed func(*http.Request) bool
	wizardMu      sync.Mutex
	store         Store
	fetch         Fetcher
	events        Events
}

func New(st Store, fetch Fetcher, events Events) *Module {
	return &Module{store: st, fetch: fetch, events: events}
}

func (*Module) Name() string { return "subscriptions" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("POST /api/v1/setup/subscription", m.wizardImport)
	r.Handle("GET /api/v1/subscriptions", m.list)
	r.Handle("POST /api/v1/subscriptions", m.create)
	r.Handle("GET /api/v1/subscriptions/{id}", m.get)
	r.Handle("PATCH /api/v1/subscriptions/{id}", m.update)
	r.Handle("DELETE /api/v1/subscriptions/{id}", m.delete)
	r.Handle("POST /api/v1/subscriptions/{id}/refresh", m.refresh)
}

// ---- 请求处理 ----

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	subs, err := m.store.ListSubscriptions(r.Context())
	if err != nil {
		m.writeStoreError(w, err, "读取订阅列表失败")
		return
	}
	out := make([]json.RawMessage, 0, len(subs))
	for _, s := range subs {
		out = append(out, m.subscriptionJSON(r, s))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	s, err := m.store.GetSubscription(r.Context(), r.PathValue("id"))
	if err != nil {
		m.writeStoreError(w, err, "读取订阅失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.subscriptionJSON(r, s))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	input, ok := decodeInput(w, r, nil)
	if !ok {
		return
	}
	s, rev, err := m.store.CreateSubscription(r.Context(), input)
	if err != nil {
		m.writeStoreError(w, err, "创建订阅失败")
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, m.subscriptionJSON(r, s))
}

func (m *Module) update(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cur, err := m.store.GetSubscription(r.Context(), id)
	if err != nil {
		m.writeStoreError(w, err, "更新订阅失败")
		return
	}
	input, ok := decodeInput(w, r, &cur)
	if !ok {
		return
	}
	s, rev, err := m.store.UpdateSubscription(r.Context(), id, input)
	if err != nil {
		m.writeStoreError(w, err, "更新订阅失败")
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, m.subscriptionJSON(r, s))
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteSubscription(r.Context(), r.PathValue("id"))
	if err != nil {
		m.writeStoreError(w, err, "删除订阅失败")
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

func (m *Module) refresh(w http.ResponseWriter, r *http.Request) {
	// 订阅下载可能很慢
	httpx.ExtendDeadline(w, 2*time.Minute)
	id := r.PathValue("id")
	sub, err := m.store.GetSubscription(r.Context(), id)
	if err != nil {
		m.writeStoreError(w, err, "刷新订阅失败")
		return
	}
	// 远端失败不推翻用户数据：记录历史、节点和草稿都不动，仍返回订阅本体（历史可见）。
	fail := func(message string) {
		if err := m.store.RecordRefresh(r.Context(), id, false, 0, message); err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "记录刷新结果失败")
			return
		}
		m.respondSubscription(w, r, id)
	}
	if !sub.Enabled {
		fail("订阅已禁用")
		return
	}
	result, err := m.fetch(r.Context(), sub.URL, netfetch.Options{})
	if err != nil {
		fail(sanitizeFetchError(err))
		return
	}
	nodes, _, parsedCount := parseSubscriptionNodes(result.Body, sub)
	if parsedCount == 0 {
		if len(strings.TrimSpace(string(result.Body))) == 0 {
			fail("订阅内容为空")
		} else {
			fail("订阅内容无法解析：没有有效的节点链接")
		}
		return
	}
	count, rev, err := m.store.ReplaceSubscriptionNodes(r.Context(), id, nodes, parseUsage(result.Header.Get("subscription-userinfo")))
	if err != nil {
		// 存储层失败同样是“刷新失败”：节点未变（事务回滚），记录后如实告知。
		_ = m.store.RecordRefresh(r.Context(), id, false, 0, "写入节点数据失败")
		m.writeStoreError(w, err, "刷新订阅失败")
		return
	}
	m.draftChanged(rev)
	if m.events != nil {
		m.events.Publish(eventbus.SubscriptionRefreshed, map[string]any{"id": id, "nodeCount": count, "ok": true})
	}
	m.respondSubscription(w, r, id)
}

// respondSubscription 重读订阅并输出；刷新路径在写入后统一走这里，避免拼两份响应代码。
func (m *Module) respondSubscription(w http.ResponseWriter, r *http.Request, id string) {
	s, err := m.store.GetSubscription(r.Context(), id)
	if err != nil {
		m.writeStoreError(w, err, "读取订阅失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.subscriptionJSON(r, s))
}

func (m *Module) draftChanged(revision int64) {
	if revision > 0 && m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": revision})
	}
}

// writeStoreError 把仓库错误映射成 HTTP。
func (m *Module) writeStoreError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case err == nil:
		return
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "订阅不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", fallback)
	}
}

// ---- 输出形状（web/schemas/subscription.ts） ----

// subscriptionJSON 拼出 subscriptionSchema：时间字段 RFC3339，usage 缺省 null，
// history 按时间倒序最多 20 条，空历史是 []。
func (m *Module) subscriptionJSON(r *http.Request, s store.Subscription) json.RawMessage {
	out := map[string]any{
		"id":              s.ID,
		"name":            s.Name,
		"url":             s.URL,
		"enabled":         s.Enabled,
		"autoUpdateHours": s.AutoUpdateHours,
		"include":         s.IncludeFilter,
		"exclude":         s.ExcludeFilter,
		"renameRules":     s.RenameRules,
		"nodeCount":       s.NodeCount,
		"lastUpdated":     nil,
		"usage":           nil,
		"history":         []any{},
	}
	if s.LastUpdated != nil {
		out["lastUpdated"] = time.UnixMilli(*s.LastUpdated).UTC().Format(time.RFC3339)
	}
	if len(s.Usage) > 0 {
		var usage struct {
			Upload   int64  `json:"upload"`
			Download int64  `json:"download"`
			Total    int64  `json:"total"`
			Expire   *int64 `json:"expire"`
		}
		if err := json.Unmarshal(s.Usage, &usage); err == nil {
			var expire any
			if usage.Expire != nil && *usage.Expire > 0 {
				expire = time.UnixMilli(*usage.Expire).UTC().Format(time.RFC3339)
			}
			out["usage"] = map[string]any{
				"upload": usage.Upload, "download": usage.Download, "total": usage.Total, "expire": expire,
			}
		}
	}
	if history, err := m.store.SubscriptionHistory(r.Context(), s.ID, 20); err == nil {
		items := make([]any, 0, len(history))
		for _, h := range history {
			items = append(items, map[string]any{
				"at":        time.UnixMilli(h.At).UTC().Format(time.RFC3339),
				"ok":        h.Ok,
				"nodeCount": h.NodeCount,
				"message":   h.Message,
			})
		}
		out["history"] = items
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(raw)
}

// decodeInput 校验请求体：PATCH 时先把字段叠加到当前订阅再整体校验（strict 解码
// 需要完整输入，和 nodes 的 mergePatch 同一思路，但订阅字段少，直接按键合并）。
func decodeInput(w http.ResponseWriter, r *http.Request, base *store.Subscription) (store.NewSubscription, bool) {
	var patch map[string]json.RawMessage
	if !httpx.ReadJSONLimit(w, r, &patch, 8192) {
		return store.NewSubscription{}, false
	}
	if len(patch) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return store.NewSubscription{}, false
	}
	merged := map[string]json.RawMessage{}
	if base != nil {
		current, _ := json.Marshal(map[string]any{
			"name": base.Name, "url": base.URL, "enabled": base.Enabled,
			"autoUpdateHours": base.AutoUpdateHours, "include": base.IncludeFilter,
			"exclude": base.ExcludeFilter, "renameRules": base.RenameRules,
		})
		_ = json.Unmarshal(current, &merged)
	}
	for k, raw := range patch {
		if string(raw) == "null" {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "该字段不能为 null")
			return store.NewSubscription{}, false
		}
		merged[k] = raw
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return store.NewSubscription{}, false
	}
	input, err := validateInput(raw)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
		return store.NewSubscription{}, false
	}
	return input, true
}

// 创建时用户输入里没有 enabled/autoUpdateHours 的缺省值：前端表单总是全量提交；
// 兼容缺省时沿用页面默认（启用、24 小时）。
func validateInput(raw []byte) (store.NewSubscription, error) {
	var in struct {
		Name            string `json:"name"`
		URL             string `json:"url"`
		Enabled         *bool  `json:"enabled"`
		AutoUpdateHours *int   `json:"autoUpdateHours"`
		Include         string `json:"include"`
		Exclude         string `json:"exclude"`
		RenameRules     string `json:"renameRules"`
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return store.NewSubscription{}, errors.New("请求参数不正确")
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return store.NewSubscription{}, errors.New("请输入名称")
	}
	if utf8.RuneCountInString(in.Name) > 40 {
		return store.NewSubscription{}, errors.New("名称不能超过 40 个字符")
	}
	in.URL = strings.TrimSpace(in.URL)
	if !validSubURL(in.URL) {
		return store.NewSubscription{}, errors.New("请输入有效的订阅地址")
	}
	hours := 24
	if in.AutoUpdateHours != nil {
		hours = *in.AutoUpdateHours
	}
	if hours < 0 || hours > 720 {
		return store.NewSubscription{}, errors.New("自动更新间隔范围 0-720 小时")
	}
	if err := compileFilters(in.Include, in.Exclude); err != nil {
		return store.NewSubscription{}, err
	}
	if _, err := parseRenameRules(in.RenameRules); err != nil {
		return store.NewSubscription{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return store.NewSubscription{
		Name: in.Name, URL: in.URL, Enabled: enabled, AutoUpdateHours: hours,
		IncludeFilter: in.Include, ExcludeFilter: in.Exclude, RenameRules: in.RenameRules,
	}, nil
}

// wizardImport 只允许本次初始化的租约修改向导创建的来源。先下载解析，再写入，失败重试无需浏览器保存 URL 或查询订阅列表。
func (m *Module) wizardImport(w http.ResponseWriter, r *http.Request) {
	httpx.ExtendDeadline(w, 2*time.Minute)
	var body struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if !httpx.ReadJSONLimit(w, r, &body, 8192) {
		return
	}
	raw, _ := json.Marshal(body)
	in, err := validateInput(raw)
	if err != nil {
		httpx.WriteError(w, 400, "VALIDATION_FAILED", err.Error())
		return
	}
	m.wizardMu.Lock()
	defer m.wizardMu.Unlock()
	if m.WizardAllowed == nil || !m.WizardAllowed(r) {
		httpx.WriteError(w, 403, "SETUP_FORBIDDEN", "向导授权已失效")
		return
	}
	ctx := r.Context()
	result, err := m.fetch(ctx, in.URL, netfetch.Options{})
	if err != nil {
		httpx.WriteError(w, 502, "SUBSCRIPTION_FETCH_FAILED", "订阅下载失败，请确认地址或更换来源")
		return
	}
	nodes, _, _ := parseSubscriptionNodes(result.Body, store.Subscription{Name: in.Name, URL: in.URL, Enabled: true})
	if len(nodes) == 0 {
		httpx.WriteError(w, 422, "SUBSCRIPTION_EMPTY", "订阅没有可用节点")
		return
	}
	sub, rev, err := m.store.ImportWizardSubscription(ctx, in, nodes, parseUsage(result.Header.Get("subscription-userinfo")))
	if err != nil {
		httpx.WriteError(w, 409, "SUBSCRIPTION_IMPORT_FAILED", "未导入订阅，请检查来源和名称冲突")
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, 200, map[string]any{"id": sub.ID, "ok": true, "nodeCount": sub.NodeCount})
}
