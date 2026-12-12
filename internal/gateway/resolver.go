package gateway

import (
	"context"
	"time"
)

// —— 来源 IP → 容器名（DNS 查询日志、连接列表、流量归档用）——

func (s *Service) rememberIPs(list []ContainerView) {
	m := map[string]string{}
	for _, c := range list {
		for _, n := range c.Networks {
			if n.IP != "" {
				m[n.IP] = c.Name
			}
		}
	}
	s.ipMu.Lock()
	s.ipName, s.ipAt = m, time.Now()
	s.ipMu.Unlock()
}

func (s *Service) invalidateIPs() {
	s.ipMu.Lock()
	s.ipAt = time.Time{}
	s.ipMu.Unlock()
}

// NameByIP 把来源 IP 映射为容器名；缓存 15 秒，Docker 事件到来时失效。
func (s *Service) NameByIP(ip string) (string, bool) {
	if s.Supported() != nil {
		return "", false
	}
	s.ipMu.Lock()
	fresh := time.Since(s.ipAt) < 15*time.Second
	name, ok := s.ipName[ip]
	s.ipMu.Unlock()
	if fresh {
		return name, ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.Containers(ctx); err != nil {
		// Docker 不可用：沿用旧映射并推迟重试，避免采集器每条连接都去等 3 秒超时。
		s.ipMu.Lock()
		s.ipAt = time.Now()
		name, ok = s.ipName[ip]
		s.ipMu.Unlock()
		return name, ok
	}
	s.ipMu.Lock()
	defer s.ipMu.Unlock()
	name, ok = s.ipName[ip]
	return name, ok
}
