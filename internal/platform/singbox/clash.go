package singbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNotRunning 表示面板托管的内核进程不在运行，Clash API 无从查询。
// 监控接口据此区分“内核没跑”（断流）和“内核在跑但没有流量”（零流量），不能用空数据冒充。
var ErrNotRunning = errors.New("内核未在运行")

// Connections 是 Clash API GET /connections 的快照。
// UploadTotal / DownloadTotal 是内核启动以来全部连接的累计字节（含已关闭的连接），内核重启后归零。
type Connections struct {
	UploadTotal   int64
	DownloadTotal int64
	Connections   []Connection
}

// Connection 是一条活动连接。Chains 保持 Clash API 原样：第一个是实际发出的出站（节点），
// 最后一个是路由规则命中的出站（策略组）；sing-box 1.14 实测 ["d1","proxy"]。
type Connection struct {
	ID          string
	Network     string // tcp / udp
	Inbound     string // metadata.type，如 mixed/mixed-in
	SourceIP    string
	SourcePort  int
	DestIP      string
	DestPort    int
	Host        string
	Upload      int64
	Download    int64
	Start       time.Time
	Chains      []string
	Rule        string // 如 "domain_suffix=[example.com] => route(proxy)"，兜底为 "final"
	RulePayload string
}

// TrafficTick 是 GET /traffic 每秒推送的一行：上一秒的上下行字节数。
type TrafficTick struct {
	Up   int64 `json:"up"`
	Down int64 `json:"down"`
}

// ClashClient 访问一个 Clash API 地址（host:port）。不判断内核进程是否存活，
// 那是 Local 的职责；单独拆出来便于用 httptest 测试解析逻辑。
type ClashClient struct {
	Addr string
}

func (c ClashClient) do(ctx context.Context, method, path string, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.Addr+path, nil)
	if err != nil {
		return nil, err
	}
	return (&http.Client{Timeout: timeout}).Do(req)
}

// port 兼容两种写法：sing-box 用字符串（"443"），部分 Clash 实现用数字。
type port int

func (p *port) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*p = 0
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("端口格式不正确: %s", b)
	}
	*p = port(n)
	return nil
}

type rawConnections struct {
	UploadTotal   int64 `json:"uploadTotal"`
	DownloadTotal int64 `json:"downloadTotal"`
	Connections   []struct {
		ID       string `json:"id"`
		Metadata struct {
			Network         string `json:"network"`
			Type            string `json:"type"`
			SourceIP        string `json:"sourceIP"`
			SourcePort      port   `json:"sourcePort"`
			DestinationIP   string `json:"destinationIP"`
			DestinationPort port   `json:"destinationPort"`
			Host            string `json:"host"`
		} `json:"metadata"`
		Upload      int64     `json:"upload"`
		Download    int64     `json:"download"`
		Start       time.Time `json:"start"`
		Chains      []string  `json:"chains"`
		Rule        string    `json:"rule"`
		RulePayload string    `json:"rulePayload"`
	} `json:"connections"`
}

// maxConnectionsBody 限制快照大小：上万条连接的 JSON 也远小于这个数。
const maxConnectionsBody = 64 << 20

// Connections 读取连接快照（GET /connections）。
func (c ClashClient) Connections(ctx context.Context) (Connections, error) {
	resp, err := c.do(ctx, http.MethodGet, "/connections", 5*time.Second)
	if err != nil {
		return Connections{}, fmt.Errorf("读取连接表失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return Connections{}, fmt.Errorf("读取连接表失败（Clash API 返回 %d）", resp.StatusCode)
	}
	var raw rawConnections
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxConnectionsBody)).Decode(&raw); err != nil {
		return Connections{}, fmt.Errorf("连接表格式不正确: %w", err)
	}
	out := Connections{UploadTotal: raw.UploadTotal, DownloadTotal: raw.DownloadTotal, Connections: make([]Connection, 0, len(raw.Connections))}
	for _, rc := range raw.Connections {
		if rc.ID == "" {
			continue
		}
		chains := rc.Chains
		if chains == nil {
			chains = []string{}
		}
		out.Connections = append(out.Connections, Connection{
			ID: rc.ID, Network: rc.Metadata.Network, Inbound: rc.Metadata.Type,
			SourceIP: rc.Metadata.SourceIP, SourcePort: int(rc.Metadata.SourcePort),
			DestIP: rc.Metadata.DestinationIP, DestPort: int(rc.Metadata.DestinationPort), Host: rc.Metadata.Host,
			Upload: rc.Upload, Download: rc.Download, Start: rc.Start,
			Chains: chains, Rule: rc.Rule, RulePayload: rc.RulePayload,
		})
	}
	return out, nil
}

// CloseConnection 关闭一条连接（DELETE /connections/{id}）。
// sing-box 对不存在的 ID 也返回 204，调用方需要“是否存在”时先查快照。
func (c ClashClient) CloseConnection(ctx context.Context, id string) error {
	return c.expectNoContent(ctx, "/connections/"+url.PathEscape(id))
}

// CloseAllConnections 关闭全部连接（DELETE /connections）。
func (c ClashClient) CloseAllConnections(ctx context.Context) error {
	return c.expectNoContent(ctx, "/connections")
}

func (c ClashClient) expectNoContent(ctx context.Context, path string) error {
	resp, err := c.do(ctx, http.MethodDelete, path, 5*time.Second)
	if err != nil {
		return fmt.Errorf("关闭连接失败: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("关闭连接失败（Clash API 返回 %d）", resp.StatusCode)
	}
	return nil
}

// Traffic 订阅实时速率（GET /traffic，HTTP 流式，每秒一行 JSON），每行回调一次 fn。
// 阻塞到 ctx 取消（返回 ctx.Err()）或流中断（内核退出、重启，返回非 nil 错误）。
func (c ClashClient) Traffic(ctx context.Context, fn func(TrafficTick)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+c.Addr+"/traffic", nil)
	if err != nil {
		return err
	}
	// 不设整体超时：这是长连接，由 ctx 控制生命周期；只限制建连和首包。
	client := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 5 * time.Second}}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("订阅实时流量失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("订阅实时流量失败（Clash API 返回 %d）", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 256), 4096)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var tick TrafficTick
		if err := json.Unmarshal([]byte(line), &tick); err != nil {
			return fmt.Errorf("实时流量格式不正确: %w", err)
		}
		fn(tick)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("实时流量中断: %w", err)
	}
	return errors.New("实时流量中断：内核关闭了连接")
}

// clash 返回指向当前 Clash API 的客户端。
func (l *Local) clash() ClashClient { return ClashClient{Addr: l.ClashAPI} }

// Connections 读取内核连接快照；内核未运行返回 ErrNotRunning。
func (l *Local) Connections(ctx context.Context) (Connections, error) {
	if !l.Running() {
		return Connections{}, ErrNotRunning
	}
	return l.clash().Connections(ctx)
}

// CloseConnection 关闭一条连接；内核未运行返回 ErrNotRunning。
func (l *Local) CloseConnection(ctx context.Context, id string) error {
	if !l.Running() {
		return ErrNotRunning
	}
	return l.clash().CloseConnection(ctx, id)
}

// CloseAllConnections 关闭全部连接；内核未运行返回 ErrNotRunning。
func (l *Local) CloseAllConnections(ctx context.Context) error {
	if !l.Running() {
		return ErrNotRunning
	}
	return l.clash().CloseAllConnections(ctx)
}

// Traffic 订阅实时速率；内核未运行返回 ErrNotRunning，流中断返回错误。
func (l *Local) Traffic(ctx context.Context, fn func(TrafficTick)) error {
	if !l.Running() {
		return ErrNotRunning
	}
	return l.clash().Traffic(ctx, fn)
}
