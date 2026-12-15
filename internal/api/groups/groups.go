// Package groups：策略组：增删改查、原子重排；selector 选择成员和组内测速依赖内核。
//
// 阶段：M2。全部实现（含草稿记录与事件发布）；选择立即生效不走草稿，测速经内核 Clash API。
// 依赖：store（草稿）、eventbus（发布 config.draft.changed）、platform/singbox（选择与测速）
package groups

import (
	"bytes"
	"context"
	"dockferry.local/core/internal/groupfilter"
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
	ListGroups(ctx context.Context) ([]store.Group, error)
	GetGroup(ctx context.Context, id string) (store.Group, error)
	CreateGroup(ctx context.Context, in store.NewGroup) (store.Group, int64, error)
	UpdateGroup(ctx context.Context, id string, expect store.Group, in store.NewGroup) (store.Group, int64, error)
	DeleteGroup(ctx context.Context, id string) (int64, error)
	ReorderGroups(ctx context.Context, ids []string) (int64, error)
	UpdateGroupSelected(ctx context.Context, id, member string) (bool, error)
	ListNodes(ctx context.Context) ([]store.Node, error)
	UpdateNodeLatency(ctx context.Context, id string, latencyMs, testedAt int64) (bool, error)
	GetSettings(ctx context.Context, key string) ([]byte, error)
}

// Kernel 是选择成员和测速需要的内核能力（platform/singbox 实现）。
type Kernel interface {
	Available() bool
	Running() bool
	Delay(ctx context.Context, tag, testURL string, timeoutMs int) (int64, error)
	Select(ctx context.Context, group, member string) error
}

// Events 是本模块需要的事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	SelectionGate sync.Locker
	store         Store
	events        Events
	kernel        Kernel
}

// New 组装策略组模块。kernel 为 nil（未配置 sing-box）时选择和测速按内核不可用如实报错。
func New(st Store, events Events, kernel Kernel) *Module {
	return &Module{store: st, events: events, kernel: kernel}
}

func (*Module) Name() string { return "groups" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/groups", m.list)
	r.Handle("POST /api/v1/groups", m.create)
	r.Handle("GET /api/v1/groups/{id}", m.get)
	r.Handle("PATCH /api/v1/groups/{id}", m.update)
	r.Handle("DELETE /api/v1/groups/{id}", m.delete)
	r.Handle("PUT /api/v1/groups/order", m.reorder)
	r.Handle("PUT /api/v1/groups/{id}/selected", m.selectMember)
	r.Handle("POST /api/v1/groups/{id}/delay", m.delay)
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	groups, err := m.store.ListGroups(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取策略组列表失败")
		return
	}
	out := make([]json.RawMessage, 0, len(groups))
	for _, g := range groups {
		out = append(out, groupJSON(g))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	g, err := m.store.GetGroup(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, groupJSON(g))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	input, err := decodeGroupInput(body)
	if err != nil {
		writeValidationError(w, err)
		return
	}
	g, rev, err := m.store.CreateGroup(r.Context(), toNewGroup(input))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, groupJSON(g))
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
	// 读取 → 合并 → 写回不是原子的：UpdateGroup 在写事务里复核可写字段，
	// 被改过就 ErrStale，此时重新读取再试一次（见 api/nodes 的同样模式）。
	for attempt := 0; attempt < 2; attempt++ {
		cur, err := m.store.GetGroup(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		merged, err := mergePatch(groupJSON(cur), patch)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		input, err := decodeGroupInput(merged)
		if err != nil {
			writeValidationError(w, err)
			return
		}
		g, rev, err := m.store.UpdateGroup(r.Context(), id, cur, toNewGroup(input))
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, groupJSON(g))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "策略组刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteGroup(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

// reorder 接收全部组的 ID 列表，原子重排 position；集合不一致整体 400，不落任何数据。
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
	rev, err := m.store.ReorderGroups(r.Context(), body.IDs)
	if errors.Is(err, store.ErrOrderMismatch) {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "排序列表与现有策略组不一致，请刷新后重试")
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

// delaySettings 从常规设置读测速参数，缺失时用与 settings 模块一致的默认值。
// 与 internal/api/nodes 的同名函数是同一份逻辑的两份实现（模块不能互相 import），
// 改动必须同步。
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

// kernelReady 是选择/测速共用的内核前置检查；通过返回 true。
func (m *Module) kernelReady(w http.ResponseWriter) bool {
	switch {
	case m.kernel == nil || !m.kernel.Available():
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", "未找到 sing-box 内核（请安装 sing-box 并加入 PATH，或设置 DOCKFERRY_SINGBOX）")
	case !m.kernel.Running():
		httpx.WriteError(w, http.StatusConflict, "KERNEL_NOT_RUNNING", "内核未在运行，请先应用配置")
	default:
		return true
	}
	return false
}

// 停用节点即使在手选列表中也不在内核出站里，不能按同名子组测速。
func effectiveMembers(g store.Group, nodes []store.Node) []string {
	disabled := map[string]bool{}
	enabled := []string{}
	manual := []string{}
	for _, n := range nodes {
		if n.Enabled {
			enabled = append(enabled, n.Name)
		} else {
			disabled[n.Name] = true
		}
	}
	for _, m := range g.Members {
		if !disabled[m] {
			manual = append(manual, m)
		}
	}
	return groupfilter.Members(g.Type, g.Filter, g.ExcludeFilter, manual, enabled)
}

// selectMember 切换 selector 的当前成员：立即生效，不走草稿。
// 顺序是先内核后落库——内核切换失败就不写 selected，不会出现“数据库已选、内核没变”的假状态
// （backend-design §5“立即生效操作”）。反过来落库失败时内核已经切了：
// 数据库失败时返回部分完成状态，不能假定持久缓存中的选择已撤销。
func (m *Module) selectMember(w http.ResponseWriter, r *http.Request) {
	if !m.kernelReady(w) {
		return
	}
	raw, ok := readBody(w, r)
	if !ok {
		return
	}
	var body struct {
		Member *string `json:"member"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil || body.Member == nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	member := strings.TrimSpace(*body.Member)
	if m.SelectionGate != nil {
		m.SelectionGate.Lock()
		defer m.SelectionGate.Unlock()
	}
	g, err := m.store.GetGroup(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	if g.Type != "selector" {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "只有「节点选择」（selector）类型支持手动选择成员")
		return
	}
	nodes, err := m.store.ListNodes(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取节点列表失败")
		return
	}
	valid := false
	for _, name := range effectiveMembers(g, nodes) {
		if name == member {
			valid = true
			break
		}
	}
	if !valid {
		writeValidationError(w, invalid("该成员不在策略组里（或节点已停用）"))
		return
	}
	if err := m.kernel.Select(r.Context(), g.Tag, member); err != nil {
		httpx.WriteError(w, http.StatusBadGateway, "SELECT_FAILED", "切换内核出站失败，请检查内核运行状态")
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if saved, err := m.store.UpdateGroupSelected(saveCtx, g.ID, member); err != nil || !saved {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "内核已切换，但保存选中状态失败")
		return
	}
	g.Selected = &member
	httpx.WriteJSON(w, http.StatusOK, groupJSON(g))
}

// delay 对组的全部生效成员测速（与 POST /nodes/delay 同一内核语义）。
// 成员是节点时把结果写回节点表（latency -1 表示超时；接口里转成 null）；
// 成员是子策略组时只测速回显——子组的延迟取决于它自己的选择，不是节点的属性。
func (m *Module) delay(w http.ResponseWriter, r *http.Request) {
	if !m.kernelReady(w) {
		return
	}
	g, err := m.store.GetGroup(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	testURL, timeoutMs := delaySettings(r.Context(), m.store)
	testURL, timeoutMs, ok := httpx.ProbeOptions(w, r, testURL, timeoutMs)
	if !ok {
		return
	}
	// 全局测速直接探测该组的实际出站，避免重复测试整组成员或拿最快成员冒充组延迟。
	if r.URL.Query().Get("mode") == "outbound" {
		httpx.ExtendDeadline(w, time.Duration(timeoutMs)*time.Millisecond+10*time.Second)
		ms, err := m.kernel.Delay(r.Context(), g.Tag, testURL, timeoutMs)
		var latency *int64
		if err == nil && ms > 0 {
			latency = &ms
		}
		httpx.WriteJSON(w, 200, []map[string]any{{"id": g.ID, "latency": latency}})
		return
	}
	nodes, err := m.store.ListNodes(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取节点列表失败")
		return
	}
	type member struct {
		tag    string
		nodeID string // 空串表示成员不是节点（子策略组 / direct）
	}
	nodeIDByName := map[string]string{}
	for _, n := range nodes {
		if n.Enabled {
			nodeIDByName[n.Name] = n.ID
		}
	}
	members := []member{}
	for _, name := range effectiveMembers(g, nodes) {
		if name == "direct" {
			continue // direct 不是内核里的出站对象，测速没有意义
		}
		members = append(members, member{tag: name, nodeID: nodeIDByName[name]})
	}
	if len(members) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "策略组没有可测速的成员")
		return
	}

	type result struct {
		ID      string `json:"id"`
		Latency *int64 `json:"latency"`
	}
	results := make([]result, len(members))
	const parallel = 8
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	testedAt := store.NowMillis()
	waves := (len(members) + parallel - 1) / parallel
	budget := time.Duration(waves)*(time.Duration(timeoutMs)*time.Millisecond+5*time.Second) + 10*time.Second
	httpx.ExtendDeadline(w, budget)
	ctx := r.Context()
	for i, mb := range members {
		wg.Add(1)
		go func(i int, mb member) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			ms, err := m.kernel.Delay(ctx, mb.tag, testURL, timeoutMs)
			<-sem
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				ms = -1
			}
			// 成员标识用节点 ID（前端按 id 匹配节点卡片）；不是节点的成员
			// 没有节点 ID，用 tag 占位——前端用不上也不影响（它只刷新节点列表）。
			id := mb.nodeID
			if id == "" {
				id = mb.tag
			}
			results[i].ID = id
			if ms > 0 {
				v := ms
				results[i].Latency = &v
			}
			if mb.nodeID != "" {
				if _, err := m.store.UpdateNodeLatency(ctx, mb.nodeID, ms, testedAt); err != nil {
					_ = err // 节点可能刚好被删除；不回滚其他成员的测速
				}
			}
		}(i, mb)
	}
	wg.Wait()
	httpx.WriteJSON(w, http.StatusOK, results)
}

func toNewGroup(in groupInput) store.NewGroup {
	interval, _ := in.IntervalSec.Int64()
	tolerance, _ := in.ToleranceMs.Int64()
	return store.NewGroup{
		Tag: strings.TrimSpace(in.Tag), Type: in.Type, Members: in.members(),
		Filter: in.Filter, ExcludeFilter: in.ExcludeFilter, TestURL: strings.TrimSpace(in.TestURL),
		IntervalSec: int(interval), ToleranceMs: int(tolerance),
	}
}

// groupJSON 拼出前端 groupSchema 的形状：输入字段 + id + selected。
// 数据损坏（members 不是数组）时 scanGroup 已经报错，这里拿到的都是干净的。
func groupJSON(g store.Group) json.RawMessage {
	members := g.Members
	if members == nil {
		members = []string{}
	}
	out, err := json.Marshal(map[string]any{
		"id":            g.ID,
		"tag":           g.Tag,
		"type":          g.Type,
		"members":       members,
		"filter":        g.Filter,
		"excludeFilter": g.ExcludeFilter,
		"testUrl":       g.TestURL,
		"intervalSec":   g.IntervalSec,
		"toleranceMs":   g.ToleranceMs,
		"selected":      g.Selected,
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

// writeStoreError 把仓库错误映射成 HTTP；没有错误时返回 true 继续。
func writeStoreError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "策略组不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "策略组操作失败")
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
