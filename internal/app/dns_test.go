package app

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/miekg/dns"

	"dockferry.local/core/internal/session"
)

// M4 DNS 集成测试：真实 HTTP + 真实 DNS 前端（监听 127.0.0.1 随机端口）。

func newDNSPanel(t *testing.T, opts Config) (*App, *httptest.Server) {
	t.Helper()
	opts.Origin = testOrigin
	if opts.DataDir == "" {
		opts.DataDir = t.TempDir()
	}
	// DNS 测试按纯面板模式初始化，避免 CI 宿主机的 Docker 触发完整网关向导。
	opts.DockerSocket = testConfig(opts.DataDir).DockerSocket
	if opts.DNSListen == "" {
		opts.DNSListen = "127.0.0.1:0"
	}
	a, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return a, srv
}

func jsonReq(t *testing.T, method, url, body, cookie string, out any) *http.Response {
	t.Helper()
	resp := request(t, method, url, body, cookie)
	if out != nil {
		decode(t, resp, out)
	} else {
		resp.Body.Close()
	}
	return resp
}

func pendingCount(t *testing.T, base, cookie string) int {
	t.Helper()
	var p struct {
		Changes []struct {
			ID string `json:"id"`
		} `json:"changes"`
	}
	jsonReq(t, http.MethodGet, base+"/api/v1/config/pending", "", cookie, &p)
	n := 0
	for _, c := range p.Changes {
		if c.ID != "gen-error" { // 生成失败的提示条目不算草稿
			n++
		}
	}
	return n
}

func dnsQuery(t *testing.T, addr, name string, qtype uint16) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	resp, _, err := (&dns.Client{Timeout: 3 * time.Second}).Exchange(m, addr)
	if err != nil {
		t.Fatalf("query %s: %v", name, err)
	}
	return resp
}

// startFakeDNS 起一个本地 UDP DNS 服务（A 查询固定返回 ip），模拟上游或 sing-box 的 dns-in。
func startFakeDNS(t *testing.T, addr, ip string) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: pc, NotifyStartedFunc: func() { close(started) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if r.Question[0].Qtype == dns.TypeA {
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP(ip).To4()}}
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return pc.LocalAddr().String()
}

func TestDNSServersCRUDAndTest(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	base := srv.URL + "/api/v1/dns/servers"

	var raw json.RawMessage
	jsonReq(t, http.MethodGet, base, "", cookie, &raw)
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("empty list = %s", raw)
	}
	upstream := startFakeDNS(t, "127.0.0.1:0", "203.0.113.7")
	var created map[string]any
	resp := jsonReq(t, http.MethodPost, base, `{"tag":"本地","type":"udp","group":"domestic","address":"udp://`+upstream+`","detour":"direct","enabled":true}`, cookie, &created)
	if resp.StatusCode != http.StatusOK || created["latency"] != nil || created["tag"] != "本地" {
		t.Fatalf("create = %d %v", resp.StatusCode, created)
	}
	id := created["id"].(string)
	for body, code := range map[string]int{
		`{"tag":"本地","type":"udp","group":"domestic","address":"1.1.1.1","detour":"","enabled":true}`:         http.StatusConflict,
		`{"tag":"local","type":"udp","group":"domestic","address":"1.1.1.1","detour":"","enabled":true}`:      http.StatusBadRequest,
		`{"tag":"x","type":"dot","group":"domestic","address":"https://1.1.1.1","detour":"","enabled":true}`:  http.StatusBadRequest,
		`{"tag":"x","type":"udp","group":"other","address":"1.1.1.1","detour":"","enabled":true}`:             http.StatusBadRequest,
		`{"tag":"x","type":"udp","group":"domestic","address":"1.1.1.1","detour":"","enabled":true,"evil":1}`: http.StatusBadRequest,
		`{"tag":"x","type":"udp","group":"domestic","address":"1.1.1.1","enabled":true}`:                      http.StatusBadRequest,
		`{"tag":"x","type":"udp","group":"domestic","address":"1.1.1.1","detour":null,"enabled":true}`:        http.StatusBadRequest,
	} {
		if r := jsonReq(t, http.MethodPost, base, body, cookie, nil); r.StatusCode != code {
			t.Fatalf("%s: status %d, want %d", body, r.StatusCode, code)
		}
	}
	if n := pendingCount(t, srv.URL, cookie); n != 1 {
		t.Fatalf("pending = %d", n)
	}

	// 真实测一次：本地 DNS 服务应答 → latency 是数字；列表里也带上
	var tested map[string]any
	jsonReq(t, http.MethodPost, base+"/"+id+"/test", "", cookie, &tested)
	if v, ok := tested["latency"].(float64); !ok || v < 1 {
		t.Fatalf("test = %v", tested)
	}
	var list []map[string]any
	jsonReq(t, http.MethodGet, base, "", cookie, &list)
	if len(list) != 1 || list[0]["latency"] == nil {
		t.Fatalf("list = %v", list)
	}
	// 改地址到没人监听的端口：旧延迟清掉，测试失败 latency=null（200，不假成功）
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	dead := pc.LocalAddr().String()
	pc.Close()
	var patched map[string]any
	resp = jsonReq(t, http.MethodPatch, base+"/"+id, `{"address":"`+dead+`"}`, cookie, &patched)
	if resp.StatusCode != http.StatusOK || patched["latency"] != nil || patched["address"] != dead {
		t.Fatalf("patch = %d %v", resp.StatusCode, patched)
	}
	resp = jsonReq(t, http.MethodPost, base+"/"+id+"/test", "", cookie, &tested)
	if resp.StatusCode != http.StatusOK || tested["latency"] != nil {
		t.Fatalf("dead test = %d %v", resp.StatusCode, tested)
	}
	if r := jsonReq(t, http.MethodPatch, base+"/"+id, `{"latency":5}`, cookie, nil); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("readonly patch = %d", r.StatusCode)
	}
	// DoQ 不支持测试；经代理但内核没运行
	var doq, proxied map[string]any
	jsonReq(t, http.MethodPost, base, `{"tag":"quad9","type":"doq","group":"foreign","address":"quic://dns.quad9.net","detour":"节点选择","enabled":true}`, cookie, &doq)
	errorCode(t, request(t, http.MethodPost, base+"/"+doq["id"].(string)+"/test", "", cookie), http.StatusUnprocessableEntity, "DNS_TEST_UNSUPPORTED")
	jsonReq(t, http.MethodPost, base, `{"tag":"cf","type":"doh","group":"foreign","address":"https://1.1.1.1/dns-query","detour":"节点选择","enabled":true}`, cookie, &proxied)
	errorCode(t, request(t, http.MethodPost, base+"/"+proxied["id"].(string)+"/test", "", cookie), http.StatusConflict, "KERNEL_NOT_RUNNING")

	if r := jsonReq(t, http.MethodDelete, base+"/"+id, "", cookie, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d", r.StatusCode)
	}
	errorCode(t, get(t, base+"/"+id, cookie), http.StatusNotFound, "NOT_FOUND")
	// 未登录
	errorCode(t, get(t, base, ""), http.StatusUnauthorized, "UNAUTHORIZED")
}

func TestDNSRulesCRUDAndOrder(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	base := srv.URL + "/api/v1/dns/rules"
	ids := []string{}
	for _, body := range []string{
		`{"matchType":"domain_suffix","values":["cn"],"server":"阿里","disableCache":false,"enabled":true}`,
		`{"matchType":"source_ip_cidr","values":["172.30.0.12/32"],"server":"CF","disableCache":true,"enabled":true}`,
		`{"matchType":"geosite","values":["cn"],"server":"阿里","disableCache":false,"enabled":false}`,
	} {
		var out map[string]any
		if r := jsonReq(t, http.MethodPost, base, body, cookie, &out); r.StatusCode != http.StatusOK {
			t.Fatalf("create %s: %d %v", body, r.StatusCode, out)
		}
		ids = append(ids, out["id"].(string))
	}
	for _, bad := range []string{
		`{"matchType":"source_ip_cidr","values":["not-an-ip"],"server":"CF","disableCache":false,"enabled":true}`,
		`{"matchType":"domain","values":[],"server":"CF","disableCache":false,"enabled":true}`,
		`{"matchType":"regex","values":["x"],"server":"CF","disableCache":false,"enabled":true}`,
		`{"matchType":"domain","values":["x"],"server":" ","disableCache":false,"enabled":true}`,
	} {
		if r := jsonReq(t, http.MethodPost, base, bad, cookie, nil); r.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, r.StatusCode)
		}
	}
	var patched map[string]any
	jsonReq(t, http.MethodPatch, base+"/"+ids[0], `{"values":["cn","apple.com"],"enabled":false}`, cookie, &patched)
	if v := patched["values"].([]any); len(v) != 2 || patched["enabled"] != false {
		t.Fatalf("patch = %v", patched)
	}
	if r := jsonReq(t, http.MethodPut, base+"/order", `{"ids":["`+ids[0]+`"]}`, cookie, nil); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatch order = %d", r.StatusCode)
	}
	if r := jsonReq(t, http.MethodPut, base+"/order", `{"ids":["`+ids[2]+`","`+ids[0]+`","`+ids[1]+`"]}`, cookie, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("order = %d", r.StatusCode)
	}
	var list []map[string]any
	jsonReq(t, http.MethodGet, base, "", cookie, &list)
	if len(list) != 3 || list[0]["id"] != ids[2] || list[2]["id"] != ids[1] {
		t.Fatalf("reordered = %v", list)
	}
	if n := pendingCount(t, srv.URL, cookie); n != 5 {
		t.Fatalf("pending = %d, want 3 create + 1 update + 1 reorder", n)
	}
	jsonReq(t, http.MethodDelete, base+"/"+ids[1], "", cookie, nil)
	jsonReq(t, http.MethodGet, base, "", cookie, &list)
	if len(list) != 2 {
		t.Fatalf("after delete = %v", list)
	}
}

func TestDNSRecordsCRUDAndImport(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	base := srv.URL + "/api/v1/dns/records"
	var rec map[string]any
	if r := jsonReq(t, http.MethodPost, base, `{"domain":"NAS.lan","type":"A","value":"192.168.50.31","ttl":600,"enabled":true}`, cookie, &rec); r.StatusCode != http.StatusOK || rec["domain"] != "nas.lan" {
		t.Fatalf("create = %d %v", r.StatusCode, rec)
	}
	for _, bad := range []string{
		`{"domain":"nas.lan","type":"A","value":"192.168.50.31","ttl":600,"enabled":true}`,
	} {
		errorCode(t, request(t, http.MethodPost, base, bad, cookie), http.StatusConflict, "CONFLICT")
	}
	for _, bad := range []string{
		`{"domain":"bad domain","type":"A","value":"1.2.3.4","ttl":60,"enabled":true}`,
		`{"domain":"a.lan","type":"A","value":"fd00::1","ttl":60,"enabled":true}`,
		`{"domain":"a.lan","type":"AAAA","value":"1.2.3.4","ttl":60,"enabled":true}`,
		`{"domain":"a.lan","type":"CNAME","value":"*.x.lan","ttl":60,"enabled":true}`,
		`{"domain":"a.lan","type":"A","value":"1.2.3.4","ttl":1.5,"enabled":true}`,
		`{"domain":"a.lan","type":"A","value":"1.2.3.4","ttl":90000,"enabled":true}`,
		`{"domain":"a.lan","type":"MX","value":"x","ttl":60,"enabled":true}`,
	} {
		errorCode(t, request(t, http.MethodPost, base, bad, cookie), http.StatusBadRequest, "VALIDATION_FAILED")
	}
	var wild map[string]any
	if r := jsonReq(t, http.MethodPost, base, `{"domain":"*.home.lan","type":"A","value":"192.168.50.40","ttl":300,"enabled":true}`, cookie, &wild); r.StatusCode != http.StatusOK {
		t.Fatalf("wildcard = %d %v", r.StatusCode, wild)
	}
	var patched map[string]any
	jsonReq(t, http.MethodPatch, base+"/"+rec["id"].(string), `{"ttl":120}`, cookie, &patched)
	if patched["ttl"] != float64(120) || patched["value"] != "192.168.50.31" {
		t.Fatalf("patch = %v", patched)
	}
	before := pendingCount(t, srv.URL, cookie)
	hosts := "# 路由器导出\n192.168.50.31 nas.lan\n192.168.50.1 router.lan gw.lan # 两个名字\nfd00::31 nas.lan\nnot-an-ip foo\n10.0.0.1 bad_host!\n\n"
	var res struct{ Added, Skipped int }
	b, _ := json.Marshal(map[string]string{"text": hosts})
	jsonReq(t, http.MethodPost, base+"/import", string(b), cookie, &res)
	if res.Added != 3 || res.Skipped != 3 {
		t.Fatalf("import = %+v", res)
	}
	if after := pendingCount(t, srv.URL, cookie); after != before+1 {
		t.Fatalf("导入应只记一条草稿：%d → %d", before, after)
	}
	var list []map[string]any
	jsonReq(t, http.MethodGet, base, "", cookie, &list)
	if len(list) != 5 {
		t.Fatalf("records = %v", list)
	}
	errorCode(t, request(t, http.MethodPost, base+"/import", `{"text":null}`, cookie), http.StatusBadRequest, "VALIDATION_FAILED")
}

func TestDNSConfigAndRuntimeEndpoints(t *testing.T) {
	_, srv := newTestServer(t) // 测试面板默认不监听 DNS
	cookie := setupAdmin(t, srv.URL)
	base := srv.URL + "/api/v1/dns"
	var cfg map[string]any
	jsonReq(t, http.MethodGet, base+"/config", "", cookie, &cfg)
	if cfg["strategy"] != "prefer_ipv4" || cfg["blockMode"] != "nxdomain" || cfg["cacheSize"] != float64(4096) ||
		cfg["antiPollution"] != "off" || len(cfg["customBlock"].([]any)) != 0 || cfg["fakeip"].(map[string]any)["inet4Range"] != "198.18.0.0/15" {
		t.Fatalf("defaults = %v", cfg)
	}
	var updated map[string]any
	resp := jsonReq(t, http.MethodPatch, base+"/config", `{"customBlock":["Tracker.test","*.ads.test","tracker.test"],"blockMode":"zero_ip",
		"fakeip":{"enabled":true,"inet4Range":"198.18.0.1/15","inet6Range":"fc00::/18","exclude":["*.lan","+.stun.*.*"]},"cacheSize":8192}`, cookie, &updated)
	if resp.StatusCode != http.StatusOK || updated["blockMode"] != "zero_ip" || len(updated["customBlock"].([]any)) != 2 ||
		updated["fakeip"].(map[string]any)["inet4Range"] != "198.18.0.0/15" || updated["strategy"] != "prefer_ipv4" {
		t.Fatalf("patch = %d %v", resp.StatusCode, updated)
	}
	if n := pendingCount(t, srv.URL, cookie); n != 1 {
		t.Fatalf("pending = %d", n)
	}
	for _, bad := range []string{
		`{"antiPollution":"verify_cn_ip"}`,
		`{"strategy":"fastest"}`,
		`{"evil":1}`,
		`{"cacheSize":null}`,
		`{"cacheSize":-1}`,
		`{"fakeip":{"enabled":true}}`,
		`{"fakeip":{"enabled":true,"inet4Range":"fc00::/18","inet6Range":"fc00::/18","exclude":[]}}`,
		`{"ecs":{"enabled":true,"subnet":"nope"}}`,
		`{"customAllow":["bad domain"]}`,
		`{}`,
	} {
		errorCode(t, request(t, http.MethodPatch, base+"/config", bad, cookie), http.StatusBadRequest, "VALIDATION_FAILED")
	}
	jsonReq(t, http.MethodGet, base+"/config", "", cookie, &cfg)
	if cfg["blockMode"] != "zero_ip" {
		t.Fatalf("失败的 PATCH 不应改动配置: %v", cfg)
	}
	// 前端未监听：stats 明确报错，缓存为空但形状完整
	errorCode(t, get(t, base+"/stats", cookie), http.StatusServiceUnavailable, "DNS_FRONT_UNAVAILABLE")
	var cache map[string]any
	jsonReq(t, http.MethodGet, base+"/cache?q=x", "", cookie, &cache)
	if cache["total"] != float64(0) || cache["entries"] == nil || len(cache["entries"].([]any)) != 0 {
		t.Fatalf("cache = %v", cache)
	}
	if r := jsonReq(t, http.MethodDelete, base+"/cache?domain=example.com", "", cookie, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("clear = %d", r.StatusCode)
	}
	errorCode(t, request(t, http.MethodDelete, base+"/cache?domain=bad%20domain", "", cookie), http.StatusBadRequest, "VALIDATION_FAILED")
}

// 过滤列表：刷新后立即生效（不需要应用配置），停用 / 删除也立即生效。
func TestDNSFilterRefreshTakesEffectImmediately(t *testing.T) {
	lists := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ag.txt":
			w.Write([]byte("! Title: test\n||ads.example^\n@@||ok.ads.example^\nexample.org##.banner\n"))
		case "/hosts":
			w.Write([]byte("0.0.0.0 tracker.example\n"))
		case "/html":
			w.Write([]byte("<html>not a list</html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(lists.Close)
	cfg := testConfig(t.TempDir())
	cfg.DNSListen = "127.0.0.1:0"
	a, srv := newServerWith(t, cfg, dependencies{fetch: fetchLoopback})
	cookie := setupAdmin(t, srv.URL)
	base := srv.URL + "/api/v1/dns/filters"
	front := a.dns.Addr()
	if front == "" {
		t.Fatal("DNS 前端没有监听")
	}

	var f map[string]any
	jsonReq(t, http.MethodPost, base, `{"name":"AG","url":"`+lists.URL+`/ag.txt","format":"adguard","enabled":true}`, cookie, &f)
	if f["entries"] != float64(0) || f["lastUpdated"] != nil {
		t.Fatalf("created = %v", f)
	}
	id := f["id"].(string)
	errorCode(t, request(t, http.MethodPost, base, `{"name":"AG2","url":"`+lists.URL+`/ag.txt","format":"hosts","enabled":true}`, cookie), http.StatusConflict, "CONFLICT")
	errorCode(t, request(t, http.MethodPost, base, `{"name":"x","url":"ftp://x/y","format":"hosts","enabled":true}`, cookie), http.StatusBadRequest, "VALIDATION_FAILED")

	// 刷新前不拦截（内核没运行，转发失败 SERVFAIL）
	if r := dnsQuery(t, front, "ads.example", dns.TypeA); r.Rcode != dns.RcodeServerFailure {
		t.Fatalf("before refresh rcode = %s", dns.RcodeToString[r.Rcode])
	}
	var refreshed map[string]any
	resp := jsonReq(t, http.MethodPost, base+"/"+id+"/refresh", "", cookie, &refreshed)
	if resp.StatusCode != http.StatusOK || refreshed["entries"] != float64(1) || refreshed["lastUpdated"] == nil {
		t.Fatalf("refresh = %d %v", resp.StatusCode, refreshed)
	}
	if n := pendingCount(t, srv.URL, cookie); n != 0 {
		t.Fatalf("过滤列表不应进草稿: %d", n)
	}
	if r := dnsQuery(t, front, "x.ads.example", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Fatalf("blocked rcode = %s", dns.RcodeToString[r.Rcode])
	}
	if r := dnsQuery(t, front, "ok.ads.example", dns.TypeA); r.Rcode == dns.RcodeNameError {
		t.Fatal("@@ 例外应放行")
	}
	// 停用立即生效
	jsonReq(t, http.MethodPatch, base+"/"+id, `{"enabled":false}`, cookie, &f)
	if f["entries"] != float64(1) {
		t.Fatalf("只停用不应清缓存: %v", f)
	}
	if r := dnsQuery(t, front, "ads.example", dns.TypeA); r.Rcode == dns.RcodeNameError {
		t.Fatal("停用后仍在拦截")
	}
	// 改地址清缓存；拉到 HTML 按失败处理且不覆盖
	jsonReq(t, http.MethodPatch, base+"/"+id, `{"url":"`+lists.URL+`/html","enabled":true}`, cookie, &f)
	if f["entries"] != float64(0) || f["lastUpdated"] != nil {
		t.Fatalf("url change = %v", f)
	}
	errorCode(t, request(t, http.MethodPost, base+"/"+id+"/refresh", "", cookie), http.StatusBadGateway, "REFRESH_FAILED")
	errorCode(t, request(t, http.MethodPatch, base+"/"+id, `{"entries":5}`, cookie), http.StatusBadRequest, "VALIDATION_FAILED")

	var hosts map[string]any
	jsonReq(t, http.MethodPost, base, `{"name":"hosts","url":"`+lists.URL+`/hosts","format":"hosts","enabled":true}`, cookie, &hosts)
	jsonReq(t, http.MethodPost, base+"/"+hosts["id"].(string)+"/refresh", "", cookie, &refreshed)
	if r := dnsQuery(t, front, "tracker.example", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Fatalf("hosts blocked rcode = %s", dns.RcodeToString[r.Rcode])
	}
	jsonReq(t, http.MethodDelete, base+"/"+hosts["id"].(string), "", cookie, nil)
	if r := dnsQuery(t, front, "tracker.example", dns.TypeA); r.Rcode == dns.RcodeNameError {
		t.Fatal("删除后仍在拦截")
	}
	// 统计来自真实计数
	var st map[string]any
	jsonReq(t, http.MethodGet, srv.URL+"/api/v1/dns/stats", "", cookie, &st)
	if st["queriesToday"].(float64) != 6 || st["blockedToday"].(float64) != 2 {
		t.Fatalf("stats = %v", st)
	}
	errorCode(t, request(t, http.MethodPost, base+"/"+hosts["id"].(string)+"/refresh", "", cookie), http.StatusNotFound, "NOT_FOUND")
}

func TestDNSFilterFetchIsolation(t *testing.T) {
	lists := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("||ads.example^\n"))
	}))
	defer lists.Close()
	create := func(srv *httptest.Server) (string, string) {
		t.Helper()
		cookie := setupAdmin(t, srv.URL)
		base := srv.URL + "/api/v1/dns/filters"
		var filter struct{ ID string }
		jsonReq(t, http.MethodPost, base, `{"name":"AG","url":"`+lists.URL+`/ag.txt","format":"adguard","enabled":true}`, cookie, &filter)
		return base + "/" + filter.ID + "/refresh", cookie
	}
	_, local := newServerWith(t, testConfig(t.TempDir()), dependencies{fetch: fetchLoopback})
	_, standard := newTestServer(t)
	localURL, localCookie := create(local)
	standardURL, standardCookie := create(standard)
	errorCode(t, request(t, http.MethodPost, standardURL, "", standardCookie), http.StatusBadRequest, "FETCH_BLOCKED")
	var refreshed struct{ Entries int }
	resp := jsonReq(t, http.MethodPost, localURL, "", localCookie, &refreshed)
	if resp.StatusCode != http.StatusOK || refreshed.Entries != 1 {
		t.Fatalf("测试面板刷新失败，状态码 %d，条目数 %d", resp.StatusCode, refreshed.Entries)
	}
}

// 记录和设置走草稿：应用前前端不认，应用后（config.applied）生效；生成的配置里 dns-in 指向 dns_inbound。
func TestDNSRecordsTakeEffectAfterApply(t *testing.T) {
	// 直接绑定 UDP，避免用临时 TCP 端口推断 UDP 可用性。
	inbound := startFakeDNS(t, "127.0.0.1:0", "203.0.113.99")
	opts := fakeKernelOptions(t)
	a, srv := newDNSPanel(t, Config{Singbox: opts, DNSInbound: inbound})
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, a)
	front := a.dns.Addr()

	jsonReq(t, http.MethodPost, srv.URL+"/api/v1/dns/records", `{"domain":"nas.lan","type":"A","value":"192.168.50.31","ttl":600,"enabled":true}`, cookie, nil)
	jsonReq(t, http.MethodPost, srv.URL+"/api/v1/dns/records", `{"domain":"*.home.lan","type":"A","value":"192.168.50.40","ttl":300,"enabled":true}`, cookie, nil)
	jsonReq(t, http.MethodPatch, srv.URL+"/api/v1/dns/config", `{"customBlock":["blocked.test"]}`, cookie, nil)
	if r := dnsQuery(t, front, "nas.lan", dns.TypeA); len(r.Answer) != 0 {
		t.Fatalf("应用前记录不应生效: %v", r.Answer)
	}
	applySeededConfig(t, srv, cookie)
	cleanupFakeKernel(t, a)

	deadline := time.Now().Add(5 * time.Second)
	for {
		r := dnsQuery(t, front, "nas.lan", dns.TypeA)
		if len(r.Answer) == 1 && r.Answer[0].(*dns.A).A.String() == "192.168.50.31" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("应用后记录未生效: %v", r)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if r := dnsQuery(t, front, "jellyfin.home.lan", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "192.168.50.40" {
		t.Fatalf("wildcard = %v", r.Answer)
	}
	if r := dnsQuery(t, front, "blocked.test", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Fatalf("customBlock = %s", dns.RcodeToString[r.Rcode])
	}
	// 生成的配置：dns-in 监听 dns_inbound
	var cur struct {
		JSON string `json:"json"`
	}
	jsonReq(t, http.MethodGet, srv.URL+"/api/v1/config/current", "", cookie, &cur)
	host, port, _ := net.SplitHostPort(inbound)
	if !strings.Contains(cur.JSON, `"tag": "dns-in"`) || !strings.Contains(cur.JSON, `"listen": "`+host+`"`) || !strings.Contains(cur.JSON, `"listen_port": `+port) {
		t.Fatalf("dns-in 未使用 dns_inbound %s", inbound)
	}
	// 未匹配本地记录的查询转发到 dns_inbound（替身内核不应答 DNS，由本地 UDP 服务代答）
	deadline = time.Now().Add(5 * time.Second)
	for {
		r := dnsQuery(t, front, "example.com", dns.TypeA)
		if len(r.Answer) == 1 && r.Answer[0].(*dns.A).A.String() == "203.0.113.99" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("转发到 dns-in 失败: %v", r)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func wsDialDNS(t *testing.T, base, cookie, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	if cookie != "" {
		header.Set("Cookie", session.CookieName+"="+cookie)
	}
	if origin != "" {
		header.Set("Origin", origin)
	}
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/ws/dns", header)
}

func TestWebSocketDNSLogs(t *testing.T) {
	a, srv := newDNSPanel(t, Config{})
	cookie := setupAdmin(t, srv.URL)
	front := a.dns.Addr()

	if conn, resp, err := wsDialDNS(t, srv.URL, "", testOrigin); err == nil {
		conn.Close()
		t.Fatal("dial without cookie succeeded")
	} else if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no cookie: %v %v", resp, err)
	}
	if conn, resp, err := wsDialDNS(t, srv.URL, cookie, "http://evil.example"); err == nil {
		conn.Close()
		t.Fatal("dial with bad origin succeeded")
	} else if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin: %v %v", resp, err)
	}
	// 用户通常先在容器里发起查询，再打开面板。已写入的查询也必须能回放。
	_, logged := a.dns.Since(0)
	dnsQuery(t, front, "before-open.example", dns.TypeA)
	select {
	case <-logged:
	case <-time.After(5 * time.Second):
		t.Fatal("打开日志页前的查询未写入")
	}
	conn, _, err := wsDialDNS(t, srv.URL, cookie, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var batch []map[string]any
	if err := conn.ReadJSON(&batch); err != nil || len(batch) != 1 || batch[0]["domain"] != "before-open.example" {
		t.Fatalf("未收到打开日志页之前的查询：%v，%v", batch, err)
	}
	dnsQuery(t, front, "pushed.example", dns.TypeAAAA)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.ReadJSON(&batch); err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(batch) == 0 {
		t.Fatal("empty batch")
	}
	e := batch[len(batch)-1]
	for _, k := range []string{"id", "time", "clientIp", "client", "domain", "qtype", "upstream", "durationMs", "answer", "status"} {
		if _, ok := e[k]; !ok {
			t.Fatalf("log entry missing %s: %v", k, e)
		}
	}
	if e["domain"] != "pushed.example" || e["qtype"] != "AAAA" || e["clientIp"] != "127.0.0.1" || e["client"] != nil || e["status"] != "error" {
		t.Fatalf("entry = %v", e)
	}

	// 会话失效后下一次推送前关闭连接（1008）
	jsonReq(t, http.MethodPost, srv.URL+"/api/v1/auth/logout", `{}`, cookie, nil)
	dnsQuery(t, front, "after-logout.example", dns.TypeA)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
			t.Fatalf("close = %v, want 1008", err)
		}
		break
	}
}
