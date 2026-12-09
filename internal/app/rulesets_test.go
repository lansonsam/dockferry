package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dockferry.local/core/internal/netfetch"
)

const testRulesetInput = `{
	"tag": "geosite-cn", "url": "https://example.com/geosite-cn.srs",
	"format": "source", "updateIntervalHours": 24, "detour": "节点选择"
}`

func postRuleset(t *testing.T, base, cookie, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp := request(t, http.MethodPost, base+"/api/v1/rulesets", body, cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

func TestRulesetsCRUDFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 空列表是 [] 而不是 null
	resp := get(t, srv.URL+"/api/v1/rulesets", cookie)
	var raw json.RawMessage
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty list body = %s, want []", raw)
	}

	// 创建：builtin 恒 false、entries 0、lastUpdated null、usedBy 0
	resp, created := postRuleset(t, srv.URL, cookie, testRulesetInput)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d, body %v", resp.StatusCode, created)
	}
	id, _ := created["id"].(string)
	if id == "" || created["tag"] != "geosite-cn" || created["builtin"] != false ||
		created["entries"] != float64(0) || created["lastUpdated"] != nil || created["usedBy"] != float64(0) {
		t.Fatalf("created = %v", created)
	}

	// tag 重复 409
	resp, dup := postRuleset(t, srv.URL, cookie, strings.Replace(testRulesetInput, `"https://example.com/geosite-cn.srs"`, `"https://other.example.com/x.srs"`, 1))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate status = %d, body %v", resp.StatusCode, dup)
	}

	// 校验失败 400（非法 tag 字符、间隔超界、未知字段）
	for _, bad := range []string{
		strings.Replace(testRulesetInput, `"geosite-cn"`, `"bad tag!"`, 1),
		strings.Replace(testRulesetInput, `24`, `721`, 1),
		`{"tag":"a","url":"https://example.com/x.srs","format":"source","updateIntervalHours":24,"detour":"","evil":1}`,
	} {
		resp = request(t, http.MethodPost, srv.URL+"/api/v1/rulesets", bad, cookie)
		errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	}

	// GET 单个
	resp = get(t, srv.URL+"/api/v1/rulesets/"+id, cookie)
	var got map[string]any
	decode(t, resp, &got)
	if got["id"] != id || got["tag"] != "geosite-cn" {
		t.Fatalf("get = %v", got)
	}

	// PATCH 部分字段：只改间隔，其余沿用
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/rulesets/"+id, `{"updateIntervalHours":12}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK || patched["updateIntervalHours"] != float64(12) || patched["url"] != "https://example.com/geosite-cn.srs" {
		t.Fatalf("patch: status %d body %v", resp.StatusCode, patched)
	}
	// PATCH 只读字段/未知字段拒绝
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/rulesets/"+id, `{"builtin":true}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	// PATCH/DELETE 不存在 404
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/rulesets/nope", `{"detour":"x"}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/rulesets/nope", "", cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	// 删除
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/rulesets/"+id, "", cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = get(t, srv.URL+"/api/v1/rulesets", cookie)
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("list after delete = %s", raw)
	}

	// 未登录 401
	resp = get(t, srv.URL+"/api/v1/rulesets", "")
	errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")
}

// usedBy 实时统计：直接在库里插入引用该 tag 的规则（rules 模块尚未实现，由它自己的代理补 CRUD）。
func TestRulesetsUsedBy(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp, created := postRuleset(t, srv.URL, cookie, testRulesetInput)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id := created["id"].(string)
	db := p.db.DB()
	if db == nil {
		t.Fatal("database missing")
	}
	_, err := db.ExecContext(t.Context(),
		`INSERT INTO rules (id, position, type, match_values, conditions, outbound, created_at, updated_at)
		 VALUES ('rule-1', 1, 'rule_set', '["geosite-cn"]', '[]', 'direct', 1, 1)`)
	if err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	resp = get(t, srv.URL+"/api/v1/rulesets/"+id, cookie)
	var got map[string]any
	decode(t, resp, &got)
	if got["usedBy"] != float64(1) {
		t.Fatalf("usedBy = %v, want 1", got["usedBy"])
	}
}

// useLoopbackFetch 把规则集拉替换装成允许私网的版本（验收服务在 loopback），返回还原函数。
func useLoopbackFetch(t *testing.T) {
	t.Helper()
	prev := rulesetFetch
	rulesetFetch = func(ctx context.Context, rawURL string, opts netfetch.Options) (*netfetch.Result, error) {
		opts.AllowPrivate = true
		return netfetch.Fetch(ctx, rawURL, opts)
	}
	t.Cleanup(func() { rulesetFetch = prev })
}

const testRulesetSource = `{"version":3,"rules":[{"domain":["a.com","b.com"],"domain_suffix":["c.cn"]},{"ip_cidr":["1.0.0.0/8"]},{"domain":["d.org"]}]}`

func createRulesetWithURL(t *testing.T, base, cookie, tag, format, url string) string {
	t.Helper()
	input := `{"tag":"` + tag + `","url":` + jsonStr(url) + `,"format":"` + format + `","updateIntervalHours":24,"detour":""}`
	resp, created := postRuleset(t, base, cookie, input)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d %v", resp.StatusCode, created)
	}
	return created["id"].(string)
}

func TestRulesetsRefresh(t *testing.T) {
	useLoopbackFetch(t)
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// source 格式：解析 JSON 统计 rules 条数，lastUpdated 变 RFC3339 字符串
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(testRulesetSource))
	}))
	t.Cleanup(upstream.Close)
	id := createRulesetWithURL(t, srv.URL, cookie, "test-rs", "source", upstream.URL)
	resp := post(t, srv.URL+"/api/v1/rulesets/"+id+"/refresh", `{}`, cookie)
	var refreshed map[string]any
	decode(t, resp, &refreshed)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh: %d %v", resp.StatusCode, refreshed)
	}
	if refreshed["entries"] != float64(3) || refreshed["validation"] != "structure_only" {
		t.Fatalf("unexpected refresh metadata: %v", refreshed)
	}
	lastUpdated, _ := refreshed["lastUpdated"].(string)
	if lastUpdated == "" || !strings.Contains(lastUpdated, "T") {
		t.Fatalf("lastUpdated = %v, want RFC3339", refreshed["lastUpdated"])
	}

	db := p.db.DB()
	var cached []byte
	if err := db.QueryRowContext(t.Context(), db.Rebind(`SELECT content FROM rulesets WHERE id = ?`), id).Scan(&cached); err != nil || string(cached) != testRulesetSource {
		t.Fatalf("source bytes not cached: %v", err)
	}
	rev, err := db.DraftRevision(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// 内核未配置（测试面板没有 sing-box）：二进制校验和代理出站如实报 503/409，不留刷新记录。
	id2 := createRulesetWithURL(t, srv.URL, cookie, "test-rs2", "binary", upstream.URL)
	resp = post(t, srv.URL+"/api/v1/rulesets/"+id2+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE")
	input := strings.Replace(testRulesetInput, `"geosite-cn"`, `"requires-detour"`, 1)
	resp, proxy := postRuleset(t, srv.URL, cookie, input)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create with detour: %d", resp.StatusCode)
	}
	resp = post(t, srv.URL+"/api/v1/rulesets/"+proxy["id"].(string)+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE")
	if got, err := db.DraftRevision(t.Context()); err != nil || got != rev+2 {
		t.Fatalf("unsupported refresh changed draft: revision %d, %v", got, err)
	}
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/rulesets/"+id,
		`{"url":"https://example.invalid/new-rules.json"}`, cookie)
	var updated map[string]any
	decode(t, resp, &updated)
	if resp.StatusCode != http.StatusOK || updated["lastUpdated"] != nil || updated["entries"] != float64(0) {
		t.Fatalf("URL change did not clear refresh state: %d, %v", resp.StatusCode, updated)
	}
	if err := db.QueryRowContext(t.Context(), db.Rebind(`SELECT content FROM rulesets WHERE id = ?`), id).Scan(&cached); err != nil || cached != nil {
		t.Fatalf("URL change did not clear the cached payload: %v", err)
	}
}

func TestRulesetsRefreshFailures(t *testing.T) {
	useLoopbackFetch(t)
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 上游返回非法 JSON：source 解析失败，502，原数据不变
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"rules":[{"domain":["example.invalid"]}]}`))
	}))
	t.Cleanup(bad.Close)
	id := createRulesetWithURL(t, srv.URL, cookie, "rs-bad", "source", bad.URL)
	resp := post(t, srv.URL+"/api/v1/rulesets/"+id+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusBadGateway, "REFRESH_FAILED")
	db := p.db.DB()
	stored, err := db.GetRuleset(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Entries != 0 || stored.LastUpdated != nil {
		t.Fatalf("failed refresh must not mutate: %+v", stored)
	}
	rev, _ := db.DraftRevision(t.Context())

	// 响应超过大小上限：502，草稿不推进
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 5<<20))
	}))
	t.Cleanup(big.Close)
	idBig := createRulesetWithURL(t, srv.URL, cookie, "rs-big", "source", big.URL)
	resp = post(t, srv.URL+"/api/v1/rulesets/"+idBig+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusBadGateway, "REFRESH_FAILED")

	// 网络失败（连接被拒）：502
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // 立刻关闭，后续连接被拒绝
	idDead := createRulesetWithURL(t, srv.URL, cookie, "rs-dead", "source", deadURL)
	resp = post(t, srv.URL+"/api/v1/rulesets/"+idDead+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusBadGateway, "REFRESH_FAILED")

	// 三次失败都不能推进草稿版本、不能写数据。
	// 基线 rev 在第一次创建后取，之后还有两次创建（rs-big、rs-dead）是合法的草稿变更。
	revAfterCreates := rev + 2
	rev2, _ := db.DraftRevision(t.Context())
	if rev2 != revAfterCreates {
		t.Fatalf("revision advanced by failed refresh: %d → %d", revAfterCreates, rev2)
	}
	for _, rid := range []string{idBig, idDead} {
		stored, err := db.GetRuleset(t.Context(), rid)
		if err != nil || stored.LastUpdated != nil {
			t.Fatalf("%s mutated: %+v, %v", rid, stored, err)
		}
	}

	// 刷新不存在的规则集：404
	resp = post(t, srv.URL+"/api/v1/rulesets/nope/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
}
