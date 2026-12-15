// DockFerry 控制面入口：读取配置（internal/conf：环境变量 > conf.yaml > 默认值）、组装 internal/app、启动和优雅关闭 HTTP 服务。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dockferry.local/core/internal/app"
	"dockferry.local/core/internal/buildinfo"
	"dockferry.local/core/internal/conf"
	"dockferry.local/core/internal/devtools"
	"dockferry.local/core/internal/platform/singbox"
)

func run() error {
	// 数据目录在 conf 里已转成绝对路径并打印出来，避免在别的目录启动时误以为数据丢了。
	cfg, err := conf.Load(os.Getenv)
	if err != nil {
		return err
	}
	addr, origin, dataDir, dev := cfg.Addr, cfg.Origin, cfg.DataDir, cfg.Dev
	a, err := app.New(app.Config{
		Origin: origin, DataDir: dataDir, Dev: dev, TrustedProxies: cfg.TrustedProxies,
		Singbox:         singbox.Options{Binary: cfg.Singbox, ClashAPI: cfg.ClashAPI, MirrorStderr: true},
		AutoStartKernel: true,
		DNSListen:       cfg.DNSListen, DNSInbound: cfg.DNSInbound,
	})
	if err != nil {
		return err
	}
	// 先让 HTTP 请求收尾，再释放它们依赖的数据库。监听失败也要清理后台任务。
	defer a.Close()
	// 标准库 log 同时输出到 stderr（docker logs）和面板总日志，避免镜像里有日志但面板总日志看不到。
	log.SetOutput(io.MultiWriter(os.Stderr, a.LogWriter("core")))
	defer log.SetOutput(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Addr: addr, Handler: a.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		// Include request reading, the 15s setup database budget, and time to save credentials and respond.
		WriteTimeout: 35 * time.Second, IdleTimeout: time.Minute,
	}
	done := make(chan error, 1)
	banner(a, cfg)
	if dev {
		log.Printf("开发模式：API 调试台 %s%s（经 Next 转发，复用面板登录）", origin, devtools.Path)
	}
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
			return fmt.Errorf("shutdown: %w", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// banner 打印版本、构建哈希、配置来源、内核和数据库状态。
func banner(a *app.App, cfg *conf.Config) {
	bi := buildinfo.Get()
	dirty := ""
	if bi.Dirty {
		dirty = "（工作区有未提交改动）"
	}
	log.Printf("DockFerry %s  构建 %s%s  %s %s", bi.Version, bi.CommitShort, dirty, bi.GoVersion, bi.Platform)
	if cfg.File != "" {
		log.Printf("配置文件：%s", cfg.File)
	} else {
		log.Printf("配置文件：无（没有 %s，使用默认值和环境变量）", conf.DefaultPath)
	}
	log.Printf("dev: %t", cfg.Dev)
	if cfg.Singbox != "" {
		log.Printf("sing-box 内核：%s（Clash API %s）", cfg.Singbox, cfg.ClashAPI)
	} else {
		log.Printf("sing-box 内核：按 PATH 查找（Clash API %s）", cfg.ClashAPI)
	}
	switch addr, upstream, err := a.DNSStatus(); {
	case err == nil:
		log.Printf("DNS 前端：监听 %s（UDP+TCP），转发到 sing-box %s", addr, upstream)
	default:
		log.Printf("DNS 前端：%v", err)
	}
	log.Printf("数据目录：%s", cfg.DataDir)
	if st, desc := a.Database(); st.Ready {
		log.Printf("数据库：%s", desc)
	} else if st.Locked {
		log.Printf("数据库：%s（由环境变量指定，等待初始化）", st.Driver)
	} else {
		log.Printf("数据库：未初始化（在初始化向导中选择 sqlite 或 postgres）")
	}
	log.Printf("监听 http://%s，面板来源 %s，%d 条路由", cfg.Addr, cfg.Origin, len(a.Routes()))
}

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		bi := buildinfo.Get()
		dirty := ""
		if bi.Dirty {
			dirty = " (dirty)"
		}
		fmt.Printf("DockFerry %s\ncommit:  %s%s\nbuilt:   %s\ngo:      %s %s\n",
			bi.Version, bi.Commit, dirty, bi.BuildTime, bi.GoVersion, bi.Platform)
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
