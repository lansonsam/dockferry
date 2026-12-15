package app

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/store"
)

// M4 DNS 的装配：core 内置 DNS 前端（platform/dnsfront）+ dns/* 模块的存储适配。
//
// 数据流：客户端 → 前端（Config.DNSListen，默认 0.0.0.0:1053）→ sing-box dns-in（Config.DNSInbound，
// 默认 127.0.0.1:1054，由 config 生成器写进配置）。
// 前端的记录 / 设置 / 规则在 config.applied 后从已应用修订重新加载（应用后生效）；
// 过滤列表由 dns/filters 模块写入后直接通知前端重载（立即生效）。

// dnsStore 适配 dns/servers、rules、records、filters 四个模块的 Store 和 dnsfront.Loader，
// 延迟解析数据库连接（同 resourceStore）。
type dnsStore struct {
	mgr *store.Manager
}

func (s dnsStore) ListDNSServers(ctx context.Context) ([]store.DNSServer, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.DNSServer, error) { return db.ListDNSServers(ctx) })
}

func (s dnsStore) GetDNSServer(ctx context.Context, id string) (store.DNSServer, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSServer, error) { return db.GetDNSServer(ctx, id) })
}

func (s dnsStore) CreateDNSServer(ctx context.Context, in store.NewDNSServer) (store.DNSServer, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.DNSServer, int64, error) { return db.CreateDNSServer(ctx, in) })
}

func (s dnsStore) UpdateDNSServer(ctx context.Context, id string, expect store.DNSServer, in store.NewDNSServer) (store.DNSServer, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.DNSServer, int64, error) { return db.UpdateDNSServer(ctx, id, expect, in) })
}

func (s dnsStore) DeleteDNSServer(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteDNSServer(ctx, id) })
}

func (s dnsStore) ListDNSRules(ctx context.Context) ([]store.DNSRule, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.DNSRule, error) { return db.ListDNSRules(ctx) })
}

func (s dnsStore) GetDNSRule(ctx context.Context, id string) (store.DNSRule, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSRule, error) { return db.GetDNSRule(ctx, id) })
}

func (s dnsStore) CreateDNSRule(ctx context.Context, in store.NewDNSRule) (store.DNSRule, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.DNSRule, int64, error) { return db.CreateDNSRule(ctx, in) })
}

func (s dnsStore) UpdateDNSRule(ctx context.Context, id string, expect store.DNSRule, in store.NewDNSRule) (store.DNSRule, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.DNSRule, int64, error) { return db.UpdateDNSRule(ctx, id, expect, in) })
}

func (s dnsStore) DeleteDNSRule(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteDNSRule(ctx, id) })
}

func (s dnsStore) ReorderDNSRules(ctx context.Context, ids []string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.ReorderDNSRules(ctx, ids) })
}

func (s dnsStore) ListDNSRecords(ctx context.Context) ([]store.DNSRecord, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.DNSRecord, error) { return db.ListDNSRecords(ctx) })
}

func (s dnsStore) GetDNSRecord(ctx context.Context, id string) (store.DNSRecord, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSRecord, error) { return db.GetDNSRecord(ctx, id) })
}

func (s dnsStore) CreateDNSRecord(ctx context.Context, in store.NewDNSRecord) (store.DNSRecord, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.DNSRecord, int64, error) { return db.CreateDNSRecord(ctx, in) })
}

func (s dnsStore) UpdateDNSRecord(ctx context.Context, id string, expect store.DNSRecord, in store.NewDNSRecord) (store.DNSRecord, int64, error) {
	return withRevision(s.mgr, func(db *store.DB) (store.DNSRecord, int64, error) { return db.UpdateDNSRecord(ctx, id, expect, in) })
}

func (s dnsStore) DeleteDNSRecord(ctx context.Context, id string) (int64, error) {
	return withDB(s.mgr, func(db *store.DB) (int64, error) { return db.DeleteDNSRecord(ctx, id) })
}

func (s dnsStore) ImportDNSRecords(ctx context.Context, items []store.NewDNSRecord) (int, int, int64, error) {
	db, err := currentDB(s.mgr)
	if err != nil {
		return 0, 0, 0, err
	}
	return db.ImportDNSRecords(ctx, items)
}

func (s dnsStore) ListDNSFilters(ctx context.Context) ([]store.DNSFilter, error) {
	return withDB(s.mgr, func(db *store.DB) ([]store.DNSFilter, error) { return db.ListDNSFilters(ctx) })
}

func (s dnsStore) GetDNSFilter(ctx context.Context, id string) (store.DNSFilter, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSFilter, error) { return db.GetDNSFilter(ctx, id) })
}

func (s dnsStore) CreateDNSFilter(ctx context.Context, in store.NewDNSFilter) (store.DNSFilter, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSFilter, error) { return db.CreateDNSFilter(ctx, in) })
}

func (s dnsStore) UpdateDNSFilter(ctx context.Context, id string, expect store.DNSFilter, in store.NewDNSFilter) (store.DNSFilter, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSFilter, error) { return db.UpdateDNSFilter(ctx, id, expect, in) })
}

func (s dnsStore) DeleteDNSFilter(ctx context.Context, id string) error {
	return execDB(s.mgr, func(db *store.DB) error { return db.DeleteDNSFilter(ctx, id) })
}

func (s dnsStore) UpdateDNSFilterRefresh(ctx context.Context, expected store.DNSFilter, content []byte, entries int) (store.DNSFilter, error) {
	return withDB(s.mgr, func(db *store.DB) (store.DNSFilter, error) {
		return db.UpdateDNSFilterRefresh(ctx, expected, content, entries)
	})
}

// Filters 实现 dnsfront.Loader：已启用过滤列表的规范化内容。
func (s dnsStore) Filters(ctx context.Context) ([][]byte, error) {
	return withDB(s.mgr, func(db *store.DB) ([][]byte, error) { return db.EnabledDNSFilterContents(ctx) })
}

// Applied 实现 dnsfront.Loader：从最近一次成功应用的修订（config_revisions.source）
// 读出本地记录、DNS 规则和 DNS 设置。读的是已应用状态而不是草稿表——
// 草稿里还没应用的改动不能提前在前端生效。从未应用过时返回默认设置。
func (s dnsStore) Applied(ctx context.Context) (dnsfront.Applied, error) {
	out := dnsfront.Applied{Settings: dnsfront.DefaultSettings()}
	raw, err := withDB(s.mgr, func(db *store.DB) ([]byte, error) { return db.AppliedSource(ctx) })
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	return parseAppliedSource(raw)
}

// parseAppliedSource 解析 config 模块的资源导出格式（internal/api/config/source.go）。
func parseAppliedSource(raw []byte) (dnsfront.Applied, error) {
	out := dnsfront.Applied{Settings: dnsfront.DefaultSettings()}
	var doc struct {
		Tables struct {
			Records []struct {
				Domain  string  `json:"domain"`
				Type    string  `json:"type"`
				Value   string  `json:"value"`
				TTL     float64 `json:"ttl"`
				Enabled any     `json:"enabled"`
			} `json:"dns_records"`
			Rules []struct {
				MatchType    string   `json:"match_type"`
				Values       []string `json:"match_values"`
				DisableCache any      `json:"disable_cache"`
				Enabled      any      `json:"enabled"`
			} `json:"dns_rules"`
			Settings struct {
				DNS *struct {
					BlockMode    string   `json:"blockMode"`
					CustomBlock  []string `json:"customBlock"`
					CustomAllow  []string `json:"customAllow"`
					CacheEnabled *bool    `json:"cacheEnabled"`
					CacheSize    *float64 `json:"cacheSize"`
					FakeIP       *struct {
						Enabled    bool   `json:"enabled"`
						Inet4Range string `json:"inet4Range"`
						Inet6Range string `json:"inet6Range"`
					} `json:"fakeip"`
				} `json:"dns"`
			} `json:"settings"`
		} `json:"tables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out, err
	}
	for _, r := range doc.Tables.Records {
		if truthy(r.Enabled) {
			out.Records = append(out.Records, dnsfront.Record{Domain: r.Domain, Type: r.Type, Value: r.Value, TTL: uint32(max(r.TTL, 0))})
		}
	}
	for _, r := range doc.Tables.Rules {
		if truthy(r.Enabled) {
			out.Rules = append(out.Rules, dnsfront.Rule{MatchType: r.MatchType, Values: r.Values, DisableCache: truthy(r.DisableCache)})
		}
	}
	if d := doc.Tables.Settings.DNS; d != nil {
		if d.BlockMode != "" {
			out.Settings.BlockMode = d.BlockMode
		}
		out.Settings.CustomBlock, out.Settings.CustomAllow = d.CustomBlock, d.CustomAllow
		if d.CacheEnabled != nil {
			out.Settings.CacheEnabled = *d.CacheEnabled
		}
		if d.CacheSize != nil {
			out.Settings.CacheSize = int(*d.CacheSize)
		}
		if d.FakeIP != nil && d.FakeIP.Enabled {
			for _, r := range []string{d.FakeIP.Inet4Range, d.FakeIP.Inet6Range} {
				if p, err := netip.ParsePrefix(r); err == nil {
					out.Settings.FakeIP = append(out.Settings.FakeIP, p.Masked())
				}
			}
		}
	}
	return out, nil
}

// truthy：导出里的布尔列是 true/false；更早的数据可能是 0/1。缺省视为启用。
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case bool:
		return t
	case float64:
		return t != 0
	}
	return false
}

// kernelWatch 缓存内核是否在运行，供 DNS 前端逐条查询判断。
// 不直接调用 singbox.Local.Running：应用配置时它会等内核换入的锁，DNS 查询不能跟着卡住。
type kernelWatch struct {
	running atomic.Bool
}

func (k *kernelWatch) Running() bool { return k.running.Load() }

// startDNS 创建并启动 DNS 前端、首次加载数据、订阅 config.applied。监听失败不阻止面板启动，
// 但会写进终端和面板日志，/dns/stats 返回 503 并带上原因。
func (a *App) startDNS(cfg Config) {
	watch := &kernelWatch{}
	a.dns = dnsfront.New(dnsfront.Options{Listen: cfg.DNSListen, Upstream: a.dnsInbound}, dnsStore{a.db}, watch, a.gateway)
	if err := a.dns.Start(); err != nil {
		log.Printf("%v", err)
		a.logs.Info("dns", err.Error())
	} else if addr := a.dns.Addr(); addr != "" {
		a.logs.Info("dns", "DNS 前端已监听 "+addr+"，转发到 sing-box "+a.dnsInbound)
	}
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	a.reloadDNS(ctx, true, true)
	cancel()

	watch.running.Store(a.kernel.Running())
	events, unsubscribe := a.bus.Subscribe(eventbus.ConfigApplied)
	a.workers.Go(func() {
		defer unsubscribe()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-a.ctx.Done():
				return
			case _, ok := <-events:
				if !ok {
					return
				}
				ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
				a.reloadDNS(ctx, true, false)
				cancel()
				watch.running.Store(a.kernel.Running())
			case <-tick.C:
				watch.running.Store(a.kernel.Running())
			}
		}
	})
}

func (a *App) reloadDNS(ctx context.Context, applied, filters bool) {
	if a.db.DB() == nil {
		return // 尚未初始化：没有记录也没有过滤列表
	}
	if applied {
		if err := a.dns.ReloadApplied(ctx); err != nil && a.ctx.Err() == nil {
			a.logs.Info("dns", "DNS 前端加载已应用配置失败："+err.Error())
		}
	}
	if filters {
		if err := a.dns.ReloadFilters(ctx); err != nil {
			a.logs.Info("dns", "DNS 前端加载过滤列表失败："+err.Error())
		}
	}
}

// dnsReady 报告网关 DNS 服务是否真实就绪：有有效监听端口、监听已启动且 DNS 前端在运行。
// 容器 DNS 注入重建前必须通过，否则注入后容器无法解析域名。
func (a *App) dnsReady() (bool, string) {
	if a.dns == nil {
		return false, "DNS 前端未创建"
	}
	if err := a.dns.ListenErr(); err != nil {
		return false, err.Error()
	}
	addr := a.dns.Addr()
	if addr == "" {
		return false, "DNS 前端未监听"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false, "DNS 前端监听地址无效"
	}
	if n, convErr := strconv.Atoi(port); convErr != nil || n <= 0 {
		return false, "DNS 前端监听端口无效"
	}
	return true, ""
}

// dnsProbe 验证 DNS 前端真能处理查询：向监听地址发一条 DNS 查询并收到应答。
// 用于在注入 DNS 前确认网关 DNS 路径可用；失败时容器 DNS 注入会被拒绝 / 回滚。
func (a *App) dnsProbe(ctx context.Context, gateway string, expectedPort int) error {
	if a.dns == nil {
		return errors.New("DNS 前端未创建")
	}
	addr := a.dns.Addr()
	if addr == "" {
		return errors.New("DNS 前端未监听")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("DNS 前端监听地址无效")
	}
	if port != strconv.Itoa(expectedPort) || host != "" && host != "0.0.0.0" && host != "::" && host != gateway {
		return errors.New("DNS 监听地址或端口与网关不符")
	}
	target := net.JoinHostPort(gateway, port)
	return probeDNSAnswer(ctx, target)
}

func probeDNSAnswer(ctx context.Context, target string) error {
	c := &dns.Client{Net: "udp", Timeout: 2 * time.Second}
	m := new(dns.Msg)
	m.SetQuestion("example.org.", dns.TypeA)
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	answer, _, err := c.ExchangeContext(pctx, m, target)
	if err != nil || answer == nil || answer.Rcode != dns.RcodeSuccess || answer.Truncated || len(answer.Question) != 1 || answer.Question[0] != m.Question[0] {
		return errors.New("DNS 未返回成功应答")
	}
	for _, rr := range answer.Answer {
		if a, ok := rr.(*dns.A); ok && a.Hdr.Name == m.Question[0].Name && a.A.IsGlobalUnicast() {
			return nil
		}
	}
	return errors.New("DNS 无有效地址")
}

// DNSStatus 返回 DNS 前端的监听地址和状态，用于启动日志。
func (a *App) DNSStatus() (addr, upstream string, err error) {
	return a.dns.Addr(), a.dnsInbound, a.dns.ListenErr()
}

func defaultDNSInbound(addr string) string {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return dnsfront.DefaultUpstream
	}
	return addr
}

// dnsPort 是受管网络 53 端口要劫持到的本机端口：显式配置的 DNSPort 优先，否则取 DNS 前端监听端口
// （前端没启用时为 0，不劫持，容器按自己的 DNS 配置解析）。
func dnsPort(cfg Config) int {
	if cfg.DNSPort > 0 {
		return cfg.DNSPort
	}
	if cfg.DNSListen == "" {
		return 0
	}
	_, p, err := net.SplitHostPort(cfg.DNSListen)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}
