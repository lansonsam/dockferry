// Package rulesets：规则集（远程 .srs 规则集）：增删改查、手动刷新。
//
// 阶段：M2。CRUD 和 refresh 已实现（含草稿记录与事件发布）。
// 依赖：store（草稿）、netfetch（远程拉取，经 Fetcher 窄接口注入）、
// platform/singbox（二进制格式校验、代理出站刷新，经 Kernel 窄接口注入）
// 事件：写操作发布 config.draft.changed；刷新成功另发 ruleset.refreshed。
//
// 文本（source）刷新检查源文件结构；二进制（binary）刷新用 sing-box rule-set decompile
// 校验并统计规则数。指定代理出站时经 sing-box 的对应出站连接已校验的目标。
package rulesets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力，由 internal/store 实现。
type Store interface {
	ListRulesets(ctx context.Context) ([]store.Ruleset, error)
	GetRuleset(ctx context.Context, id string) (store.Ruleset, error)
	CreateRuleset(ctx context.Context, in store.NewRuleset) (store.Ruleset, int64, error)
	UpdateRuleset(ctx context.Context, id string, expect store.Ruleset, in store.NewRuleset) (store.Ruleset, int64, error)
	DeleteRuleset(ctx context.Context, id string) (int64, error)
	UpdateRulesetRefresh(ctx context.Context, expected store.Ruleset, content []byte, entries int) (store.Ruleset, int64, error)
	RulesetUsage(ctx context.Context) (map[string]int, error)
}

// Events 是本模块需要的事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

// Fetcher 是一次远程拉取；真实实现是 netfetch.Fetch，测试注入替身。
type Fetcher func(ctx context.Context, rawURL string, opts netfetch.Options) (*netfetch.Result, error)

// Kernel 是二进制校验和代理出站刷新需要的内核能力（platform/singbox 实现）；可为 nil。
type Kernel interface {
	Available() bool
	Running() bool
	// DecompileRuleset 校验二进制（.srs）内容，返回规则条数和反编译出的源 JSON。
	DecompileRuleset(ctx context.Context, content []byte) (entries int, source []byte, output string, err error)
	// RulesetDialer 返回指定出站的拨号器。
	RulesetDialer(ctx context.Context, detour string) (func(context.Context, string, string) (net.Conn, error), error)
}

type Module struct {
	store  Store
	events Events
	fetch  Fetcher
	kernel Kernel
}

func New(st Store, events Events, fetch Fetcher, kernel Kernel) *Module {
	return &Module{store: st, events: events, fetch: fetch, kernel: kernel}
}

func (*Module) Name() string { return "rulesets" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/rulesets", m.list)
	r.Handle("POST /api/v1/rulesets", m.create)
	r.Handle("GET /api/v1/rulesets/{id}", m.get)
	r.Handle("PATCH /api/v1/rulesets/{id}", m.update)
	r.Handle("DELETE /api/v1/rulesets/{id}", m.delete)
	r.Handle("POST /api/v1/rulesets/{id}/refresh", m.refresh)
}

// rulesetJSON 拼出前端 rulesetSchema 的形状（snake_case 列名转 camelCase）。
// usedBy 是实时统计，由调用方查询后传入；lastUpdated 是 RFC3339 或 null。
func rulesetJSON(rs store.Ruleset, usedBy int) map[string]any {
	var lastUpdated any
	if rs.LastUpdated != nil {
		lastUpdated = time.UnixMilli(*rs.LastUpdated).UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"id":                  rs.ID,
		"tag":                 rs.Tag,
		"url":                 rs.URL,
		"format":              rs.Format,
		"updateIntervalHours": rs.UpdateIntervalHours,
		"detour":              rs.Detour,
		"builtin":             rs.Builtin,
		"entries":             rs.Entries,
		"lastUpdated":         lastUpdated,
		"usedBy":              usedBy,
	}
}

func (m *Module) readUsage(w http.ResponseWriter, r *http.Request) (map[string]int, bool) {
	counts, err := m.store.RulesetUsage(r.Context())
	return counts, writeStoreError(w, err)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	items, err := m.store.ListRulesets(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	usage, ok := m.readUsage(w, r)
	if !ok {
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, rs := range items {
		out = append(out, rulesetJSON(rs, usage[rs.Tag]))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	rs, err := m.store.GetRuleset(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	usage, ok := m.readUsage(w, r)
	if !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rulesetJSON(rs, usage[rs.Tag]))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	in, err := decodeRulesetInput(body)
	if err != nil {
		writeValidationError(w, err)
		return
	}
	usage, ok := m.readUsage(w, r)
	if !ok {
		return
	}
	rs, rev, err := m.store.CreateRuleset(r.Context(), in)
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, rulesetJSON(rs, usage[rs.Tag]))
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
	usage, ok := m.readUsage(w, r)
	if !ok {
		return
	}
	// 读取 → 合并 → 写回不是原子的：UpdateRuleset 在写事务里复核可写字段，
	// 被改过就 ErrStale，重试一次后仍冲突就如实报告（同 nodes 的模式）。
	for attempt := 0; attempt < 2; attempt++ {
		cur, err := m.store.GetRuleset(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		merged, err := mergePatch(cur, patch)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		in, err := decodeRulesetInput(merged)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		rs, rev, err := m.store.UpdateRuleset(r.Context(), id, cur, in)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, rulesetJSON(rs, usage[rs.Tag]))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "规则集刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteRuleset(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

// refresh 拉取规则集并保存草稿缓存，失败时保留原缓存和草稿版本。
func (m *Module) refresh(w http.ResponseWriter, r *http.Request) {
	// 下载（可能经代理）+ 内核校验
	httpx.ExtendDeadline(w, 2*time.Minute)
	rs, validation, entries, body, err := m.fetchAndValidate(r.Context(), r.PathValue("id"))
	if err != nil {
		m.writeRefreshError(w, err)
		return
	}
	usage, ok := m.readUsage(w, r)
	if !ok {
		return
	}
	updated, err := m.writeBack(r.Context(), rs, body, entries)
	if err != nil {
		m.writeRefreshError(w, err)
		return
	}
	response := rulesetJSON(updated, usage[updated.Tag])
	response["validation"] = validation
	httpx.WriteJSON(w, http.StatusOK, response)
}

// RefreshOne 拉取、校验并写回一条规则集的缓存（含草稿记录与事件）。
// core 模块的 geo-update 复用它批量刷新内置规则集——编排逻辑只有一份，
// 跨模块复用走这个导出入口（core 声明同签名窄接口，由 internal/app 注入）。
func (m *Module) RefreshOne(ctx context.Context, id string) (entries int, err error) {
	rs, _, entries, body, err := m.fetchAndValidate(ctx, id)
	if err != nil {
		return 0, err
	}
	if _, err := m.writeBack(ctx, rs, body, entries); err != nil {
		return 0, err
	}
	return entries, nil
}

// refreshError 是刷新失败的分类错误：kind 决定 HTTP 状态码和用户提示。
type refreshError struct {
	kind string // conflict / unavailable / fetch / format / notfound / internal
	msg  string
	err  error
}

func (e *refreshError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return e.msg
}

func (m *Module) writeRefreshError(w http.ResponseWriter, err error) {
	re := &refreshError{}
	if !errors.As(err, &re) {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "规则集刷新失败")
		return
	}
	switch re.kind {
	case "notfound":
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "规则集不存在")
	case "conflict":
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", "刷新期间规则集已变更，请重试")
	case "unavailable":
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", re.msg)
	case "notrunning":
		httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", re.msg)
	case "format":
		httpx.WriteError(w, http.StatusBadGateway, "REFRESH_FAILED", re.msg)
	case "fetch":
		if errors.Is(re.err, netfetch.ErrPolicy) {
			httpx.WriteError(w, http.StatusBadRequest, "FETCH_BLOCKED", "该地址不允许访问（仅支持公网 http/https）")
			return
		}
		httpx.WriteError(w, http.StatusBadGateway, "REFRESH_FAILED", "规则集拉取失败，请检查地址是否可访问")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "规则集操作失败")
	}
}

// fetchAndValidate 读取规则集、按其 detour 选择出站拉取、按格式校验内容。
// validation 是合同 rulesetRefreshSchema 的枚举：source 只有结构检查（structure_only），
// binary 经内核 decompile 完整校验（kernel）。
func (m *Module) fetchAndValidate(ctx context.Context, id string) (rs store.Ruleset, validation string, entries int, body []byte, err error) {
	rs, err = m.store.GetRuleset(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return rs, "", 0, nil, &refreshError{kind: "notfound", err: err}
		}
		if errors.Is(err, store.ErrUnavailable) {
			return rs, "", 0, nil, &refreshError{kind: "internal", err: err}
		}
		return rs, "", 0, nil, &refreshError{kind: "internal", err: err}
	}
	opts := netfetch.Options{}
	if rs.Detour != "" && rs.Detour != "direct" {
		if m.kernel == nil || !m.kernel.Available() {
			return rs, "", 0, nil, &refreshError{kind: "unavailable", msg: "指定代理出站需要 sing-box 内核（请安装 sing-box 并加入 PATH，或设置 DOCKFERRY_SINGBOX）"}
		}
		if !m.kernel.Running() {
			return rs, "", 0, nil, &refreshError{kind: "notrunning", msg: "内核未在运行，无法经代理出站下载；请先应用配置，或把下载出站改为直连"}
		}
		dial, kerr := m.kernel.RulesetDialer(ctx, rs.Detour)
		if kerr != nil {
			return rs, "", 0, nil, &refreshError{kind: "notrunning", msg: "无法使用指定的代理出站：" + kerr.Error()}
		}
		opts.DialContext = dial
	}
	result, err := m.fetch(ctx, rs.URL, opts)
	if err != nil {
		return rs, "", 0, nil, &refreshError{kind: "fetch", err: err}
	}
	if rs.Format == "binary" {
		// 二进制（.srs）用内核 decompile 校验：内容是不是合法规则集由 sing-box 说了算，
		// 面板不猜二进制格式。
		if m.kernel == nil || !m.kernel.Available() {
			return rs, "", 0, nil, &refreshError{kind: "unavailable", msg: "二进制规则集校验需要 sing-box 内核（请安装 sing-box 并加入 PATH，或设置 DOCKFERRY_SINGBOX）"}
		}
		entries, source, output, kerr := m.kernel.DecompileRuleset(ctx, result.Body)
		if kerr != nil {
			msg := "二进制规则集校验未通过"
			if output != "" {
				msg += "：" + output
			}
			return rs, "", 0, nil, &refreshError{kind: "format", msg: msg, err: kerr}
		}
		// 缓存存反编译后的源 JSON 而不是原始二进制：sing-box 运行时自己下载远程二进制，
		// 面板缓存的唯一用途是本地展开（/rules/test 预演 geosite/geoip/rule_set），
		// 存 JSON 就不必在面板里重实现二进制格式。
		return rs, "kernel", entries, source, nil
	}
	entries, err = countSourceEntries(result.Body)
	if err != nil {
		return rs, "", 0, nil, &refreshError{kind: "format", msg: "规则集内容格式不正确，无法解析", err: err}
	}
	return rs, "structure_only", entries, result.Body, nil
}

// writeBack 把校验过的内容写回草稿缓存（含并发版本复核、草稿记录和事件）。
func (m *Module) writeBack(ctx context.Context, expected store.Ruleset, content []byte, entries int) (store.Ruleset, error) {
	updated, rev, err := m.store.UpdateRulesetRefresh(ctx, expected, content, entries)
	if errors.Is(err, store.ErrStale) {
		return store.Ruleset{}, &refreshError{kind: "conflict", err: err}
	}
	if err != nil {
		return store.Ruleset{}, &refreshError{kind: "internal", err: err}
	}
	m.draftChanged(rev)
	if m.events != nil {
		m.events.Publish(eventbus.RulesetRefreshed, map[string]any{"id": updated.ID, "tag": updated.Tag})
	}
	return updated, nil
}

// countSourceEntries 验证已知的源文件结构。规则兼容性由实际应用配置的内核校验。
func countSourceEntries(body []byte) (int, error) {
	var doc struct {
		Version int                          `json:"version"`
		Rules   []map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return 0, err
	}
	if doc.Version < 1 || doc.Version > 5 || doc.Rules == nil {
		return 0, errors.New("missing rules or unsupported version")
	}
	for _, rule := range doc.Rules {
		if len(rule) == 0 {
			return 0, errors.New("empty rule")
		}
	}
	return len(doc.Rules), nil
}

func (m *Module) draftChanged(revision int64) {
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": revision})
	}
}

// —— 输入校验（合同：web/schemas/ruleset.ts rulesetInputSchema）——

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

// tag 字符集与前端 Zod 一致：/^[a-z0-9._!-]+$/i（字母数字点下划线叹号连字符）。
var tagPattern = regexp.MustCompile(`^[a-zA-Z0-9._!-]+$`)

type inputFields struct {
	Tag                 string      `json:"tag"`
	URL                 string      `json:"url"`
	Format              string      `json:"format"`
	UpdateIntervalHours json.Number `json:"updateIntervalHours"`
	Detour              string      `json:"detour"`
}

// decodeRulesetInput 严格解码并校验一份完整输入（创建表单或 PATCH 合并结果）。
func decodeRulesetInput(body []byte) (store.NewRuleset, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return store.NewRuleset{}, invalid("请求参数不正确")
	}
	for _, raw := range fields {
		if string(raw) == "null" {
			return store.NewRuleset{}, invalid("该字段不能为 null")
		}
	}
	var in inputFields
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return store.NewRuleset{}, invalid("请求参数不正确")
	}
	tag := strings.TrimSpace(in.Tag)
	if tag == "" {
		return store.NewRuleset{}, invalid("请输入标签")
	}
	if utf8.RuneCountInString(tag) > 48 || !tagPattern.MatchString(tag) {
		return store.NewRuleset{}, invalid("只能包含字母、数字、点、下划线、! 和连字符")
	}
	if !validRemoteURL(in.URL) {
		return store.NewRuleset{}, invalid("请输入有效地址")
	}
	if in.Format != "binary" && in.Format != "source" {
		return store.NewRuleset{}, invalid("格式不正确")
	}
	hours, err := in.UpdateIntervalHours.Int64()
	if err != nil || hours < 1 || hours > 720 {
		return store.NewRuleset{}, invalid("更新间隔范围 1-720 小时")
	}
	// json.Number 会接受带引号的数字（"24"），z.number() 不会——原始令牌必须是数字开头。
	if raw := bytes.TrimSpace(fields["updateIntervalHours"]); len(raw) == 0 || raw[0] < '0' || raw[0] > '9' {
		return store.NewRuleset{}, invalid("更新间隔范围 1-720 小时")
	}
	return store.NewRuleset{
		Tag: tag, URL: in.URL, Format: in.Format,
		UpdateIntervalHours: int(hours), Detour: in.Detour,
	}, nil
}

// validRemoteURL 对应前端 z.url()：合法 URL 且带主机名；协议限制（http/https）
// 由 netfetch 在拉取时把关——存一个将来才用的地址不该被私网政策挡在创建阶段。
func validRemoteURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.Scheme != ""
}

// mergePatch 把 PATCH 的部分字段叠加到当前记录上得到完整输入：
// 缺省沿用已保存的值；服务端字段（id/entries/lastUpdated/builtin/usedBy）不是合法输入，
// 出现在 patch 里直接拒绝，不与前端合同混淆。
func mergePatch(cur store.Ruleset, patch map[string]json.RawMessage) ([]byte, error) {
	base := map[string]json.RawMessage{}
	full, err := json.Marshal(rulesetJSON(cur, 0))
	if err != nil {
		return nil, errors.New("已保存的规则集数据损坏")
	}
	if err := json.Unmarshal(full, &base); err != nil {
		return nil, errors.New("已保存的规则集数据损坏")
	}
	for k := range patch {
		switch k {
		case "id", "entries", "lastUpdated", "builtin", "usedBy":
			return nil, invalid("该字段为只读")
		case "tag", "url", "format", "updateIntervalHours", "detour":
		default:
			return nil, invalid("请求参数不正确")
		}
	}
	for k, raw := range patch {
		if string(raw) == "null" {
			return nil, invalid("该字段不能为 null")
		}
		base[k] = raw
	}
	for _, k := range []string{"id", "entries", "lastUpdated", "builtin", "usedBy"} {
		delete(base, k)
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

// writeStoreError 把仓库错误映射成 HTTP；没有错误时返回 true 继续。
func writeStoreError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "规则集不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "规则集操作失败")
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
