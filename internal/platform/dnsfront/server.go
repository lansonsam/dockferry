// Package dnsfront 是 core 内置的 DNS 前端：客户端（局域网设备、容器）把 DNS 指向它，
// 它在本地处理记录、过滤和缓存，其余查询转发给 sing-box 的 DNS 入站做分流解析。
//
// sing-box 不提供查询日志和缓存列表的 API，所以查询日志、统计、缓存、过滤、本地记录
// 都在这里实现，数据是真实计数（进程内，重启清零）。
//
// 处理顺序：本地记录 → 自定义放行（customAllow）→ 过滤（customBlock + 已启用的过滤列表）
// → 缓存 → 转发 sing-box。内核没运行或转发失败返回 SERVFAIL，日志 status=error。
//
// 数据来源（由 Loader 注入）：
//   - 本地记录、DNS 设置、DNS 规则取**已应用**的配置（应用后生效，与面板“保存为草稿”一致）；
//   - 过滤列表是运行时数据，增删改和刷新后立即重载。
package dnsfront

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
)

// Record 是一条本地记录（dns_records 的启用行）。
type Record struct {
	Domain string // 可带 *. 前缀
	Type   string // A / AAAA / CNAME / TXT
	Value  string
	TTL    uint32
}

// Rule 是一条启用的 DNS 分流规则（只用来判断来源规则和 disableCache）。
type Rule struct {
	MatchType    string
	Values       []string
	DisableCache bool
}

// Settings 是前端用到的 DNS 设置（dnsConfigSchema 的子集）。
type Settings struct {
	BlockMode    string // nxdomain / zero_ip
	CustomBlock  []string
	CustomAllow  []string
	CacheEnabled bool
	CacheSize    int
	FakeIP       []netip.Prefix // 启用 FakeIP 时的 inet4Range / inet6Range；用于日志 status=fakeip
}

// DefaultSettings 是从未应用过配置时的设置（与 dns/settings 模块的默认值一致）。
func DefaultSettings() Settings {
	return Settings{BlockMode: "nxdomain", CacheEnabled: true, CacheSize: 4096}
}

// Applied 是最近一次应用的配置里前端需要的部分。
type Applied struct {
	Records  []Record
	Rules    []Rule
	Settings Settings
}

// Loader 读取前端的数据。
type Loader interface {
	// Applied 返回已应用配置里的记录、规则和设置；从未应用过时返回零值和 DefaultSettings。
	Applied(ctx context.Context) (Applied, error)
	// Filters 返回已启用过滤列表的规范化内容（ParseFilter 的输出）。
	Filters(ctx context.Context) ([][]byte, error)
}

// ClientResolver 把客户端 IP 映射成容器名；由容器模块实现，可为 nil。
type ClientResolver interface {
	NameByIP(ip string) (string, bool)
}

// KernelState 报告 sing-box 是否在运行；可为 nil（总是尝试转发）。
type KernelState interface {
	Running() bool
}

// Options 是前端参数。
type Options struct {
	Listen   string        // 监听地址（UDP+TCP）；空串表示不监听
	Upstream string        // sing-box dns-in 地址，默认 DefaultUpstream
	Timeout  time.Duration // 单次转发超时，默认 5 秒
}

// ErrDisabled：没有配置监听地址。
var ErrDisabled = errors.New("DNS 前端未启用（dns_listen 为空）")

type sourceRoute struct {
	prefixes []netip.Prefix
	addr     string
	label    string
}

// appliedState 是 Applied 编译后的查找结构，整体替换（atomic）。
type appliedState struct {
	exact     map[string][]Record
	wild      map[string][]Record // *.x 的 x
	allow     *domainSet
	block     *domainSet
	blockMode string
	cacheOn   bool
	fakeip    []netip.Prefix
	sources   []sourceRoute
	noCache   []Rule
}

type stats struct {
	day         string
	queries     int64
	blocked     int64
	lookups     int64
	hits        int64
	durationSum float64
	durationN   int64
}

// Stats 对应 dnsStatsSchema。
type Stats struct {
	QueriesToday int64   `json:"queriesToday"`
	BlockedToday int64   `json:"blockedToday"`
	BlockRate    float64 `json:"blockRate"`
	CacheHitRate float64 `json:"cacheHitRate"`
	CacheEntries int     `json:"cacheEntries"`
	AvgLatencyMs float64 `json:"avgLatencyMs"`
}

// CacheView 对应 dnsCacheSchema。
type CacheView struct {
	Total       int          `json:"total"`
	HitRate     float64      `json:"hitRate"`
	MemoryBytes int          `json:"memoryBytes"`
	Entries     []CacheEntry `json:"entries"`
}

type Server struct {
	opts    Options
	loader  Loader
	kernel  KernelState
	clients ClientResolver
	now     func() time.Time

	applied atomic.Pointer[appliedState]
	filters atomic.Pointer[filterRules]
	cache   *cache
	log     *queryLog

	statsMu sync.Mutex
	st      stats

	mu        sync.Mutex
	udp       *dns.Server
	tcp       *dns.Server
	listenErr error
	addr      string
}

// New 创建前端（未监听）；loader 必须非空，kernel、clients 可为 nil。
func New(opts Options, loader Loader, kernel KernelState, clients ClientResolver) *Server {
	if opts.Upstream == "" {
		opts.Upstream = DefaultUpstream
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 5 * time.Second
	}
	s := &Server{opts: opts, loader: loader, kernel: kernel, clients: clients, now: time.Now, log: newQueryLog()}
	def := DefaultSettings()
	s.cache = newCache(def.CacheSize, func() time.Time { return s.now() })
	s.applied.Store(s.compile(Applied{Settings: def}))
	s.filters.Store(newFilterRules())
	s.listenErr = ErrDisabled
	return s
}

// SetClock 替换时钟（测试缓存过期和跨天统计用）。
func (s *Server) SetClock(now func() time.Time) { s.now = now }

// Upstream 返回 sing-box DNS 入站地址。
func (s *Server) Upstream() string { return s.opts.Upstream }

// Start 监听 UDP 和 TCP。Listen 为空时不监听（ListenErr 返回 ErrDisabled）。
// 监听失败返回错误并记下原因（/dns/stats 据此明确报错，不静默）。
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opts.Listen == "" {
		s.listenErr = ErrDisabled
		return nil
	}
	pc, ln, err := listenBoth(s.opts.Listen)
	if err != nil {
		s.listenErr = fmt.Errorf("DNS 前端监听 %s 失败：%w", s.opts.Listen, err)
		return s.listenErr
	}
	h := dns.HandlerFunc(s.serve)
	var started sync.WaitGroup
	started.Add(2)
	notify := func() { started.Done() }
	s.udp = &dns.Server{PacketConn: pc, Handler: h, NotifyStartedFunc: notify}
	s.tcp = &dns.Server{Listener: ln, Handler: h, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, NotifyStartedFunc: notify}
	s.addr = pc.LocalAddr().String()
	s.listenErr = nil
	for _, srv := range []*dns.Server{s.udp, s.tcp} {
		go func() {
			if err := srv.ActivateAndServe(); err != nil {
				log.Printf("DNS 前端停止服务：%v", err)
			}
		}()
	}
	// 等两个服务都进入循环再返回：否则紧接着的 Close 会因“尚未启动”关不掉监听。
	started.Wait()
	return nil
}

// listenBoth 在同一个地址上监听 UDP 和 TCP。端口写 0 时让系统分配端口，再在另一种协议上绑同一端口，
// 冲突就换顺序重试（Windows 上 Hyper-V 保留端口段常让一种协议分到的端口在另一种上不可用）。
func listenBoth(addr string) (net.PacketConn, net.Listener, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, nil, err
	}
	tries := 1
	if port == "0" {
		tries = 40
	}
	for i := 0; ; i++ {
		var pc net.PacketConn
		var ln net.Listener
		if i%2 == 0 {
			if ln, err = net.Listen("tcp", addr); err != nil {
				return nil, nil, err
			}
			if pc, err = net.ListenPacket("udp", ln.Addr().String()); err == nil {
				return pc, ln, nil
			}
			ln.Close()
		} else {
			if pc, err = net.ListenPacket("udp", addr); err != nil {
				return nil, nil, err
			}
			if ln, err = net.Listen("tcp", pc.LocalAddr().String()); err == nil {
				return pc, ln, nil
			}
			pc.Close()
		}
		if i+1 >= tries {
			return nil, nil, err
		}
	}
}

// Addr 返回实际监听地址；未监听时为空。
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// ListenErr 返回监听状态：nil 表示正在服务。
func (s *Server) ListenErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listenErr
}

// Close 停止监听并通知查询日志的长连接退出。
func (s *Server) Close() {
	s.mu.Lock()
	for _, srv := range []*dns.Server{s.udp, s.tcp} {
		if srv != nil {
			_ = srv.Shutdown()
		}
	}
	s.udp, s.tcp, s.addr = nil, nil, ""
	if s.listenErr == nil {
		s.listenErr = errors.New("DNS 前端已停止")
	}
	s.mu.Unlock()
	s.log.close()
}

// ReloadApplied 重新加载已应用的记录、规则和设置，并清空缓存
// （上游分流可能变了，旧应答不能再用）。失败时保留旧数据。
func (s *Server) ReloadApplied(ctx context.Context) error {
	a, err := s.loader.Applied(ctx)
	if err != nil {
		return err
	}
	st := s.compile(a)
	s.applied.Store(st)
	size := a.Settings.CacheSize
	if !a.Settings.CacheEnabled {
		size = 0
	}
	s.cache.setCapacity(size)
	s.cache.clear("")
	return nil
}

// ReloadFilters 重新加载已启用的过滤列表；立即生效。失败时保留旧数据。
func (s *Server) ReloadFilters(ctx context.Context) error {
	contents, err := s.loader.Filters(ctx)
	if err != nil {
		return err
	}
	f := newFilterRules()
	for _, c := range contents {
		f.add(c)
	}
	s.filters.Store(f)
	return nil
}

func (s *Server) compile(a Applied) *appliedState {
	st := &appliedState{
		exact: map[string][]Record{}, wild: map[string][]Record{},
		allow: newDomainSet(), block: newDomainSet(),
		blockMode: a.Settings.BlockMode, cacheOn: a.Settings.CacheEnabled && a.Settings.CacheSize > 0,
		fakeip: a.Settings.FakeIP,
	}
	for _, r := range a.Records {
		d := NormalizeDomain(r.Domain)
		r.Type = strings.ToUpper(r.Type)
		if rest, ok := strings.CutPrefix(d, "*."); ok {
			st.wild[rest] = append(st.wild[rest], r)
		} else {
			st.exact[d] = append(st.exact[d], r)
		}
	}
	for _, p := range a.Settings.CustomAllow {
		st.allow.addPattern(p)
	}
	for _, p := range a.Settings.CustomBlock {
		st.block.addPattern(p)
	}
	k := 0
	for _, r := range a.Rules {
		if r.DisableCache {
			st.noCache = append(st.noCache, r)
		}
		if r.MatchType != "source_ip_cidr" {
			continue
		}
		k++
		addr, err := SourceInboundAddr(s.opts.Upstream, k)
		if err != nil {
			continue
		}
		route := sourceRoute{addr: addr, label: fmt.Sprintf("sing-box（来源规则 %d）", k)}
		for _, v := range r.Values {
			if p, err := parsePrefix(v); err == nil {
				route.prefixes = append(route.prefixes, p)
			}
		}
		st.sources = append(st.sources, route)
	}
	return st
}

func parsePrefix(v string) (netip.Prefix, error) {
	v = strings.TrimSpace(v)
	if !strings.Contains(v, "/") {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return netip.Prefix{}, err
		}
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(v)
	return p.Masked(), err
}

// lookupRecords 找本地记录：精确匹配优先，其次最具体的 *. 泛域名。
func (st *appliedState) lookupRecords(domain string) ([]Record, bool) {
	if rs, ok := st.exact[domain]; ok {
		return rs, true
	}
	for d := domain; ; {
		i := strings.IndexByte(d, '.')
		if i < 0 {
			return nil, false
		}
		d = d[i+1:]
		if rs, ok := st.wild[d]; ok {
			return rs, true
		}
	}
}

func (st *appliedState) cacheDisabledFor(domain string, client netip.Addr) bool {
	for _, r := range st.noCache {
		for _, v := range r.Values {
			v = strings.ToLower(strings.TrimSpace(v))
			switch r.MatchType {
			case "domain":
				if domain == NormalizeDomain(v) {
					return true
				}
			case "domain_suffix":
				v = strings.TrimPrefix(NormalizeDomain(v), ".")
				if domain == v || strings.HasSuffix(domain, "."+v) {
					return true
				}
			case "domain_keyword":
				if v != "" && strings.Contains(domain, v) {
					return true
				}
			case "source_ip_cidr":
				if p, err := parsePrefix(v); err == nil && client.IsValid() && p.Contains(client) {
					return true
				}
			default:
				// geosite / rule_set 的内容前端不知道：保守起见，有这类禁用缓存规则时一律不缓存。
				return true
			}
		}
	}
	return false
}

func (st *appliedState) upstreamFor(client netip.Addr, def string) (addr, label string) {
	if client.IsValid() {
		for _, r := range st.sources {
			for _, p := range r.prefixes {
				if p.Contains(client) {
					return r.addr, r.label
				}
			}
		}
	}
	return def, "sing-box"
}

func (st *appliedState) isFakeIP(m *dns.Msg) bool {
	if len(st.fakeip) == 0 || m == nil {
		return false
	}
	for _, rr := range m.Answer {
		var ip net.IP
		switch v := rr.(type) {
		case *dns.A:
			ip = v.A
		case *dns.AAAA:
			ip = v.AAAA
		default:
			continue
		}
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		for _, p := range st.fakeip {
			if p.Contains(a.Unmap()) {
				return true
			}
		}
	}
	return false
}

// serve 处理一次查询并记日志。
func (s *Server) serve(w dns.ResponseWriter, req *dns.Msg) {
	start := s.now()
	clientIP := remoteIP(w.RemoteAddr())
	if len(req.Question) == 0 {
		m := new(dns.Msg)
		m.SetRcode(req, dns.RcodeFormatError)
		_ = w.WriteMsg(m)
		return
	}
	q := req.Question[0]
	domain := NormalizeDomain(q.Name)
	qtype := dns.TypeToString[q.Qtype]
	if qtype == "" {
		qtype = fmt.Sprintf("TYPE%d", q.Qtype)
	}
	resp, upstream, status := s.resolve(req, domain, q.Qtype, clientIP)
	resp.Id = req.Id
	if w.LocalAddr().Network() == "udp" {
		resp.Truncate(udpSize(req))
	}
	_ = w.WriteMsg(resp)

	dur := float64(s.now().Sub(start).Microseconds()) / 1000
	dur = math.Round(dur*10) / 10
	entry := LogEntry{
		Time: start.UnixMilli(), Domain: domain, QType: qtype, Upstream: upstream,
		DurationMs: dur, Answer: answerText(resp), Status: status,
	}
	if clientIP.IsValid() {
		entry.ClientIP = clientIP.String()
		if s.clients != nil {
			if name, ok := s.clients.NameByIP(entry.ClientIP); ok {
				entry.Client = &name
			}
		}
	}
	s.log.add(entry)
	s.count(status, dur)
}

func udpSize(req *dns.Msg) int {
	if opt := req.IsEdns0(); opt != nil && opt.UDPSize() > dns.MinMsgSize {
		return int(opt.UDPSize())
	}
	return dns.MinMsgSize
}

func remoteIP(a net.Addr) netip.Addr {
	if a == nil {
		return netip.Addr{}
	}
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// resolve 按“本地记录 → 放行 → 过滤 → 缓存 → 转发”处理，返回应答、上游说明和日志状态。
func (s *Server) resolve(req *dns.Msg, domain string, qtype uint16, client netip.Addr) (*dns.Msg, string, string) {
	st := s.applied.Load()
	if m, ok := s.localAnswer(st, req, domain, qtype, client, 0); ok {
		return m, "本地记录", "ok"
	}
	if !st.allow.match(domain) && (st.block.match(domain) || s.filters.Load().blocked(domain)) {
		return blockedReply(req, st.blockMode, qtype), "过滤", "blocked"
	}
	qtypeText := dns.TypeToString[qtype]
	useCache := st.cacheOn && !st.cacheDisabledFor(domain, client)
	if useCache {
		m, hit := s.cache.get(domain, qtypeText)
		s.countLookup(hit)
		if hit {
			rcode := m.Rcode // SetReply 会把 rcode 改成 NOERROR，缓存的 NXDOMAIN 要保留
			m.SetReply(req)
			m.Rcode = rcode
			return m, "缓存", "cached"
		}
	}
	m, label, err := s.forward(st, req, client)
	if err != nil {
		fail := new(dns.Msg)
		fail.SetRcode(req, dns.RcodeServerFailure)
		return fail, label, "error"
	}
	if m.Rcode == dns.RcodeServerFailure || m.Rcode == dns.RcodeRefused {
		return m, label, "error"
	}
	if useCache {
		s.cache.put(domain, qtypeText, m)
	}
	if st.isFakeIP(m) {
		return m, label, "fakeip"
	}
	return m, label, "ok"
}

func (s *Server) forward(st *appliedState, req *dns.Msg, client netip.Addr) (*dns.Msg, string, error) {
	addr, label := st.upstreamFor(client, s.opts.Upstream)
	if s.kernel != nil && !s.kernel.Running() {
		return nil, "sing-box（未运行）", errors.New("kernel not running")
	}
	out := req.Copy()
	c := &dns.Client{Net: "udp", Timeout: s.opts.Timeout, UDPSize: 4096}
	m, _, err := c.Exchange(out, addr)
	if err == nil && m.Truncated {
		c.Net = "tcp"
		m, _, err = c.Exchange(out, addr)
	}
	if err != nil {
		return nil, label, err
	}
	return m, label, nil
}

// localAnswer 用本地记录作答。域名有记录但没有所查类型时返回空应答（NODATA），
// 不再问上游——局域网域名不应泄漏到外部 DNS。CNAME 记录会继续解析目标。
func (s *Server) localAnswer(st *appliedState, req *dns.Msg, domain string, qtype uint16, client netip.Addr, depth int) (*dns.Msg, bool) {
	recs, ok := st.lookupRecords(domain)
	if !ok || depth > 5 {
		return nil, false
	}
	m := new(dns.Msg)
	m.SetReply(req)
	m.Authoritative = true
	m.RecursionAvailable = true
	name := dns.Fqdn(domain)
	want := dns.TypeToString[qtype]
	var cname *Record
	for i := range recs {
		r := recs[i]
		if r.Type == "CNAME" {
			cname = &recs[i]
		}
		if r.Type != want {
			continue
		}
		if rr := recordRR(name, r); rr != nil {
			m.Answer = append(m.Answer, rr)
		}
	}
	if len(m.Answer) == 0 && cname != nil && qtype != dns.TypeCNAME {
		rr := recordRR(name, *cname)
		if rr == nil {
			return m, true
		}
		m.Answer = append(m.Answer, rr)
		target := NormalizeDomain(cname.Value)
		sub := new(dns.Msg)
		sub.SetQuestion(dns.Fqdn(target), qtype)
		sub.RecursionDesired = true
		if t, ok := s.localAnswer(st, sub, target, qtype, client, depth+1); ok {
			m.Answer = append(m.Answer, t.Answer...)
		} else if up, _, err := s.forward(st, sub, client); err == nil {
			m.Answer = append(m.Answer, up.Answer...)
		}
	}
	return m, true
}

func recordRR(name string, r Record) dns.RR {
	hdr := dns.RR_Header{Name: name, Class: dns.ClassINET, Ttl: r.TTL}
	switch r.Type {
	case "A":
		a, err := netip.ParseAddr(r.Value)
		if err != nil || !a.Is4() {
			return nil
		}
		hdr.Rrtype = dns.TypeA
		return &dns.A{Hdr: hdr, A: net.IP(a.AsSlice())}
	case "AAAA":
		a, err := netip.ParseAddr(r.Value)
		if err != nil || !a.Is6() {
			return nil
		}
		hdr.Rrtype = dns.TypeAAAA
		return &dns.AAAA{Hdr: hdr, AAAA: net.IP(a.AsSlice())}
	case "CNAME":
		hdr.Rrtype = dns.TypeCNAME
		return &dns.CNAME{Hdr: hdr, Target: dns.Fqdn(NormalizeDomain(r.Value))}
	case "TXT":
		hdr.Rrtype = dns.TypeTXT
		return &dns.TXT{Hdr: hdr, Txt: splitTXT(r.Value)}
	}
	return nil
}

// splitTXT 按 255 字节切分（单个字符串的上限）。
func splitTXT(v string) []string {
	out := []string{}
	for len(v) > 255 {
		out = append(out, v[:255])
		v = v[255:]
	}
	return append(out, v)
}

func blockedReply(req *dns.Msg, mode string, qtype uint16) *dns.Msg {
	m := new(dns.Msg)
	if mode != "zero_ip" {
		m.SetRcode(req, dns.RcodeNameError)
		return m
	}
	m.SetReply(req)
	name := req.Question[0].Name
	hdr := dns.RR_Header{Name: name, Class: dns.ClassINET, Ttl: 60}
	switch qtype {
	case dns.TypeA:
		hdr.Rrtype = dns.TypeA
		m.Answer = []dns.RR{&dns.A{Hdr: hdr, A: net.IPv4zero.To4()}}
	case dns.TypeAAAA:
		hdr.Rrtype = dns.TypeAAAA
		m.Answer = []dns.RR{&dns.AAAA{Hdr: hdr, AAAA: net.IPv6zero}}
	}
	return m
}

// answerText 把应答概括成一行：答案的数据部分用逗号连接；非成功应答写 rcode。
func answerText(m *dns.Msg) string {
	if m == nil {
		return ""
	}
	if m.Rcode != dns.RcodeSuccess {
		return dns.RcodeToString[m.Rcode]
	}
	parts := []string{}
	for _, rr := range m.Answer {
		switch v := rr.(type) {
		case *dns.A:
			parts = append(parts, v.A.String())
		case *dns.AAAA:
			parts = append(parts, v.AAAA.String())
		case *dns.CNAME:
			parts = append(parts, strings.TrimSuffix(v.Target, "."))
		case *dns.TXT:
			parts = append(parts, strings.Join(v.Txt, ""))
		default:
			text := rr.String()
			hdr := rr.Header().String()
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(text, hdr)))
		}
	}
	return strings.Join(parts, ", ")
}

func (s *Server) rollDay() {
	day := s.now().Format("2006-01-02")
	if s.st.day != day {
		s.st = stats{day: day}
	}
}

func (s *Server) count(status string, dur float64) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	s.rollDay()
	s.st.queries++
	if status == "blocked" {
		s.st.blocked++
	}
	s.st.durationSum += dur
	s.st.durationN++
}

func (s *Server) countLookup(hit bool) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	s.rollDay()
	s.st.lookups++
	if hit {
		s.st.hits++
	}
}

func ratio(a, b int64) float64 {
	if b == 0 {
		return 0
	}
	return math.Round(float64(a)/float64(b)*10000) / 10000
}

// Stats 返回今日统计（本地时区自然日；进程内计数，重启清零）。
func (s *Server) Stats() Stats {
	s.statsMu.Lock()
	s.rollDay()
	st := s.st
	s.statsMu.Unlock()
	avg := 0.0
	if st.durationN > 0 {
		avg = math.Round(st.durationSum/float64(st.durationN)*10) / 10
	}
	return Stats{
		QueriesToday: st.queries, BlockedToday: st.blocked, BlockRate: ratio(st.blocked, st.queries),
		CacheHitRate: ratio(st.hits, st.lookups), CacheEntries: s.cache.len(), AvgLatencyMs: avg,
	}
}

// Cache 返回缓存视图；q 非空时按域名子串过滤，条目最多 500 条（按命中数）。
func (s *Server) Cache(q string) CacheView {
	entries, total, bytes := s.cache.snapshot(strings.ToLower(strings.TrimSpace(q)), 500)
	return CacheView{Total: total, HitRate: s.Stats().CacheHitRate, MemoryBytes: bytes, Entries: entries}
}

// ClearCache 清空缓存（domain 为空）或某个域名的全部类型，返回删除条数。
func (s *Server) ClearCache(domain string) int { return s.cache.clear(NormalizeDomain(domain)) }

// Since 返回 seq 大于 cursor 的查询日志（cursor 为 0 时最多最近 200 条）和新日志通知通道。
func (s *Server) Since(cursor uint64) ([]LogEntry, <-chan struct{}) {
	limit := 0
	if cursor == 0 {
		limit = 200
	}
	return s.log.since(cursor, limit)
}

// Done 在前端关闭时关闭，/ws/dns 据此退出。
func (s *Server) Done() <-chan struct{} { return s.log.stop }

// RecentByClient 返回解析为该容器名的最近查询（新的在前），最多 limit 条。
func (s *Server) RecentByClient(name string, limit int) []LogEntry { return s.log.byClient(name, limit) }

// TopDomains 返回 since（毫秒时间戳）之后查询次数最多的域名（来自最近 2000 条查询日志）。
func (s *Server) TopDomains(since int64, limit int) []DomainCount { return s.log.topDomains(since, limit) }
