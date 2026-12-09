package config

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/store"
)

// handlers：合同以 web/schemas/system.ts 为准——
// pendingSchema / applyResultSchema / currentConfigSchema / overrideSchema / checkResultSchema。
// 数组总是 []，时间是 RFC3339 字符串，draft_changes 的自增 id 转成 string。

func (m *Module) dbOrUnavailable(w http.ResponseWriter, r *http.Request) *store.DB {
	db, err := m.database.Conn(r.Context())
	if err != nil {
		if errors.Is(err, store.ErrUnavailable) {
			httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
		} else {
			httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "数据库不可用")
		}
		return nil
	}
	return db
}

// getPending 返回待应用的变更和 before/after 配置文本。
// after 由当前草稿实时生成（纯函数，不依赖内核）；生成失败（引用校验）时在
// changes 末尾合成一条说明记录，after 置空——合同里没有错误字段，前端按空串展示。
func (m *Module) getPending(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	m.mu.Lock()
	m.recoverOnce(r.Context(), db)
	m.mu.Unlock()

	changes, err := db.DraftChanges(r.Context())
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取草稿变更失败")
		return
	}
	out := map[string]any{
		"changes": []any{},
		"before":  "",
		"after":   "",
	}
	list := make([]any, 0, len(changes)+1)
	for _, c := range changes {
		list = append(list, map[string]any{
			"id":       strconv.FormatInt(c.ID, 10),
			"resource": c.Resource,
			"action":   c.Action,
			"summary":  c.Summary,
			"at":       time.UnixMilli(c.At).UTC().Format(time.RFC3339),
		})
	}
	if rev, ok, err := appliedRevision(r.Context(), db); err == nil && ok {
		// before 是最近应用修订的配置原文（pretty 打印便于阅读）。
		out["before"] = prettyJSON(rev.Config)
	}
	pretty, _, _, genErrs, err := generateFromDB(r.Context(), db, m.kernelParams())
	switch {
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取草稿失败")
		return
	case len(genErrs) > 0:
		list = append(list, map[string]any{
			"id":       "gen-error",
			"resource": "config",
			"action":   "update",
			"summary":  "草稿无法生成合法配置：" + strings.Join(genErrs, "；"),
			"at":       time.Now().UTC().Format(time.RFC3339),
		})
	default:
		out["after"] = string(pretty)
	}
	out["changes"] = list
	httpx.WriteJSON(w, http.StatusOK, out)
}

// prettyJSON 把紧凑 JSON 转成缩进格式；解析失败原样返回。
func prettyJSON(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return s
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return s
	}
	return string(out)
}

// discardPending 丢弃草稿：资源表恢复到基线修订的状态（见 recover.go discardDraft）。
func (m *Module) discardPending(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dropped, err := discardDraft(r.Context(), db)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "丢弃草稿失败："+err.Error())
		return
	}
	m.publish(eventbus.DraftChanged, map[string]any{"revision": 0})
	m.logf("config", "已丢弃草稿（%d 项变更）", dropped)
	httpx.WriteOK(w)
}

// apply 执行应用流水线。
func (m *Module) apply(w http.ResponseWriter, r *http.Request) {
	// check + 内核就绪等待 + 失败回滚的再次就绪等待，可能超过服务器默认的读写超时
	httpx.ExtendDeadline(w, 2*time.Minute)
	res, err := m.Apply(r.Context(), fmt.Sprintf("手动应用（%s）", time.Now().UTC().Format("2006-01-02 15:04")))
	if err != nil {
		if errors.Is(err, store.ErrUnavailable) {
			httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "应用配置失败："+err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// current 返回当前生效配置：最近修订的原文、时间和当时的 check 输出。
// 从未应用过时 json 为空串（合同没有 null 形态）。
func (m *Module) current(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	out := map[string]any{
		"json":        "",
		"generatedAt": "",
		"check":       map[string]any{"ok": false, "output": ""},
	}
	rev, ok, err := appliedRevision(r.Context(), db)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取配置修订失败")
		return
	}
	if ok {
		out["json"] = prettyJSON(rev.Config)
		out["generatedAt"] = time.UnixMilli(rev.CreatedAt).UTC().Format(time.RFC3339)
		out["check"] = map[string]any{"ok": true, "output": rev.CheckOutput}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// overrideShape 是 GET/PUT /config/override 的合同（overrideSchema）。
type overrideShape struct {
	Enabled bool   `json:"enabled"`
	JSON    string `json:"json"`
}

func (m *Module) getOverride(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	var raw string
	err := db.QueryRowContext(r.Context(), db.Rebind(
		`SELECT value FROM settings WHERE key = 'override'`)).Scan(&raw)
	shape := overrideShape{}
	if err == nil {
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			shape.Enabled = boolOr(parsed, "enabled", false)
			shape.JSON = strOr(parsed, "json", "")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取配置覆盖失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, shape)
}

func (m *Module) putOverride(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	var shape overrideShape
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.DisallowUnknownFields()
	if err := d.Decode(&shape); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	// 覆盖片段必须是合法 JSON 对象（数组、字符串、数字都不接受——深合并的对象语义）。
	if strings.TrimSpace(shape.JSON) != "" {
		var probe map[string]any
		if err := json.Unmarshal([]byte(shape.JSON), &probe); err != nil || probe == nil {
			httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "覆盖片段不是合法的 JSON 对象")
			return
		}
	}
	stored, _ := json.Marshal(map[string]any{"enabled": shape.Enabled, "json": shape.JSON})
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "保存配置覆盖失败")
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), db.Rebind(
		`INSERT INTO settings (key, value, updated_at) VALUES ('override', ?, ?)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`),
		string(stored), store.NowMillis()); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "保存配置覆盖失败")
		return
	}
	var rev int64
	if err := tx.QueryRowContext(r.Context(), db.Rebind(
		`UPDATE draft_state SET revision = revision + 1, updated_at = ? WHERE id = 1 RETURNING revision`),
		store.NowMillis()).Scan(&rev); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "保存配置覆盖失败")
		return
	}
	if _, err := tx.ExecContext(r.Context(), db.Rebind(
		`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES ('settings', '', 'update', '修改配置覆盖（override）', ?)`),
		store.NowMillis()); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "保存配置覆盖失败")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "保存配置覆盖失败")
		return
	}
	m.publish(eventbus.DraftChanged, map[string]any{"revision": rev})
	httpx.WriteJSON(w, http.StatusOK, shape)
}

// check 对任意 JSON 文本跑 sing-box check：先确认是合法 JSON，再交给内核。
// 内核不可用返回 ok=false + 中文说明（不是 500——这是工具型接口，不可用是正常结果）。
func (m *Module) check(w http.ResponseWriter, r *http.Request) {
	var body struct {
		JSON string `json:"json"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	out := map[string]any{"ok": false, "output": ""}
	var probe any
	if err := json.Unmarshal([]byte(body.JSON), &probe); err != nil {
		out["output"] = "不是合法的 JSON：" + err.Error()
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	if m.kernel == nil || !m.kernel.Available() {
		out["output"] = unavailableMessage
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	output, err := m.kernel.Check(r.Context(), []byte(body.JSON))
	if err != nil {
		if errors.Is(err, singbox.ErrUnavailable) || errors.Is(err, errKernelUnavailable) {
			out["output"] = unavailableMessage
		} else {
			out["output"] = output
			if out["output"] == "" {
				out["output"] = err.Error()
			}
		}
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	out["ok"] = true
	out["output"] = output
	httpx.WriteJSON(w, http.StatusOK, out)
}
