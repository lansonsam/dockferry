package app

import (
	"dockferry.local/core/internal/api/setup"
	"dockferry.local/core/internal/session"
	"testing"
)

type supportedGateway struct{ setup.Gateway }

func (supportedGateway) Supported() error { return nil }

func TestSetupGatewayRequiresAppliedSnapshot(t *testing.T) {
	p, srv := newFakeKernelServerWith(t, dependencies{setupGateway: supportedGateway{}})
	defer cleanupFakeKernel(t, p)
	initial := claimSetup(t, srv.URL)
	resp := submitSetup(t, srv.URL, `{"password":"first-password"}`, initial)
	resp.Body.Close()
	var lease string
	for _, c := range resp.Cookies() {
		if c.Name == session.CookieName {
			t.Fatal("创建密码时过早签发会话")
		}
		if c.Name == "dockferry_setup" {
			lease = c.Name + "=" + c.Value
		}
	}
	if resp.StatusCode != 200 || lease == "" || lease == initial || !p.session.SetupPending() {
		t.Fatalf("未进入网关配置阶段 %d", resp.StatusCode)
	}
	check := func(method, path, body, cookie string, want int) {
		t.Helper()
		r := requestCookies(t, method, srv.URL+"/api/v1/"+path, body, cookie)
		r.Body.Close()
		if r.StatusCode != want {
			t.Fatalf("%s %s 返回 %d，期望 %d", method, path, r.StatusCode, want)
		}
	}
	check("GET", "nodes", "", initial, 401)
	check("GET", "nodes", "", lease, 200)
	check("GET", "auth/me", "", lease, 401)
	check("POST", "setup/claim", "", "", 423)
	check("POST", "auth/login", `{"password":"first-password"}`, "", 423)
	check("POST", "setup/complete", "{}", lease, 409)
	check("POST", "setup/complete", `{"snapshotId":"1"}`, lease, 409)
	seedNodeAndGroup(t, p)
	resp = requestCookies(t, "POST", srv.URL+"/api/v1/config/apply", "{}", lease)
	var applied struct {
		SnapshotID string `json:"snapshotId"`
	}
	decode(t, resp, &applied)
	if applied.SnapshotID == "" {
		t.Fatalf("配置应用失败 %d", resp.StatusCode)
	}
	check("POST", "setup/complete", `{"snapshotId":"99999"}`, lease, 409)
	body := `{"snapshotId":` + jsonStr(applied.SnapshotID) + `}`
	check("POST", "setup/complete", body, "", 423)
	resp = requestCookies(t, "POST", srv.URL+"/api/v1/setup/complete", body, lease)
	defer resp.Body.Close()
	if resp.StatusCode != 200 || p.session.SetupPending() || sessionCookieValue(t, resp) == "" {
		t.Fatalf("未完成初始化 %d", resp.StatusCode)
	}
	check("GET", "nodes", "", lease, 401)
}
