package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/store"
)

func (s *Service) validOutbound(ctx context.Context, outbound string) error {
	if outbound == "rule" || outbound == "direct" {
		return nil
	}
	st, err := s.db()
	if err != nil {
		return err
	}
	groups, err := st.ListGroups(ctx)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.Tag == outbound {
			return nil
		}
	}
	return fail(ErrInvalid, "出站「%s」不存在（可选：跟随规则、直连或已有策略组）", outbound)
}

// SetProxy 把容器加入或移出代理网络（立即生效），并记录它的出站。
// 返回草稿修订号：出站变化会改变生成的配置，需要应用（0 表示配置不变）。
func (s *Service) SetProxy(ctx context.Context, id string, enabled bool, outbound string) (ContainerView, int64, error) {
	if err := s.Supported(); err != nil {
		return ContainerView{}, 0, err
	}
	if outbound == "" {
		outbound = "rule"
	}
	if err := s.validOutbound(ctx, outbound); err != nil {
		return ContainerView{}, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return ContainerView{}, 0, err
	}
	d, err := s.docker.Inspect(ctx, id)
	if errors.Is(err, docker.ErrNotFound) {
		return ContainerView{}, 0, fail(ErrNotFound, "容器不存在")
	}
	if err != nil {
		return ContainerView{}, 0, err
	}
	mode := d.HostConfig.NetworkMode
	if enabled && (mode == "host" || strings.HasPrefix(mode, "container:") || mode == "none") {
		return ContainerView{}, 0, fail(ErrInvalid, "容器使用 %s 网络模式，不能加入代理网络", mode)
	}
	st, err := s.db()
	if err != nil {
		return ContainerView{}, 0, err
	}
	pol, err := st.GetContainerPolicy(ctx, d.Name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return ContainerView{}, 0, err
	}
	pol.Name = d.Name
	ep, connected := d.NetworkSettings.Networks[cfg.Name]
	if enabled {
		n, err := s.docker.Network(ctx, cfg.Name)
		if errors.Is(err, docker.ErrNotFound) {
			return ContainerView{}, 0, fail(ErrConflict, "代理网络 %s 不存在，请先在网络页创建或修复", cfg.Name)
		}
		if err != nil {
			return ContainerView{}, 0, err
		}
		if !n.Managed() {
			return ContainerView{}, 0, fail(ErrConflict, "网络 %s 不是 DockFerry 创建的", cfg.Name)
		}
		ip := ep.StaticIP()
		if !connected {
			if ip, err = s.allocate(ctx, cfg, n, pol); err != nil {
				return ContainerView{}, 0, err
			}
			if err := s.docker.Connect(ctx, cfg.Name, d.ID, ip, cfg.GwPriority); err != nil {
				return ContainerView{}, 0, fmt.Errorf("加入代理网络失败: %w", err)
			}
			// 核对实际状态再报成功
			chk, err := s.docker.Inspect(ctx, d.ID)
			got, ok := chk.NetworkSettings.Networks[cfg.Name]
			if err != nil || !ok || got.StaticIP() != ip {
				return ContainerView{}, 0, fmt.Errorf("加入代理网络后核对失败（期望地址 %s）", ip)
			}
		}
		pol.Proxied, pol.IP = true, ip
	} else {
		if connected {
			if err := s.docker.Disconnect(ctx, cfg.Name, d.ID); err != nil {
				return ContainerView{}, 0, fmt.Errorf("移出代理网络失败: %w", err)
			}
			chk, err := s.docker.Inspect(ctx, d.ID)
			if _, still := chk.NetworkSettings.Networks[cfg.Name]; err != nil || still {
				return ContainerView{}, 0, errors.New("移出代理网络后核对失败：容器仍在网络里")
			}
		}
		pol.Proxied = false // 保留 IP：再次加入时用回同一个地址
	}
	pol.Outbound = outbound
	verb := "加入"
	if !enabled {
		verb = "移出"
	}
	rev, err := st.SaveContainerPolicy(ctx, pol, fmt.Sprintf("容器 %s %s代理网络，出站 %s", d.Name, verb, outboundLabel(outbound)))
	if err != nil {
		return ContainerView{}, 0, fmt.Errorf("容器已%s代理网络，但保存策略失败: %w", verb, err)
	}
	if rev > 0 && s.events != nil {
		s.events.Publish(eventbus.DraftChanged, map[string]any{"revision": rev})
	}
	s.logf("容器 %s 已%s代理网络（%s）", d.Name, verb, outboundLabel(outbound))
	s.publish(map[string]any{"container": d.Name, "proxied": enabled})
	s.invalidateIPs()
	list, err := s.Containers(ctx)
	if err != nil {
		return ContainerView{}, rev, err
	}
	for _, c := range list {
		if c.ID == d.ID {
			return c, rev, nil
		}
	}
	return ContainerView{}, rev, fail(ErrNotFound, "容器不存在")
}

func outboundLabel(o string) string {
	switch o {
	case "rule":
		return "跟随规则"
	case "direct":
		return "直连"
	}
	return o
}

// allocate 选一个固定地址：优先用策略里记过的（没被别的容器占用），否则取子网里最小的空闲地址。
// 所有策略里记过的地址都保留，保证容器重新加入时地址不变。
func (s *Service) allocate(ctx context.Context, cfg NetworkConfig, n docker.Network, pol store.ContainerPolicy) (string, error) {
	p, err := netip.ParsePrefix(cfg.Subnet)
	if err != nil {
		return "", err
	}
	used := map[netip.Addr]string{}
	if gw, err := netip.ParseAddr(cfg.Gateway); err == nil {
		used[gw] = "网关"
	}
	for _, c := range n.Containers {
		if a, err := netip.ParsePrefix(c.IPv4Address); err == nil {
			used[a.Addr()] = c.Name
		}
	}
	for name, other := range s.policies(ctx) {
		if a, err := netip.ParseAddr(other.IP); err == nil && name != pol.Name {
			if _, taken := used[a]; !taken {
				used[a] = name
			}
		}
	}
	if a, err := netip.ParseAddr(pol.IP); err == nil && p.Contains(a) {
		if owner, taken := used[a]; !taken {
			return a.String(), nil
		} else if owner == pol.Name {
			return a.String(), nil
		}
	}
	last := lastAddr(p)
	for a := p.Addr().Next(); a.IsValid() && a.Less(last); a = a.Next() {
		if _, taken := used[a]; !taken {
			return a.String(), nil
		}
	}
	return "", fail(ErrConflict, "代理网络 %s 的地址已用完", cfg.Subnet)
}
