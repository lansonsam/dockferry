// Package settings：全局设置（web/schemas/system.ts settingsSchema）：
// 代理模式、端口、日志级别、探测、测速参数。存储在 settings 表 key=general 一行 JSON。
//
// 阶段：M2。GET/PATCH 已实现（含草稿记录与事件发布）。
// 依赖：store（草稿）
// 事件：PATCH 发布 config.draft.changed（全部字段都影响生成的 sing-box 配置）。
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"unicode/utf8"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力，由 internal/store 实现。
type Store interface {
	GetSettings(ctx context.Context, key string) ([]byte, error)
	UpdateSettings(ctx context.Context, key string, defaults []byte, summary string, merge func([]byte) ([]byte, error)) ([]byte, int64, error)
}

// Events 是本模块需要的事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

// keyGeneral 是常规设置在 settings 表里的 key。
const keyGeneral = "general"

type Module struct {
	store  Store
	events Events
}

func New(st Store, events Events) *Module {
	return &Module{store: st, events: events}
}

func (*Module) Name() string { return "settings" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/settings", m.get)
	r.Handle("PATCH /api/v1/settings", m.patch)
}

// defaults 是 settings 表还没有行时的初始形状，字段值与前端 mock 种子
// （web/mocks/seed.ts seedSettings）一致——前端合同假定这些字段永远存在。
var defaults = json.RawMessage(`{
	"defaultMode": "rule",
	"mode": "rule",
	"mixedPort": 17890,
	"tproxyPort": 17893,
	"allowLan": true,
	"logLevel": "info",
	"sniff": true,
	"sniffOverrideDestination": false,
	"ipv6": false,
	"delayTestUrl": "https://www.gstatic.com/generate_204",
	"delayTimeoutMs": 5000,
	"subscriptionDetour": "节点选择"
}`)

func (m *Module) current(ctx context.Context) (json.RawMessage, error) {
	doc, err := m.store.GetSettings(ctx, keyGeneral)
	if errors.Is(err, store.ErrSettingsMissing) {
		return defaults, nil
	}
	if err != nil {
		return nil, err
	}
	// 库里的文档每次写入前都经过完整校验；读出来直接信任，不重复校验。
	return json.RawMessage(doc), nil
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	doc, err := m.current(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeRawJSON(w, doc)
}

func (m *Module) patch(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(body, &patch); err != nil || len(patch) == 0 {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	merged, rev, err := m.store.UpdateSettings(r.Context(), keyGeneral, defaults, "更新常规设置", func(cur []byte) ([]byte, error) {
		merged, err := mergePatch(cur, patch)
		if err != nil {
			return nil, err
		}
		return merged, validateSettings(merged)
	})
	if _, ok := errors.AsType[*validationError](err); ok {
		writeValidationError(w, err)
		return
	}
	if !writeStoreError(w, err) {
		return
	}
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": rev})
	}
	writeRawJSON(w, merged)
}

// writeRawJSON 原样输出已校验的 JSON 文档：字段顺序保留，数值精度不变。
func writeRawJSON(w http.ResponseWriter, doc json.RawMessage) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc)
}

// —— 校验（逐字段对应 settingsSchema；PATCH 合并结果总是完整文档）——

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

// schemaKeys 是合同里的全部字段；其他键一律拒绝（Zod 严格模式语义）。
var schemaKeys = []string{
	"defaultMode", "mode", "mixedPort", "tproxyPort", "allowLan", "logLevel",
	"sniff", "sniffOverrideDestination", "ipv6", "delayTestUrl", "delayTimeoutMs", "subscriptionDetour",
}

// mergePatch 把 PATCH 的部分字段叠加到当前文档：缺省沿用，未知键/只读语义不存在
// （settings 没有服务端生成字段），显式 null 拒绝。
func mergePatch(current json.RawMessage, patch map[string]json.RawMessage) (json.RawMessage, error) {
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(current, &base); err != nil || base == nil {
		return nil, errors.New("已保存的设置数据损坏")
	}
	known := map[string]bool{}
	for _, k := range schemaKeys {
		known[k] = true
	}
	for k, raw := range patch {
		if !known[k] {
			return nil, invalid("请求参数不正确")
		}
		if bytes.Equal(raw, []byte("null")) {
			return nil, invalid("该字段不能为 null")
		}
		base[k] = raw
	}
	return json.Marshal(base)
}

// input 是完整设置的解码结构；数值用 json.Number 以拒绝小数（Zod 的 .int()）。
type input struct {
	DefaultMode              string      `json:"defaultMode"`
	Mode                     string      `json:"mode"`
	MixedPort                json.Number `json:"mixedPort"`
	TproxyPort               json.Number `json:"tproxyPort"`
	AllowLan                 *bool       `json:"allowLan"`
	LogLevel                 string      `json:"logLevel"`
	Sniff                    *bool       `json:"sniff"`
	SniffOverrideDestination *bool       `json:"sniffOverrideDestination"`
	IPv6                     *bool       `json:"ipv6"`
	DelayTestURL             string      `json:"delayTestUrl"`
	DelayTimeoutMs           json.Number `json:"delayTimeoutMs"`
	SubscriptionDetour       string      `json:"subscriptionDetour"`
}

func oneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

func portRange(n json.Number) bool {
	v, err := n.Int64()
	return err == nil && v >= 1 && v <= 65535
}

// validURL 对应 z.url()：合法 URL 且带 scheme 和主机名。
func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && u.Hostname() != ""
}

// validateSettings 对合并后的完整文档逐字段复核。布尔字段用指针区分“缺失”和 false：
// 合并结果的 12 个键必须全部存在且类型正确。
func validateSettings(doc json.RawMessage) error {
	var in input
	d := json.NewDecoder(bytes.NewReader(doc))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return invalid("请求参数不正确")
	}
	// 缺失的键解码后是零值，与合法值不可区分；显式复核每个键都在场。
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(doc, &keys); err != nil {
		return invalid("请求参数不正确")
	}
	for _, k := range schemaKeys {
		if _, ok := keys[k]; !ok {
			return invalid("请求参数不正确")
		}
	}
	// json.Number 会接受带引号的数字（"7890"），z.number() 不会——数值字段的原始
	// 令牌必须以数字或负号开头，挡住字符串形式的数字。
	for _, k := range []string{"mixedPort", "tproxyPort", "delayTimeoutMs"} {
		raw := bytes.TrimSpace(keys[k])
		if len(raw) == 0 || !(raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
			return invalid("请求参数不正确")
		}
	}
	if !oneOf(in.DefaultMode, "rule", "global", "direct") || !oneOf(in.Mode, "rule", "global", "direct") {
		return invalid("代理模式不正确")
	}
	if !portRange(in.MixedPort) || !portRange(in.TproxyPort) {
		return invalid("端口范围 1-65535")
	}
	if in.AllowLan == nil || in.Sniff == nil || in.SniffOverrideDestination == nil || in.IPv6 == nil {
		return invalid("请求参数不正确")
	}
	if !oneOf(in.LogLevel, "debug", "info", "warn", "error") {
		return invalid("日志级别不正确")
	}
	if !validURL(in.DelayTestURL) {
		return invalid("请输入有效地址")
	}
	timeout, err := in.DelayTimeoutMs.Int64()
	if err != nil || timeout < 500 || timeout > 30000 {
		return invalid("测速超时范围 500-30000 毫秒")
	}
	if utf8.RuneCountInString(in.SubscriptionDetour) < 1 {
		return invalid("请选择订阅更新出站")
	}
	return nil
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
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "设置操作失败")
	}
	return false
}
