package app

import (
	"sync"
	"testing"
	"time"

	"dockferry.local/core/internal/platform/singbox"
)

func TestKernelOptionsWiring(t *testing.T) {
	dir := t.TempDir()
	opts := singbox.Options{DataDir: "unused", FetchAddr: "127.0.0.1:19091"}
	a, err := New(Config{DataDir: dir, Origin: testOrigin, Singbox: opts})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.kernel.DataDir != dir || a.kernel.FetchAddr != opts.FetchAddr {
		t.Fatal("内核应使用面板数据目录，并保留显式指定的下载代理地址")
	}
}

func TestConcurrentCloseWaitsForWorkers(t *testing.T) {
	a, srv := newTestServer(t)
	setupAdmin(t, srv.URL)
	// 模拟收到取消信号后还需要最后一次写库的采集器。
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	a.workers.Go(func() {
		<-a.ctx.Done()
		<-release
		if a.db.DB() == nil {
			t.Error("后台任务退出前数据库已关闭")
		}
	})
	closed := make(chan struct{}, 2)
	for range 2 {
		go func() {
			a.Close()
			closed <- struct{}{}
		}()
	}
	select {
	case <-a.logs.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("后台任务收尾期间未通知日志连接关闭")
	}
	select {
	case <-closed:
		t.Fatal("后台任务尚未退出，Close 已返回")
	default:
	}
	unblock()
	for range 2 {
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("并发关闭未完成")
		}
	}
	if a.db.DB() != nil {
		t.Fatal("关闭完成后数据库仍可用")
	}
}
