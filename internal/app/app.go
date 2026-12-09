// Package app 是唯一的组装点：创建共享服务，把它们注入各接口模块，并挂载路由。
// 接口模块之间互不 import；新增模块只需在 modules() 里加一行。
package app

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"path/filepath"
	"time"

	"dockferry.local/core/internal/api/access"
	"dockferry.local/core/internal/api/auth"
	"dockferry.local/core/internal/api/backup"
	"dockferry.local/core/internal/api/config"
	"dockferry.local/core/internal/api/connections"
	"dockferry.local/core/internal/api/containers"
	"dockferry.local/core/internal/api/core"
	dnsfilters "dockferry.local/core/internal/api/dns/filters"
	dnsquerylog "dockferry.local/core/internal/api/dns/querylog"
	dnsrecords "dockferry.local/core/internal/api/dns/records"
	dnsrules "dockferry.local/core/internal/api/dns/rules"
	dnsservers "dockferry.local/core/internal/api/dns/servers"
	dnssettings "dockferry.local/core/internal/api/dns/settings"
	"dockferry.local/core/internal/api/egress"
	"dockferry.local/core/internal/api/events"
	"dockferry.local/core/internal/api/groups"
	"dockferry.local/core/internal/api/health"
	"dockferry.local/core/internal/api/logs"
	"dockferry.local/core/internal/api/network"
	"dockferry.local/core/internal/api/nodes"
	"dockferry.local/core/internal/api/overview"
	"dockferry.local/core/internal/api/rules"
	"dockferry.local/core/internal/api/rulesets"
	"dockferry.local/core/internal/api/settings"
	"dockferry.local/core/internal/api/setup"
	"dockferry.local/core/internal/api/snapshots"
	"dockferry.local/core/internal/api/subscriptions"
	"dockferry.local/core/internal/api/tokens"
	"dockferry.local/core/internal/api/traffic"
	"dockferry.local/core/internal/api/version"
	"dockferry.local/core/internal/buildinfo"
	"dockferry.local/core/internal/devtools"
	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/gateway"
	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/logbuf"
	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/platform/dnsfront"
	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/platform/netfilter"
	"dockferry.local/core/internal/platform/singbox"
	"dockferry.local/core/internal/session"
	"dockferry.local/core/internal/store"
)

type Config struct {
	Origin  string          // 浏览器访问面板用的 Origin，如 http://localhost:3000
	DataDir string          // 数据目录：admin.json、database.json、默认的 dockferry.db
	Dev     bool            // 开发模式：挂载 /api/v1/_debug API 调试台，并在终端打印每个请求
	Singbox singbox.Options // 本地内核参数；DataDir 由 App 填，其余零值取默认
	// 容器分流（M3，仅 Linux）：Docker socket（空 = DOCKER_HOST 或 /var/run/docker.sock），
	// DNSPort 是 core DNS 前端端口，受管网络的 53 端口劫持到它（0 = 不劫持）。
	DockerSocket string
	DNSPort      int
	// AutoStartKernel：启动时如果有已应用的配置就拉起 sing-box（部署形态下面板重启 / 容器重建后
	// 分流要自动恢复）。测试默认关闭。
	AutoStartKernel bool
	// TrustedProxies 是受信转发代理的地址或网段（访问控制据此决定是否读 X-Forwarded-For）。
	TrustedProxies []string

	DNSListen  string // 内置 DNS 前端监听地址（UDP+TCP）；空串不监听（测试默认）
	DNSInbound string // sing-box dns-in 监听地址（前端转发目标）；空串用 127.0.0.1:1054
}

type App struct {
	origin  *httpx.Origins
	dataDir string
	singbox singbox.Options
	start   time.Time
	logs    *logbuf.Buffer
	bus     *eventbus.Bus
	session *session.Store
	db      *store.Manager
	kernel  *singbox.Local
	gateway *gateway.Service
	router  *httpx.Router
	handler http.Handler
	tokens  *tokens.Module // 同时是 Router 的令牌校验器
	access  *access.Module // 同时是最外层的来源过滤

	// 后台任务（流量归档）随 App 启停：ctx 取消即是面板关闭信号，长连接据此退出。
	ctx     context.Context
	stop    context.CancelFunc
	bgDone  chan struct{}
	traffic *traffic.Collector

	dns        *dnsfront.Server // 内置 DNS 前端（dns.go）
	dnsInbound string
	dnsStop    func()
}

// 流量采集周期；集成测试在同包内调小。
var (
	trafficSample = 2 * time.Second
	trafficFlush  = 30 * time.Second
)

func New(cfg Config) (*App, error) {
	origins, err := httpx.ParseOrigins(cfg.Origin)
	if err != nil {
		return nil, err
	}
	var trusted []netip.Prefix
	for _, s := range cfg.TrustedProxies {
		p, err := access.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies 里的 %q 不是合法的地址或网段", s)
		}
		trusted = append(trusted, p)
	}
	sessions, err := session.Open(filepath.Join(cfg.DataDir, "admin.json"), origins.Secure())
	if err != nil {
		return nil, fmt.Errorf("load administrator: %w", err)
	}
	db, err := store.NewManager(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	// 初始化顺序是：数据库迁移并保存 database.json → 写 admin.json。admin.json 是“初始化完成”的唯一标志。
	discarded := false
	if sessions.Initialized() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := db.OpenExisting(ctx)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("open database: %w", err)
		}
	} else if discarded, err = db.DiscardIncomplete(); err != nil {
		return nil, fmt.Errorf("discard incomplete setup: %w", err)
	}
	a := &App{
		origin: origins, dataDir: cfg.DataDir, singbox: cfg.Singbox, start: time.Now(),
		logs: logbuf.New(), bus: eventbus.New(), session: sessions, db: db,
		bgDone: make(chan struct{}),
	}
	a.ctx, a.stop = context.WithCancel(context.Background())
	a.kernel = singbox.NewLocal(singbox.Options{
		DataDir: cfg.DataDir, Binary: cfg.Singbox.Binary, Args: cfg.Singbox.Args,
		ClashAPI: cfg.Singbox.ClashAPI, ReadyWait: cfg.Singbox.ReadyWait,
		TestURL: cfg.Singbox.TestURL, DelayMs: cfg.Singbox.DelayMs, EchoAPIs: cfg.Singbox.EchoAPIs,
	})
	a.dnsInbound = defaultDNSInbound(cfg.DNSInbound)
	a.gateway = gateway.New(docker.New(cfg.DockerSocket), netfilter.New(), func() (gateway.Store, error) {
		if db := a.db.DB(); db != nil {
			return db, nil
		}
		return nil, store.ErrUnavailable
	}, a.kernel, a.bus, a.logs, gateway.Options{DNSPort: dnsPort(cfg)})
	if err := a.gateway.Supported(); err != nil {
		a.logs.Info("core", "面板服务已启动；容器分流不可用："+err.Error())
	} else {
		a.logs.Info("core", "面板服务已启动；容器分流已启用")
	}
	a.startDNS(cfg)
	if discarded {
		const msg = "检测到上次初始化未完成（数据库已选择但管理员密码未保存），已撤销数据库选择，请重新初始化"
		log.Print(msg)
		a.logs.Info("core", msg)
	}

	a.tokens = tokens.New(tokensStore{db}, a.logs)
	a.access = access.New(settingsStore{db}, sessions, trusted)
	mux := http.NewServeMux()
	a.router = httpx.NewRouter(mux, sessions)
	a.router.UseTokens(a.tokens)
	// 流量采集器先于模块创建：容器页的实时速度直接读它。来源 IP → 容器名由 gateway 解析。
	a.traffic = traffic.NewCollector(a.kernel, trafficStore{a.db}, a.gateway, a.logs, trafficSample, trafficFlush)
	for _, m := range a.modules() {
		m.Mount(a.router.For(m.Name()))
	}
	if cfg.Dev {
		devtools.Mount(mux, origins.String(), a.router.Routes)
		a.logs.Info("core", "开发模式：API 调试台已启用 "+devtools.Path)
	}
	// 没有任何模块认领的路径：/api/v1 与 /ws 下先鉴权再 501，其余 404。
	mux.HandleFunc("/api/v1/", a.router.RequireSession(httpx.NotImplemented))
	mux.HandleFunc("/ws/", a.router.RequireSession(httpx.NotImplemented))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "接口不存在")
	})
	a.handler = httpx.ClientGate(a.access, a.middleware(mux))
	if cfg.AutoStartKernel && sessions.Initialized() {
		a.autoStartKernel(a.ctx)
	}
	go a.gateway.Run(a.ctx)
	if cfg.Dev {
		a.handler = devtools.AccessLog(a.handler, mux, a.router.Routes, log.Default())
	}
	go func() {
		defer close(a.bgDone)
		a.traffic.Run(a.ctx)
	}()
	return a, nil
}

// modules 列出全部接口模块。依赖在这里显式注入，是模块之间唯一的"接线图"。
// config 模块只实例化一次：应用流水线的互斥锁在模块实例上，
// 快照恢复和手动应用必须串行，不能让两个实例各锁各的。
func (a *App) modules() []httpx.Module {
	configMod := config.New(configStore{a.db}, a.kernelInstance(), a.bus, a.logs).SetDNSInbound(a.dnsInbound)
	rulesetsMod := rulesets.New(rulesetsStore{a.db}, a.bus, func(ctx context.Context, url string, opts netfetch.Options) (*netfetch.Result, error) {
		return rulesetFetch(ctx, url, opts)
	}, a.kernelInstance())
	return []httpx.Module{
		// M1 面板
		health.New(),
		version.New(a.kernelInstance()),
		setup.New(buildinfo.Version, a.session, a.db, a.logs, a.gateway, a.kernelInstance()),
		auth.New(a.session, a.logs, a.bus),
		overview.New(buildinfo.Version, a.start, a.dynamicFeatures, gatewayOverview{a}),
		logs.New(a.origin, a.logs, a.session),
		// M2 代理配置
		settings.New(settingsStore{a.db}, a.bus),
		egress.New(a.kernelInstance()),
		nodes.New(nodesStore{a.db}, a.bus, a.kernelInstance()),
		subscriptions.New(subscriptionsStore{a.db}, subscriptionFetch, a.bus),
		groups.New(groupsStore{a.db}, a.bus, a.kernelInstance()),
		rules.New(rulesStore{a.db}, a.bus),
		rulesetsMod,
		configMod,
		snapshots.New(configStore{a.db}, configApplier{configMod}),
		core.New(a.start, a.db, a.logs, a.logs, a.kernelInstance(), geoRefresher{a.db, rulesetsMod}, a.bus),
		// M3 容器
		containers.New(a.gateway, &containerMonitor{kernel: a.kernel, names: a.gateway, db: trafficStore{a.db}, speeds: a.traffic}, containerDNS{a.dns}),
		network.New(a.gateway),
		// M4 DNS
		dnsservers.New(dnsStore{a.db}, a.bus, a.kernelInstance()),
		dnsrules.New(dnsStore{a.db}, a.bus),
		dnsrecords.New(dnsStore{a.db}, a.bus),
		dnsfilters.New(dnsStore{a.db}, a.bus, func(ctx context.Context, url string, opts netfetch.Options) (*netfetch.Result, error) {
			return dnsFetch(ctx, url, opts)
		}, a.dns, a.logs),
		dnssettings.New(settingsStore{a.db}, a.bus, a.dns),
		dnsquerylog.New(a.origin, a.dns, a.session),
		// M5 监控
		connections.New(a.origin, a.kernelInstance(), a.gateway, a.session, a.ctx.Done()),
		traffic.New(a.origin, a.kernelInstance(), trafficStore{a.db}, a.session, a.ctx.Done()),
		events.New(a.origin, a.bus, a.session, a.ctx.Done()),
		// M6 运维
		a.tokens,
		a.access,
		backup.New(backupStore{a.db}, a.bus, a.logs, nodes.SecretKeys, buildinfo.Version),
	}
}

func (a *App) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Next 转发时会改变 Host；只信任配置允许的浏览器 Origin（见 httpx.Origins）。
		// 只带 Bearer 令牌、不带 Cookie 的请求来自脚本，不做 Origin 校验（理由见 httpx.BearerOnly）。
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !httpx.BearerOnly(r) && !a.origin.Allow(r.Header.Get("Origin")) {
			httpx.WriteError(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "请求来源不允许")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) Handler() http.Handler { return a.handler }

// Routes 返回所有模块注册的路由（含占位），用于启动日志和测试。
func (a *App) Routes() []httpx.RouteInfo { return a.router.Routes() }

// Close 通知所有长连接退出（在 http.Server.Shutdown 之前调用）；
// 先等流量采集器写完最后一批，再关数据库。可重复调用。
func (a *App) Close() {
	a.closeDNS()
	a.stop()
	<-a.bgDone
	a.logs.Close()
	a.db.Close()
}

// Database 返回数据库状态（不含连接串），用于启动日志。
func (a *App) Database() (store.Status, string) {
	if db := a.db.DB(); db != nil {
		return a.db.Status(), db.Describe()
	}
	return a.db.Status(), ""
}

// dynamicFeatures 是依赖运行环境的功能：容器分流只在 Linux + 可用的 Docker 上出现。
func (a *App) dynamicFeatures() []string {
	if a.gateway.Supported() == nil {
		return []string{"containers"}
	}
	return nil
}

// autoStartKernel 用上次成功应用的活跃配置启动内核（同步执行，几秒内完成）：
// 网关对账要读内核实际的 tproxy 端口，必须在它之前。失败只记日志，不阻止面板启动。
func (a *App) autoStartKernel(ctx context.Context) {
	if !a.kernel.Available() {
		return
	}
	data, err := a.kernel.ActiveConfig(ctx)
	if err != nil || len(data) == 0 {
		return
	}
	start, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.kernel.Restart(start); err != nil {
		msg := "启动时拉起 sing-box 失败：" + err.Error()
		log.Print(msg)
		a.logs.Info("core", msg)
		return
	}
	a.logs.Info("core", "已用上次应用的配置启动 sing-box")
	a.bus.Publish(eventbus.CoreStateChanged, map[string]any{"running": true})
}

// kernel 返回共享的本地内核实例（在 New 里装配，DataDir 已注入）。
// 所有模块共用一个实例——Running/StartedAt/Select 看到的是同一个内核进程。
func (a *App) kernelInstance() *singbox.Local { return a.kernel }

