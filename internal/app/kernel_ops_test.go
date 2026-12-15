package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 内核联动的 M2 路由集成测试：节点测速、策略组选择/测速、出口检测、快照、内核重启与 geo 刷新。
// 全部用替身内核（TestSingboxHelperProcess）：测速固定 42ms，tag 含 "down"/"missing" 视为超时，
// selector 切换校验成员在 outbounds 里，rule-set decompile 认 "SRS" 开头的伪二进制。

func applySeededConfig(t *testing.T, srv *httptest.Server, cookie string) {
	t.Helper()
	resp := post(t, srv.URL+"/api/v1/config/apply", `{}`, cookie)
	var res struct {
		OK bool `json:"ok"`
	}
	decode(t, resp, &res)
	if !res.OK {
		t.Fatalf("apply failed (status %d)", resp.StatusCode)
	}
}

func TestNodesDelayWithKernel(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)
	// 一个停用节点和一个“总是超时”的节点
	seedSQL(t, p,
		`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, created_at, updated_at)
		 VALUES ('n2', 2, 'down-01', 'shadowsocks', 'down.example.com', 443, '', '{"method":"aes-256-gcm","password":"s"}', 1, 1, 1)`,
		`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, created_at, updated_at)
		 VALUES ('n3', 3, '停用节点', 'shadowsocks', 'x.example.com', 443, '', '{"method":"aes-256-gcm","password":"s"}', 0, 1, 1)`,
		"UPDATE nodes SET latency_ms=77,tested_at=123 WHERE id='n3'",
		`UPDATE proxy_groups SET members = '["香港 01","down-01"]' WHERE id = 'g1'`,
		`UPDATE draft_state SET revision = revision + 2 WHERE id = 1`,
	)
	applySeededConfig(t, srv, cookie)

	resp := post(t, srv.URL+"/api/v1/nodes/delay", `{"ids":["n1","n2","n3"]}`, cookie)
	var results []struct {
		ID      string `json:"id"`
		Skipped bool
		Latency *int64 `json:"latency"`
	}
	decode(t, resp, &results)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delay status = %d", resp.StatusCode)
	}
	if len(results) != 3 {
		t.Fatalf("results = %v", results)
	}
	byID := map[string]*int64{}
	for _, r := range results {
		if r.Skipped != (r.ID == "n3") {
			t.Fatal("停用标志错误")
		}
		byID[r.ID] = r.Latency
	}
	if byID["n1"] == nil || *byID["n1"] != 42 {
		t.Fatalf("n1 latency = %v, want 42", byID["n1"])
	}
	if byID["n2"] != nil {
		t.Fatalf("n2 latency = %v, want null（超时）", *byID["n2"])
	}
	if byID["n3"] != nil {
		t.Fatalf("n3 latency = %v, want null（停用）", *byID["n3"])
	}
	// 测速结果写回节点表
	var latency, testedAt int64
	db := p.db.DB()
	if err := db.QueryRowContext(t.Context(), `SELECT latency_ms, tested_at FROM nodes WHERE id = 'n1'`).Scan(&latency, &testedAt); err != nil {
		t.Fatal(err)
	}
	if latency != 42 || testedAt == 0 {
		t.Fatalf("n1 row latency=%d testedAt=%d", latency, testedAt)
	}
	if err := db.QueryRow("SELECT latency_ms,tested_at FROM nodes WHERE id='n3'").Scan(&latency, &testedAt); err != nil || latency != 77 || testedAt != 123 {
		t.Fatal("停用节点样本被改写")
	}
	// 不存在的 ID 404，空列表 400
	resp = post(t, srv.URL+"/api/v1/nodes/delay", `{"ids":["nope"]}`, cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")
	resp = post(t, srv.URL+"/api/v1/nodes/delay", `{"ids":[]}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	// 测速不写草稿
	var drafts int64
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM draft_changes`).Scan(&drafts); err != nil {
		t.Fatal(err)
	}
	if drafts != 0 {
		t.Fatalf("delay wrote draft changes: %d", drafts)
	}
	cleanupFakeKernel(t, p)
}

func TestGroupsSelectAndDelay(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)
	seedSQL(t, p,
		`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, created_at, updated_at)
		 VALUES ('n2', 2, '日本 01', 'shadowsocks', 'jp.example.com', 443, '', '{"method":"aes-256-gcm","password":"s"}', 1, 1, 1)`,
		`INSERT INTO proxy_groups (id, position, tag, type, members, filter, test_url, interval_sec, tolerance_ms, created_at, updated_at)
		 VALUES ('g2', 2, '自动选择', 'urltest', '["香港 01","日本 01"]', '', 'https://www.gstatic.com/generate_204', 300, 50, 1, 1)`,
		`UPDATE proxy_groups SET members = '["香港 01","日本 01"]' WHERE id = 'g1'`,
		`UPDATE draft_state SET revision = revision + 2 WHERE id = 1`,
	)
	applySeededConfig(t, srv, cookie)

	// 合法成员：内核切换成功并落库 selected
	resp := request(t, http.MethodPut, srv.URL+"/api/v1/groups/g1/selected", `{"member":"日本 01"}`, cookie)
	var g map[string]any
	decode(t, resp, &g)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("select status = %d", resp.StatusCode)
	}
	if g["selected"] != "日本 01" {
		t.Fatalf("selected = %v", g["selected"])
	}
	var selected string
	db := p.db.DB()
	if err := db.QueryRowContext(t.Context(), `SELECT selected FROM proxy_groups WHERE id = 'g1'`).Scan(&selected); err != nil {
		t.Fatal(err)
	}
	if selected != "日本 01" {
		t.Fatalf("db selected = %q", selected)
	}
	// 不在组里的成员 400
	resp = request(t, http.MethodPut, srv.URL+"/api/v1/groups/g1/selected", `{"member":"missing-node"}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	// urltest 不能手动选择
	resp = request(t, http.MethodPut, srv.URL+"/api/v1/groups/g2/selected", `{"member":"香港 01"}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")
	// 全局测速不展开组成员。
	resp = post(t, srv.URL+"/api/v1/groups/g2/delay?mode=outbound&timeoutMs=3000", "{}", cookie)
	var outbound []struct {
		ID      string
		Latency int64
	}
	decode(t, resp, &outbound)
	if resp.StatusCode != 200 || len(outbound) != 1 || outbound[0].ID != "g2" || outbound[0].Latency != 42 {
		t.Fatalf("组出站测速结果异常 %v", outbound)
	}
	errorCode(t, post(t, srv.URL+"/api/v1/nodes/delay?target=unknown", `{"ids":["n1"]}`, cookie), 400, "VALIDATION_FAILED")
	errorCode(t, post(t, srv.URL+"/api/v1/groups/g2/delay?timeoutMs=0", "{}", cookie), 400, "VALIDATION_FAILED")
	// 组内测速：两个节点成员都有结果，写回节点表
	resp = post(t, srv.URL+"/api/v1/groups/g2/delay", `{}`, cookie)
	var results []struct {
		ID      string `json:"id"`
		Latency *int64 `json:"latency"`
	}
	decode(t, resp, &results)
	if resp.StatusCode != http.StatusOK || len(results) != 2 {
		t.Fatalf("group delay: status %d results %v", resp.StatusCode, results)
	}
	var latency int64
	if err := db.QueryRowContext(t.Context(), `SELECT latency_ms FROM nodes WHERE id = 'n2'`).Scan(&latency); err != nil {
		t.Fatal(err)
	}
	if latency != 42 {
		t.Fatalf("n2 latency = %d", latency)
	}
	cleanupFakeKernel(t, p)
}

func TestEgressIP(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 模拟 api.ip.sb：Go 默认 UA 一律 403
		if strings.HasPrefix(r.UserAgent(), "Go-http-client") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ip":"203.0.113.7","country":"中国","country_code":"cn","region":"上海"}`))
	}))
	defer echo.Close()

	p, srv := newFakeKernelServer(t)
	// 替换 EchoAPI 指向测试服务（内核 Options 在装配前已注入；这里直接改共享实例）
	p.kernel.EchoAPIs = []string{echo.URL}
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)
	applySeededConfig(t, srv, cookie)

	resp := get(t, srv.URL+"/api/v1/egress-ip", cookie)
	var out struct {
		Direct struct {
			IP          string `json:"ip"`
			Country     string `json:"country"`
			CountryCode string `json:"countryCode"`
		} `json:"direct"`
		Proxy *struct {
			IP string `json:"ip"`
		} `json:"proxy"`
	}
	decode(t, resp, &out)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("egress status = %d", resp.StatusCode)
	}
	if out.Direct.IP != "203.0.113.7" || out.Direct.Country != "中国" || out.Direct.CountryCode != "CN" {
		t.Fatalf("direct = %+v", out.Direct)
	}
	// 替身内核不提供真实的 mixed 入站代理服务，代理侧查询失败 → proxy 为 null（合同允许）
	if out.Proxy != nil {
		t.Fatalf("proxy = %+v, want null（替身内核没有代理服务）", out.Proxy)
	}
	// 两侧都失败（echo 服务挂了、代理侧也查不到）才是 502，不填假数据
	echo.Close()
	resp = get(t, srv.URL+"/api/v1/egress-ip", cookie)
	errorCode(t, resp, http.StatusBadGateway, "EGRESS_FAILED")
	cleanupFakeKernel(t, p)
}

func TestSnapshotsFlow(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)
	applySeededConfig(t, srv, cookie)

	// 手动快照
	resp := post(t, srv.URL+"/api/v1/snapshots", `{"reason":"改前备份"}`, cookie)
	var snap map[string]any
	decode(t, resp, &snap)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create snapshot status = %d", resp.StatusCode)
	}
	snapID, _ := snap["id"].(string)
	if snapID == "" || snap["auto"] != false || snap["reason"] != "改前备份" {
		t.Fatalf("snapshot = %v", snap)
	}
	// 列表：新的在前，包含 apply 自动产生的快照
	resp = get(t, srv.URL+"/api/v1/snapshots", cookie)
	var list []map[string]any
	decode(t, resp, &list)
	if len(list) != 2 || list[0]["id"] != snapID || list[1]["auto"] != true {
		t.Fatalf("list = %v", list)
	}
	// diff：before 是快照，after 是当前生效配置
	resp = get(t, srv.URL+"/api/v1/snapshots/"+snapID+"/diff", cookie)
	var diff struct {
		Before string `json:"before"`
		After  string `json:"after"`
	}
	decode(t, resp, &diff)
	if diff.Before == "" || diff.After == "" || !strings.Contains(diff.Before, "香港 01") {
		t.Fatalf("diff = %+v", diff)
	}
	// 基线修订（apply 自动快照）不允许删除
	baseID, _ := list[1]["id"].(string)
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/snapshots/"+baseID, "", cookie)
	errorCode(t, resp, http.StatusConflict, "CONFLICT")
	// 手动快照可以删
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/snapshots/"+snapID, "", cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete snapshot status = %d", resp.StatusCode)
	}
	resp = get(t, srv.URL+"/api/v1/snapshots/"+snapID+"/diff", cookie)
	errorCode(t, resp, http.StatusNotFound, "NOT_FOUND")

	// 恢复：删掉节点后恢复快照，节点回来且配置重新应用
	resp = post(t, srv.URL+"/api/v1/snapshots", `{"reason":"恢复点"}`, cookie)
	decode(t, resp, &snap)
	restoreID, _ := snap["id"].(string)
	if _, err := p.db.DB().ExecContext(t.Context(), `DELETE FROM nodes`); err != nil {
		t.Fatal(err)
	}
	resp = post(t, srv.URL+"/api/v1/snapshots/"+restoreID+"/restore", `{}`, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore status = %d", resp.StatusCode)
	}
	var count int64
	if err := p.db.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM nodes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("nodes after restore = %d, want 1", count)
	}
	var status string
	if err := p.db.DB().QueryRowContext(t.Context(), `SELECT status FROM apply_jobs ORDER BY id DESC LIMIT 1`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" {
		t.Fatalf("restore job = %s", status)
	}
	cleanupFakeKernel(t, p)
}

func TestCoreRestartAndGeoUpdate(t *testing.T) {
	p, srv := newFakeKernelServerWith(t, dependencies{fetch: fetchLoopback})
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)

	// 未应用过配置：重启如实失败
	resp := post(t, srv.URL+"/api/v1/core/restart", `{}`, cookie)
	errorCode(t, resp, http.StatusBadGateway, "RESTART_FAILED")

	applySeededConfig(t, srv, cookie)
	firstPid := 0
	if pid := readIntColumn(t, p, `SELECT 1`); pid != 1 { // 数据库可用性自检
		t.Fatal("db check")
	}
	_ = firstPid

	// GET /core 带 singbox 状态
	resp = get(t, srv.URL+"/api/v1/core", cookie)
	var core struct {
		Singbox *struct {
			Running bool   `json:"running"`
			Version string `json:"version"`
			Pid     int    `json:"pid"`
			Geo     []any  `json:"geo"`
		} `json:"singbox"`
	}
	decode(t, resp, &core)
	if core.Singbox == nil || !core.Singbox.Running || core.Singbox.Version != "9.9.9-test" || core.Singbox.Pid == 0 {
		t.Fatalf("singbox = %+v", core.Singbox)
	}

	// 重启成功
	resp = post(t, srv.URL+"/api/v1/core/restart", `{}`, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restart status = %d", resp.StatusCode)
	}

	// 事件记录：前端把 backend.history 和 singbox.history 合并展示，同一事件只能出现一次
	resp = get(t, srv.URL+"/api/v1/core", cookie)
	var hist struct {
		Backend struct {
			History []struct{ Event string } `json:"history"`
		} `json:"backend"`
		Singbox struct {
			History []struct{ Event string } `json:"history"`
		} `json:"singbox"`
	}
	decode(t, resp, &hist)
	restarts := 0
	for _, h := range append(hist.Backend.History, hist.Singbox.History...) {
		if h.Event == "内核已重启" {
			restarts++
		}
	}
	if restarts != 1 || hist.Singbox.History == nil {
		t.Fatalf("合并后「内核已重启」出现 %d 次（singbox.history=%v）", restarts, hist.Singbox.History)
	}

	// geo-update：内置 geoip 规则集走 binary 刷新（替身 decompile 出 7 条）
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("SRS-binary-payload"))
	}))
	defer upstream.Close()
	seedSQL(t, p,
		fmt.Sprintf(`INSERT INTO rulesets (id, tag, url, format, update_interval_hours, detour, builtin, entries, created_at, updated_at)
		 VALUES ('rs-geo', 'geoip-cn', '%s/geoip-cn.srs', 'binary', 24, '', 1, 0, 1, 1)`, upstream.URL),
	)
	resp = post(t, srv.URL+"/api/v1/core/geo-update", `{}`, cookie)
	decode(t, resp, &core)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("geo-update status = %d", resp.StatusCode)
	}
	if core.Singbox == nil || len(core.Singbox.Geo) != 1 {
		t.Fatalf("geo = %+v", core.Singbox)
	}
	var entries int
	if err := p.db.DB().QueryRowContext(t.Context(), `SELECT entries FROM rulesets WHERE id = 'rs-geo'`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if entries != 7 {
		t.Fatalf("geoip-cn entries = %d, want 7", entries)
	}
	cleanupFakeKernel(t, p)
}

func TestRulesetBinaryAndDetourRefresh(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("SRS-binary-payload"))
	}))
	defer upstream.Close()

	_, srv := newFakeKernelServerWith(t, dependencies{fetch: fetchLoopback})
	cookie := setupAdmin(t, srv.URL)

	// 二进制规则集：内核 decompile 校验通过，entries = 7，validation = kernel
	resp, created := postRuleset(t, srv.URL, cookie, fmt.Sprintf(
		`{"tag":"geoip-cn","url":"%s/geoip-cn.srs","format":"binary","updateIntervalHours":24,"detour":""}`, upstream.URL))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create binary ruleset: %d", resp.StatusCode)
	}
	resp = post(t, srv.URL+"/api/v1/rulesets/"+created["id"].(string)+"/refresh", `{}`, cookie)
	var refreshed map[string]any
	decode(t, resp, &refreshed)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("binary refresh status = %d", resp.StatusCode)
	}
	if refreshed["validation"] != "kernel" {
		t.Fatalf("validation = %v", refreshed["validation"])
	}
	if refreshed["entries"].(float64) != 7 {
		t.Fatalf("entries = %v", refreshed["entries"])
	}
	// 非法内容：内核校验失败，不留缓存
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not-a-ruleset"))
	}))
	defer bad.Close()
	resp, badCreated := postRuleset(t, srv.URL, cookie, fmt.Sprintf(
		`{"tag":"broken","url":"%s/x.srs","format":"binary","updateIntervalHours":24,"detour":""}`, bad.URL))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create broken: %d", resp.StatusCode)
	}
	resp = post(t, srv.URL+"/api/v1/rulesets/"+badCreated["id"].(string)+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusBadGateway, "REFRESH_FAILED")

	// 代理出站但内核未运行：409，不是假成功
	resp, detourCreated := postRuleset(t, srv.URL, cookie, fmt.Sprintf(
		`{"tag":"detoured","url":"%s/y.srs","format":"binary","updateIntervalHours":24,"detour":"节点选择"}`, upstream.URL))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create detoured: %d", resp.StatusCode)
	}
	resp = post(t, srv.URL+"/api/v1/rulesets/"+detourCreated["id"].(string)+"/refresh", `{}`, cookie)
	errorCode(t, resp, http.StatusConflict, "KERNEL_NOT_RUNNING")
}

func readIntColumn(t *testing.T, p *App, q string) int64 {
	t.Helper()
	var v int64
	if err := p.db.DB().QueryRowContext(t.Context(), q).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
