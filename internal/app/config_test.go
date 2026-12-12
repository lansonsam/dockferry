package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dockferry.local/core/internal/platform/singbox"
)

// TestSingboxHelperProcess 是集成测试里的 sing-box 替身进程（模式同
// internal/platform/singbox 的 TestHelperProcess）：由环境变量激活，
// check 看配置里有没有 "__check_fail__"，run 解析配置里的 clash_api 地址
// 自己应答 /version 并常驻。
func TestSingboxHelperProcess(t *testing.T) {
	if os.Getenv("DOCKFERRY_FAKE_SINGBOX") != "1" {
		return
	}
	args := os.Args
	cmd := ""
	var rest []string
	for i, a := range args {
		if a == "check" || a == "run" || a == "version" || a == "rule-set" {
			cmd = a
			rest = args[i+1:]
			break
		}
	}
	if cmd == "" {
		os.Exit(2)
	}
	cfgPath := ""
	for i, a := range rest {
		if a == "-c" && i+1 < len(rest) {
			cfgPath = rest[i+1]
		}
	}
	readCfg := func() string {
		data, _ := os.ReadFile(cfgPath)
		return string(data)
	}
	switch cmd {
	case "version":
		fmt.Println("sing-box version 9.9.9-test")
	case "check":
		if strings.Contains(readCfg(), "__check_fail__") {
			fmt.Fprintln(os.Stderr, "FATAL parse config: invalid")
			os.Exit(1)
		}
		fmt.Println("check ok")
	case "rule-set":
		// 替身 rule-set decompile：内容以 "SRS" 开头视为合法二进制规则集，
		// 反编译出 7 条规则；否则非零退出（模拟格式损坏）。
		inPath, outPath := "", ""
		for i, a := range rest {
			if a == "decompile" && i+1 < len(rest) {
				inPath = rest[i+1]
			}
			if a == "-o" && i+1 < len(rest) {
				outPath = rest[i+1]
			}
		}
		content, _ := os.ReadFile(inPath)
		if !strings.HasPrefix(string(content), "SRS") {
			fmt.Fprintln(os.Stderr, "FATAL decode rule-set: invalid magic")
			os.Exit(1)
		}
		// v1 平铺形状：rule 的每个字段一个列表，条目总数 7（3+2+2）
		doc := `{"version":3,"rules":[{"domain":["a","b","c"],"domain_suffix":["d","e"],"ip_cidr":["1","2"]}]}`
		if err := os.WriteFile(outPath, []byte(doc), 0600); err != nil {
			os.Exit(1)
		}
		fmt.Println("decompile ok")
	case "run":
		content := readCfg()
		if strings.Contains(content, "__crash__") {
			os.Exit(1)
		}
		var cfg struct {
			Experimental struct {
				ClashAPI struct {
					Addr string `json:"external_controller"`
				} `json:"clash_api"`
			} `json:"experimental"`
			Outbounds []struct {
				Tag       string   `json:"tag"`
				Type      string   `json:"type"`
				Outbounds []string `json:"outbounds"`
			} `json:"outbounds"`
		}
		if json.Unmarshal([]byte(content), &cfg) == nil && cfg.Experimental.ClashAPI.Addr != "" {
			ln, err := net.Listen("tcp", cfg.Experimental.ClashAPI.Addr)
			if err != nil {
				os.Exit(1)
			}
			go func() {
				// 替身的 Clash API：/version 供就绪探测；/proxies/{tag}/delay 模拟测速
				// （tag 含 "down" 视为超时 → 非 200；其余返回 42ms）；
				// PUT /proxies/{group} 校验成员在 selector 的 outbounds 里，不在就 400。
				born := time.Now()
				_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/version" {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`{"version":"fake"}`))
						return
					}
					// 监控（M5）：/connections 返回一条字节数随时间增长的连接，DELETE 一律 204；
					// /traffic 每 100ms 推一行，直到客户端断开。
					if r.URL.Path == "/connections" && r.Method == http.MethodGet {
						n := time.Since(born).Milliseconds() + 1
						fmt.Fprintf(w, `{"uploadTotal":%d,"downloadTotal":%d,"connections":[{"id":"c1","metadata":{"network":"tcp","type":"mixed/mixed-in","sourceIP":"172.30.0.9","sourcePort":"40000","destinationIP":"","destinationPort":"443","host":"example.com"},"upload":%d,"download":%d,"start":%q,"chains":["香港 01","节点选择"],"rule":"final","rulePayload":""}]}`,
							n, n*10, n, n*10, born.Format(time.RFC3339Nano))
						return
					}
					if strings.HasPrefix(r.URL.Path, "/connections") && r.Method == http.MethodDelete {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					if r.URL.Path == "/traffic" {
						for {
							if _, err := fmt.Fprintln(w, `{"up":7,"down":70}`); err != nil {
								return
							}
							w.(http.Flusher).Flush()
							select {
							case <-r.Context().Done():
								return
							case <-time.After(100 * time.Millisecond):
							}
						}
					}
					rest := strings.TrimPrefix(r.URL.Path, "/proxies/")
					if rest != r.URL.Path {
						parts := strings.SplitN(rest, "/", 2)
						tag, _ := url.PathUnescape(parts[0])
						if len(parts) == 2 && parts[1] == "delay" {
							if strings.Contains(tag, "down") || strings.Contains(tag, "missing") {
								w.WriteHeader(http.StatusBadGateway)
								return
							}
							// 与真实内核一致：delay 是出站级探测，selector/urltest 也能测。
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"delay":42}`))
							return
						}
						if r.Method == http.MethodPut {
							var body struct {
								Name string `json:"name"`
							}
							data, _ := io.ReadAll(r.Body)
							_ = json.Unmarshal(data, &body)
							for _, ob := range cfg.Outbounds {
								if ob.Tag == tag && ob.Type == "selector" {
									for _, member := range ob.Outbounds {
										if member == body.Name {
											w.WriteHeader(http.StatusNoContent)
											return
										}
									}
								}
							}
							w.WriteHeader(http.StatusBadRequest)
							return
						}
					}
					w.WriteHeader(http.StatusNotFound)
				}))
			}()
		}
		for {
			time.Sleep(time.Hour)
		}
	}
	os.Exit(0)
}

// fakeKernelOptions 返回指向替身进程的内核参数：经 Config 注入，
// 和生产路径一样不经过 internal/app 读环境变量。DOCKFERRY_FAKE_SINGBOX 只用来激活替身进程。
func fakeKernelOptions(t *testing.T) singbox.Options {
	t.Helper()
	if os.Getenv("DOCKFERRY_FAKE_SINGBOX") == "1" {
		t.Skip("替身进程内部")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKFERRY_FAKE_SINGBOX", "1") // 子进程继承，激活 TestSingboxHelperProcess
	return singbox.Options{
		Binary:   exe,
		ClashAPI: freeLoopback(t),
		Args:     []string{"-test.run=^TestSingboxHelperProcess$", "--"},
	}
}

// newFakeKernelPanel 在 dir 上创建一个内核指向替身进程的面板。
func newFakeKernelPanel(t *testing.T, dir string, opts singbox.Options) *App {
	t.Helper()
	cfg := testConfig(dir)
	cfg.Singbox = opts
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

func newFakeKernelServer(t *testing.T) (*App, *httptest.Server) {
	t.Helper()
	return newFakeKernelServerWith(t, dependencies{})
}

func newFakeKernelServerWith(t *testing.T, deps dependencies) (*App, *httptest.Server) {
	t.Helper()
	cfg := testConfig(t.TempDir())
	cfg.Singbox = fakeKernelOptions(t)
	return newServerWith(t, cfg, deps)
}

func freeLoopback(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func insertNode(t *testing.T, base, cookie string) {
	t.Helper()
	body := `{
		"protocol": "shadowsocks", "name": "香港 01", "server": "hk.example.com", "port": 443, "region": "",
		"method": "aes-256-gcm", "password": "integration-secret", "plugin": ""
	}`
	resp := request(t, http.MethodPost, base+"/api/v1/nodes", body, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create node: %d", resp.StatusCode)
	}
}

// seedSQL 直接向资源表插入测试数据（groups/rules 等模块由其他代理并行开发，
// 集成测试不依赖它们的接口，只依赖 schema.go 固定的表结构）。
func seedSQL(t *testing.T, p *App, stmts ...string) {
	t.Helper()
	db := p.db.DB()
	if db == nil {
		t.Fatal("no database")
	}
	for _, q := range stmts {
		if _, err := db.ExecContext(t.Context(), db.Rebind(q)); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
}

func seedNodeAndGroup(t *testing.T, p *App) {
	t.Helper()
	seedSQL(t, p,
		`INSERT INTO nodes (id, position, name, protocol, server, port, region, options, enabled, created_at, updated_at)
		 VALUES ('n1', 1, '香港 01', 'shadowsocks', 'hk.example.com', 443, '', '{"method":"aes-256-gcm","password":"s"}', 1, 1, 1)`,
		`INSERT INTO proxy_groups (id, position, tag, type, members, filter, test_url, interval_sec, tolerance_ms, created_at, updated_at)
		 VALUES ('g1', 1, '节点选择', 'selector', '["香港 01"]', '', 'https://www.gstatic.com/generate_204', 300, 50, 1, 1)`,
		`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES ('node', 'n1', 'create', '新增节点「香港 01」', 1)`,
		`UPDATE draft_state SET revision = 1 WHERE id = 1`,
	)
}

// TestConfigApplyEndToEnd 用替身内核跑完整流水线：种子数据 → apply → 修订/草稿/任务状态核对。
func TestConfigApplyEndToEnd(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)

	resp := post(t, srv.URL+"/api/v1/config/apply", `{}`, cookie)
	var res struct {
		OK         bool    `json:"ok"`
		SnapshotID *string `json:"snapshotId"`
		Check      struct {
			OK     bool   `json:"ok"`
			Output string `json:"output"`
		} `json:"check"`
		DurationMs int64 `json:"durationMs"`
	}
	decode(t, resp, &res)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply status = %d", resp.StatusCode)
	}
	if !res.OK {
		t.Fatalf("apply failed: %s", res.Check.Output)
	}
	if res.SnapshotID == nil || *res.SnapshotID == "" {
		t.Fatal("no snapshotId")
	}
	if !res.Check.OK {
		t.Fatalf("check not ok: %v", res.Check)
	}

	// current 返回已应用的配置
	resp = get(t, srv.URL+"/api/v1/config/current", cookie)
	var cur struct {
		JSON        string `json:"json"`
		GeneratedAt string `json:"generatedAt"`
		Check       struct {
			OK bool `json:"ok"`
		} `json:"check"`
	}
	decode(t, resp, &cur)
	if cur.JSON == "" {
		t.Fatal("current empty after apply")
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(cur.JSON), &cfg); err != nil {
		t.Fatalf("current not valid JSON: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, cur.GeneratedAt); err != nil {
		t.Fatalf("generatedAt = %q", cur.GeneratedAt)
	}
	// 配置里有我们的节点出站和 clash api 地址
	text := cur.JSON
	if !strings.Contains(text, "香港 01") || !strings.Contains(text, "clash_api") {
		t.Fatalf("current config missing node or clash_api")
	}

	// pending 清空（草稿已应用）
	resp = get(t, srv.URL+"/api/v1/config/pending", cookie)
	var pending struct {
		Changes []any  `json:"changes"`
		Before  string `json:"before"`
		After   string `json:"after"`
	}
	decode(t, resp, &pending)
	if len(pending.Changes) != 0 {
		t.Fatalf("changes after apply = %v", pending.Changes)
	}
	if pending.Before == "" || pending.After == "" {
		t.Fatal("before/after empty after successful apply")
	}

	// apply_jobs 状态
	db := p.db.DB()
	var status string
	if err := db.QueryRowContext(t.Context(), `SELECT status FROM apply_jobs ORDER BY id DESC LIMIT 1`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "succeeded" {
		t.Fatalf("job = %s", status)
	}
	// 内核真的被拉起来了（数据目录下有配置文件和 pid 文件）
	if _, err := os.Stat(p.dataDir + string(os.PathSeparator) + "singbox" + string(os.PathSeparator) + "config.json"); err != nil {
		t.Fatalf("active config missing: %v", err)
	}
	cleanupFakeKernel(t, p)
}

// cleanupFakeKernel 按 pid 文件结束替身内核进程。面板退出不回收内核（守护性质），
// 但测试不能留孤儿进程——它们会一直睡到一小时后被系统清理。
func cleanupFakeKernel(t *testing.T, p *App) {
	t.Helper()
	pidFile := filepath.Join(p.dataDir, "singbox", "sing-box.pid")
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	var pid int
	if _, err := fmt.Sscan(strings.TrimSpace(string(data)), &pid); err != nil || pid <= 0 {
		return
	}
	t.Cleanup(func() {
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
	})
}

// TestConfigApplyCheckFailureE2E 在校验失败时草稿保留、没有修订产生。
func TestConfigApplyCheckFailureE2E(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)
	// override 注入非法标记，让替身内核的 check 失败
	resp := request(t, http.MethodPut, srv.URL+"/api/v1/config/override",
		`{"enabled": true, "json": "{\"__check_fail__\": true}"}`, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put override: %d", resp.StatusCode)
	}

	resp = post(t, srv.URL+"/api/v1/config/apply", `{}`, cookie)
	var res struct {
		OK    bool `json:"ok"`
		Check struct {
			Output string `json:"output"`
		} `json:"check"`
	}
	decode(t, resp, &res)
	if res.OK {
		t.Fatal("apply succeeded with failing check")
	}
	if !strings.Contains(res.Check.Output, "invalid") {
		t.Fatalf("output = %q", res.Check.Output)
	}
	// 草稿保留（至少有种子的 1 条 + override 的 1 条）
	var changes int
	db := p.db.DB()
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM draft_changes`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if changes < 2 {
		t.Fatalf("draft changes = %d, want >= 2", changes)
	}
	var revs int
	db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM config_revisions`).Scan(&revs)
	if revs != 0 {
		t.Fatalf("revisions = %d", revs)
	}
}

// TestConfigDiscardE2E 验证丢弃草稿后资源表恢复基线。
func TestConfigDiscardE2E(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	seedNodeAndGroup(t, p)

	// 应用基线
	resp := post(t, srv.URL+"/api/v1/config/apply", `{}`, cookie)
	var res struct {
		OK bool `json:"ok"`
	}
	decode(t, resp, &res)
	if !res.OK {
		t.Fatal("baseline apply failed")
	}
	cleanupFakeKernel(t, p)
	// 删除节点 + 记一条草稿（模拟用户改动）
	seedSQL(t, p,
		`DELETE FROM nodes`,
		`INSERT INTO draft_changes (resource, resource_id, action, summary, at) VALUES ('node', 'n1', 'delete', '删除节点「香港 01」', 2)`,
	)
	// 丢弃
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/config/pending", "", cookie)
	var ok map[string]bool
	decode(t, resp, &ok)
	if resp.StatusCode != http.StatusOK || !ok["ok"] {
		t.Fatalf("discard: %d", resp.StatusCode)
	}
	// 节点恢复
	var count int
	p.db.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM nodes`).Scan(&count)
	if count != 1 {
		t.Fatalf("nodes after discard = %d", count)
	}
}

// TestConfigRecoveryE2E 模拟重启：中断的任务被核对收尾。
func TestConfigRecoveryE2E(t *testing.T) {
	opts := fakeKernelOptions(t)
	dir := t.TempDir()
	p1 := newFakeKernelPanel(t, dir, opts)
	srv1 := httptest.NewServer(p1.Handler())
	defer srv1.Close()
	setupAdmin(t, srv1.URL)
	seedNodeAndGroup(t, p1)

	// 手工插入一个中断任务（模拟进程在 checking 阶段死掉）
	seedSQL(t, p1, `INSERT INTO apply_jobs (status, draft_revision, started_at) VALUES ('checking', 1, 1)`)
	p1.Close()

	// “重启”面板：同一数据目录（会话在内存里，需要重新登录）
	p2 := newFakeKernelPanel(t, dir, opts)
	srv2 := httptest.NewServer(p2.Handler())
	defer srv2.Close()
	resp, cookie2 := login(t, srv2.URL, "first-password")
	resp.Body.Close()
	if cookie2 == "" {
		t.Fatal("re-login after restart failed")
	}
	// 触发核对：任何 config 请求
	resp = get(t, srv2.URL+"/api/v1/config/pending", cookie2)
	resp.Body.Close()

	var status string
	var finished any
	db := p2.db.DB()
	if err := db.QueryRowContext(t.Context(), `SELECT status, finished_at FROM apply_jobs`).Scan(&status, &finished); err != nil {
		t.Fatal(err)
	}
	if status != "degraded" && status != "failed" {
		t.Fatalf("unfinished job not reconciled: %s", status)
	}
	if finished == nil {
		t.Fatal("job not finished after recovery")
	}
}

func TestConfigPendingEmpty(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	resp := get(t, srv.URL+"/api/v1/config/pending", cookie)
	var pending struct {
		Changes []any  `json:"changes"`
		Before  string `json:"before"`
		After   string `json:"after"`
	}
	decode(t, resp, &pending)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pending: %d", resp.StatusCode)
	}
	if pending.Changes == nil {
		t.Fatal("changes is null, want []")
	}
	if len(pending.Changes) != 1 {
		t.Fatalf("changes = %v, want exactly the generation error entry", pending.Changes)
	}
	// 空面板没有「节点选择」组：生成失败，after 为空，合成一条说明
	entry := pending.Changes[0].(map[string]any)
	if entry["id"] != "gen-error" {
		t.Fatalf("entry = %v", entry)
	}
	summary, _ := entry["summary"].(string)
	if !strings.Contains(summary, "节点选择") {
		t.Fatalf("summary = %q", summary)
	}
	if pending.Before != "" || pending.After != "" {
		t.Fatalf("before/after = %q/%q", pending.Before, pending.After)
	}
	if _, err := time.Parse(time.RFC3339, entry["at"].(string)); err != nil {
		t.Fatalf("at = %v not RFC3339", entry["at"])
	}
}

func TestConfigOverrideRoundtrip(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 默认关闭
	resp := get(t, srv.URL+"/api/v1/config/override", cookie)
	var ov struct {
		Enabled bool   `json:"enabled"`
		JSON    string `json:"json"`
	}
	decode(t, resp, &ov)
	if ov.Enabled || ov.JSON != "" {
		t.Fatalf("default override = %+v", ov)
	}

	// PUT 合法对象
	resp = request(t, http.MethodPut, srv.URL+"/api/v1/config/override",
		`{"enabled": true, "json": "{\"log\":{\"level\":\"debug\"}}"}`, cookie)
	decode(t, resp, &ov)
	if resp.StatusCode != http.StatusOK || !ov.Enabled {
		t.Fatalf("put override: %d %+v", resp.StatusCode, ov)
	}

	// PUT 非法 JSON 片段 → 400
	resp = request(t, http.MethodPut, srv.URL+"/api/v1/config/override",
		`{"enabled": true, "json": "{not json"}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// PUT 非对象 JSON（数组）→ 400
	resp = request(t, http.MethodPut, srv.URL+"/api/v1/config/override",
		`{"enabled": true, "json": "[1,2]"}`, cookie)
	errorCode(t, resp, http.StatusBadRequest, "VALIDATION_FAILED")

	// GET 回来是保存的值
	resp = get(t, srv.URL+"/api/v1/config/override", cookie)
	decode(t, resp, &ov)
	if !ov.Enabled || !strings.Contains(ov.JSON, "debug") {
		t.Fatalf("saved override = %+v", ov)
	}

	// override 变更进了草稿
	resp = get(t, srv.URL+"/api/v1/config/pending", cookie)
	var pending struct {
		Changes []map[string]any `json:"changes"`
	}
	decode(t, resp, &pending)
	found := false
	for _, c := range pending.Changes {
		if c["resource"] == "settings" {
			found = true
		}
	}
	if !found {
		t.Fatalf("override change not in pending: %v", pending.Changes)
	}
}

func TestConfigCheckEndpoint(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	// 非法 JSON：ok=false + 说明（200，不是 4xx）
	resp := post(t, srv.URL+"/api/v1/config/check", `{"json": "{oops"}`, cookie)
	var out struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	}
	decode(t, resp, &out)
	if resp.StatusCode != http.StatusOK || out.OK || !strings.Contains(out.Output, "JSON") {
		t.Fatalf("invalid json: %d %+v", resp.StatusCode, out)
	}

	// 合法 JSON 但没有内核：ok=false + 中文说明（测试机没有 sing-box）
	resp = post(t, srv.URL+"/api/v1/config/check", `{"json": "{\"log\":{}}"}`, cookie)
	decode(t, resp, &out)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("check status = %d", resp.StatusCode)
	}
	// 有内核的测试机（PATH 里有 sing-box）结果可能相反——这里只验证合同形状：
	// 无论内核在不在，都必须返回 {ok, output} 结构而不是 5xx。
	_ = out.OK
}

func TestConfigCurrentEmpty(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp := get(t, srv.URL+"/api/v1/config/current", cookie)
	var cur struct {
		JSON        string `json:"json"`
		GeneratedAt string `json:"generatedAt"`
		Check       struct {
			OK     bool   `json:"ok"`
			Output string `json:"output"`
		} `json:"check"`
	}
	decode(t, resp, &cur)
	if resp.StatusCode != http.StatusOK || cur.JSON != "" || cur.GeneratedAt != "" {
		t.Fatalf("current = %+v", cur)
	}
}

func TestConfigApplyWithoutKernel(t *testing.T) {
	if _, err := exec.LookPath("sing-box"); err == nil {
		t.Skip("测试机 PATH 里有真实内核，跳过无内核断言")
	}
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)

	resp := post(t, srv.URL+"/api/v1/config/apply", `{}`, cookie)
	var res struct {
		OK         bool    `json:"ok"`
		SnapshotID *string `json:"snapshotId"`
		Check      struct {
			OK     bool   `json:"ok"`
			Output string `json:"output"`
		} `json:"check"`
		DurationMs int64 `json:"durationMs"`
	}
	decode(t, resp, &res)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply status = %d", resp.StatusCode)
	}
	// 生成就会失败（没有「节点选择」组）——重点是形状和 200
	if res.OK || res.SnapshotID != nil {
		t.Fatalf("apply = %+v", res)
	}
	if res.Check.Output == "" {
		t.Fatal("empty check output on failure")
	}
}

func TestConfigDiscardEmpty(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp := request(t, http.MethodDelete, srv.URL+"/api/v1/config/pending", "", cookie)
	var ok map[string]bool
	decode(t, resp, &ok)
	if resp.StatusCode != http.StatusOK || !ok["ok"] {
		t.Fatalf("discard: %d %v", resp.StatusCode, ok)
	}
}
