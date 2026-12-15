package docker

// 容器重建（DNS 注入用）所需的原子操作：原始 inspect、按原始配置创建、改名、停止、启动、删除。
// 用 map 传递配置是因为 Engine API 的创建参数和 inspect 输出基本同构，
// 逐字段映射既冗长又容易在新版本加字段时丢配置；原样拷贝保真度最高。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ContainerInfo 是 GET /containers/{id}/json 里重建需要核对的字段（字段名与 Engine API 一致）。
type ContainerInfo struct {
	ID              string          `json:"Id"`
	Name            string          `json:"Name"`
	Config          ConfigInfo      `json:"Config"`
	HostConfig      HostConfigInfo  `json:"HostConfig"`
	NetworkSettings NetworkSettings `json:"NetworkSettings"`
	State           struct {
		Status string `json:"Status"`
	} `json:"State"`
}

type ConfigInfo struct {
	Image  string            `json:"Image"`
	Labels map[string]string `json:"Labels"`
}

type HostConfigInfo struct {
	NetworkMode string   `json:"NetworkMode"`
	DNS         []string `json:"Dns"`
	AutoRemove  bool     `json:"AutoRemove"`
}

type NetworkSettings struct {
	Networks map[string]EndpointInfo `json:"Networks"`
}

type EndpointInfo struct {
	NetworkID string `json:"NetworkID"`
}

// ContainerInfo 读取容器原始 inspect 的关键字段；Docker 报错保持原样，由调用方决定是否脱敏。
func (c *Client) ContainerInfo(ctx context.Context, idOrName string) (ContainerInfo, error) {
	raw, err := c.RawInspect(ctx, idOrName)
	if err != nil {
		return ContainerInfo{}, err
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ContainerInfo{}, err
	}
	var out ContainerInfo
	if err := json.Unmarshal(b, &out); err != nil {
		return ContainerInfo{}, err
	}
	out.Name = strings.TrimPrefix(out.Name, "/")
	if out.Config.Labels == nil {
		out.Config.Labels = map[string]string{}
	}
	if out.NetworkSettings.Networks == nil {
		out.NetworkSettings.Networks = map[string]EndpointInfo{}
	}
	return out, nil
}

// RawInspect 返回 GET /containers/{id}/json 的原始 JSON（未裁剪）。
func (c *Client) RawInspect(ctx context.Context, idOrName string) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(idOrName)+"/json", nil, nil, &out)
	return out, err
}

// CreateRaw 按 body（Config 拍平 + HostConfig/NetworkingConfig）创建容器，返回新 ID。
func (c *Client) CreateRaw(ctx context.Context, name string, body map[string]any) (string, error) {
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		ID string `json:"Id"`
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", q, body, &out)
	return out.ID, err
}

// Rename 改容器名（运行中也可以）。
func (c *Client) Rename(ctx context.Context, id, name string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/rename", url.Values{"name": {name}}, nil, nil)
}

// Stop 停止容器，超时秒数与 restart 一致用 10。
func (c *Client) Stop(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop", url.Values{"t": {"10"}}, nil, nil)
}

// Start 启动容器。
func (c *Client) Start(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil, nil)
}

// RemoveContainer 删除容器（force 强删运行中的）。匿名卷随容器删除由 Docker 处理，这里不删卷。
func (c *Client) RemoveContainer(ctx context.Context, id string, force bool) error {
	q := url.Values{"v": {"0"}}
	if force {
		q.Set("force", "1")
	}
	return c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), q, nil, nil)
}

// WritableClean 只看是否有写层差异，不记录或返回路径。停止后复核，防止退出时写入。
func (c *Client) WritableClean(ctx context.Context, id string) (bool, error) {
	var changes []json.RawMessage
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/changes", nil, nil, &changes)
	return len(changes) == 0, err
}

// ProbeDNS 用原用户在目标网络内验证网关 53，不调用 shell，不采集容器输出。
// 缺少 nslookup 或退出非零时无法证明可用，保留原容器。
func (c *Client) ProbeDNS(ctx context.Context, id, gateway string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var created struct{ ID string }
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, map[string]any{"Cmd": []string{"nslookup", "example.org.", gateway}}, &created); err != nil {
		return err
	}
	if created.ID == "" {
		return errors.New("探测任务未创建")
	}
	path := "/exec/" + url.PathEscape(created.ID)
	if err := c.do(ctx, http.MethodPost, path+"/start", nil, map[string]any{"Detach": true}, nil); err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		var result struct {
			Running     bool
			ExitCode    *int
			ContainerID string
		}
		if err := c.do(ctx, http.MethodGet, path+"/json", nil, nil, &result); err != nil {
			return err
		}
		if !result.Running {
			if result.ContainerID != id || result.ExitCode == nil || *result.ExitCode != 0 {
				return errors.New("目标网络解析失败")
			}
			return nil
		}
	}
}
