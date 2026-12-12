// Package rules：路由规则：增删改查、原子重排、输入域名/IP 测试命中哪条规则。
//
// 阶段：M2。CRUD、order 与 test 已实现（含草稿记录与事件发布）。
// 依赖：store（草稿）、eventbus（发布 config.draft.changed）；无内核依赖。
package rules

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力：规则读写，读出策略组用于 test 的出站链展开，
// 以及按 tag 读规则集缓存内容供 test 本地展开 geosite/geoip/rule_set。
type Store interface {
	ListRules(ctx context.Context) ([]store.Rule, error)
	GetRule(ctx context.Context, id string) (store.Rule, error)
	CreateRule(ctx context.Context, in store.NewRule) (store.Rule, int64, error)
	UpdateRule(ctx context.Context, id string, expect store.Rule, in store.NewRule) (store.Rule, int64, error)
	DeleteRule(ctx context.Context, id string) (int64, error)
	ReorderRules(ctx context.Context, ids []string) (int64, error)
	ListGroups(ctx context.Context) ([]store.Group, error)
	RulesetContentsByTags(ctx context.Context, tags []string) (map[string]store.RulesetCache, error)
}

// Events 是本模块需要的事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	store    Store
	events   Events
	resolver Resolver      // 可注入替身测试 DNS；nil 时用系统 resolver
	sets     *matcherCache // 规则集缓存的解析结果，按 refresh_version 惰性重解析
}

func New(st Store, events Events) *Module {
	return &Module{store: st, events: events, sets: newMatcherCache()}
}

func (*Module) Name() string { return "rules" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/rules", m.list)
	r.Handle("POST /api/v1/rules", m.create)
	r.Handle("GET /api/v1/rules/{id}", m.get)
	r.Handle("PATCH /api/v1/rules/{id}", m.update)
	r.Handle("DELETE /api/v1/rules/{id}", m.delete)
	r.Handle("PUT /api/v1/rules/order", m.reorder)
	r.Handle("POST /api/v1/rules/test", m.test)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	rules, err := m.store.ListRules(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取规则列表失败")
		return
	}
	out := make([]json.RawMessage, 0, len(rules))
	for _, rule := range rules {
		out = append(out, ruleJSON(rule))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	rule, err := m.store.GetRule(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ruleJSON(rule))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	input, err := decodeRuleInput(body)
	if err != nil {
		writeValidationError(w, err)
		return
	}
	rule, rev, err := m.store.CreateRule(r.Context(), toNewRule(input))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, ruleJSON(rule))
}

func (m *Module) update(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(body, &patch); err != nil || len(patch) == 0 {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	for attempt := 0; attempt < 2; attempt++ {
		cur, err := m.store.GetRule(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		merged, err := mergePatch(ruleJSON(cur), patch)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		input, err := decodeRuleInput(merged)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		rule, rev, err := m.store.UpdateRule(r.Context(), id, cur, toNewRule(input))
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, ruleJSON(rule))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "规则刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteRule(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

func (m *Module) reorder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	if body.IDs == nil {
		writeValidationError(w, invalid("该字段不能为 null"))
		return
	}
	rev, err := m.store.ReorderRules(r.Context(), body.IDs)
	if errors.Is(err, store.ErrOrderMismatch) {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "排序列表与现有规则不一致，请刷新后重试")
		return
	}
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

func (m *Module) test(w http.ResponseWriter, r *http.Request) {
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	var body struct {
		Input    string `json:"input"`
		SourceIP string `json:"sourceIp"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	if strings.TrimSpace(body.Input) == "" {
		writeValidationError(w, invalid("请输入要测试的域名或 IP"))
		return
	}
	rules, err := m.store.ListRules(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取规则列表失败")
		return
	}
	groups, err := m.store.ListGroups(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取策略组列表失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.simulate(r.Context(), body.Input, body.SourceIP, rules, groups))
}

func (m *Module) draftChanged(revision int64) {
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": revision})
	}
}

func toNewRule(in ruleInput) store.NewRule {
	conditions := make([]store.RuleCondition, len(in.Conditions))
	for i, c := range in.Conditions {
		conditions[i] = store.RuleCondition{Type: c.Type, Values: trimAll(c.Values)}
	}
	return store.NewRule{
		Type: in.Type, Values: trimAll(in.Values), LogicalMode: in.LogicalMode,
		Conditions: conditions, Invert: in.Invert,
		Outbound: strings.TrimSpace(in.Outbound), Note: in.Note, Enabled: in.Enabled,
	}
}

// ruleJSON 拼出前端 ruleSchema 的形状。hits 是运行时统计（内核上报），不持久化，
// 响应里固定 0——不能因为还没接入统计就省略字段，前端 Zod 会拒绝。
func ruleJSON(rule store.Rule) json.RawMessage {
	values := rule.Values
	if values == nil {
		values = []string{}
	}
	conditions := rule.Conditions
	if conditions == nil {
		conditions = []store.RuleCondition{}
	}
	for i := range conditions {
		if conditions[i].Values == nil {
			conditions[i].Values = []string{}
		}
	}
	out, err := json.Marshal(map[string]any{
		"id":          rule.ID,
		"type":        rule.Type,
		"values":      values,
		"logicalMode": rule.LogicalMode,
		"conditions":  conditions,
		"invert":      rule.Invert,
		"outbound":    rule.Outbound,
		"note":        rule.Note,
		"enabled":     rule.Enabled,
		"hits":        0,
	})
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(out)
}

func writeValidationError(w http.ResponseWriter, err error) {
	if ve, ok := errors.AsType[*validationError](err); ok {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", ve.msg)
		return
	}
	httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
}

func writeStoreError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "规则不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "规则操作失败")
	}
	return false
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return nil, false
	}
	return body, true
}
