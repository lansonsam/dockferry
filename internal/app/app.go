// Package app 是唯一的组装点：创建共享服务，把它们注入各接口模块，并挂载路由。
// 接口模块之间互不 import；新增模块只需在 modules() 里加一行。
package app

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync"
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
	wizard  *setup.Module
	// wizardMu 是向导的提交边界锁：向导写操作在读锁内全程执行，setup/complete 持写锁完成「校验 → 落盘 → 签发」。
	wizardMu sync.RWMutex
	db       *store.Manager
	kernel   *singbox.Local
	gateway  *gateway.Service
	router   *httpx.Router
	ws       *httpx.WebSockets
	handler  http.Handler
	mounted  []httpx.Module
	// clientIPResolver 是 access 模块的客户端地址解析（可信代理），访问日志复用它记录真实客户端 IP。
	clientIPResolver clientIPResolver

	// 后台任务共享取消信号，数据库要等最后一次流量归档和网关、DNS 订阅退出后才能关闭。
	ctx       context.Context
	stop      context.CancelFunc
	workers   sync.WaitGroup
	closeOnce sync.Once
	traffic   *traffic.Collector

	dns        *dnsfront.Server // 内置 DNS 前端（dns.go）
	dnsInbound string
}

// dependencies 只在组装时传入，避免不同面板共享可变的下载策略和采集周期。
// 采集周期为零时由 traffic.NewCollector 统一提供默认值。
type dependencies struct {
	setupGateway  setup.Gateway
	fetch         func(context.Context, string, netfetch.Options) (*netfetch.Result, error)
	sample, flush time.Duration
}

func New(cfg Config) (*App, error) {
	return newApp(cfg, dependencies{})
}

func newApp(cfg Config, deps dependencies) (*App, error) {
	if deps.fetch == nil {
		deps.fetch = netfetch.Fetch
	}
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
	// 初始化顺序是：数据库迁移并保存 database.json → 写 admin.json。admin.json 存在时保留数据库选择，网关向导是否已完成由凭据中的 setupPending 判断。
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
	cfg.Singbox.DataDir = cfg.DataDir
	a := &App{
		origin: origins, dataDir: cfg.DataDir, singbox: cfg.Singbox, start: time.Now(),
		logs: logbuf.New(), bus: eventbus.New(), session: sessions, db: db,
	}
	if cfg.Singbox.LogSink == nil {
		cfg.Singbox.LogSink = func(level, msg string) {
			a.logs.Add(level, "sing-box", msg)
		}
	}
	a.ctx, a.stop = context.WithCancel(context.Background())
	a.kernel = singbox.NewLocal(cfg.Singbox)
	a.dnsInbound = defaultDNSInbound(cfg.DNSInbound)
	a.gateway = gateway.New(docker.New(cfg.DockerSocket), netfilter.New(), func() (gateway.Store, error) {
		if db := a.db.DB(); db != nil {
			return db, nil
		}
		return nil, store.ErrUnavailable
	}, a.kernel, a.bus, a.logs, gateway.Options{
		DNSPort:  dnsPort(cfg),
		DNSReady: a.dnsReady,
		DNSProbe: a.dnsProbe,
	})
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

	// 流量采集器先于模块创建：容器页的实时速度直接读它。来源 IP → 容器名由 gateway 解析。
	a.traffic = traffic.NewCollector(a.kernel, trafficStore{a.db}, a.gateway, a.logs, deps.sample, deps.flush)
	a.mountHTTP(trusted, cfg.Dev, deps)
	if cfg.AutoStartKernel && sessions.Initialized() {
		a.autoStartKernel(a.ctx)
	}
	a.workers.Go(func() { a.gateway.Run(a.ctx) })
	a.workers.Go(func() { a.traffic.Run(a.ctx) })
	return a, nil
}

// modules 列出全部接口模块。依赖在这里显式注入，是模块之间唯一的"接线图"。
// config 模块只实例化一次：应用流水线的互斥锁在模块实例上，
// 快照恢复和手动应用必须串行，不能让两个实例各锁各的。
func (a *App) modules(deps dependencies, tokenAPI *tokens.Module, accessAPI *access.Module) []httpx.Module {
	resources := resourceStore{a.db}
	configMod := config.New(configStore{a.db}, a.kernel, a.bus, a.logs).SetDNSInbound(a.dnsInbound)
	rulesetsMod := rulesets.New(resources, a.bus, deps.fetch, a.kernel)
	overviewMod := overview.New(buildinfo.Version, a.start, a.dynamicFeatures, gatewayOverview{a})
	setupGateway := deps.setupGateway
	if setupGateway == nil {
		setupGateway = a.gateway
	}
	a.wizard = setup.New(buildinfo.Version, a.session, a.db, a.logs, setupGateway, a.kernel, portCheck{a}, a.origin.Secure(), overviewMod.Features)
	a.wizard.CompletionGate = &a.wizardMu
	subMod := subscriptions.New(resources, deps.fetch, a.bus)
	subMod.WizardAllowed = a.wizard.AllowWizard
	groupMod := groups.New(resources, a.bus, a.kernel)
	groupMod.SelectionGate = configMod.SelectionGate()
	return []httpx.Module{
		// M1 面板
		health.New(),
		version.New(a.kernel),
		a.wizard,
		auth.New(a.session, a.logs, a.bus),
		overviewMod,
		logs.New(a.ws, a.logs),
		// M2 代理配置
		settings.New(resources, a.bus),
		egress.New(a.kernel),
		nodes.New(resources, a.bus, a.kernel),
		subMod,
		groupMod,
		rules.New(resources, a.bus),
		rulesetsMod,
		configMod,
		snapshots.New(configStore{a.db}, configApplier{configMod}),
		core.New(a.start, a.db, a.logs, a.logs, a.kernel, geoRefresher{a.db, rulesetsMod}, a.bus),
		// M3 容器
		containers.New(a.gateway, &containerMonitor{kernel: a.kernel, names: a.gateway, db: trafficStore{a.db}, speeds: a.traffic}, containerDNS{a.dns}),
		network.New(a.gateway),
		// M4 DNS
		dnsservers.New(dnsStore{a.db}, a.bus, a.kernel),
		dnsrules.New(dnsStore{a.db}, a.bus),
		dnsrecords.New(dnsStore{a.db}, a.bus),
		dnsfilters.New(dnsStore{a.db}, a.bus, deps.fetch, a.dns, a.logs),
		dnssettings.New(resources, a.bus, a.dns),
		dnsquerylog.New(a.ws, a.dns),
		// M5 监控
		connections.New(a.ws, a.kernel, a.gateway, a.ctx.Done()),
		traffic.New(a.ws, a.kernel, trafficStore{a.db}, a.ctx.Done()).SetLive(a.traffic),
		events.New(a.ws, a.bus, a.ctx.Done()),
		// M6 运维
		tokenAPI,
		accessAPI,
		backup.New(backupStore{a.db}, a.bus, a.logs, nodes.SecretKeys, buildinfo.Version),
	}
}

// Close 在 HTTP 停止接收请求后调用。WebSocket 已脱离 HTTP 服务，由各频道响应关闭信号。
func (a *App) Close() {
	a.closeOnce.Do(func() {
		a.stop()
		a.dns.Close()
		a.logs.Close()
		a.ws.Drain()
		a.workers.Wait()
		a.db.Close()
	})
}

// LogWriter 返回按行写入面板日志缓冲的 io.Writer，供入口挂载标准库 log 输出，
// 让容器 stdout/stderr 里的启动与运行日志同步出现在面板总日志中。
func (a *App) LogWriter(source string) io.Writer { return a.logs.LineWriter(source) }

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
