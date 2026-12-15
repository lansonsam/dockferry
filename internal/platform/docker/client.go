// Package docker 是 Docker 适配层（M3）：列出容器、读取网络、创建/修复 dockferry-net、
// 把容器接入或移出代理网络、订阅容器事件。直接调用 Engine API（unix socket 上的 HTTP），
// 不引入 SDK 依赖。
//
// 边界：只创建 / 删除带 dockferry.managed 标签的网络；接入 / 移出只针对受管网络；
// 不自动重启用户容器（restart 只在用户显式请求或开启了 restartOnJoin 时调用）。
package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// APIVersion 固定 Engine API 版本：1.48（Docker 28）起 EndpointSettings 支持 GwPriority，
// 加入代理网络时靠它把容器默认路由切到 dockferry-net。
const APIVersion = "v1.48"

// ManagedLabel 标记 DockFerry 创建的网络；删除 / 重建只认带这个标签的网络。
const ManagedLabel = "dockferry.managed"

// ErrNotFound 表示容器或网络不存在（Engine API 404）。
var ErrNotFound = errors.New("docker: not found")

// Client 通过 unix socket 调 Docker Engine API。
type Client struct {
	socket string
	base   string // 测试用：非空时直接用这个 HTTP 地址（httptest），不走 socket
	http   *http.Client
	stream *http.Client // 事件流：不设整体超时
}

// New 创建客户端。socket 为空时用 DOCKER_HOST（unix://）或 /var/run/docker.sock。
func New(socket string) *Client {
	if socket == "" {
		socket = "/var/run/docker.sock"
		if h := os.Getenv("DOCKER_HOST"); strings.HasPrefix(h, "unix://") {
			socket = strings.TrimPrefix(h, "unix://")
		}
	}
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
	return &Client{
		socket: socket,
		http:   &http.Client{Transport: &http.Transport{DialContext: dial}, Timeout: 30 * time.Second},
		stream: &http.Client{Transport: &http.Transport{DialContext: dial}},
	}
}

// NewHTTP 用普通 HTTP 地址创建客户端（测试替身用 httptest.Server）。
func NewHTTP(base string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), http: &http.Client{Timeout: 30 * time.Second}, stream: &http.Client{}}
}

// Socket 返回使用的 socket 路径（环境检查展示用）。
func (c *Client) Socket() string { return c.socket }

// Available 只检查 socket 文件存在（不发请求）；真正可用以 Ping 为准。
func (c *Client) Available() bool {
	if c.base != "" {
		return true
	}
	_, err := os.Stat(c.socket)
	return err == nil
}

func (c *Client) url(path string, q url.Values) string {
	base := "http://docker"
	if c.base != "" {
		base = c.base
	}
	u := base + "/" + APIVersion + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// do 发请求并把 JSON 响应解到 out（out 为 nil 时丢弃响应体）。
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(path, q), rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("连接 Docker 失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ErrNotFound, apiMessage(resp.Body))
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("Docker 返回 %d: %s", resp.StatusCode, apiMessage(resp.Body))
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

func apiMessage(r io.Reader) string {
	var e struct {
		Message string `json:"message"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r, 8192))
	if json.Unmarshal(raw, &e) == nil && e.Message != "" {
		return e.Message
	}
	return strings.TrimSpace(string(raw))
}

// Version 是 GET /version 的子集。
type Version struct {
	Version    string `json:"Version"`
	APIVersion string `json:"ApiVersion"`
	OS         string `json:"Os"`
}

func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.do(ctx, http.MethodGet, "/version", nil, nil, &v)
	return v, err
}

// Port 是容器端口映射。
type Port struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

// EndpointIPAM 是端点的静态地址配置。
type EndpointIPAM struct {
	IPv4Address string `json:"IPv4Address,omitempty"`
}

// Endpoint 是容器在某个网络里的端点。
type Endpoint struct {
	NetworkID  string        `json:"NetworkID"`
	IPAddress  string        `json:"IPAddress"`
	Gateway    string        `json:"Gateway"`
	GwPriority int           `json:"GwPriority"`
	IPAMConfig *EndpointIPAM `json:"IPAMConfig"`
}

// StaticIP 返回端点的静态地址（我们接入时指定的），没有就用当前地址。
func (e Endpoint) StaticIP() string {
	if e.IPAMConfig != nil && e.IPAMConfig.IPv4Address != "" {
		return e.IPAMConfig.IPv4Address
	}
	return e.IPAddress
}

// Container 是 GET /containers/json 的一项。
type Container struct {
	ID              string            `json:"Id"`
	Names           []string          `json:"Names"`
	Image           string            `json:"Image"`
	State           string            `json:"State"`
	Status          string            `json:"Status"`
	Created         int64             `json:"Created"`
	Labels          map[string]string `json:"Labels"`
	Ports           []Port            `json:"Ports"`
	NetworkSettings struct {
		Networks map[string]Endpoint `json:"Networks"`
	} `json:"NetworkSettings"`
}

// Name 返回去掉前导 / 的容器名。
func (c Container) Name() string {
	if len(c.Names) == 0 {
		return strings.TrimPrefix(c.ID, "/")
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// Containers 列出全部容器（含已停止）。
func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	var out []Container
	err := c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}}, nil, &out)
	if out == nil {
		out = []Container{}
	}
	return out, err
}

// ContainerDetail 是 GET /containers/{id}/json 的子集。
type ContainerDetail struct {
	ID      string `json:"Id"`
	Name    string `json:"Name"`
	Created string `json:"Created"`
	Config  struct {
		Image  string            `json:"Image"`
		Env    []string          `json:"Env"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Status string `json:"Status"`
	} `json:"State"`
	HostConfig struct {
		NetworkMode string   `json:"NetworkMode"`
		DNS         []string `json:"Dns"`
		ShmSize     int64    `json:"ShmSize"` // Engine 默认也会填充正数
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]Endpoint `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (c *Client) Inspect(ctx context.Context, idOrName string) (ContainerDetail, error) {
	var d ContainerDetail
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(idOrName)+"/json", nil, nil, &d)
	d.Name = strings.TrimPrefix(d.Name, "/")
	return d, err
}

// Restart 重启容器（只在用户显式请求或开启 restartOnJoin 时调用）。
func (c *Client) Restart(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/restart", url.Values{"t": {"10"}}, nil, nil)
}

// IPAMConfig 是网络的一个地址段。
type IPAMConfig struct {
	Subnet  string `json:"Subnet"`
	Gateway string `json:"Gateway"`
}

// Network 是 GET /networks/{id} 的子集。
type Network struct {
	ID         string            `json:"Id"`
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	EnableIPv6 bool              `json:"EnableIPv6"`
	Internal   bool              `json:"Internal"`
	Options    map[string]string `json:"Options"`
	Labels     map[string]string `json:"Labels"`
	IPAM       struct {
		Config []IPAMConfig `json:"Config"`
	} `json:"IPAM"`
	Containers map[string]struct {
		Name        string `json:"Name"`
		IPv4Address string `json:"IPv4Address"`
	} `json:"Containers"`
}

// Managed 表示网络是 DockFerry 创建的。
func (n Network) Managed() bool { return n.Labels[ManagedLabel] == "true" }

func (c *Client) Network(ctx context.Context, name string) (Network, error) {
	var n Network
	err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil, &n)
	return n, err
}

// Networks 列出全部网络（检查子网冲突用）。
func (c *Client) Networks(ctx context.Context) ([]Network, error) {
	var out []Network
	err := c.do(ctx, http.MethodGet, "/networks", nil, nil, &out)
	return out, err
}

// NetworkSpec 是创建受管网络的参数。
type NetworkSpec struct {
	Name    string
	Bridge  string // 宿主机网桥名（固定下来，nftables 按它匹配），如 df0
	Subnet  string
	Gateway string
}

// CreateNetwork 创建受管 bridge 网络（不启用 IPv6，见 backend-design §6）。
func (c *Client) CreateNetwork(ctx context.Context, s NetworkSpec) (string, error) {
	body := map[string]any{
		"Name":           s.Name,
		"Driver":         "bridge",
		"CheckDuplicate": true,
		"EnableIPv6":     false,
		"IPAM":           map[string]any{"Driver": "default", "Config": []map[string]string{{"Subnet": s.Subnet, "Gateway": s.Gateway}}},
		"Options":        map[string]string{"com.docker.network.bridge.name": s.Bridge},
		"Labels":         map[string]string{ManagedLabel: "true"},
	}
	var out struct {
		ID string `json:"Id"`
	}
	err := c.do(ctx, http.MethodPost, "/networks/create", nil, body, &out)
	return out.ID, err
}

// RemoveNetwork 删除网络；只允许删除带受管标签的网络。
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	n, err := c.Network(ctx, name)
	if err != nil {
		return err
	}
	if !n.Managed() {
		return fmt.Errorf("网络 %s 不是 DockFerry 创建的，拒绝删除", name)
	}
	return c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(n.ID), nil, nil, nil)
}

// Connect 把容器接入网络：ip 非空时固定地址（重启、重建后保持不变，路由规则按它匹配），
// gwPriority 决定默认路由走哪个网络（数值大的优先）。
func (c *Client) Connect(ctx context.Context, network, container, ip string, gwPriority int) error {
	ep := map[string]any{"GwPriority": gwPriority}
	if ip != "" {
		ep["IPAMConfig"] = map[string]string{"IPv4Address": ip}
	}
	return c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil,
		map[string]any{"Container": container, "EndpointConfig": ep}, nil)
}

// Disconnect 把容器移出网络。
func (c *Client) Disconnect(ctx context.Context, network, container string) error {
	return c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/disconnect", nil,
		map[string]any{"Container": container, "Force": false}, nil)
}

// Event 是容器事件流的一条。
type Event struct {
	Action string `json:"Action"`
	Actor  struct {
		ID         string            `json:"ID"`
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
}

// Events 订阅容器的 start / die / destroy 事件，直到 ctx 结束或连接断开。
func (c *Client) Events(ctx context.Context, fn func(Event)) error {
	filters, _ := json.Marshal(map[string][]string{"type": {"container"}, "event": {"start", "die", "destroy", "rename"}})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/events", url.Values{"filters": {string(filters)}}), nil)
	if err != nil {
		return err
	}
	resp, err := c.stream.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Docker 事件流返回 %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			fn(e)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return sc.Err()
}
