package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"dockferry.local/core/internal/platform/singbox"
)

// TestMonitorRealSingbox 是监控链路的真实内核冒烟：设置 DOCKFERRY_SMOKE_SINGBOX=<sing-box 可执行文件> 才运行。
// 起 mixed 入站 + selector → direct 的最小配置，经入站慢速下载本机 httptest 内容，
// 确认 /ws/connections 看到连接、/ws/traffic 有速率、采集器写入 traffic_stats 三个维度。
func TestMonitorRealSingbox(t *testing.T) {
	bin := os.Getenv("DOCKFERRY_SMOKE_SINGBOX")
	if bin == "" {
		t.Skip("DOCKFERRY_SMOKE_SINGBOX not set")
	}
	oldSample, oldFlush := trafficSample, trafficFlush
	trafficSample, trafficFlush = 200*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { trafficSample, trafficFlush = oldSample, oldFlush })

	p := newFakeKernelPanel(t, t.TempDir(), singbox.Options{Binary: bin, ClashAPI: freeLoopback(t)})
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	cookie := setupAdmin(t, srv.URL)

	mixed := freeLoopback(t)
	host, port, _ := strings.Cut(mixed, ":")
	cfg := fmt.Sprintf(`{"log":{"level":"warn"},
		"inbounds":[{"type":"mixed","tag":"mixed-in","listen":%q,"listen_port":%s}],
		"outbounds":[{"type":"direct","tag":"d1"},{"type":"selector","tag":"proxy","outbounds":["d1"]},{"type":"direct","tag":"direct"}],
		"route":{"rules":[{"ip_cidr":["127.0.0.0/8"],"outbound":"proxy"}],"final":"direct"},
		"experimental":{"clash_api":{"external_controller":%q}}}`, host, port, p.kernel.ClashAPIAddr())
	if err := p.kernel.Apply(t.Context(), []byte(cfg)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	t.Cleanup(func() { p.kernel.Stop(); time.Sleep(200 * time.Millisecond) })

	// 慢速源：每 100ms 写 16KB，共 4 秒。
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := make([]byte, 16<<10)
		for range 40 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	t.Cleanup(origin.Close)
	proxyURL, _ := url.Parse("http://" + mixed)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	done := make(chan int64, 1)
	go func() {
		resp, err := client.Get(origin.URL)
		if err != nil {
			done <- -1
			return
		}
		n, _ := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		done <- n
	}()

	conns, _, err := wsDialPath(srv.URL, "/ws/connections", cookie, testOrigin)
	if err != nil {
		t.Fatalf("dial connections: %v", err)
	}
	defer conns.Close()
	var snap struct {
		Connections []struct {
			SourceIP  string   `json:"sourceIp"`
			DestIP    string   `json:"destIp"`
			DestPort  int      `json:"destPort"`
			Chain     []string `json:"chain"`
			Rule      string   `json:"rule"`
			Download  int64    `json:"download"`
			DownSpeed int64    `json:"downSpeed"`
		} `json:"connections"`
		DownloadTotal int64 `json:"downloadTotal"`
	}
	seen := false
	for range 5 {
		_ = conns.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := conns.ReadJSON(&snap); err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		for _, c := range snap.Connections {
			if strings.Join(c.Chain, ",") == "proxy,d1" && c.DownSpeed > 0 {
				t.Logf("连接：%+v", c)
				seen = true
			}
		}
		if seen {
			break
		}
	}
	if !seen {
		t.Fatalf("/ws/connections 没看到经 proxy→d1 的连接：%+v", snap)
	}

	tr, _, err := wsDialPath(srv.URL, "/ws/traffic", cookie, testOrigin)
	if err != nil {
		t.Fatalf("dial traffic: %v", err)
	}
	defer tr.Close()
	var tick struct{ Up, Down int64 }
	gotDown := false
	for range 5 {
		_ = tr.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := tr.ReadJSON(&tick); err != nil {
			t.Fatalf("read tick: %v", err)
		}
		if tick.Down > 0 {
			gotDown = true
			break
		}
	}
	if !gotDown {
		t.Fatalf("/ws/traffic 没有下行速率：%+v", tick)
	}

	if n := <-done; n != 40*16<<10 {
		t.Fatalf("下载字节 = %d", n)
	}
	db := p.db.DB()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rows, err := db.QueryContext(context.Background(), `SELECT dimension, key, up, down FROM traffic_stats ORDER BY dimension, key`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for rows.Next() {
			var dim, key string
			var up, down int64
			if err := rows.Scan(&dim, &key, &up, &down); err != nil {
				t.Fatal(err)
			}
			got[dim+"/"+key] = down
		}
		rows.Close()
		if got["container/127.0.0.1"] >= 40*16<<10 && got["node/d1"] > 0 && got["outbound/proxy"] > 0 {
			t.Logf("traffic_stats：%v", got)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("traffic_stats 未写入预期数据：%v", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
