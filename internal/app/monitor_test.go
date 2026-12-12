package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/session"
)

// startFakeKernel 直接把最小配置交给替身内核启动（不走配置流水线），测试结束时结束进程。
func startFakeKernel(t *testing.T, p *App) {
	t.Helper()
	cfg := `{"experimental":{"clash_api":{"external_controller":"` + p.kernel.ClashAPIAddr() + `"}}}`
	if err := p.kernel.Apply(t.Context(), []byte(cfg)); err != nil {
		t.Fatalf("start fake kernel: %v", err)
	}
	t.Cleanup(func() {
		p.kernel.Stop()
		// Windows 上被结束的进程句柄释放有延迟，立刻删临时目录偶发 "directory is not empty"。
		time.Sleep(100 * time.Millisecond)
	})
}

func wsDialPath(base, path, cookie, origin string) (*websocket.Conn, *http.Response, error) {
	header := http.Header{}
	if cookie != "" {
		header.Set("Cookie", session.CookieName+"="+cookie)
	}
	if origin != "" {
		header.Set("Origin", origin)
	}
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+path, header)
}

// revokeOthers 用新会话撤销其余所有会话（即 WS 所用的会话）。
func revokeOthers(t *testing.T, base string) {
	t.Helper()
	_, admin := login(t, base, "first-password")
	resp := get(t, base+"/api/v1/auth/sessions", admin)
	var list []session.Info
	decode(t, resp, &list)
	for _, s := range list {
		if !s.Current {
			r := request(t, http.MethodDelete, base+"/api/v1/auth/sessions/"+s.ID, "", admin)
			r.Body.Close()
		}
	}
}

// expectClose 读到关闭帧为止，核对关闭码。
func expectClose(t *testing.T, conn *websocket.Conn, code int) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		ce, ok := err.(*websocket.CloseError)
		if !ok || ce.Code != code {
			t.Fatalf("read: err %v, want close %d", err, code)
		}
		return
	}
}

func TestMonitorWebSocketHandshake(t *testing.T) {
	_, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	for _, path := range []string{"/ws/connections", "/ws/traffic", "/ws/events"} {
		if c, resp, err := wsDialPath(srv.URL, path, "", testOrigin); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			if c != nil {
				c.Close()
			}
			t.Fatalf("%s 未登录: resp %v err %v", path, resp, err)
		}
		if c, resp, err := wsDialPath(srv.URL, path, cookie, "http://evil.example"); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			if c != nil {
				c.Close()
			}
			t.Fatalf("%s 错误 Origin: resp %v err %v", path, resp, err)
		}
	}
	// 内核没跑：握手直接 409，不升级后推空数据。
	for _, path := range []string{"/ws/connections", "/ws/traffic"} {
		c, resp, err := wsDialPath(srv.URL, path, cookie, testOrigin)
		if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
			if c != nil {
				c.Close()
			}
			t.Fatalf("%s 内核未运行: resp %v err %v", path, resp, err)
		}
	}
	resp := request(t, http.MethodDelete, srv.URL+"/api/v1/connections", "", cookie)
	errorCode(t, resp, http.StatusConflict, "KERNEL_NOT_RUNNING")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/connections/c1", "", "")
	errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")
}

// 握手和后续推送必须使用同一种凭据。带了 Bearer 时，Cookie 不能替已吊销的令牌续命。
func TestWebSocketTokenLifetime(t *testing.T) {
	_, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	for _, tc := range []struct {
		name       string
		withCookie bool
	}{
		{"仅令牌", false},
		{"同时带有效会话", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := createToken(t, srv.URL, cookie, "read")
			header := http.Header{}
			header.Set("Origin", testOrigin)
			header.Set("Authorization", "Bearer "+token.Secret)
			if tc.withCookie {
				header.Set("Cookie", session.CookieName+"="+cookie)
			}
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/logs", header)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			var lines []json.RawMessage
			if err := conn.ReadJSON(&lines); err != nil || len(lines) == 0 {
				t.Fatalf("有效令牌未收到首批日志：%v", err)
			}
			// 吊销操作本身会产生日志，连接应在发送这批日志之前关闭。
			status(t, request(t, http.MethodDelete, srv.URL+"/api/v1/auth/tokens/"+token.ID, "", cookie), http.StatusOK)
			if _, _, err := conn.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
				t.Fatalf("吊销后应收到关闭码 1008，实际错误为 %v", err)
			}
		})
	}
}

func TestWebSocketConnectionsAndTraffic(t *testing.T) {
	p, srv := newFakeKernelServer(t)
	cookie := setupAdmin(t, srv.URL)
	startFakeKernel(t, p)

	conns, _, err := wsDialPath(srv.URL, "/ws/connections", cookie, testOrigin)
	if err != nil {
		t.Fatalf("dial connections: %v", err)
	}
	defer conns.Close()
	_ = conns.SetReadDeadline(time.Now().Add(5 * time.Second))
	var snap struct {
		Connections []struct {
			ID        string   `json:"id"`
			Network   string   `json:"network"`
			SourceIP  string   `json:"sourceIp"`
			Source    *string  `json:"source"`
			Host      string   `json:"host"`
			DestIP    string   `json:"destIp"`
			DestPort  int      `json:"destPort"`
			Rule      string   `json:"rule"`
			Chain     []string `json:"chain"`
			Upload    int64    `json:"upload"`
			Download  int64    `json:"download"`
			UpSpeed   int64    `json:"upSpeed"`
			DownSpeed int64    `json:"downSpeed"`
			Start     int64    `json:"start"`
		} `json:"connections"`
		UploadTotal   *int64 `json:"uploadTotal"`
		DownloadTotal *int64 `json:"downloadTotal"`
	}
	if err := conns.ReadJSON(&snap); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if len(snap.Connections) != 1 || snap.UploadTotal == nil || snap.DownloadTotal == nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	c := snap.Connections[0]
	if c.ID != "c1" || c.Network != "tcp" || c.SourceIP != "172.30.0.9" || c.Source != nil || c.Host != "example.com" ||
		c.DestPort != 443 || c.Rule != "final" || strings.Join(c.Chain, ",") != "节点选择,香港 01" || c.Start == 0 {
		t.Fatalf("connection = %+v", c)
	}
	// 第一帧已有基线：替身连接字节数随时间增长，速度应为正。
	if c.UpSpeed <= 0 || c.DownSpeed <= 0 {
		t.Fatalf("speed = %d/%d, want > 0", c.UpSpeed, c.DownSpeed)
	}

	traffic, _, err := wsDialPath(srv.URL, "/ws/traffic", cookie, testOrigin)
	if err != nil {
		t.Fatalf("dial traffic: %v", err)
	}
	defer traffic.Close()
	_ = traffic.SetReadDeadline(time.Now().Add(5 * time.Second))
	var tick map[string]int64
	if err := traffic.ReadJSON(&tick); err != nil {
		t.Fatalf("read tick: %v", err)
	}
	if len(tick) != 2 || tick["up"] != 7 || tick["down"] != 70 {
		t.Fatalf("tick = %v", tick)
	}

	resp := request(t, http.MethodDelete, srv.URL+"/api/v1/connections/c1", "", cookie)
	var ok map[string]bool
	decode(t, resp, &ok)
	if resp.StatusCode != http.StatusOK || !ok["ok"] {
		t.Fatalf("close c1: %d %v", resp.StatusCode, ok)
	}
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/connections/nope", "", cookie)
	errorCode(t, resp, http.StatusNotFound, "CONNECTION_NOT_FOUND")
	resp = request(t, http.MethodDelete, srv.URL+"/api/v1/connections", `{"ids":["c1","nope"]}`, cookie)
	var closed map[string]int
	decode(t, resp, &closed)
	if resp.StatusCode != http.StatusOK || closed["closed"] != 1 {
		t.Fatalf("closeMany: %d %v", resp.StatusCode, closed)
	}

	revokeOthers(t, srv.URL)
	expectClose(t, conns, websocket.ClosePolicyViolation)
	expectClose(t, traffic, websocket.ClosePolicyViolation)
}

func TestWebSocketEvents(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	conn, _, err := wsDialPath(srv.URL, "/ws/events", cookie, testOrigin)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// 订阅在握手之后才登记：持续发布直到收到第一条。
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			p.bus.Publish(eventbus.SessionRevoked, nil) // 会话仍有效：不转发、不断开
			p.bus.Publish(eventbus.ConfigApplied, map[string]any{"revision": 3})
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var msg struct {
		Topic   string         `json:"topic"`
		Time    int64          `json:"time"`
		Payload map[string]any `json:"payload"`
	}
	err = conn.ReadJSON(&msg)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if msg.Topic != eventbus.ConfigApplied || msg.Time == 0 || msg.Payload["revision"] != float64(3) {
		t.Fatalf("msg = %+v", msg)
	}

	revokeOthers(t, srv.URL)
	expectClose(t, conn, websocket.ClosePolicyViolation)

	// 面板关闭：新连接收到 1001。
	_, cookie2 := login(t, srv.URL, "first-password")
	conn2, _, err := wsDialPath(srv.URL, "/ws/events", cookie2, testOrigin)
	if err != nil {
		t.Fatalf("dial 2: %v", err)
	}
	defer conn2.Close()
	p.Close()
	expectClose(t, conn2, websocket.CloseGoingAway)
}

func TestTrafficHistoryShapes(t *testing.T) {
	p, srv := newTestServer(t)
	cookie := setupAdmin(t, srv.URL)
	resp := get(t, srv.URL+"/api/v1/traffic/history?range=24h&groupBy=container", "")
	errorCode(t, resp, http.StatusUnauthorized, "UNAUTHORIZED")

	hour := time.Now().UnixMilli() / 3600_000 * 3600_000
	db := p.db.DB()
	if err := db.AddTraffic(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	seedSQL(t, p,
		`INSERT INTO traffic_stats (bucket, dimension, key, up, down) VALUES (`+itoa(hour)+`, 'container', 'jellyfin', 10, 100)`,
		`INSERT INTO traffic_stats (bucket, dimension, key, up, down) VALUES (`+itoa(hour-3600_000)+`, 'container', '172.30.0.9', 1, 5)`,
		`INSERT INTO traffic_stats (bucket, dimension, key, up, down) VALUES (`+itoa(hour)+`, 'node', '香港 01', 11, 105)`,
	)
	sizes := map[string]int{"24h": 24, "7d": 28, "30d": 30, "12m": 12}
	for rng, n := range sizes {
		for _, by := range []string{"container", "node", "outbound"} {
			resp := get(t, srv.URL+"/api/v1/traffic/history?range="+rng+"&groupBy="+by, cookie)
			var h struct {
				Range   string           `json:"range"`
				GroupBy string           `json:"groupBy"`
				Keys    []string         `json:"keys"`
				Buckets []map[string]any `json:"buckets"`
				Totals  []struct {
					Key      string
					Up, Down int64
				} `json:"totals"`
			}
			decode(t, resp, &h)
			if resp.StatusCode != http.StatusOK || h.Range != rng || h.GroupBy != by || h.Keys == nil || h.Buckets == nil || h.Totals == nil {
				t.Fatalf("%s/%s: %d %+v", rng, by, resp.StatusCode, h)
			}
			switch by {
			case "outbound": // 没有数据：buckets 为空（无数据），不是一串 0
				if len(h.Buckets) != 0 || len(h.Keys) != 0 {
					t.Fatalf("%s/outbound = %+v", rng, h)
				}
			case "container":
				if len(h.Buckets) != n || strings.Join(h.Keys, ",") != "jellyfin,172.30.0.9" || h.Totals[0].Down != 100 {
					t.Fatalf("%s/container = keys %v buckets %d totals %+v", rng, h.Keys, len(h.Buckets), h.Totals)
				}
				last := h.Buckets[n-1]
				if _, err := time.Parse(time.RFC3339, last["t"].(string)); err != nil || last["jellyfin"] != float64(100) {
					t.Fatalf("%s 最后一桶 = %v", rng, last)
				}
			case "node":
				if len(h.Buckets) != n || len(h.Keys) != 1 {
					t.Fatalf("%s/node = %+v", rng, h)
				}
			}
		}
	}
	resp = get(t, srv.URL+"/api/v1/traffic/history?range=1y&groupBy=node", cookie)
	errorCode(t, resp, http.StatusBadRequest, "INVALID_RANGE")
	resp = get(t, srv.URL+"/api/v1/traffic/history?range=24h&groupBy=rule", cookie)
	errorCode(t, resp, http.StatusBadRequest, "INVALID_GROUP_BY")
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// TestTrafficCollectorArchives：采集器随 App 启动，从替身内核连接表采样并按小时写入 traffic_stats。
func TestTrafficCollectorArchives(t *testing.T) {
	oldSample, oldFlush := trafficSample, trafficFlush
	trafficSample, trafficFlush = 50*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { trafficSample, trafficFlush = oldSample, oldFlush })

	p, srv := newFakeKernelServer(t)
	setupAdmin(t, srv.URL)
	startFakeKernel(t, p)

	db := p.db.DB()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var dims int
		var down int64
		err := db.QueryRowContext(context.Background(), db.Rebind(
			`SELECT COUNT(DISTINCT dimension), COALESCE(SUM(down), 0) FROM traffic_stats WHERE key IN (?, ?, ?)`),
			"172.30.0.9", "香港 01", "节点选择").Scan(&dims, &down)
		if err != nil {
			t.Fatal(err)
		}
		if dims == 3 && down > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("采集器没有写入三个维度：dims=%d down=%d", dims, down)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
