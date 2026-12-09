// Package backup：整体备份导出 / 导入。
//
// 阶段：M6。
// 依赖：Store（资源表通用导出 / 事务导入）、SecretKeys（各协议的节点凭据字段，nodes 提供）、Events、Logger
// 事件：导入成功后发布 config.draft.changed
//
// 导出（GET /export）：
//   - 范围：subscriptions、nodes、proxy_groups、rules、rulesets（含缓存的源文件）、dns_servers、
//     dns_rules、dns_records、dns_filters、container_policies，以及 settings 的 general / dns / autojoin；
//   - 始终脱敏：节点凭据字段置空、订阅地址置空、不导出 settings.override（自定义 JSON 里可能写了出站密码）；
//     文件里 redacted=true 并列出 redactedFields，响应头 X-DockFerry-Backup-Redacted: true；
//   - 从不导出：管理员凭据（admin.json）、会话、API Token、数据库连接串、访问控制（access）、
//     订阅刷新历史、草稿记录和配置修订。前端没有“包含密钥”选项，所以没有明文导出路径。
//
// 导入（POST /import）：校验 format / version / schemaVersion，在一个事务里把备份里出现的表整体替换、
// 覆盖 general / dns / override 设置，并记一条草稿变更；任何一行失败整体回滚。导入结果是草稿，需要「应用」才生效。
//   - 节点凭据或订阅地址为空（脱敏备份）时一律视为“未提供”：按 ID、再按名称找到同协议的现有节点 /
//     现有订阅，保留库里的原值，绝不把已有密钥覆盖成空；找不到原值的在响应 warnings 里列出数量，需要手动补填；
//   - container_policies 和 settings.autojoin 是立即生效的容器设置（M3），导入时跳过并给出提示，
//     避免出现“数据库已改、网络未变”的假状态。
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力，由 internal/store 实现。
type Store interface {
	ExportBackup(ctx context.Context, settingsKeys []string) (store.BackupData, error)
	ImportBackup(ctx context.Context, in store.BackupImport) (int64, error)
}

type Events interface {
	Publish(topic string, payload any)
}

type Logger interface{ Info(source, message string) }

// SecretKeys 返回某协议节点 options 里属于凭据的字段。
type SecretKeys func(protocol string) []string

const (
	Format        = "dockferry-backup"
	FormatVersion = 1
	maxImport     = 32 << 20 // 规则集缓存可能较大
)

var (
	exportSettings = []string{"general", "dns", "autojoin"}
	importSettings = []string{"general", "dns", "override"}
	skippedTables  = []string{"container_policies"}
	skippedSetting = []string{"autojoin"}
	redactedFields = []string{"nodes.options（各协议凭据字段）", "subscriptions.url", "settings.override"}
)

type Module struct {
	store   Store
	events  Events
	log     Logger
	secrets SecretKeys
	version string
	now     func() time.Time
}

func New(st Store, events Events, logger Logger, secrets SecretKeys, version string) *Module {
	return &Module{store: st, events: events, log: logger, secrets: secrets, version: version, now: time.Now}
}

func (*Module) Name() string { return "backup" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/export", m.export)
	r.Handle("POST /api/v1/import", m.importAll)
}

// File 是备份文件的结构。
type File struct {
	Format           string                       `json:"format"`
	Version          int                          `json:"version"`
	SchemaVersion    int                          `json:"schemaVersion"`
	DockferryVersion string                       `json:"dockferryVersion"`
	ExportedAt       string                       `json:"exportedAt"`
	Redacted         bool                         `json:"redacted"`
	RedactedFields   []string                     `json:"redactedFields"`
	Tables           map[string][]store.BackupRow `json:"tables"`
	Settings         map[string]json.RawMessage   `json:"settings"`
}

func (m *Module) export(w http.ResponseWriter, r *http.Request) {
	data, err := m.store.ExportBackup(r.Context(), exportSettings)
	if err != nil {
		writeStoreError(w, err, "导出失败")
		return
	}
	for _, row := range data.Tables["nodes"] {
		m.redactNode(row)
	}
	for _, row := range data.Tables["subscriptions"] {
		if _, ok := row["url"]; ok {
			row["url"] = ""
		}
	}
	w.Header().Set("X-DockFerry-Backup-Redacted", "true")
	httpx.WriteJSON(w, http.StatusOK, File{
		Format: Format, Version: FormatVersion, SchemaVersion: data.SchemaVersion,
		DockferryVersion: m.version, ExportedAt: m.now().UTC().Format(time.RFC3339),
		Redacted: true, RedactedFields: redactedFields, Tables: data.Tables, Settings: data.Settings,
	})
}

func (m *Module) redactNode(row store.BackupRow) {
	protocol, _ := row["protocol"].(string)
	opts, ok := row["options"].(map[string]any)
	if !ok {
		// options 不是对象（历史坏数据）：整体置空，宁可丢字段也不泄露。
		row["options"] = map[string]any{}
		return
	}
	for _, k := range m.secrets(protocol) {
		if _, ok := opts[k]; ok {
			opts[k] = ""
		}
	}
}

type importError struct{ code, msg string }

func (e *importError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return &importError{"IMPORT_INVALID", fmt.Sprintf(format, args...)}
}

// parse 校验备份文件并解码各表（数字保留为 json.Number，交给 store 按整数写入）。
func parse(body []byte) (File, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return File{}, invalid("文件不是合法的 JSON 对象")
	}
	var f File
	str := func(k string, dst *string) error {
		if raw, ok := top[k]; ok && json.Unmarshal(raw, dst) != nil {
			return invalid("字段 %s 格式不正确", k)
		}
		return nil
	}
	if err := str("format", &f.Format); err != nil {
		return f, err
	}
	if f.Format != Format {
		return f, invalid("不是 DockFerry 备份文件（缺少 format: %q）", Format)
	}
	if raw, ok := top["version"]; !ok || json.Unmarshal(raw, &f.Version) != nil {
		return f, invalid("备份缺少格式版本 version")
	}
	if f.Version != FormatVersion {
		return f, &importError{"IMPORT_UNSUPPORTED", fmt.Sprintf("备份格式版本 %d 不受支持，当前只支持 %d", f.Version, FormatVersion)}
	}
	if raw, ok := top["schemaVersion"]; !ok || json.Unmarshal(raw, &f.SchemaVersion) != nil || f.SchemaVersion < 1 {
		return f, invalid("备份缺少数据库结构版本 schemaVersion")
	}
	if f.SchemaVersion > store.LatestSchema() {
		return f, &importError{"IMPORT_UNSUPPORTED", fmt.Sprintf("备份来自更新版本的 DockFerry（数据库结构 v%d，本机 v%d），请先升级", f.SchemaVersion, store.LatestSchema())}
	}
	for k := range top {
		switch k {
		case "format", "version", "schemaVersion", "dockferryVersion", "exportedAt", "redacted", "redactedFields", "tables", "settings":
		default:
			return f, invalid("备份里有未知字段 %q", k)
		}
	}
	var tables map[string]json.RawMessage
	if raw, ok := top["tables"]; !ok || json.Unmarshal(raw, &tables) != nil || tables == nil {
		return f, invalid("备份缺少 tables 段")
	}
	f.Tables = map[string][]store.BackupRow{}
	for name, raw := range tables {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var rows []store.BackupRow
		if err := d.Decode(&rows); err != nil || rows == nil {
			return f, invalid("tables.%s 应为数组", name)
		}
		for i, row := range rows {
			if row == nil {
				return f, invalid("tables.%s 第 %d 行不是对象", name, i+1)
			}
		}
		f.Tables[name] = rows
	}
	if raw, ok := top["settings"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &f.Settings) != nil {
			return f, invalid("settings 段应为对象")
		}
	}
	return f, nil
}

func (m *Module) importAll(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		httpx.WriteError(w, http.StatusUnsupportedMediaType, "VALIDATION_FAILED", "请求需要 application/json")
		return
	}
	httpx.ExtendDeadline(w, time.Minute)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImport))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, "IMPORT_TOO_LARGE", "备份文件超过 32 MB")
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, "IMPORT_INVALID", "读取备份文件失败")
		return
	}
	f, err := parse(body)
	if err != nil {
		writeImportError(w, err)
		return
	}
	warnings := []string{}
	for _, t := range skippedTables {
		if rows, ok := f.Tables[t]; ok {
			delete(f.Tables, t)
			if len(rows) > 0 {
				warnings = append(warnings, fmt.Sprintf("跳过了 %d 条容器分流设置（立即生效的容器设置不随备份导入）", len(rows)))
			}
		}
	}
	settings := map[string]json.RawMessage{}
	for k, v := range f.Settings {
		switch {
		case slices.Contains(importSettings, k):
			settings[k] = v
		case slices.Contains(skippedSetting, k):
			warnings = append(warnings, "跳过了容器自动加入设置（autojoin）")
		default:
			writeImportError(w, invalid("备份里有不支持的设置 %q", k))
			return
		}
	}
	var missingNodes, missingSubs int
	in := store.BackupImport{
		Tables: f.Tables, Settings: settings,
		Summary: fmt.Sprintf("从备份导入配置（节点 %d、订阅 %d、策略组 %d、规则 %d）",
			len(f.Tables["nodes"]), len(f.Tables["subscriptions"]), len(f.Tables["proxy_groups"]), len(f.Tables["rules"])),
		Prepare: func(existing map[string][]store.BackupRow) error {
			missingNodes = m.keepNodeSecrets(f.Tables["nodes"], existing["nodes"])
			missingSubs = keepSubscriptionURLs(f.Tables["subscriptions"], existing["subscriptions"])
			return nil
		},
	}
	rev, err := m.store.ImportBackup(r.Context(), in)
	if err != nil {
		writeImportError(w, err)
		return
	}
	if missingNodes > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 个节点有凭据为空且本机没有可保留的原值，请在节点页补填（可选凭据可忽略）", missingNodes))
	}
	if missingSubs > 0 {
		warnings = append(warnings, fmt.Sprintf("%d 个订阅的地址为空且本机没有可保留的原值，请在订阅页补填", missingSubs))
	}
	m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": rev})
	m.log.Info("core", "已从备份导入配置到草稿，应用后生效")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": rev, "warnings": warnings})
}

// keepNodeSecrets 把导入节点里为空的凭据换成库里同一节点（先按 ID、再按名称，且协议相同）的原值。
// 返回仍有空凭据的节点数。
func (m *Module) keepNodeSecrets(incoming, existing []store.BackupRow) int {
	byID, byName := index(existing)
	missing := 0
	for _, row := range incoming {
		protocol, _ := row["protocol"].(string)
		opts, ok := row["options"].(map[string]any)
		if !ok {
			continue // 类型错误交给 store 报错
		}
		old := match(row, byID, byName)
		var oldOpts map[string]any
		if old != nil && old["protocol"] == protocol {
			oldOpts, _ = old["options"].(map[string]any)
		}
		lacking := false
		for _, k := range m.secrets(protocol) {
			if v, _ := opts[k].(string); v != "" {
				continue
			}
			if prev, _ := oldOpts[k].(string); prev != "" {
				opts[k] = prev
				continue
			}
			// 匹配到了同一节点且原值也是空：本来就没设（如可选的混淆密码），不算缺失。
			if _, present := opts[k]; present && oldOpts == nil {
				lacking = true
			}
		}
		if lacking {
			missing++
		}
	}
	return missing
}

func keepSubscriptionURLs(incoming, existing []store.BackupRow) int {
	byID, byName := index(existing)
	missing := 0
	for _, row := range incoming {
		if v, _ := row["url"].(string); v != "" {
			continue
		}
		if old := match(row, byID, byName); old != nil {
			if prev, _ := old["url"].(string); prev != "" {
				row["url"] = prev
				continue
			}
		}
		missing++
	}
	return missing
}

func index(rows []store.BackupRow) (byID, byName map[string]store.BackupRow) {
	byID, byName = map[string]store.BackupRow{}, map[string]store.BackupRow{}
	for _, row := range rows {
		if id, ok := row["id"].(string); ok {
			byID[id] = row
		}
		if name, ok := row["name"].(string); ok {
			byName[name] = row
		}
	}
	return byID, byName
}

func match(row store.BackupRow, byID, byName map[string]store.BackupRow) store.BackupRow {
	if id, ok := row["id"].(string); ok {
		if old, ok := byID[id]; ok {
			return old
		}
	}
	if name, ok := row["name"].(string); ok {
		return byName[name]
	}
	return nil
}

func writeImportError(w http.ResponseWriter, err error) {
	if ie, ok := errors.AsType[*importError](err); ok {
		httpx.WriteError(w, http.StatusBadRequest, ie.code, ie.msg)
		return
	}
	if se, ok := errors.AsType[*store.InvalidError](err); ok {
		httpx.WriteError(w, http.StatusBadRequest, "IMPORT_INVALID", se.Message+"，未做任何修改")
		return
	}
	writeStoreError(w, err, "导入失败，未做任何修改")
}

func writeStoreError(w http.ResponseWriter, err error, msg string) {
	if errors.Is(err, store.ErrUnavailable) {
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
		return
	}
	httpx.WriteError(w, http.StatusInternalServerError, "BACKUP_FAILED", msg)
}
