// Package gateway 编排 M3 容器分流：受管代理网络（dockferry-net）、透明代理规则、
// 容器加入 / 移出、自动加入、启动时的对账，以及来源 IP → 容器名的查询。
//
// 它不是接口模块：api/containers、api/network、api/setup 通过各自的窄接口使用它，
// 由 internal/app 注入（模块之间不互相 import）。
//
// 立即生效的操作（创建网络、加入 / 移出容器）只在 Docker 侧实际状态核对通过后才报成功；
// 容器“走指定出站”写进 sing-box 配置（按来源 IP 的路由规则），记草稿，由用户应用。
package gateway

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"time"

	"dockferry.local/core/internal/eventbus"
	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/platform/netfilter"
	"dockferry.local/core/internal/store"
)

// 错误分类：API 模块按它们映射 HTTP 状态。
var (
	ErrUnsupported = errors.New("gateway unsupported") // 非 Linux / 没有 Docker socket
	ErrInvalid     = errors.New("invalid input")
	ErrConflict    = errors.New("conflict")
	ErrNotFound    = errors.New("not found")
	ErrDocker      = errors.New("docker failed")  // Docker 操作失败（消息已脱敏）
	ErrRebuild     = errors.New("rebuild failed") // 重建 / 回滚阶段的失败（消息已脱敏）
)

// Error 带面向用户的中文说明。Msg 是可直接展示的中文信息（不含原始守护进程报错路径）；
// Err 保留原因链，只用于日志与 errors.Is / errors.As，不直接拼接进响应。
type Error struct {
	Kind error
	Msg  string
	Err  error
}

func (e *Error) Error() string      { return e.Msg }
func (e *Error) Unwrap() error      { return e.Kind }
func (e *Error) UnwrapCause() error { return e.Err }

func fail(kind error, format string, args ...any) error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}

// Store 是本服务需要的持久化能力（internal/store 实现）。
type Store interface {
	GetSettings(ctx context.Context, key string) ([]byte, error)
	PutSetting(ctx context.Context, key string, value []byte) error
	ListContainerPolicies(ctx context.Context) ([]store.ContainerPolicy, error)
	GetContainerPolicy(ctx context.Context, name string) (store.ContainerPolicy, error)
	SaveContainerPolicy(ctx context.Context, p store.ContainerPolicy, summary string) (int64, error)
	ListGroups(ctx context.Context) ([]store.Group, error)
}

// Kernel 提供正在运行的内核实际监听的 tproxy 端口。
type Kernel interface {
	TProxyPort() int
}

type Events interface {
	Publish(topic string, payload any)
	Subscribe(topics ...string) (<-chan eventbus.Event, func())
}

type Logger interface {
	Info(source, message string)
}

// Options 是部署相关参数。
type Options struct {
	DNSPort int  // core DNS 前端端口，用于劫持受管网络的 53 端口；0 = 不劫持
	Linux   bool // 测试可强制为 true；默认 runtime.GOOS == "linux"

	// DNSReady 报告网关 DNS 服务是否真实就绪（监听端口 > 0、网关 IP 可用且服务在运行）。
	// 由 internal/app 注入；缺少时拒绝重建。
	DNSReady func() (bool, string)
	// DNSProbe 直查真实网关和监听端口。
	DNSProbe func(ctx context.Context, gateway string, port int) error
}

type Service struct {
	docker *docker.Client
	nf     *netfilter.Manager
	store  func() (Store, error) // 数据库可能尚未初始化
	kernel Kernel
	events Events
	log    Logger
	opts   Options

	networkMu sync.RWMutex      // 网络重建独占，成员操作和 DNS 重建共享
	mu        sync.Mutex        // 串行化改变网络 / 成员关系的操作
	reserved  map[string]string // 由 mu 保护，直到 Docker 与策略写入均结束
	ipMu      sync.Mutex
	ipName    map[string]string
	ipAt      time.Time

	opMu    sync.Mutex // 保护 opLocks 映射本身
	opLocks map[string]*operationLock
}

type operationLock struct {
	refs  int
	token chan struct{}
}

// 全 ID 跨改名保持稳定，原名跨重建保持稳定。按相同顺序获取，等待取消也归还引用。
func (s *Service) lockContainer(ctx context.Context, keys ...string) (func(), error) {
	sort.Strings(keys)
	s.opMu.Lock()
	if s.opLocks == nil {
		s.opLocks = map[string]*operationLock{}
	}
	locks := []*operationLock{}
	names := []string{}
	for i, k := range keys {
		if k == "" || i > 0 && keys[i-1] == k {
			continue
		}
		l := s.opLocks[k]
		if l == nil {
			l = &operationLock{token: make(chan struct{}, 1)}
			s.opLocks[k] = l
		}
		l.refs++
		locks = append(locks, l)
		names = append(names, k)
	}
	s.opMu.Unlock()
	held := 0
	release := func() {
		s.opMu.Lock()
		defer s.opMu.Unlock()
		for i, l := range locks {
			if i < held {
				<-l.token
			}
			l.refs--
			if l.refs == 0 {
				delete(s.opLocks, names[i])
			}
		}
	}
	for _, l := range locks {
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		select {
		case l.token <- struct{}{}:
			held++
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
	}
	return release, nil
}

func (s *Service) resolveLocked(ctx context.Context, ref string) (docker.ContainerDetail, func(), error) {
	d, err := s.docker.Inspect(ctx, ref)
	// 重建过程中原名可能短暂空缺，先等同名操作完成。
	if errors.Is(err, docker.ErrNotFound) {
		release, e := s.lockContainer(ctx, ref)
		if e != nil {
			return d, nil, e
		}
		release()
		d, err = s.docker.Inspect(ctx, ref)
	}
	if errors.Is(err, docker.ErrNotFound) {
		return d, nil, fail(ErrNotFound, "容器不存在")
	}
	if err != nil || d.ID == "" || d.Name == "" {
		return d, nil, fail(ErrDocker, "无法确认容器身份")
	}
	release, err := s.lockContainer(ctx, d.ID, d.Name)
	if err != nil {
		return d, nil, err
	}
	current, err := s.docker.Inspect(ctx, ref)
	if err != nil || current.ID != d.ID || current.Name != d.Name {
		release()
		return d, nil, fail(ErrConflict, "容器身份已改变，请刷新后重试")
	}
	return current, release, nil
}

func New(d *docker.Client, nf *netfilter.Manager, st func() (Store, error), k Kernel, ev Events, log Logger, opts Options) *Service {
	if !opts.Linux {
		opts.Linux = runtime.GOOS == "linux"
	}
	return &Service{docker: d, nf: nf, store: st, kernel: k, events: ev, log: log, opts: opts}
}

// Supported 判断当前环境能不能做容器分流；不能时返回原因。
func (s *Service) Supported() error {
	if !s.opts.Linux {
		return fail(ErrUnsupported, "容器分流只支持 Linux 部署（当前系统 %s）", runtime.GOOS)
	}
	if s.docker == nil || !s.docker.Available() {
		sock := ""
		if s.docker != nil {
			sock = s.docker.Socket()
		}
		return fail(ErrUnsupported, "找不到 Docker socket（%s），请把 /var/run/docker.sock 挂载进容器", sock)
	}
	return nil
}

func (s *Service) logf(format string, args ...any) {
	if s.log != nil {
		s.log.Info("gateway", fmt.Sprintf(format, args...))
	}
}

func (s *Service) publish(payload any) {
	if s.events != nil {
		s.events.Publish(eventbus.ContainerChanged, payload)
	}
}

func (s *Service) db() (Store, error) {
	st, err := s.store()
	if err != nil {
		return nil, fail(ErrUnsupported, "面板尚未完成初始化")
	}
	return st, nil
}
