// Package rules：DNS 分流规则：增删改查、原子重排。
//
// 阶段：M4。依赖：store（草稿）。事件：写操作发布 config.draft.changed（应用后生效）。
// 规则引用的上游、规则集是否存在由配置生成阶段统一核对（同路由规则）。
package rules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力。
type Store interface {
	ListDNSRules(ctx context.Context) ([]store.DNSRule, error)
	GetDNSRule(ctx context.Context, id string) (store.DNSRule, error)
	CreateDNSRule(ctx context.Context, in store.NewDNSRule) (store.DNSRule, int64, error)
	UpdateDNSRule(ctx context.Context, id string, expect store.DNSRule, in store.NewDNSRule) (store.DNSRule, int64, error)
	DeleteDNSRule(ctx context.Context, id string) (int64, error)
	ReorderDNSRules(ctx context.Context, ids []string) (int64, error)
}

// Events 是事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	store  Store
	events Events
}

func New(st Store, events Events) *Module { return &Module{store: st, events: events} }

func (*Module) Name() string { return "dns.rules" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/dns/rules", m.list)
	r.Handle("POST /api/v1/dns/rules", m.create)
	r.Handle("GET /api/v1/dns/rules/{id}", m.get)
	r.Handle("PATCH /api/v1/dns/rules/{id}", m.update)
	r.Handle("DELETE /api/v1/dns/rules/{id}", m.delete)
	r.Handle("PUT /api/v1/dns/rules/order", m.reorder)
}

type ruleInput struct {
	MatchType    string   `json:"matchType"`
	Values       []string `json:"values"`
	Server       string   `json:"server"`
	DisableCache bool     `json:"disableCache"`
	Enabled      bool     `json:"enabled"`
}

var inputFields = []string{"matchType", "values", "server", "disableCache", "enabled"}

func (in ruleInput) validate() (store.NewDNSRule, error) {
	switch in.MatchType {
	case "domain", "domain_suffix", "domain_keyword", "geosite", "rule_set", "source_ip_cidr":
	default:
		return store.NewDNSRule{}, invalid("不支持的匹配方式")
	}
	if len(in.Values) == 0 {
		return store.NewDNSRule{}, invalid("至少填写一个匹配值")
	}
	values := make([]string, len(in.Values))
	for i, v := range in.Values {
		v = strings.TrimSpace(v)
		if v == "" {
			return store.NewDNSRule{}, invalid("匹配值不能为空")
		}
		if in.MatchType == "source_ip_cidr" && !validCIDR(v) {
			return store.NewDNSRule{}, invalid("来源地址「" + v + "」不是合法的 IP 或 CIDR")
		}
		values[i] = v
	}
	server := strings.TrimSpace(in.Server)
	if server == "" {
		return store.NewDNSRule{}, invalid("请选择上游")
	}
	return store.NewDNSRule{MatchType: in.MatchType, Values: values, Server: server, DisableCache: in.DisableCache, Enabled: in.Enabled}, nil
}

func validCIDR(v string) bool {
	if strings.Contains(v, "/") {
		_, err := netip.ParsePrefix(v)
		return err == nil
	}
	_, err := netip.ParseAddr(v)
	return err == nil
}

func ruleJSON(r store.DNSRule) map[string]any {
	values := r.Values
	if values == nil {
		values = []string{}
	}
	return map[string]any{"id": r.ID, "matchType": r.MatchType, "values": values, "server": r.Server, "disableCache": r.DisableCache, "enabled": r.Enabled}
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	items, err := m.store.ListDNSRules(r.Context())
	if !writeStoreError(w, err) {
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, ruleJSON(it))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	it, err := m.store.GetDNSRule(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ruleJSON(it))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var in ruleInput
	if err := decodeStrict(body, &in, inputFields); err != nil {
		writeValidationError(w, err)
		return
	}
	nin, err := in.validate()
	if err != nil {
		writeValidationError(w, err)
		return
	}
	it, rev, err := m.store.CreateDNSRule(r.Context(), nin)
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, ruleJSON(it))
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
		cur, err := m.store.GetDNSRule(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		base, _ := json.Marshal(ruleInput{MatchType: cur.MatchType, Values: cur.Values, Server: cur.Server, DisableCache: cur.DisableCache, Enabled: cur.Enabled})
		merged, err := mergePatch(base, patch, []string{"id"})
		if err != nil {
			writeValidationError(w, err)
			return
		}
		var in ruleInput
		if err := decodeStrict(merged, &in, inputFields); err != nil {
			writeValidationError(w, err)
			return
		}
		nin, err := in.validate()
		if err != nil {
			writeValidationError(w, err)
			return
		}
		it, rev, err := m.store.UpdateDNSRule(r.Context(), id, cur, nin)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, ruleJSON(it))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "规则刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteDNSRule(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

func (m *Module) reorder(w http.ResponseWriter, r *http.Request) {
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	if body.IDs == nil {
		writeValidationError(w, invalid("该字段不能为 null"))
		return
	}
	rev, err := m.store.ReorderDNSRules(r.Context(), body.IDs)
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

func (m *Module) draftChanged(revision int64) {
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": revision})
	}
}
