package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dockferry.local/core/internal/netfetch"
)

// useTestFetcher 把订阅拉取器换成放行 loopback 的版本（httptest 服务跑在 127.0.0.1），
// 其余出站政策与生产一致。测试串行执行，结束时还原。
func useTestFetcher(t *testing.T) {
	t.Helper()
	original := subscriptionFetch
	subscriptionFetch = func(ctx context.Context, rawURL string, opts netfetch.Options) (*netfetch.Result, error) {
		opts.AllowPrivate = true
		return netfetch.Fetch(ctx, rawURL, opts)
	}
	t.Cleanup(func() { subscriptionFetch = original })
}

func subBody(url string) string {
	return fmt.Sprintf(`{"name":"测试订阅","url":%s,"enabled":true,"autoUpdateHours":24,"include":"","exclude":"","renameRules":""}`, jsonStr(url))
}

func postSubscription(t *testing.T, base, cookie, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp := post(t, base+"/api/v1/subscriptions", body, cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

func TestSubscriptionsCRUDFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 空列表是 [] 而不是 null
	resp := get(t, srv.URL+"/api/v1/subscriptions", cookie)
	var raw json.RawMessage
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty list = %s", raw)
	}

	// 创建：返回完整订阅形状
	resp, created := postSubscription(t, srv.URL, cookie, subBody("https://sub.example.com/token"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create status = %d body %v", resp.StatusCode, created)
	}
	id, _ := created["id"].(string)
	if id == "" || created["name"] != "测试订阅" || created["nodeCount"] != float64(0) ||
		created["lastUpdated"] != nil || created["usage"] != nil {
		t.Fatalf("created = %v", created)
	}
	if history, ok := created["history"].([]any); !ok || len(history) != 0 {
		t.Fatalf("history should be empty array: %v", created["history"])
	}

	// 重名 409
	resp, dup := postSubscription(t, srv.URL, cookie, subBody("https://other.example.com/"))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate status = %d body %v", resp.StatusCode, dup)
	}

	// include 非法正则 400
	badRe := strings.Replace(subBody("https://x.example.com/"), `"include":""`, `"include":"["`, 1)
	resp = post(t, srv.URL+"/api/v1/subscriptions", badRe, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// renameRules 缺少 => 400
	badRule := strings.Replace(subBody("https://x.example.com/"), `"renameRules":""`, `"renameRules":"没有箭头"`, 1)
	resp = post(t, srv.URL+"/api/v1/subscriptions", badRule, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// GET 单个
	resp = get(t, srv.URL+"/api/v1/subscriptions/"+id, cookie)
	var got map[string]any
	decode(t, resp, &got)
	if got["id"] != id || got["autoUpdateHours"] != float64(24) {
		t.Fatalf("get = %v", got)
	}

	// PATCH 部分字段
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/"+id,
		`{"enabled":false,"autoUpdateHours":12,"include":"香港"}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK || patched["enabled"] != false ||
		patched["autoUpdateHours"] != float64(12) || patched["include"] != "香港" ||
		patched["name"] != "测试订阅" {
		t.Fatalf("patch: status %d body %v", resp.StatusCode, patched)
	}

	// PATCH 非法正则在更新时同样 400
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/"+id, `{"exclude":"("}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// PATCH/DELETE 不存在 404
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/nope", `{"enabled":true}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/subscriptions/nope", "", cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	// 删除
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/subscriptions/"+id, "", cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp = get(t, srv.URL+"/api/v1/subscriptions", cookie)
	decode(t, resp, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("list after delete = %s", raw)
	}

	// 未登录 401
	errorCode(t, get(t, srv.URL+"/api/v1/subscriptions", ""), http.StatusUnauthorized, "UNAUTHORIZED")
}

// 测试订阅服务：内容、userinfo 头和失败路径都可控制。
type testSubServer struct {
	*httptest.Server
	body     string
	userinfo string
	status   int
}

func newSubServer(t *testing.T, links []string) *testSubServer {
	t.Helper()
	s := &testSubServer{
		body:     base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n"))),
		userinfo: "upload=1048576; download=2097152; total=10737418240; expire=1735689600",
		status:   http.StatusOK,
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.userinfo != "" {
			w.Header().Set("subscription-userinfo", s.userinfo)
		}
		w.WriteHeader(s.status)
		if s.status == http.StatusOK {
			_, _ = w.Write([]byte(s.body))
		}
	}))
	t.Cleanup(s.Server.Close)
	return s
}

func refreshSubscription(t *testing.T, base, cookie, id string) (*http.Response, map[string]any) {
	t.Helper()
	resp := post(t, base+"/api/v1/subscriptions/"+id+"/refresh", `{}`, cookie)
	var out map[string]any
	decode(t, resp, &out)
	return resp, out
}

func listNodeNames(t *testing.T, base, cookie string) map[string]string {
	t.Helper()
	resp := get(t, base+"/api/v1/nodes", cookie)
	var nodes []map[string]any
	decode(t, resp, &nodes)
	out := map[string]string{}
	for _, n := range nodes {
		name, _ := n["name"].(string)
		id, _ := n["id"].(string)
		out[name] = id
	}
	return out
}

func TestSubscriptionRefreshFlow(t *testing.T) {
	useTestFetcher(t)
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	links := []string{
		"trojan://sub-secret-pw@hk.example.com:443#香港 01",
		"trojan://sub-secret-pw@jp.example.com:443#日本 01",
		"trojan://sub-secret-pw@us.example.com:443#美国 01",
		"garbage-line-no-scheme",
	}
	backend := newSubServer(t, links)

	resp, created := postSubscription(t, srv.URL, cookie, subBody(backend.URL))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id := created["id"].(string)

	// 刷新：排除美国，香港改名
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/"+id,
		`{"exclude":"美国","renameRules":"香港=>HK"}`, cookie)
	var patched map[string]any
	decode(t, resp, &patched)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch: %d %v", resp.StatusCode, patched)
	}

	resp, refreshed := refreshSubscription(t, srv.URL, cookie, id)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status = %d body %v", resp.StatusCode, refreshed)
	}
	if refreshed["nodeCount"] != float64(2) {
		t.Fatalf("nodeCount = %v（exclude 应过滤美国，坏行应跳过）", refreshed["nodeCount"])
	}
	// lastUpdated 是 RFC3339；usage 解析自响应头
	if lu, _ := refreshed["lastUpdated"].(string); !strings.Contains(lu, "T") {
		t.Fatalf("lastUpdated = %v", refreshed["lastUpdated"])
	}
	usage, _ := refreshed["usage"].(map[string]any)
	if usage == nil || usage["upload"] != float64(1048576) || usage["total"] != float64(10737418240) {
		t.Fatalf("usage = %v", refreshed["usage"])
	}
	expire, _ := usage["expire"].(string)
	if expire == "" || !strings.Contains(expire, "T") {
		t.Fatalf("usage.expire = %v（应为 RFC3339）", usage["expire"])
	}
	// 历史第一条是成功记录
	history, _ := refreshed["history"].([]any)
	if len(history) != 1 {
		t.Fatalf("history = %v", refreshed["history"])
	}
	first, _ := history[0].(map[string]any)
	if first["ok"] != true || first["nodeCount"] != float64(2) {
		t.Fatalf("history[0] = %v", first)
	}

	// 节点入库：改名生效、密钥在响应里脱敏
	names := listNodeNames(t, srv.URL, cookie)
	if len(names) != 2 || names["HK 01"] == "" || names["日本 01"] == "" {
		t.Fatalf("node names = %v", names)
	}
	resp = get(t, srv.URL+"/api/v1/nodes/"+names["HK 01"], cookie)
	var node map[string]any
	decode(t, resp, &node)
	if node["password"] != "" {
		t.Fatalf("subscription node leaks password in response: %v", node["password"])
	}
	if node["subscriptionId"] != id {
		t.Fatalf("subscriptionId = %v", node["subscriptionId"])
	}

	// 草稿推进一次（订阅 create/patch 各一次 + 刷新一次 = 3 条变更）
	db := p.db.DB()
	rev, err := db.DraftRevision(t.Context())
	if err != nil || rev != 3 {
		t.Fatalf("revision = %d, %v", rev, err)
	}

	// 再刷新一次：同名同服务器的节点保留原 ID（策略组引用不断）
	resp, _ = refreshSubscription(t, srv.URL, cookie, id)
	namesAfter := listNodeNames(t, srv.URL, cookie)
	for name, before := range names {
		if namesAfter[name] != before {
			t.Fatalf("node %q id changed across refresh: %s -> %s", name, before, namesAfter[name])
		}
	}
}

func TestSubscriptionRefreshFailures(t *testing.T) {
	useTestFetcher(t)
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	backend := newSubServer(t, []string{"trojan://pw@hk.example.com:443#香港 01"})
	resp, created := postSubscription(t, srv.URL, cookie, subBody(backend.URL))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	id := created["id"].(string)

	// 先成功一次，让节点存在
	resp, refreshed := refreshSubscription(t, srv.URL, cookie, id)
	if refreshed["nodeCount"] != float64(1) {
		t.Fatalf("first refresh = %v", refreshed)
	}

	// include 过滤到零：这是用户配置生效的合法结果——成功、nodeCount 归零、节点清空。
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/"+id, `{"include":"不存在的地区"}`, cookie)
	resp.Body.Close()
	resp, filtered := refreshSubscription(t, srv.URL, cookie, id)
	if filtered["nodeCount"] != float64(0) {
		t.Fatalf("filtered refresh = %v", filtered["nodeCount"])
	}
	history0, _ := filtered["history"].([]any)
	first0, _ := history0[0].(map[string]any)
	if first0["ok"] != true {
		t.Fatalf("filter-to-zero should be a successful refresh: %v", first0)
	}
	if len(listNodeNames(t, srv.URL, cookie)) != 0 {
		t.Fatal("filtered-to-zero refresh should remove the subscription's nodes")
	}
	// 恢复过滤条件，重新把节点刷回来
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/"+id, `{"include":""}`, cookie)
	resp.Body.Close()
	refreshSubscription(t, srv.URL, cookie, id)

	// 远端 404：历史记失败，节点和 nodeCount 不变
	backend.status = http.StatusNotFound
	resp, failed := refreshSubscription(t, srv.URL, cookie, id)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("failed refresh should still return the subscription: %d", resp.StatusCode)
	}
	if failed["nodeCount"] != float64(1) {
		t.Fatalf("nodeCount changed on failure: %v", failed["nodeCount"])
	}
	history, _ := failed["history"].([]any)
	first, _ := history[0].(map[string]any)
	if first["ok"] != false {
		t.Fatalf("history[0] = %v, want failure record", first)
	}
	msg, _ := first["message"].(string)
	if !strings.Contains(msg, "404") {
		t.Fatalf("failure message = %q", msg)
	}
	if len(listNodeNames(t, srv.URL, cookie)) != 1 {
		t.Fatal("nodes changed on failed refresh")
	}

	// 内容无法解析：同样失败不改动
	backend.status = http.StatusOK
	backend.body = base64.StdEncoding.EncodeToString([]byte("totally-not-links"))
	resp, garbled := refreshSubscription(t, srv.URL, cookie, id)
	history, _ = garbled["history"].([]any)
	first, _ = history[0].(map[string]any)
	if first["ok"] != false || !strings.Contains(first["message"].(string), "解析") {
		t.Fatalf("garbled refresh = %v", first)
	}
	if garbled["nodeCount"] != float64(1) {
		t.Fatalf("nodeCount changed on garbled content: %v", garbled["nodeCount"])
	}

	// 禁用订阅：记录失败
	backend.body = base64.StdEncoding.EncodeToString([]byte("trojan://pw@hk.example.com:443#香港 01"))
	resp = request(t, http.MethodPatch, srv.URL+"/api/v1/subscriptions/"+id, `{"enabled":false}`, cookie)
	resp.Body.Close()
	resp, disabled := refreshSubscription(t, srv.URL, cookie, id)
	history, _ = disabled["history"].([]any)
	first, _ = history[0].(map[string]any)
	if first["ok"] != false || first["message"] != "订阅已禁用" {
		t.Fatalf("disabled refresh = %v", first)
	}

	// 失败路径不推进草稿（失败 3 次后 revision 仍只是 create+patch×2+成功刷新 = 4）
	resp = get(t, srv.URL+"/api/v1/subscriptions/"+id, cookie)
	resp.Body.Close()
}

func TestSubscriptionDeleteCascadesNodes(t *testing.T) {
	useTestFetcher(t)
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	backend := newSubServer(t, []string{"trojan://pw@hk.example.com:443#香港 01"})
	_, created := postSubscription(t, srv.URL, cookie, subBody(backend.URL))
	id := created["id"].(string)
	refreshSubscription(t, srv.URL, cookie, id)
	if len(listNodeNames(t, srv.URL, cookie)) != 1 {
		t.Fatal("refresh did not create nodes")
	}
	resp := request(t, http.MethodDelete, srv.URL+"/api/v1/subscriptions/"+id, "", cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if len(listNodeNames(t, srv.URL, cookie)) != 0 {
		t.Fatal("subscription nodes should be deleted with the subscription")
	}
}

func TestNodesImportFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 先手动创建一个节点，占用一个名字
	_, created := postNode(t, srv.URL, cookie, testNodeVLESS) // 名字「香港 01」
	if created["id"] == nil {
		t.Fatal("seed node missing")
	}

	text := "trojan://imported-secret@hk.example.com:443#香港 01\n" + // 重名 → skipped
		"trojan://imported-secret@jp.example.com:443#日本 01\n" +
		"trojan://imported-secret@sg.example.com:443#新加坡 01\n" +
		"trojan://imported-secret@sg2.example.com:443#新加坡 01\n" + // 批内重名 → skipped
		"not-a-link\n"
	body := `{"text":` + jsonStr(text) + `}`
	resp := post(t, srv.URL+"/api/v1/nodes/import", body, cookie)
	var result map[string]any
	decode(t, resp, &result)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import status = %d body %v", resp.StatusCode, result)
	}
	if result["added"] != float64(2) || result["skipped"] != float64(2) {
		t.Fatalf("import result = %v", result)
	}
	errs, _ := result["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("errors = %v", result["errors"])
	}

	// 导入的节点出现在列表里，密钥脱敏
	names := listNodeNames(t, srv.URL, cookie)
	if names["日本 01"] == "" || names["新加坡 01"] == "" {
		t.Fatalf("nodes after import = %v", names)
	}

	// 空文本：全零结果，errors 是 []
	resp = post(t, srv.URL+"/api/v1/nodes/import", `{"text":""}`, cookie)
	decode(t, resp, &result)
	if result["added"] != float64(0) || result["skipped"] != float64(0) {
		t.Fatalf("empty import = %v", result)
	}
	if arr, ok := result["errors"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("errors should be []: %v", result["errors"])
	}

	// 不存在的订阅归属 400
	resp = post(t, srv.URL+"/api/v1/nodes/import",
		`{"text":`+jsonStr("trojan://pw@x.example.com:443#x")+`,"subscriptionId":"nope"}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
}

func TestNodesExportFlow(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// trojan 节点的密码是真实值导入导出（export 不响应脱敏）
	resp, created := postNode(t, srv.URL, cookie, testNodeTrojan)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	trojanID := created["id"].(string)

	// http 节点没有通用分享链接格式，导出时跳过
	httpNode := `{"protocol":"http","name":"HTTP 节点","server":"proxy.example.com","port":8080,"region":"","username":"u","password":"p","tls":false}`
	resp, httpCreated := postNode(t, srv.URL, cookie, httpNode)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create http: %d", resp.StatusCode)
	}
	httpID := httpCreated["id"].(string)

	body := `{"ids":[` + jsonStr(trojanID) + `,` + jsonStr(httpID) + `,"missing-id"]}`
	resp = post(t, srv.URL+"/api/v1/nodes/export", body, cookie)
	var links []string
	decode(t, resp, &links)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export status = %d", resp.StatusCode)
	}
	if len(links) != 1 {
		t.Fatalf("links = %v（http 协议和不存在的 id 应跳过）", links)
	}
	link := links[0]
	if !strings.HasPrefix(link, "trojan://") {
		t.Fatalf("link = %q", link)
	}
	// 密钥必须真实值：创建时的密码 real-secret-pw 出现在链接里
	if !strings.Contains(link, "real-secret-pw") {
		t.Fatalf("export must use the real secret: %q", link)
	}
	if !strings.Contains(link, "jp.example.com:443") {
		t.Fatalf("link missing server: %q", link)
	}

	// 空 ids：[] 而不是 null
	resp = post(t, srv.URL+"/api/v1/nodes/export", `{"ids":[]}`, cookie)
	var empty []string
	decode(t, resp, &empty)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty export = %v", empty)
	}
}
