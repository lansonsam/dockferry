package nodes

import (
	"encoding/json"
	"errors"
	"net/http"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/sharelink"
	"dockferry.local/core/internal/store"
)

// 分享链接的批量导入和导出（import/export 两条路由）。
//
// 导入：粘贴文本逐行解析，单行失败只进 errors 不中断；与现有节点或批次内部
// 重名的跳过（计入 skipped）。解析结果先过 decodeNodeInput 的严格复核（和手动创建
// 同一条校验路径），再批量入库并记一次草稿。
// 导出：按 ids 顺序生成链接数组，密钥用存储的真实值——导出本来就是给用户复制走，
// 这是面板里唯一有意输出明文凭据的路径，响应不缓存、不进日志。

func (m *Module) importNodes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text           string `json:"text"`
		SubscriptionID string `json:"subscriptionId"`
	}
	if !httpx.ReadJSONLimit(w, r, &body, 1<<20) {
		return
	}
	parsed, errs := sharelink.ParseLines(body.Text)
	if errs == nil {
		errs = []string{}
	}
	var input []store.NewNode
	for _, node := range parsed {
		// sharelink 输出里的数值是 int64，json.Marshal 出来即整数形式，
		// decodeNodeInput 用 json.Number 接收没有精度问题。
		raw, err := json.Marshal(node)
		if err != nil {
			continue
		}
		decoded, err := decodeNodeInput(raw)
		if err != nil {
			continue // sharelink.Parse 已复核；二次校验失败是解析器漏洞，跳过比误报错安全
		}
		nn, err := decoded.toNewNode(true)
		if err != nil {
			continue
		}
		if body.SubscriptionID != "" {
			subID := body.SubscriptionID
			nn.SubscriptionID = &subID
		}
		input = append(input, nn)
	}
	result := map[string]any{"added": 0, "skipped": 0, "errors": errs}
	if len(input) == 0 {
		httpx.WriteJSON(w, http.StatusOK, result)
		return
	}
	added, rev, err := m.store.InsertImportedNodes(r.Context(), input)
	switch {
	case err == nil:
		result["added"] = added
		result["skipped"] = len(input) - added
		if rev > 0 {
			m.draftChanged(rev)
		}
		httpx.WriteJSON(w, http.StatusOK, result)
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "指定的订阅不存在")
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "导入节点失败")
	}
}

func (m *Module) exportNodes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if !httpx.ReadJSONLimit(w, r, &body, 16384) {
		return
	}
	if body.IDs == nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	links := []string{}
	for _, id := range body.IDs {
		n, err := m.store.GetNode(r.Context(), id)
		if err != nil {
			continue // 并发删除或拼错的 id：跳过，导出结果与可用节点一一对应
		}
		// 密钥必须真实值：nodeJSON 的 maskSecrets=false 只在服务端内部使用，不出现在其它响应。
		var node map[string]any
		if err := json.Unmarshal(nodeJSON(n, false), &node); err != nil {
			continue
		}
		link, err := sharelink.Encode(node)
		if err != nil {
			continue // wireguard/socks/http 没有通用分享链接格式
		}
		links = append(links, link)
	}
	httpx.WriteJSON(w, http.StatusOK, links)
}
