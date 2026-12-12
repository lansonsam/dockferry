package dnsfront

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// fakeLoader 是测试用的数据源。
type fakeLoader struct {
	mu      sync.Mutex
	applied Applied
	filters [][]byte
}

func (l *fakeLoader) Applied(context.Context) (Applied, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applied, nil
}

func (l *fakeLoader) Filters(context.Context) ([][]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.filters, nil
}

type kernelFlag struct{ running atomic.Bool }

func (k *kernelFlag) Running() bool { return k.running.Load() }

type clientMap map[string]string

func (c clientMap) NameByIP(ip string) (string, bool) { n, ok := c[ip]; return n, ok }

// fakeUpstream 模拟 sing-box 的 DNS 入站：A 查询返回 answer（TTL 由 ttl 决定），
// 其余类型返回空应答；记录收到的查询次数。
type fakeUpstream struct {
	addr  string
	hits  atomic.Int64
	srv   *dns.Server
	ttl   uint32
	ip    string
	names sync.Map // 收到过的域名
}

func startUpstream(t *testing.T, addr, ip string, ttl uint32) *fakeUpstream {
	t.Helper()
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	u := &fakeUpstream{addr: pc.LocalAddr().String(), ttl: ttl, ip: ip}
	started := make(chan struct{})
	u.srv = &dns.Server{PacketConn: pc, NotifyStartedFunc: func() { close(started) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		u.hits.Add(1)
		u.names.Store(NormalizeDomain(r.Question[0].Name), true)
		m := new(dns.Msg)
		m.SetReply(r)
		if r.Question[0].Qtype == dns.TypeA {
			m.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: u.ttl}, A: net.ParseIP(u.ip).To4()}}
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = u.srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = u.srv.Shutdown() })
	return u
}

func startFront(t *testing.T, upstream string, loader *fakeLoader, kernel KernelState, clients ClientResolver) *Server {
	t.Helper()
	s := New(Options{Listen: "127.0.0.1:0", Upstream: upstream, Timeout: time.Second}, loader, kernel, clients)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.ReloadApplied(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.ReloadFilters(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

func query(t *testing.T, s *Server, name string, qtype uint16) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	c := &dns.Client{Timeout: 3 * time.Second}
	// 服务端先发响应再完成容器归属和日志写入。先订阅，避免断言读到上一次查询。
	_, logged := s.Since(0)
	resp, _, err := c.Exchange(m, s.Addr())
	if err != nil {
		t.Fatalf("query %s: %v", name, err)
	}
	select {
	case <-logged:
	case <-time.After(c.Timeout):
		t.Fatalf("等待 %s 的查询日志超时", name)
	}
	return resp
}

func lastLog(t *testing.T, s *Server) LogEntry {
	t.Helper()
	logs, _ := s.log.since(0, 0)
	if len(logs) == 0 {
		t.Fatal("no query log")
	}
	return logs[len(logs)-1]
}

func TestLocalRecordsAndWildcard(t *testing.T) {
	up := startUpstream(t, "127.0.0.1:0", "203.0.113.9", 300)
	loader := &fakeLoader{applied: Applied{Settings: DefaultSettings(), Records: []Record{
		{Domain: "nas.lan", Type: "A", Value: "192.168.50.31", TTL: 600},
		{Domain: "*.home.lan", Type: "A", Value: "192.168.50.40", TTL: 300},
		{Domain: "ha.home.lan", Type: "A", Value: "192.168.50.41", TTL: 300},
		{Domain: "jellyfin.home.lan", Type: "CNAME", Value: "nas.lan", TTL: 300},
		{Domain: "_acme.home.lan", Type: "TXT", Value: "token-value", TTL: 60},
		{Domain: "v6.lan", Type: "AAAA", Value: "fd00::31", TTL: 60},
	}}}
	s := startFront(t, up.addr, loader, nil, clientMap{"127.0.0.1": "qbittorrent"})

	r := query(t, s, "NAS.lan", dns.TypeA)
	if len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "192.168.50.31" || r.Answer[0].Header().Ttl != 600 {
		t.Fatalf("nas.lan = %v", r.Answer)
	}
	e := lastLog(t, s)
	if e.Status != "ok" || e.Upstream != "本地记录" || e.Domain != "nas.lan" || e.QType != "A" ||
		e.ClientIP != "127.0.0.1" || e.Client == nil || *e.Client != "qbittorrent" || e.Answer != "192.168.50.31" || e.ID == "" || e.Time == 0 {
		t.Fatalf("log = %+v", e)
	}
	// 泛域名：任意层子域名；精确记录优先
	if r := query(t, s, "a.b.home.lan", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "192.168.50.40" {
		t.Fatalf("wildcard = %v", r.Answer)
	}
	if r := query(t, s, "ha.home.lan", dns.TypeA); r.Answer[0].(*dns.A).A.String() != "192.168.50.41" {
		t.Fatalf("exact beats wildcard = %v", r.Answer)
	}
	// 泛域名不含自身：home.lan 走上游
	if r := query(t, s, "home.lan", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "203.0.113.9" {
		t.Fatalf("apex should go upstream = %v", r.Answer)
	}
	// CNAME 继续解析本地目标
	r = query(t, s, "jellyfin.home.lan", dns.TypeA)
	if len(r.Answer) != 2 || r.Answer[0].(*dns.CNAME).Target != "nas.lan." || r.Answer[1].(*dns.A).A.String() != "192.168.50.31" {
		t.Fatalf("cname chase = %v", r.Answer)
	}
	if r := query(t, s, "_acme.home.lan", dns.TypeTXT); len(r.Answer) != 1 || r.Answer[0].(*dns.TXT).Txt[0] != "token-value" {
		t.Fatalf("txt = %v", r.Answer)
	}
	if r := query(t, s, "v6.lan", dns.TypeAAAA); len(r.Answer) != 1 || r.Answer[0].(*dns.AAAA).AAAA.String() != "fd00::31" {
		t.Fatalf("aaaa = %v", r.Answer)
	}
	// 有记录但没有该类型：NODATA，不问上游
	before := up.hits.Load()
	if r := query(t, s, "nas.lan", dns.TypeAAAA); r.Rcode != dns.RcodeSuccess || len(r.Answer) != 0 {
		t.Fatalf("nodata = %v", r)
	}
	if up.hits.Load() != before {
		t.Fatal("局域网域名不应发往上游")
	}
}

func TestBlockingModesAndAllow(t *testing.T) {
	up := startUpstream(t, "127.0.0.1:0", "203.0.113.9", 300)
	content, n, err := ParseFilter("adguard", []byte("! comment\n||ads.example^\n@@||ok.ads.example^\n||x.test^$third-party\n"))
	if err != nil || n != 1 {
		t.Fatalf("parse = %d, %v", n, err)
	}
	set := DefaultSettings()
	set.CustomBlock = []string{"tracker.test", "*.doubleclick.test"}
	set.CustomAllow = []string{"keep.doubleclick.test"}
	loader := &fakeLoader{applied: Applied{Settings: set}, filters: [][]byte{content}}
	s := startFront(t, up.addr, loader, nil, nil)

	for _, d := range []string{"tracker.test", "a.doubleclick.test", "ads.example", "sub.ads.example"} {
		r := query(t, s, d, dns.TypeA)
		if r.Rcode != dns.RcodeNameError {
			t.Fatalf("%s rcode = %s", d, dns.RcodeToString[r.Rcode])
		}
		if e := lastLog(t, s); e.Status != "blocked" || e.Answer != "NXDOMAIN" {
			t.Fatalf("%s log = %+v", d, e)
		}
	}
	// 放行优先：customAllow 和列表自己的 @@ 例外
	for _, d := range []string{"keep.doubleclick.test", "ok.ads.example", "doubleclick.test", "x.test"} {
		if r := query(t, s, d, dns.TypeA); r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
			t.Fatalf("%s should pass: %v", d, r)
		}
	}
	// zero_ip
	set.BlockMode = "zero_ip"
	loader.applied.Settings = set
	if err := s.ReloadApplied(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := query(t, s, "tracker.test", dns.TypeA)
	if r.Rcode != dns.RcodeSuccess || r.Answer[0].(*dns.A).A.String() != "0.0.0.0" {
		t.Fatalf("zero_ip A = %v", r)
	}
	r = query(t, s, "tracker.test", dns.TypeAAAA)
	if r.Answer[0].(*dns.AAAA).AAAA.String() != "::" {
		t.Fatalf("zero_ip AAAA = %v", r)
	}
	// 过滤列表关闭后立即不再拦截
	loader.filters = nil
	if err := s.ReloadFilters(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := query(t, s, "ads.example", dns.TypeA); len(r.Answer) != 1 || r.Answer[0].(*dns.A).A.String() != "203.0.113.9" {
		t.Fatalf("filter removed = %v", r)
	}
	st := s.Stats()
	if st.BlockedToday < 6 || st.QueriesToday < 10 || st.BlockRate <= 0 || st.BlockRate >= 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestCacheHitAndExpiry(t *testing.T) {
	up := startUpstream(t, "127.0.0.1:0", "203.0.113.9", 30)
	loader := &fakeLoader{applied: Applied{Settings: DefaultSettings()}}
	s := startFront(t, up.addr, loader, nil, nil)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	var mu sync.Mutex
	s.SetClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	query(t, s, "cdn.example", dns.TypeA)
	if e := lastLog(t, s); e.Status != "ok" || e.Upstream != "sing-box" {
		t.Fatalf("first = %+v", e)
	}
	advance(10 * time.Second)
	r := query(t, s, "cdn.example", dns.TypeA)
	if e := lastLog(t, s); e.Status != "cached" || e.Upstream != "缓存" {
		t.Fatalf("second = %+v", e)
	}
	if ttl := r.Answer[0].Header().Ttl; ttl != 20 {
		t.Fatalf("remaining ttl = %d", ttl)
	}
	if up.hits.Load() != 1 {
		t.Fatalf("upstream hits = %d", up.hits.Load())
	}
	view := s.Cache("cdn")
	if view.Total != 1 || view.Entries[0].Hits != 1 || view.Entries[0].Answer != "203.0.113.9" || view.Entries[0].TTL != 20 || view.MemoryBytes <= 0 {
		t.Fatalf("cache view = %+v", view)
	}
	if st := s.Stats(); st.CacheEntries != 1 || st.CacheHitRate != 0.5 {
		t.Fatalf("stats = %+v", st)
	}
	// 过期后重新问上游
	advance(25 * time.Second)
	query(t, s, "cdn.example", dns.TypeA)
	if e := lastLog(t, s); e.Status != "ok" || up.hits.Load() != 2 {
		t.Fatalf("after expiry = %+v hits %d", e, up.hits.Load())
	}
	// 清除单个域名 / 全部
	query(t, s, "other.example", dns.TypeA)
	if n := s.ClearCache("cdn.example"); n != 1 {
		t.Fatalf("clear one = %d", n)
	}
	if n := s.ClearCache(""); n != 1 {
		t.Fatalf("clear all = %d", n)
	}
	// 关闭缓存（应用后生效）
	set := DefaultSettings()
	set.CacheEnabled = false
	loader.applied.Settings = set
	_ = s.ReloadApplied(t.Context())
	query(t, s, "cdn.example", dns.TypeA)
	query(t, s, "cdn.example", dns.TypeA)
	if e := lastLog(t, s); e.Status != "ok" || s.Stats().CacheEntries != 0 {
		t.Fatalf("cache disabled = %+v", e)
	}
	// 跨天统计清零
	advance(24 * time.Hour)
	if st := s.Stats(); st.QueriesToday != 0 {
		t.Fatalf("new day stats = %+v", st)
	}
}

func TestDisableCacheRule(t *testing.T) {
	up := startUpstream(t, "127.0.0.1:0", "203.0.113.9", 300)
	loader := &fakeLoader{applied: Applied{Settings: DefaultSettings(), Rules: []Rule{
		{MatchType: "domain_suffix", Values: []string{"nocache.test"}, DisableCache: true},
	}}}
	s := startFront(t, up.addr, loader, nil, nil)
	query(t, s, "a.nocache.test", dns.TypeA)
	query(t, s, "a.nocache.test", dns.TypeA)
	if up.hits.Load() != 2 {
		t.Fatalf("disable_cache rule ignored: hits %d", up.hits.Load())
	}
}

func TestUpstreamDownServfail(t *testing.T) {
	// 找一个没有监听的端口
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	dead := pc.LocalAddr().String()
	pc.Close()
	loader := &fakeLoader{applied: Applied{Settings: DefaultSettings()}}
	k := &kernelFlag{}
	s := startFront(t, dead, loader, k, nil)
	r := query(t, s, "example.com", dns.TypeA)
	if r.Rcode != dns.RcodeServerFailure {
		t.Fatalf("kernel stopped rcode = %s", dns.RcodeToString[r.Rcode])
	}
	if e := lastLog(t, s); e.Status != "error" || !strings.Contains(e.Upstream, "未运行") || e.Answer != "SERVFAIL" {
		t.Fatalf("log = %+v", e)
	}
	// 内核“在运行”但端口没人听：同样 SERVFAIL
	k.running.Store(true)
	r = query(t, s, "example.com", dns.TypeA)
	if r.Rcode != dns.RcodeServerFailure || lastLog(t, s).Status != "error" {
		t.Fatalf("dead upstream = %v", r)
	}
}

func TestFakeIPStatusAndSourceRoute(t *testing.T) {
	main := startUpstream(t, "127.0.0.1:0", "198.18.0.7", 1)
	srcAddr, err := SourceInboundAddr(main.addr, 1)
	if err != nil {
		t.Fatal(err)
	}
	src := startUpstream(t, srcAddr, "203.0.113.50", 60)
	set := DefaultSettings()
	set.FakeIP = []netip.Prefix{netip.MustParsePrefix("198.18.0.0/15")}
	loader := &fakeLoader{applied: Applied{Settings: set, Rules: []Rule{
		{MatchType: "source_ip_cidr", Values: []string{"10.9.9.0/24"}},
		{MatchType: "source_ip_cidr", Values: []string{"127.0.0.1/32"}},
	}}}
	// 第二条来源规则命中 127.0.0.1，应发往端口 +2；第一条不命中
	src2Addr, _ := SourceInboundAddr(main.addr, 2)
	src2 := startUpstream(t, src2Addr, "203.0.113.60", 60)
	s := startFront(t, main.addr, loader, nil, nil)
	r := query(t, s, "video.example", dns.TypeA)
	if r.Answer[0].(*dns.A).A.String() != "203.0.113.60" || src2.hits.Load() != 1 || src.hits.Load() != 0 || main.hits.Load() != 0 {
		t.Fatalf("source route: answer %v main %d src1 %d src2 %d", r.Answer, main.hits.Load(), src.hits.Load(), src2.hits.Load())
	}
	if e := lastLog(t, s); !strings.Contains(e.Upstream, "来源规则 2") {
		t.Fatalf("log upstream = %q", e.Upstream)
	}
	// 去掉来源规则后走主入站，答案在 fakeip 网段内
	loader.applied.Rules = nil
	_ = s.ReloadApplied(t.Context())
	query(t, s, "video.example", dns.TypeA)
	if e := lastLog(t, s); e.Status != "fakeip" || e.Answer != "198.18.0.7" || e.Client != nil {
		t.Fatalf("fakeip log = %+v", e)
	}
}

func TestListenFailureReported(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s := New(Options{Listen: pc.LocalAddr().String()}, &fakeLoader{}, nil, nil)
	if err := s.Start(); err == nil || s.ListenErr() == nil || !strings.Contains(s.ListenErr().Error(), "监听") {
		t.Fatalf("expected listen error, got %v / %v", err, s.ListenErr())
	}
	d := New(Options{}, &fakeLoader{}, nil, nil)
	if err := d.Start(); err != nil || d.ListenErr() != ErrDisabled {
		t.Fatalf("disabled = %v / %v", err, d.ListenErr())
	}
}

func TestTCPQuery(t *testing.T) {
	up := startUpstream(t, "127.0.0.1:0", "203.0.113.9", 60)
	s := startFront(t, up.addr, &fakeLoader{applied: Applied{Settings: DefaultSettings()}}, nil, nil)
	m := new(dns.Msg)
	m.SetQuestion("tcp.example.", dns.TypeA)
	resp, _, err := (&dns.Client{Net: "tcp", Timeout: 3 * time.Second}).Exchange(m, s.Addr())
	if err != nil || len(resp.Answer) != 1 {
		t.Fatalf("tcp = %v, %v", resp, err)
	}
}

func TestParseFilterFormats(t *testing.T) {
	hosts := "# StevenBlack\n127.0.0.1 localhost\n0.0.0.0 ads.one.test ads.two.test # inline\n::1 ip6-localhost\nbad line\n"
	content, n, err := ParseFilter("hosts", []byte(hosts))
	if err != nil || n != 2 || !strings.Contains(string(content), "E ads.one.test") {
		t.Fatalf("hosts = %q %d %v", content, n, err)
	}
	f := newFilterRules()
	f.add(content)
	if !f.blocked("ads.one.test") || f.blocked("x.ads.one.test") || f.blocked("localhost") {
		t.Fatal("hosts 规则是精确匹配")
	}
	ag := "[Adblock Plus 2.0]\n||ad.test^\n||ad.test^\nexample.com##.banner\n/regex/\n|http://x.test/path\nplain.test\n0.0.0.0 h.test\n"
	content, n, err = ParseFilter("adguard", []byte(ag))
	if err != nil || n != 3 {
		t.Fatalf("adguard = %q %d %v", content, n, err)
	}
	if _, _, err := ParseFilter("adguard", []byte("<html>not a list</html>")); err != ErrEmptyFilter {
		t.Fatalf("empty = %v", err)
	}
}
