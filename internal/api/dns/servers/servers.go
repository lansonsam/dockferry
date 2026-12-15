// Package servers：DNS 上游服务器：增删改查、测试可用性与延迟。
//
// 阶段：M4。依赖：store（草稿）、platform/dnsfront（地址解析、测试查询）、
// Kernel（经代理出站测试时借用 sing-box 的 fetch-in 通道，可为 nil）。
// 事件：写操作发布 config.draft.changed（应用后生效）。
//
// 延迟是运行时测量值：存在模块内存里，不入库，面板重启后为 null。
package servers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力。
type Store interface {
	ListDNSServers(ctx context.Context) ([]store.DNSServer, error)
	GetDNSServer(ctx context.Context, id string) (store.DNSServer, error)
	CreateDNSServer(ctx context.Context, in store.NewDNSServer) (store.DNSServer, int64, error)
	UpdateDNSServer(ctx context.Context, id string, expect store.DNSServer, in store.NewDNSServer) (store.DNSServer, int64, error)
	DeleteDNSServer(ctx context.Context, id string) (int64, error)
}

// Events 是事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

// Kernel 提供经指定出站拨号的能力（platform/singbox.Local 实现）；可为 nil。
type Kernel interface {
	Running() bool
	RulesetDialer(ctx context.Context, detour string) (func(context.Context, string, string) (net.Conn, error), error)
}

// Prober 执行一次测试查询；默认是 dnsfront.ProbeServer，测试可替换。
type Prober func(ctx context.Context, typ, address string, dial dnsfront.Dialer, proxied bool) (time.Duration, error)

type Module struct {
	store  Store
	events Events
	kernel Kernel
	probe  Prober

	mu      sync.Mutex
	latency map[string]int64 // id → 毫秒；-1 表示最近一次测试失败
}

func New(st Store, events Events, kernel Kernel) *Module {
	return &Module{store: st, events: events, kernel: kernel, probe: dnsfront.ProbeServer, latency: map[string]int64{}}
}

// SetProber 替换测试实现（单元测试用）。
func (m *Module) SetProber(p Prober) { m.probe = p }

func (*Module) Name() string { return "dns.servers" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/dns/servers", m.list)
	r.Handle("POST /api/v1/dns/servers", m.create)
	r.Handle("GET /api/v1/dns/servers/{id}", m.get)
	r.Handle("PATCH /api/v1/dns/servers/{id}", m.update)
	r.Handle("DELETE /api/v1/dns/servers/{id}", m.delete)
	r.Handle("POST /api/v1/dns/servers/{id}/test", m.test)
}

// 生成器自己会写出的服务器 tag，用户不能占用。
var reservedTags = map[string]bool{"local": true, "local-hosts": true, "fakeip": true}

type serverInput struct {
	Tag     string `json:"tag"`
	Type    string `json:"type"`
	Group   string `json:"group"`
	Address string `json:"address"`
	Detour  string `json:"detour"`
	Enabled bool   `json:"enabled"`
}

var inputFields = []string{"tag", "type", "group", "address", "detour", "enabled"}

func (in serverInput) validate() (store.NewDNSServer, error) {
	tag := strings.TrimSpace(in.Tag)
	switch {
	case tag == "":
		return store.NewDNSServer{}, invalid("请输入名称")
	case utf8.RuneCountInString(tag) > 32:
		return store.NewDNSServer{}, invalid("名称不能超过 32 个字符")
	case reservedTags[tag]:
		return store.NewDNSServer{}, invalid("名称「" + tag + "」是保留名称，请换一个")
	}
	switch in.Type {
	case "udp", "tcp", "doh", "dot", "doq", "dhcp":
	default:
		return store.NewDNSServer{}, invalid("不支持的上游类型")
	}
	switch in.Group {
	case "domestic", "foreign", "bootstrap":
	default:
		return store.NewDNSServer{}, invalid("不支持的分组")
	}
	address := strings.TrimSpace(in.Address)
	if _, err := dnsfront.ParseServerAddress(in.Type, address); err != nil {
		return store.NewDNSServer{}, invalid(err.Error())
	}
	return store.NewDNSServer{Tag: tag, Type: in.Type, Group: in.Group, Address: address, Detour: strings.TrimSpace(in.Detour), Enabled: in.Enabled}, nil
}

func (m *Module) serverJSON(s store.DNSServer) map[string]any {
	m.mu.Lock()
	ms, ok := m.latency[s.ID]
	m.mu.Unlock()
	var latency any
	if ok && ms >= 0 {
		latency = ms
	}
	return map[string]any{
		"id": s.ID, "tag": s.Tag, "type": s.Type, "group": s.Group, "address": s.Address,
		"detour": s.Detour, "enabled": s.Enabled, "latency": latency,
	}
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	items, err := m.store.ListDNSServers(r.Context())
	if !writeStoreError(w, err) {
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, s := range items {
		out = append(out, m.serverJSON(s))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	s, err := m.store.GetDNSServer(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, m.serverJSON(s))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var in serverInput
	if err := decodeStrict(body, &in, inputFields); err != nil {
		writeValidationError(w, err)
		return
	}
	nin, err := in.validate()
	if err != nil {
		writeValidationError(w, err)
		return
	}
	s, rev, err := m.store.CreateDNSServer(r.Context(), nin)
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, m.serverJSON(s))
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
		cur, err := m.store.GetDNSServer(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		base, _ := json.Marshal(serverInput{Tag: cur.Tag, Type: cur.Type, Group: cur.Group, Address: cur.Address, Detour: cur.Detour, Enabled: cur.Enabled})
		merged, err := mergePatch(base, patch, []string{"id", "latency"})
		if err != nil {
			writeValidationError(w, err)
			return
		}
		var in serverInput
		if err := decodeStrict(merged, &in, inputFields); err != nil {
			writeValidationError(w, err)
			return
		}
		nin, err := in.validate()
		if err != nil {
			writeValidationError(w, err)
			return
		}
		s, rev, err := m.store.UpdateDNSServer(r.Context(), id, cur, nin)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		// 地址或出站变了，旧延迟不再代表这个上游。
		if cur.Address != s.Address || cur.Type != s.Type || cur.Detour != s.Detour {
			m.mu.Lock()
			delete(m.latency, id)
			m.mu.Unlock()
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, m.serverJSON(s))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "上游刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rev, err := m.store.DeleteDNSServer(r.Context(), id)
	if !writeStoreError(w, err) {
		return
	}
	m.mu.Lock()
	delete(m.latency, id)
	m.mu.Unlock()
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

// test 真实发一次查询。直连上游由面板直接查；经代理的上游借 sing-box 的 fetch-in 通道
// 走对应出站（需要内核在运行，且活跃配置里已有该出站的通道——应用过包含它的配置）。
// DoQ / DHCP 面板无法直接测试，返回 422 说明原因，不伪造延迟。
// 查询失败（超时、拒绝、SERVFAIL）返回 200 且 latency=null。
func (m *Module) test(w http.ResponseWriter, r *http.Request) {
	httpx.ExtendDeadline(w, 30*time.Second)
	s, err := m.store.GetDNSServer(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	if s.Type == "doq" || s.Type == "dhcp" {
		httpx.WriteError(w, http.StatusUnprocessableEntity, "DNS_TEST_UNSUPPORTED", "DoQ 和 DHCP 上游暂不支持在面板里测试，可应用配置后在查询日志里观察解析结果")
		return
	}
	var dial dnsfront.Dialer
	proxied := s.Detour != "" && s.Detour != "direct"
	if proxied {
		if m.kernel == nil || !m.kernel.Running() {
			httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", "该上游经代理出站「"+s.Detour+"」，需要内核在运行才能测试；请先应用配置")
			return
		}
		d, err := m.kernel.RulesetDialer(r.Context(), s.Detour)
		if err != nil {
			httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", "无法经出站「"+s.Detour+"」测试：当前生效的配置里还没有这个出站的通道，请先应用配置")
			return
		}
		dial = d
	}
	_, timeout, ok := httpx.ProbeOptions(w, r, "", 0)
	if !ok {
		return
	}
	ctx := r.Context()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
		defer cancel()
	}
	elapsed, err := m.probe(ctx, s.Type, s.Address, dial, proxied)
	if r.Context().Err() != nil {
		return
	}
	ms := int64(-1)
	if err == nil {
		ms = max(elapsed.Milliseconds(), 1)
	}
	m.mu.Lock()
	m.latency[s.ID] = ms
	m.mu.Unlock()
	httpx.WriteJSON(w, http.StatusOK, m.serverJSON(s))
}

func (m *Module) draftChanged(revision int64) {
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": revision})
	}
}

// —— 通用的请求解析与错误映射 ——

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

// decodeStrict 严格解码完整输入：未知字段、null、缺少必填字段都拒绝。
func decodeStrict(body []byte, v any, required []string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return invalid("请求参数不正确")
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return invalid("该字段不能为 null")
		}
	}
	for _, k := range required {
		if _, ok := fields[k]; !ok {
			return invalid("缺少字段 " + k)
		}
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("请求参数不正确")
	}
	return nil
}

// mergePatch 把 PATCH 的字段叠加到当前输入上；服务端字段出现在 patch 里直接拒绝。
func mergePatch(current []byte, patch map[string]json.RawMessage, readonly []string) ([]byte, error) {
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(current, &base); err != nil {
		return nil, errors.New("已保存的数据损坏")
	}
	for k, raw := range patch {
		for _, ro := range readonly {
			if k == ro {
				return nil, invalid("该字段为只读")
			}
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, invalid("该字段不能为 null")
		}
		base[k] = raw
	}
	return json.Marshal(base)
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
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "DNS 上游不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "DNS 上游操作失败")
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
