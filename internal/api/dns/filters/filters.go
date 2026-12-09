// Package filters：DNS 过滤列表（广告拦截）：增删改查、手动刷新。
//
// 阶段：M4。依赖：store、netfetch（经 Fetcher 注入）、platform/dnsfront（解析列表）、
// Reloader（通知 DNS 前端重载，可为 nil）。事件：刷新成功发布 dns.filter.refreshed。
//
// 过滤列表是 DNS 前端的运行时数据：增删改和刷新都**立即生效**，不写草稿、不进配置快照。
// 刷新时把列表解析成规范化的拦截域名存进 dns_filters.content，前端加载时直接读。
package filters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力。
type Store interface {
	ListDNSFilters(ctx context.Context) ([]store.DNSFilter, error)
	GetDNSFilter(ctx context.Context, id string) (store.DNSFilter, error)
	CreateDNSFilter(ctx context.Context, in store.NewDNSFilter) (store.DNSFilter, error)
	UpdateDNSFilter(ctx context.Context, id string, expect store.DNSFilter, in store.NewDNSFilter) (store.DNSFilter, error)
	DeleteDNSFilter(ctx context.Context, id string) error
	UpdateDNSFilterRefresh(ctx context.Context, expected store.DNSFilter, content []byte, entries int) (store.DNSFilter, error)
}

// Events 是事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

// Fetcher 是一次远程拉取；真实实现是 netfetch.Fetch。
type Fetcher func(ctx context.Context, rawURL string, opts netfetch.Options) (*netfetch.Result, error)

// Reloader 让 DNS 前端重新加载已启用的过滤列表。
type Reloader interface {
	ReloadFilters(ctx context.Context) error
}

// Logger 写面板日志；可为 nil。
type Logger interface {
	Info(source, message string)
}

type Module struct {
	store  Store
	events Events
	fetch  Fetcher
	front  Reloader
	logger Logger
}

func New(st Store, events Events, fetch Fetcher, front Reloader, logger Logger) *Module {
	return &Module{store: st, events: events, fetch: fetch, front: front, logger: logger}
}

func (*Module) Name() string { return "dns.filters" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/dns/filters", m.list)
	r.Handle("POST /api/v1/dns/filters", m.create)
	r.Handle("GET /api/v1/dns/filters/{id}", m.get)
	r.Handle("PATCH /api/v1/dns/filters/{id}", m.update)
	r.Handle("DELETE /api/v1/dns/filters/{id}", m.delete)
	r.Handle("POST /api/v1/dns/filters/{id}/refresh", m.refresh)
}

// 远程列表的大小上限：大型 hosts 列表（StevenBlack 全量约 4 MiB）留足余量。
const maxListBytes = 32 << 20

type filterInput struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Format  string `json:"format"`
	Enabled bool   `json:"enabled"`
}

var inputFields = []string{"name", "url", "format", "enabled"}

func (in filterInput) validate() (store.NewDNSFilter, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return store.NewDNSFilter{}, invalid("请输入名称")
	}
	if utf8.RuneCountInString(name) > 64 {
		return store.NewDNSFilter{}, invalid("名称不能超过 64 个字符")
	}
	raw := strings.TrimSpace(in.URL)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return store.NewDNSFilter{}, invalid("请输入有效地址（http/https）")
	}
	if in.Format != "adguard" && in.Format != "hosts" {
		return store.NewDNSFilter{}, invalid("格式只能是 adguard 或 hosts")
	}
	return store.NewDNSFilter{Name: name, URL: raw, Format: in.Format, Enabled: in.Enabled}, nil
}

func filterJSON(f store.DNSFilter) map[string]any {
	var last any
	if f.LastUpdated != nil {
		last = time.UnixMilli(*f.LastUpdated).UTC().Format(time.RFC3339)
	}
	return map[string]any{"id": f.ID, "name": f.Name, "url": f.URL, "format": f.Format, "enabled": f.Enabled, "entries": f.Entries, "lastUpdated": last}
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	items, err := m.store.ListDNSFilters(r.Context())
	if !writeStoreError(w, err) {
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, f := range items {
		out = append(out, filterJSON(f))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	f, err := m.store.GetDNSFilter(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, filterJSON(f))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var in filterInput
	if err := decodeStrict(body, &in, inputFields); err != nil {
		writeValidationError(w, err)
		return
	}
	nin, err := in.validate()
	if err != nil {
		writeValidationError(w, err)
		return
	}
	f, err := m.store.CreateDNSFilter(r.Context(), nin)
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, filterJSON(f))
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
		cur, err := m.store.GetDNSFilter(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		base, _ := json.Marshal(filterInput{Name: cur.Name, URL: cur.URL, Format: cur.Format, Enabled: cur.Enabled})
		merged, err := mergePatch(base, patch, []string{"id", "entries", "lastUpdated"})
		if err != nil {
			writeValidationError(w, err)
			return
		}
		var in filterInput
		if err := decodeStrict(merged, &in, inputFields); err != nil {
			writeValidationError(w, err)
			return
		}
		nin, err := in.validate()
		if err != nil {
			writeValidationError(w, err)
			return
		}
		f, err := m.store.UpdateDNSFilter(r.Context(), id, cur, nin)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.reload(r.Context())
		httpx.WriteJSON(w, http.StatusOK, filterJSON(f))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "过滤列表刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	if !writeStoreError(w, m.store.DeleteDNSFilter(r.Context(), r.PathValue("id"))) {
		return
	}
	m.reload(r.Context())
	httpx.WriteOK(w)
}

// refresh 直连拉取列表（netfetch 默认出站政策：只允许公网 http/https），解析、写回并重载前端。
// 解析不出任何拦截规则时按失败处理，不覆盖已有缓存。
func (m *Module) refresh(w http.ResponseWriter, r *http.Request) {
	httpx.ExtendDeadline(w, 2*time.Minute)
	ctx := r.Context()
	f, err := m.store.GetDNSFilter(ctx, r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	res, err := m.fetch(ctx, f.URL, netfetch.Options{MaxBytes: maxListBytes, Timeout: 90 * time.Second})
	if err != nil {
		if errors.Is(err, netfetch.ErrPolicy) {
			httpx.WriteError(w, http.StatusBadRequest, "FETCH_BLOCKED", "该地址不允许访问（仅支持公网 http/https）")
			return
		}
		httpx.WriteError(w, http.StatusBadGateway, "REFRESH_FAILED", "过滤列表拉取失败，请检查地址是否可访问")
		return
	}
	content, entries, err := dnsfront.ParseFilter(f.Format, res.Body)
	if err != nil {
		msg := "过滤列表内容无法解析"
		if errors.Is(err, dnsfront.ErrEmptyFilter) {
			msg = "列表里没有可用的拦截规则，请检查地址和格式（adguard / hosts）是否选对"
		}
		httpx.WriteError(w, http.StatusBadGateway, "REFRESH_FAILED", msg)
		return
	}
	updated, err := m.store.UpdateDNSFilterRefresh(ctx, f, content, entries)
	if errors.Is(err, store.ErrStale) {
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", "刷新期间过滤列表已变更，请重试")
		return
	}
	if !writeStoreError(w, err) {
		return
	}
	m.reload(ctx)
	if m.events != nil {
		m.events.Publish(eventbus.DNSFilterRefreshed, map[string]any{"id": updated.ID, "entries": entries})
	}
	httpx.WriteJSON(w, http.StatusOK, filterJSON(updated))
}

// reload 通知前端重载。失败只记日志：数据已经写入，下次重载（或面板重启）会生效。
func (m *Module) reload(ctx context.Context) {
	if m.front == nil {
		return
	}
	if err := m.front.ReloadFilters(ctx); err != nil && m.logger != nil {
		m.logger.Info("dns", "重新加载过滤列表失败："+err.Error())
	}
}
