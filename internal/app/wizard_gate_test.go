package app

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dockferry.local/core/internal/api/setup"
	"dockferry.local/core/internal/gateway"
	"dockferry.local/core/internal/netfetch"
)

// gateBlockingGateway 用于在向导写入 handler 内人为阻塞，固定「写在途 → complete 等待」的时序。
type gateBlockingGateway struct {
	setup.Gateway
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gateBlockingGateway) Supported() error { return nil }

func (g *gateBlockingGateway) Check(context.Context, bool, string) []gateway.EnvCheck {
	g.once.Do(func() { close(g.started) })
	<-g.release
	return nil
}

// 固定在途向导写入与 complete 的时序：写入（POST /api/v1/setup/check，在 AllowWizard 白名单内）
// 进入 handler 后被阻塞，此时 complete 不能在校验后落盘前抢跑完成；写入结束后 complete 才继续。
func TestWizardGateWaitsForInFlightWizardWrite(t *testing.T) {
	gw := &gateBlockingGateway{started: make(chan struct{}), release: make(chan struct{})}
	p, srv := newFakeKernelServerWith(t, dependencies{setupGateway: gw})
	defer cleanupFakeKernel(t, p)
	initial := claimSetup(t, srv.URL)
	resp := submitSetup(t, srv.URL, `{"password":"first-password"}`, initial)
	resp.Body.Close()
	var lease string
	for _, c := range resp.Cookies() {
		if c.Name == "dockferry_setup" {
			lease = c.Name + "=" + c.Value
		}
	}
	if lease == "" {
		t.Fatal("未拿到向导凭证")
	}

	checkDone := make(chan struct{})
	go func() {
		defer close(checkDone)
		// 用无超时的客户端：测试里人为阻塞的写入可能持续到被测目标结束。
		req, err := http.NewRequest("POST", srv.URL+"/api/v1/setup/check", strings.NewReader(""))
		if err != nil {
			t.Errorf("NewRequest: %v", err)
			return
		}
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Cookie", lease)
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			t.Errorf("check: %v", err)
			return
		}
		resp.Body.Close()
	}()
	select {
	case <-gw.started:
	case <-time.After(3 * time.Second):
		t.Fatal("向导写入未进入 handler")
	}
	// 写入仍在途时发起 complete：必须等写入结束（写锁等待读锁），不会提前完成。
	// complete 需要快照 ID；用已应用后的快照（下面的第二个用例覆盖）这里先只用占位：
	completeDone := make(chan int, 1)
	go func() {
		req, err := http.NewRequest("POST", srv.URL+"/api/v1/setup/complete", strings.NewReader(`{"snapshotId":"1"}`))
		if err != nil {
			t.Errorf("NewRequest: %v", err)
			completeDone <- 0
			return
		}
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", lease)
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			t.Errorf("complete: %v", err)
			completeDone <- 0
			return
		}
		resp.Body.Close()
		completeDone <- resp.StatusCode
	}()
	select {
	case code := <-completeDone:
		t.Fatalf("在途向导写入未结束时 complete 不应完成（%d）", code)
	case <-time.After(200 * time.Millisecond):
	}
	// 检查门闸确实持有读锁：外部尝试获取读锁应成功（读锁共享），写锁应被阻挡。
	// （complete 被挡住的间接证据：completeDone 在写入释放前没有返回。）
	close(gw.release)
	select {
	case <-checkDone:
	case <-time.After(3 * time.Second):
		t.Fatal("向导写入未结束")
	}
	select {
	case code := <-completeDone:
		if code != http.StatusConflict {
			// 未应用任何配置：complete 应如实返回 409 SETUP_NOT_READY
			t.Fatalf("complete 应返回 409，实际 %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("写入结束后 complete 应能继续")
	}
}

// 并发写与 complete 的提交边界：AllowWizard 白名单里的写请求持读锁，complete 持写锁。
func TestWizardGateHoldsReadLockDuringWizardWrite(t *testing.T) {
	p, srv := newFakeKernelServerWith(t, dependencies{setupGateway: supportedGateway{}})
	defer cleanupFakeKernel(t, p)
	initial := claimSetup(t, srv.URL)
	resp := submitSetup(t, srv.URL, `{"password":"first-password"}`, initial)
	resp.Body.Close()
	var lease string
	for _, c := range resp.Cookies() {
		if c.Name == "dockferry_setup" {
			lease = c.Name + "=" + c.Value
		}
	}
	seedNodeAndGroup(t, p)
	ap := requestCookies(t, "POST", srv.URL+"/api/v1/config/apply", "{}", lease)
	var applied struct {
		SnapshotID string `json:"snapshotId"`
	}
	decode(t, ap, &applied)
	if applied.SnapshotID == "" {
		t.Fatalf("应用失败: %d", ap.StatusCode)
	}
	// 持读锁模拟在途向导写请求：complete 应等待
	p.wizardMu.RLock()
	completeDone := make(chan int, 1)
	go func() {
		r := requestCookies(t, "POST", srv.URL+"/api/v1/setup/complete", `{"snapshotId":`+jsonStr(applied.SnapshotID)+`}`, lease)
		r.Body.Close()
		completeDone <- r.StatusCode
	}()
	select {
	case code := <-completeDone:
		t.Fatalf("读锁持有期间 complete 不应进入（%d）", code)
	case <-time.After(200 * time.Millisecond):
	}
	p.wizardMu.RUnlock()
	select {
	case code := <-completeDone:
		if code != http.StatusOK {
			t.Fatalf("complete 应成功: %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("读锁释放后 complete 应继续")
	}
	if p.session.SetupPending() {
		t.Fatal("complete 后不应仍在初始化阶段")
	}
}

// 访问日志：已匹配路由记录模板；未知路径限长；控制字符不会进入日志。
func TestAccessLogRecordsTemplateAndTruncates(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp := get(t, srv.URL+"/api/v1/nodes/n1", cookie)
	resp.Body.Close()
	longPath := "/api/v1/unknown/" + strings.Repeat("a", 2000)
	resp = get(t, srv.URL+longPath, cookie)
	resp.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	var lines []string
	for time.Now().Before(deadline) {
		lines = accessLines(p)
		if len(lines) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	foundTemplate := false
	foundTruncated := false
	for _, l := range lines {
		if strings.Contains(l, "GET /api/v1/nodes/{id}") {
			foundTemplate = true
		}
		if strings.Contains(l, "/api/v1/unknown/") {
			foundTruncated = true
			if len([]rune(l)) > maxPathLen+100 {
				t.Fatalf("未知路径未限长: %d", len([]rune(l)))
			}
		}
		if strings.ContainsAny(l, "\r\n") {
			t.Fatalf("访问日志不应含控制字符: %q", l)
		}
	}
	if !foundTemplate {
		t.Fatalf("访问日志应记录路由模板: %v", lines)
	}
	if !foundTruncated {
		t.Fatalf("访问日志应包含未知路径（限长后）: %v", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, cookie) {
			t.Fatalf("访问日志泄露会话 cookie: %s", l)
		}
	}
}

// 可信代理下访问日志记录 X-Forwarded-For 解析出的客户端 IP。
func TestAccessLogTrustedProxyClientIP(t *testing.T) {
	cfg := testConfig(t.TempDir())
	cfg.TrustedProxies = []string{"127.0.0.1"}
	p, srv := newServerWith(t, cfg, dependencies{})
	_ = setupAdmin(t, srv.URL)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/version", nil)
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, l := range accessLines(p) {
			if strings.Contains(l, "203.0.113.9") {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("访问日志应记录可信代理转发来的客户端 IP: %v", accessLines(p))
}

func accessLines(p *App) []string {
	lines, _ := p.logs.Since(0)
	var out []string
	for _, l := range lines {
		if l.Source == "access" {
			out = append(out, l.Message)
		}
	}
	return out
}

// 网关 DNS 就绪：已监听的 DNS 前端应报告就绪；未启用时报告未就绪；探活应有应答。
func TestDNSReadyAndProbe(t *testing.T) {
	a, _ := newDNSPanel(t, Config{})
	if ready, reason := a.dnsReady(); !ready {
		t.Fatalf("DNS 前端应就绪: %s", reason)
	}
	if err := a.dnsProbe(context.Background(), "172.30.0.1", 1053); err == nil {
		t.Fatal("回环监听不应通过网关探活")
	}
	if err := probeDNSAnswer(context.Background(), a.dns.Addr()); err == nil {
		t.Fatal("无内核的 SERVFAIL 不应通过")
	}
	addr := startFakeDNS(t, "127.0.0.1:0", "203.0.113.2")
	if err := probeDNSAnswer(context.Background(), addr); err != nil {
		t.Fatal(err)
	}
	// 关闭后应报告未就绪
	a.dns.Close()
	if ready, _ := a.dnsReady(); ready {
		t.Fatal("DNS 前端关闭后不应报告就绪")
	}
}

// 在真实订阅下载期间提交，下载放行后事务写草稿，必须拒绝旧快照。
func TestWizardImportAndCompletionConflict(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	fetch := func(ctx context.Context, url string, _ netfetch.Options) (*netfetch.Result, error) {
		if strings.HasSuffix(url, "fail") {
			return nil, context.DeadlineExceeded
		}
		if strings.HasSuffix(url, "slow") {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &netfetch.Result{Body: []byte("trojan://secret@hk.example.org:443#向导测试")}, nil
	}
	p, srv := newFakeKernelServerWith(t, dependencies{setupGateway: supportedGateway{}, fetch: fetch})
	defer cleanupFakeKernel(t, p)
	resp := submitSetup(t, srv.URL, `{"password":"first-password"}`, claimSetup(t, srv.URL))
	resp.Body.Close()
	var lease string
	for _, c := range resp.Cookies() {
		if c.Name == "dockferry_setup" {
			lease = c.Name + "=" + c.Value
		}
	}
	base := srv.URL + "/api/v1/"
	r := requestCookies(t, "GET", base+"subscriptions", "", lease)
	r.Body.Close()
	if r.StatusCode != 401 {
		t.Fatal("向导不应读取订阅列表")
	}
	send := func(name, path string) *http.Response {
		return requestCookies(t, "POST", base+"setup/subscription", `{"name":"`+name+`","url":"https://example.org/`+path+`"}`, lease)
	}
	r = send("来源", "fail")
	r.Body.Close()
	if r.StatusCode != 502 {
		t.Fatal("失败被误报成功")
	}
	var id string
	for _, name := range []string{"来源", "来源", "新来源"} {
		var body map[string]any
		r = send(name, "test")
		decode(t, r, &body)
		if r.StatusCode != 200 || len(body) != 3 || body["ok"] != true || body["nodeCount"] != float64(1) || body["url"] != nil {
			t.Fatal("订阅响应不符合约定", r.StatusCode)
		}
		if id != "" && body["id"] != id {
			t.Fatal("重试产生重复来源")
		}
		id = body["id"].(string)
	}
	seedNodeAndGroup(t, p)
	var applied struct{ SnapshotID string }
	decode(t, requestCookies(t, "POST", base+"config/apply", "{}", lease), &applied)
	if applied.SnapshotID == "" {
		t.Fatal("未应用")
	}
	imported := make(chan int, 1)
	go func() { r := send("新来源", "slow"); r.Body.Close(); imported <- r.StatusCode }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("未进入下载")
	}
	done := make(chan int, 1)
	go func() {
		r := requestCookies(t, "POST", base+"setup/complete", `{"snapshotId":"`+applied.SnapshotID+`"}`, lease)
		r.Body.Close()
		done <- r.StatusCode
	}()
	select {
	case <-done:
		t.Fatal("在途写入未拦截")
	case <-time.After(150 * time.Millisecond):
	}
	once.Do(func() { close(release) })
	if <-imported != 200 || <-done != 409 || !p.session.SetupPending() {
		t.Fatal("旧修订不应完成初始化")
	}
	subs, err := p.db.DB().ListSubscriptions(t.Context())
	if err != nil || len(subs) != 1 || subs[0].ID != id || subs[0].Name != "新来源" || !strings.HasSuffix(subs[0].URL, "slow") {
		t.Fatal("换源未生效")
	}
}
