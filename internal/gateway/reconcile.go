package gateway

import (
	"context"
	"sync"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/docker"
)

// reconcileLocked 把策略里已加入、但当前不在网络里的容器按固定地址重新接入。
func (s *Service) reconcileLocked(ctx context.Context, cfg NetworkConfig) {
	st, err := s.db()
	if err != nil {
		return
	}
	pols, err := st.ListContainerPolicies(ctx)
	if err != nil {
		return
	}
	list, err := s.docker.Containers(ctx)
	if err != nil {
		return
	}
	byName := map[string]docker.Container{}
	for _, c := range list {
		byName[c.Name()] = c
	}
	for _, p := range pols {
		c, ok := byName[p.Name]
		if !p.Proxied || !ok {
			continue
		}
		if _, in := c.NetworkSettings.Networks[cfg.Name]; in {
			continue
		}
		if err := s.docker.Connect(ctx, cfg.Name, c.ID, p.IP, cfg.GwPriority); err != nil {
			s.logf("重新接入容器 %s 失败：%s", p.Name, err.Error())
			continue
		}
		s.logf("容器 %s 已按固定地址 %s 重新接入代理网络", p.Name, p.IP)
		s.publish(map[string]any{"container": p.Name, "proxied": true})
	}
}

// —— 后台：启动对账 + 事件订阅 ——

// Run 在后台运行直到 ctx 结束：启动时下发规则并对账，之后跟随 Docker 事件
// （容器启动时重新接入 / 自动加入）和配置应用事件（tproxy 端口可能变了，重新下发规则）。
func (s *Service) Run(ctx context.Context) {
	if s.Supported() != nil {
		return
	}
	s.startup(ctx)
	var applied <-chan eventbus.Event
	if s.events != nil {
		ch, cancel := s.events.Subscribe(eventbus.ConfigApplied)
		defer cancel()
		applied = ch
	}
	dockerEvents := make(chan docker.Event, 64)
	// Run 返回时 Docker 事件流也必须已关闭，避免 App 释放资源后还有重连任务。
	var stream sync.WaitGroup
	defer stream.Wait()
	stream.Go(func() {
		for ctx.Err() == nil {
			err := s.docker.Events(ctx, func(e docker.Event) {
				select {
				case dockerEvents <- e:
				default: // 处理不过来时丢弃；下一次列表 / 对账会补上
				}
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				s.logf("Docker 事件流断开（%s），5 秒后重连", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	})
	for {
		select {
		case <-ctx.Done():
			return
		case <-applied:
			s.reapply(ctx)
		case e := <-dockerEvents:
			s.invalidateIPs()
			if e.Action == "start" {
				s.onStart(ctx, e.Actor.ID, e.Actor.Attributes["name"], e.Actor.Attributes)
			}
		}
	}
}

func (s *Service) startup(ctx context.Context) {
	s.networkMu.Lock()
	defer s.networkMu.Unlock()
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return
	}
	if _, err := s.docker.Network(ctx, cfg.Name); err != nil {
		return // 还没创建网络：等用户在向导 / 网络页创建
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.applyRules(ctx, cfg); err != nil {
		s.logf("启动时下发透明代理规则失败：%s", err.Error())
	} else {
		s.logf("透明代理规则已下发（网桥 %s）", cfg.Bridge)
	}
	s.reconcileLocked(ctx, cfg)
}

func (s *Service) reapply(ctx context.Context) {
	s.networkMu.Lock()
	defer s.networkMu.Unlock()
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return
	}
	if _, err := s.docker.Network(ctx, cfg.Name); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.applyRules(ctx, cfg); err != nil {
		s.logf("配置应用后重新下发透明代理规则失败：%s", err.Error())
	}
}

func (s *Service) onStart(ctx context.Context, id, name string, attrs map[string]string) {
	if name == "" {
		return
	}
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return
	}
	st, err := s.db()
	if err != nil {
		return
	}
	pol, err := st.GetContainerPolicy(ctx, name)
	if err == nil {
		if pol.Proxied { // 被重建的容器：按固定地址接回
			s.networkMu.Lock()
			defer s.networkMu.Unlock()
			if current, e := s.networkConfig(ctx); e == nil && current == cfg {
				s.mu.Lock()
				s.reconcileLocked(ctx, cfg)
				s.mu.Unlock()
			}
		}
		return // 用户显式移出过的容器不自动加回
	}
	a, err := s.AutoJoin(ctx)
	if err != nil || !a.Matches(name, attrs) {
		return
	}
	if _, _, err := s.SetProxy(ctx, id, true, a.DefaultOutbound); err != nil {
		s.logf("自动加入容器 %s 失败：%s", name, err.Error())
		return
	}
	s.logf("容器 %s 命中自动加入规则，已加入代理网络", name)
	if a.RestartOnJoin {
		if err := s.Restart(ctx, id); err != nil {
			s.logf("自动加入后重启容器 %s 失败：%s", name, err.Error())
		}
	}
}
