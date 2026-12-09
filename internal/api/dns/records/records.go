// Package records：本地 DNS 记录（hosts）：增删改查、批量导入 hosts 文本。
//
// 阶段：M4。依赖：store（草稿）。事件：写操作发布 config.draft.changed。
// 生效时机：应用配置后由 core 内置的 DNS 前端作答（platform/dnsfront），
// A/AAAA 记录同时写进 sing-box 的 hosts 服务器。
package records

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/netip"
	"strings"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/store"
)

// Store 是本模块需要的持久化能力。
type Store interface {
	ListDNSRecords(ctx context.Context) ([]store.DNSRecord, error)
	GetDNSRecord(ctx context.Context, id string) (store.DNSRecord, error)
	CreateDNSRecord(ctx context.Context, in store.NewDNSRecord) (store.DNSRecord, int64, error)
	UpdateDNSRecord(ctx context.Context, id string, expect store.DNSRecord, in store.NewDNSRecord) (store.DNSRecord, int64, error)
	DeleteDNSRecord(ctx context.Context, id string) (int64, error)
	ImportDNSRecords(ctx context.Context, items []store.NewDNSRecord) (added, skipped int, rev int64, err error)
}

// Events 是事件发布能力。
type Events interface {
	Publish(topic string, payload any)
}

type Module struct {
	store  Store
	events Events
}

func New(st Store, events Events) *Module { return &Module{store: st, events: events} }

func (*Module) Name() string { return "dns.records" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/dns/records", m.list)
	r.Handle("POST /api/v1/dns/records", m.create)
	r.Handle("GET /api/v1/dns/records/{id}", m.get)
	r.Handle("PATCH /api/v1/dns/records/{id}", m.update)
	r.Handle("DELETE /api/v1/dns/records/{id}", m.delete)
	r.Handle("POST /api/v1/dns/records/import", m.importHosts)
}

type recordInput struct {
	Domain  string  `json:"domain"`
	Type    string  `json:"type"`
	Value   string  `json:"value"`
	TTL     float64 `json:"ttl"`
	Enabled bool    `json:"enabled"`
}

var inputFields = []string{"domain", "type", "value", "ttl", "enabled"}

const importTTL = 600 // hosts 导入的记录 TTL（与 mock 一致）

func (in recordInput) validate() (store.NewDNSRecord, error) {
	domain := dnsfront.NormalizeDomain(in.Domain)
	if domain == "" {
		return store.NewDNSRecord{}, invalid("请输入域名")
	}
	if !dnsfront.ValidPattern(domain) {
		return store.NewDNSRecord{}, invalid("域名格式不正确（支持 *.home.lan 泛域名）")
	}
	if in.TTL != math.Trunc(in.TTL) || in.TTL < 0 || in.TTL > 86400 {
		return store.NewDNSRecord{}, invalid("TTL 必须是 0–86400 的整数")
	}
	value, err := validValue(in.Type, strings.TrimSpace(in.Value))
	if err != nil {
		return store.NewDNSRecord{}, err
	}
	return store.NewDNSRecord{Domain: domain, Type: in.Type, Value: value, TTL: int(in.TTL), Enabled: in.Enabled}, nil
}

func validValue(typ, v string) (string, error) {
	if v == "" {
		return "", invalid("请输入记录值")
	}
	switch typ {
	case "A":
		a, err := netip.ParseAddr(v)
		if err != nil || !a.Is4() {
			return "", invalid("A 记录的值必须是 IPv4 地址")
		}
		return a.String(), nil
	case "AAAA":
		a, err := netip.ParseAddr(v)
		if err != nil || !a.Is6() || a.Is4In6() {
			return "", invalid("AAAA 记录的值必须是 IPv6 地址")
		}
		return a.String(), nil
	case "CNAME":
		d := dnsfront.NormalizeDomain(v)
		if strings.HasPrefix(d, "*.") || !dnsfront.ValidPattern(d) {
			return "", invalid("CNAME 记录的值必须是域名")
		}
		return d, nil
	case "TXT":
		if len(v) > 2048 {
			return "", invalid("TXT 记录不能超过 2048 字节")
		}
		return v, nil
	}
	return "", invalid("不支持的记录类型")
}

func recordJSON(r store.DNSRecord) map[string]any {
	return map[string]any{"id": r.ID, "domain": r.Domain, "type": r.Type, "value": r.Value, "ttl": r.TTL, "enabled": r.Enabled}
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	items, err := m.store.ListDNSRecords(r.Context())
	if !writeStoreError(w, err) {
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, recordJSON(it))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	it, err := m.store.GetDNSRecord(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, recordJSON(it))
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var in recordInput
	if err := decodeStrict(body, &in, inputFields); err != nil {
		writeValidationError(w, err)
		return
	}
	nin, err := in.validate()
	if err != nil {
		writeValidationError(w, err)
		return
	}
	it, rev, err := m.store.CreateDNSRecord(r.Context(), nin)
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteJSON(w, http.StatusOK, recordJSON(it))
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
		cur, err := m.store.GetDNSRecord(r.Context(), id)
		if !writeStoreError(w, err) {
			return
		}
		base, _ := json.Marshal(recordInput{Domain: cur.Domain, Type: cur.Type, Value: cur.Value, TTL: float64(cur.TTL), Enabled: cur.Enabled})
		merged, err := mergePatch(base, patch, []string{"id"})
		if err != nil {
			writeValidationError(w, err)
			return
		}
		var in recordInput
		if err := decodeStrict(merged, &in, inputFields); err != nil {
			writeValidationError(w, err)
			return
		}
		nin, err := in.validate()
		if err != nil {
			writeValidationError(w, err)
			return
		}
		it, rev, err := m.store.UpdateDNSRecord(r.Context(), id, cur, nin)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if !writeStoreError(w, err) {
			return
		}
		m.draftChanged(rev)
		httpx.WriteJSON(w, http.StatusOK, recordJSON(it))
		return
	}
	httpx.WriteError(w, http.StatusConflict, "CONFLICT", "记录刚被其他操作修改，请刷新后重试")
}

func (m *Module) delete(w http.ResponseWriter, r *http.Request) {
	rev, err := m.store.DeleteDNSRecord(r.Context(), r.PathValue("id"))
	if !writeStoreError(w, err) {
		return
	}
	m.draftChanged(rev)
	httpx.WriteOK(w)
}

// importHosts 解析 hosts 文本：每行 “IP 域名 [域名…]”，# 之后是注释。
// IP 或域名不合法的条目、与已有记录（或本次前面的条目）完全相同的条目计入 skipped。
func (m *Module) importHosts(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeValidationError(w, invalid("hosts 文本过大（上限 2 MiB）"))
		return
	}
	var body struct {
		Text *string `json:"text"`
	}
	if err := decodeStrict(raw, &body, []string{"text"}); err != nil || body.Text == nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return
	}
	items, skipped := ParseHosts(*body.Text)
	added, dup, rev, err := m.store.ImportDNSRecords(r.Context(), items)
	if !writeStoreError(w, err) {
		return
	}
	if rev > 0 {
		m.draftChanged(rev)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]int{"added": added, "skipped": skipped + dup})
}

// ParseHosts 把 hosts 文本拆成记录；返回合法条目和不合法条目数。
func ParseHosts(text string) (items []store.NewDNSRecord, invalidCount int) {
	items = []store.NewDNSRecord{}
	for _, line := range strings.Split(text, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		addr, err := netip.ParseAddr(fields[0])
		if err != nil || len(fields) == 1 {
			invalidCount += max(len(fields)-1, 1)
			continue
		}
		typ := "A"
		if addr.Is6() && !addr.Is4In6() {
			typ = "AAAA"
		}
		addr = addr.Unmap()
		for _, h := range fields[1:] {
			d := dnsfront.NormalizeDomain(h)
			if !dnsfront.ValidPattern(d) {
				invalidCount++
				continue
			}
			items = append(items, store.NewDNSRecord{Domain: d, Type: typ, Value: addr.String(), TTL: importTTL, Enabled: true})
		}
	}
	return items, invalidCount
}

func (m *Module) draftChanged(revision int64) {
	if m.events != nil {
		m.events.Publish(eventbus.DraftChanged, map[string]any{"revision": revision})
	}
}
