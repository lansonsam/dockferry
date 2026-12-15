// Package nodes：代理节点：增删改查、粘贴分享链接导入、批量测速、导出分享链接。
//
// 阶段：M2。全部实现（含草稿记录与事件发布）；测速经内核 Clash API，内核不可用时如实报错。
// 依赖：store（草稿）、eventbus（发布 config.draft.changed）、platform/singbox（测速）
package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力，由 internal/store 实现。
type Store interface {
	ListNodes(ctx context.Context) ([]store.Node, error)
	GetNode(ctx context.Context, id string) (store.Node, error)
	CreateNode(ctx context.Context, in store.NewNode) (store.Node, int64, error)
	UpdateNode(ctx context.Context, id string, expect store.Node, in store.NewNode) (store.Node, int64, error)
	DeleteNode(ctx context.Context, id string) (int64, error)
	InsertImportedNodes(ctx context.Context, nodes []store.NewNode) (int, int64, error)
	UpdateNodeLatency(ctx context.Context, id string, latencyMs, testedAt int64) (bool, error)
	GetSettings(ctx context.Context, key string) ([]byte, error)
}

// Kernel 是测速需要的内核能力（platform/singbox 实现）。
type Kernel interface {
	Available() bool
	Running() bool
	Delay(ctx context.Context, tag, testURL string, timeoutMs int) (int64, error)
}

// Events 是本模块需要的事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	store  Store
	events Events
	kernel Kernel
}

// New 组装节点模块。kernel 为 nil（未配置 sing-box）时测速按内核不可用如实报错。
func New(st Store, events Events, kernel Kernel) *Module {
	return &Module{store: st, events: events, kernel: kernel}
}

func (*Module) Name() string { return "nodes" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/nodes", m.list)
	r.Handle("POST /api/v1/nodes", m.create)
	r.Handle("GET /api/v1/nodes/{id}", m.get)
	r.Handle("PATCH /api/v1/nodes/{id}", m.update)
	r.Handle("DELETE /api/v1/nodes/{id}", m.delete)
	r.Handle("POST /api/v1/nodes/import", m.importNodes)
	r.Handle("POST /api/v1/nodes/export", m.exportNodes)
	r.Handle("POST /api/v1/nodes/delay", m.delay)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	nodes, err := m.store.ListNodes(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取节点列表失败")
		return
	}
	out := make([]json.RawMessage, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, nodeJSON(n, true))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	n, err := m.store.GetNode(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, nodeJSON(n, true))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	input, err := decodeNodeInput(body)
	if err != nil {
		writeValidationError(w, err)
		return
	}
	in, err := input.toNewNode(true)
	if err != nil {
		writeValidationError(w, err)
		return
	}
	n, rev, err := m.store.CreateNode(r.Context(), in)
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, nodeJSON(n, true))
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
	// 读取 → 合并 → 写回不是原子的：另一个请求可能在我们读完后改动同一节点。
	// UpdateNode 在写事务里复核可写字段，发现被改过就返回 ErrStale；
	// 此时重新读取再试一次，仍冲突就如实告诉用户，而不是拿旧数据覆盖别人的修改。
	for attempt := 0; attempt < 2; attempt++ {
		cur, err := m.store.GetNode(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		merged, err := mergePatch(nodeJSON(cur, false), patch)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		input, err := decodeNodeInput(merged)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		in, err := input.toNewNode(false)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		// 订阅归属、测速结果由系统维护，PATCH 不能改
		in.SubscriptionID = cur.SubscriptionID
		n, rev, err := m.store.UpdateNode(r.Context(), id, cur, in)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, nodeJSON(n, true))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "节点刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteNode(r.Context(), r.PathValue("id"))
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

// delay 批量测速：对每个节点经 Clash API 测出站到测试地址的延迟，结果写回节点表。
// 合同：delayResultSchema = [{id, latency: number|null}]——超时是 -1，转成 null 返回；
// 测速不存在的 ID 400，停用的节点不在内核出站里，直接按超时（null）记。
// 并发测速限 8 路：Clash API 每次测试是一条真实 HTTPS 探测，全开会放大对目标的并发。
func (m *Module) delay(w http.ResponseWriter, r *http.Request) {
	if m.kernel == nil || !m.kernel.Available() {
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", "未找到 sing-box 内核，无法测速（请安装 sing-box 并加入 PATH，或设置 DOCKFERRY_SINGBOX）")
		return
	}
	if !m.kernel.Running() {
		httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", "内核未在运行，请先应用配置")
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var input struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal(body, &input); err != nil || len(input.IDs) == 0 {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	if len(input.IDs) > 200 {
		writeValidationError(w, invalid("一次最多测速 200 个节点"))
		return
	}
	type item struct {
		id   string
		node store.Node
	}
	items := make([]item, 0, len(input.IDs))
	seen := map[string]bool{}
	for _, id := range input.IDs {
		if id == "" || seen[id] {
			writeValidationError(w, invalid("请求参数不正确"))
			return
		}
		seen[id] = true
		n, err := m.store.GetNode(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		items = append(items, item{id: id, node: n})
	}
	testURL, timeoutMs := delaySettings(r.Context(), m.store)
	testURL, timeoutMs, ok = httpx.ProbeOptions(w, r, testURL, timeoutMs)
	if !ok {
		return
	}

	type result struct {
		Skipped bool   `json:"skipped"`
		ID      string `json:"id"`
		Latency *int64 `json:"latency"`
	}
	results := make([]result, len(items))
	const parallel = 8
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	testedAt := store.NowMillis()
	waves := (len(items) + parallel - 1) / parallel
	// 每轮包含 Clash HTTP 请求的开销，批次的写期限按轮数计算。
	budget := time.Duration(waves)*(time.Duration(timeoutMs)*time.Millisecond+5*time.Second) + 10*time.Second
	httpx.ExtendDeadline(w, budget)
	ctx := r.Context()
	for i, it := range items {
		wg.Add(1)
		go func(i int, it item) {
			defer wg.Done()
			// 停用的节点不在内核出站里，无法探测：明确标记跳过并保留原延迟，
			// 不计入失败统计（不覆写为 -1 超时），结果同样返回 null。
			if !it.node.Enabled {
				results[i].Skipped = true
				results[i].ID = it.id
				return
			}
			ms := int64(-1)
			// 内核查询出错也如实按超时记，单个节点的失败不该让整个批量请求失败。
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			v, err := m.kernel.Delay(ctx, it.node.Name, testURL, timeoutMs)
			<-sem
			if err == nil {
				ms = v
			}
			if ctx.Err() != nil {
				return
			}
			if ms > 0 {
				v := ms
				results[i].Latency = &v
			}
			results[i].ID = it.id
			if _, err := m.store.UpdateNodeLatency(ctx, it.id, ms, testedAt); err != nil {
				// 节点可能在测速期间被删除；结果照样返回，写不进库不影响正确性。
				_ = err
			}
		}(i, it)
	}
	wg.Wait()
	httpx.WriteJSON(w, http.StatusOK, results)
}

// delaySettings 从常规设置（settings.key=general）读测速参数。
// 缺失或损坏时用与 settings 模块、生成器一致的默认值——三处必须同源，
// 否则面板测速和 urltest 组的自动测速会对不上。
func delaySettings(ctx context.Context, st Store) (testURL string, timeoutMs int) {
	testURL, timeoutMs = "https://www.gstatic.com/generate_204", 5000
	raw, err := st.GetSettings(ctx, "general")
	if err != nil {
		return testURL, timeoutMs
	}
	var doc struct {
		DelayTestURL   string `json:"delayTestUrl"`
		DelayTimeoutMs int    `json:"delayTimeoutMs"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return testURL, timeoutMs
	}
	if doc.DelayTestURL != "" {
		testURL = doc.DelayTestURL
	}
	if doc.DelayTimeoutMs > 0 {
		timeoutMs = doc.DelayTimeoutMs
	}
	return testURL, timeoutMs
}

// toNewNode 把校验过的输入转成仓库写入结构。forCreate 为 true 时 enabled 缺省取 true，
// 否则沿用输入里的值（mergePatch 合并后一定带原值）。
func (in nodeInput) toNewNode(forCreate bool) (store.NewNode, error) {
	c := in.common()
	options, err := optionsJSON(in)
	if err != nil {
		return store.NewNode{}, err
	}
	port, _ := c.Port.Int64()
	enabled := true
	if !forCreate || c.Enabled != nil {
		if c.Enabled != nil {
			enabled = *c.Enabled
		}
	}
	return store.NewNode{
		Name: strings.TrimSpace(c.Name), Protocol: c.Protocol,
		Server: strings.TrimSpace(c.Server), Port: int(port), Region: c.Region,
		Options: options, Enabled: enabled,
	}, nil
}

// nodeJSON 拼出前端 nodeSchema 的形状：公共字段 + meta + 协议字段平铺。
// 协议字段原样来自数据库（输入时已校验是 JSON 对象），拼接不经过反序列化，数值精度不变。
//
// maskSecrets 为 true 时按协议把凭据字段替换为空串（对外响应）：
// 面板接口返回明文密码意味着任何能截获响应的环节都拿到节点凭据；
// 为 false 的版本只用于服务端内部（PATCH 合并的基准），不出现在任何响应里。
func nodeJSON(n store.Node, maskSecrets bool) json.RawMessage {
	meta := map[string]any{
		"protocol":       n.Protocol,
		"name":           n.Name,
		"server":         n.Server,
		"port":           n.Port,
		"region":         n.Region,
		"id":             n.ID,
		"enabled":        n.Enabled,
		"subscriptionId": n.SubscriptionID,
		"latency":        n.LatencyMs,
		"testedAt":       nil,
	}
	if n.TestedAt != nil {
		meta["testedAt"] = time.UnixMilli(*n.TestedAt).UTC().Format(time.RFC3339)
	}
	head, err := json.Marshal(meta)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	options := n.Options
	if len(options) < 2 {
		options = json.RawMessage(`{}`)
	}
	if maskSecrets {
		if keys := secretKeys[n.Protocol]; len(keys) > 0 {
			original := options
			options = json.RawMessage(`{}`)
			var m map[string]json.RawMessage
			if err := json.Unmarshal(original, &m); err == nil && m != nil {
				for _, k := range keys {
					if _, ok := m[k]; ok {
						m[k] = json.RawMessage(`""`)
					}
				}
				if re, err := json.Marshal(m); err == nil {
					options = re
				}
			}
		}
	}
	// head 和 options 都是完整 JSON 对象：去掉相接的花括号直接拼接。
	out := make([]byte, 0, len(head)+len(options)-1)
	out = append(out, head[:len(head)-1]...)
	if len(options) > 2 {
		out = append(out, ',')
		out = append(out, options[1:len(options)-1]...)
	}
	out = append(out, '}')
	return json.RawMessage(out)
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
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "节点不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "节点操作失败")
	}
	return false
}

// readBody 读 JSON 请求体（节点输入很小，沿用默认上限），不做 content-type 强制：
// 前端总是带 application/json，类型错误会在严格解码阶段报出来。
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return nil, false
	}
	return body, true
}
