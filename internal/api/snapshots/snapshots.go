// Package snapshots：配置快照：列表、与当前的 diff、手动创建、删除、恢复（恢复走 config 的同一条校验和应用路径）。
//
// 阶段：M2。快照就是 config_revisions 的行：apply 自动产生（auto=true），
// POST /snapshots 手动对当前草稿生成一份（auto=false，不触碰内核）。
// 依赖：store（修订查询）、config 的快照创建和应用流程（经 app 注入的 Applier 接口）
// 事件：恢复成功的 config.applied 由 config 模块在应用流水线里发布
package snapshots

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Database 是本模块需要的持久化能力：数据库在初始化后才存在，每次请求时解析。
type Database interface {
	Conn(ctx context.Context) (*store.DB, error)
}

// Applier 是快照写入路径的入口，由 internal/api/config.Module 实现、app 适配注入。
// 模块解耦规则禁止 import config 包，所以类型在这里重新声明。
type Applier interface {
	// CreateSnapshot 对当前草稿生成手动快照；genErrs 非空表示草稿无法生成合法配置。
	CreateSnapshot(ctx context.Context, reason string) (snap SnapshotMeta, genErrs []string, err error)
	// ApplySnapshot 恢复快照：替换资源表后走同一条校验和应用流水线，返回新修订 id。
	ApplySnapshot(ctx context.Context, sourceJSON []byte, reason string) (int64, error)
}

// SnapshotMeta 是创建结果（与 config.ManualSnapshot 同构，由 app 的适配器转换）。
type SnapshotMeta struct {
	ID        int64
	SizeBytes int64
	Changes   int64
	CreatedAt int64
}

type Module struct {
	database Database
	applier  Applier
}

func New(db Database, applier Applier) *Module {
	return &Module{database: db, applier: applier}
}

func (*Module) Name() string { return "snapshots" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/snapshots", m.list)
	r.Handle("POST /api/v1/snapshots", m.create)
	r.Handle("DELETE /api/v1/snapshots/{id}", m.remove)
	r.Handle("GET /api/v1/snapshots/{id}/diff", m.diff)
	r.Handle("POST /api/v1/snapshots/{id}/restore", m.restore)
}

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

// revision 是 config_revisions 面向接口的一行。
type revision struct {
	id        int64
	source    string
	config    string
	sizeBytes int64
	changes   int64
	reason    string
	auto      bool
	createdAt int64
}

const revisionColumns = `id, source, config, size_bytes, changes, reason, auto, created_at`

func scanRevision(row interface{ Scan(...any) error }) (revision, error) {
	var rev revision
	err := row.Scan(&rev.id, &rev.source, &rev.config, &rev.sizeBytes, &rev.changes, &rev.reason, &rev.auto, &rev.createdAt)
	return rev, err
}

// snapshotJSON 对齐 web/schemas/system.ts snapshotSchema。
func snapshotJSON(rev revision) map[string]any {
	return map[string]any{
		"id":        strconv.FormatInt(rev.id, 10),
		"createdAt": time.UnixMilli(rev.createdAt).UTC().Format(time.RFC3339),
		"reason":    rev.reason,
		"sizeBytes": rev.sizeBytes,
		"changes":   rev.changes,
		"auto":      rev.auto,
	}
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	rows, err := db.QueryContext(r.Context(), db.Rebind(
		`SELECT `+revisionColumns+` FROM config_revisions ORDER BY id DESC`))
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取快照列表失败")
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		rev, err := scanRevision(rows)
		if err != nil {
			rows.Close()
			httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取快照列表失败")
			return
		}
		out = append(out, snapshotJSON(rev))
	}
	if err := rows.Err(); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取快照列表失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// create 对当前草稿生成一份手动快照：不触碰内核（快照是“存档这个状态”，应用是另一件事）。
// 草稿本身无法生成合法配置时报 422，不留残缺快照。
func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	if m.applier == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", "配置应用流程不可用")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		reason = "手动快照"
	}
	if utf8.RuneCountInString(reason) > 100 {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "备注不能超过 100 个字符")
		return
	}
	snap, genErrs, err := m.applier.CreateSnapshot(r.Context(), reason)
	switch {
	case err != nil:
		if errors.Is(err, store.ErrUnavailable) {
			httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "保存快照失败："+firstLine(err.Error()))
		return
	case len(genErrs) > 0:
		httpx.WriteError(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED",
			"草稿无法生成合法配置，不能快照："+strings.Join(genErrs, "；"))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, snapshotJSON(revision{
		id: snap.ID, sizeBytes: snap.SizeBytes, changes: snap.Changes, reason: reason, createdAt: snap.CreatedAt,
	}))
}

// diff 返回快照与当前生效配置的对比（合同 snapshotDiffSchema）：
// before 是快照的配置原文（pretty），after 是草稿基线对应的已应用配置；
// 从未应用过时 after 为空串。想对比草稿中的待应用状态应该看 /config/pending。
func (m *Module) diff(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	rev, ok := m.getRevision(w, r, db)
	if !ok {
		return
	}
	out := map[string]any{"before": prettyJSON(rev.config), "after": ""}
	var latest string
	err := db.QueryRowContext(r.Context(), db.Rebind(
		`SELECT config FROM config_revisions WHERE id = (SELECT base_revision FROM draft_state WHERE id = 1)`)).Scan(&latest)
	switch {
	case err == nil:
		out["after"] = prettyJSON(latest)
	case errors.Is(err, sql.ErrNoRows):
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取当前配置失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// restore 恢复快照：资源表替换 + 重新校验 + 应用，由 config 模块的流水线完成。
// 错误文本里已包含校验/回滚/降级说明，按 502 返回（是内核侧失败，不是参数问题）。
func (m *Module) restore(w http.ResponseWriter, r *http.Request) {
	// 恢复走完整应用流水线（含内核重载与回滚）
	httpx.ExtendDeadline(w, 2*time.Minute)
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	if m.applier == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", "配置应用流程不可用")
		return
	}
	rev, ok := m.getRevision(w, r, db)
	if !ok {
		return
	}
	reason := fmt.Sprintf("恢复快照 #%d", rev.id)
	if _, err := m.applier.ApplySnapshot(r.Context(), []byte(rev.source), reason); err != nil {
		if errors.Is(err, store.ErrUnavailable) {
			httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
			return
		}
		httpx.WriteError(w, http.StatusBadGateway, "RESTORE_FAILED", "恢复快照失败："+err.Error())
		return
	}
	httpx.WriteOK(w)
}

// remove 删除一条快照。草稿基线（draft_state.base_revision）指向的修订不允许删除：
// 丢弃草稿要靠它恢复资源表，删了基线会让 discard 退化成不可恢复的失败。
func (m *Module) remove(w http.ResponseWriter, r *http.Request) {
	db := m.dbOrUnavailable(w, r)
	if db == nil {
		return
	}
	rev, ok := m.getRevision(w, r, db)
	if !ok {
		return
	}
	err := deleteRevision(r.Context(), db, rev.id)
	switch {
	case errors.Is(err, errSnapshotInUse):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", "这是当前草稿的基线修订（最近一次应用的配置），丢弃草稿需要它，请先应用新的配置")
	case errors.Is(err, errSnapshotJobInProgress):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", "有未结束的应用任务引用此快照")
	case errors.Is(err, sql.ErrNoRows):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "快照不存在")
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "删除快照失败")
	default:
		httpx.WriteOK(w)
	}
}

var (
	errSnapshotInUse         = errors.New("snapshot is the current base revision")
	errSnapshotJobInProgress = errors.New("snapshot is referenced by an unfinished job")
)

func deleteRevision(ctx context.Context, db *store.DB, id int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var base sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT base_revision FROM draft_state WHERE id = 1`).Scan(&base); err != nil {
		return err
	}
	if base.Valid && base.Int64 == id {
		return errSnapshotInUse
	}
	var unfinished bool
	if err := tx.QueryRowContext(ctx, db.Rebind(
		`SELECT EXISTS (SELECT 1 FROM apply_jobs WHERE finished_at IS NULL AND (from_revision = ? OR to_revision = ?))`),
		id, id).Scan(&unfinished); err != nil {
		return err
	}
	if unfinished {
		return errSnapshotJobInProgress
	}
	// 已结束的任务保留审计记录，只解除到已删除快照的引用。
	for _, query := range []string{
		`UPDATE apply_jobs SET from_revision = NULL WHERE finished_at IS NOT NULL AND from_revision = ?`,
		`UPDATE apply_jobs SET to_revision = NULL WHERE finished_at IS NOT NULL AND to_revision = ?`,
	} {
		if _, err := tx.ExecContext(ctx, db.Rebind(query), id); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, db.Rebind(`DELETE FROM config_revisions WHERE id = ?`), id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// getRevision 按路径 id 读一条修订；出错时已写响应，ok=false。
func (m *Module) getRevision(w http.ResponseWriter, r *http.Request, db *store.DB) (revision, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "快照不存在")
		return revision{}, false
	}
	rev, err := scanRevision(db.QueryRowContext(r.Context(), db.Rebind(
		`SELECT `+revisionColumns+` FROM config_revisions WHERE id = ?`), id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "快照不存在")
		return revision{}, false
	case err != nil:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "读取快照失败")
		return revision{}, false
	}
	return rev, true
}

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

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
