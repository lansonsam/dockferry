// Package eventbus 是模块之间的异步协调通道：发布方不知道谁在订阅。
// 例：nodes 改了草稿 → 发布 DraftChanged → config 模块刷新待应用数；
// config 应用成功 → 发布 ConfigApplied → events 模块推给前端 /ws/events。
package eventbus

import "sync"

// 主题清单。新增主题在这里登记，并在 docs/backend-outline.md 的事件表里补一行。
const (
	DraftChanged          = "config.draft.changed" // 节点/订阅/策略组/规则/规则集/DNS 写入草稿
	ConfigApplied         = "config.applied"       // 草稿已应用到 sing-box
	ConfigApplyFailed     = "config.apply.failed"  // 校验或重载失败，已回滚
	SubscriptionRefreshed = "subscription.refreshed"
	RulesetRefreshed      = "ruleset.refreshed"
	DNSFilterRefreshed    = "dns.filter.refreshed"
	ContainerChanged      = "container.changed"  // 容器启停、加入/移出代理网络
	CoreStateChanged      = "core.state.changed" // 内核启动/崩溃/重启
	SessionRevoked        = "session.revoked"    // 登出、踢下线、改密码
)

type Event struct {
	Topic   string `json:"topic"`
	Payload any    `json:"payload,omitempty"`
}

type Bus struct {
	mu   sync.RWMutex
	subs map[chan Event]map[string]bool // nil 表示订阅全部主题
}

func New() *Bus { return &Bus{subs: make(map[chan Event]map[string]bool)} }

// Subscribe 订阅指定主题（不传即全部）。返回的取消函数必须调用。
func (b *Bus) Subscribe(topics ...string) (<-chan Event, func()) {
	ch := make(chan Event, 32)
	var filter map[string]bool
	if len(topics) > 0 {
		filter = make(map[string]bool, len(topics))
		for _, t := range topics {
			filter[t] = true
		}
	}
	b.mu.Lock()
	b.subs[ch] = filter
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish 非阻塞投递；订阅者处理太慢时丢弃该事件，不拖慢发布方。
func (b *Bus) Publish(topic string, payload any) {
	e := Event{Topic: topic, Payload: payload}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch, filter := range b.subs {
		if filter != nil && !filter[topic] {
			continue
		}
		select {
		case ch <- e:
		default:
		}
	}
}
