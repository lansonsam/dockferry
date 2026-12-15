package singbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Local 是 M2 的本地进程模式内核：sing-box 作为子进程托管（spawn/kill），
// 配置文件放在 <DataDir>/singbox/。容器模式（M3+）实现同一个 Kernel 接口。
//
// 进程归属约定：面板退出不保证回收内核（守护性质）；重启面板时靠 pid 文件识别
// 上次留下的内核进程并在再次启动前结束它，避免新旧实例抢端口。
// procHandle 跟踪一个内核子进程。done 在进程退出时关闭（不管什么原因），
// 之后调用方才读 exitErr——关闭动作本身就是同步点，避免直接读 ProcessState 的数据竞争。
type procHandle struct {
	cmd     *exec.Cmd
	done    chan struct{}
	exitErr error
}

type Local struct {
	Options

	mu         sync.Mutex // binary / args / version 缓存
	binary     string
	args       []string // 测试注入：可执行文件之后、真实子命令之前的额外参数
	version    string
	fetchToken string // fetch-in 入站密码缓存（FetchProxy，持久化在数据目录）

	procMu  sync.Mutex // 内核进程生命周期：Apply/Restart/Stop 串行，proc/started 由它保护
	proc    *procHandle
	started time.Time
}

// Options 是本地内核的可调参数；零值即可用（全部取默认）。
type Options struct {
	DataDir   string   // 数据目录；配置写 <DataDir>/singbox/config.json
	Binary    string   // 可执行文件路径；留空按 PATH 查找
	Args      []string // 插在所有子命令之前的参数；只用于测试替身进程，部署时留空
	ClashAPI  string   // Clash API 监听地址（host:port），默认 127.0.0.1:9090
	FetchAddr string   // 面板经指定出站下载用的回环 http 入站（host:port），默认 Clash API 端口 +1
	ReadyWait time.Duration
	TestURL      string                       // Delay 的测速地址
	DelayMs      int                          // Delay 的超时毫秒
	EchoAPIs     []string                     // EgressIP 的 echo 服务，按顺序尝试，前一个失败再用下一个
	LogSink      func(level, message string)  // sing-box 运行日志回调（接入面板总日志）
	MirrorStderr bool                         // 同时把 sing-box 日志镜像到 stderr（便于 docker logs 排查）
}

const defaultClashAPI = "127.0.0.1:9090"

// NewLocal 创建本地进程内核；不写盘、不启动进程，可以随时丢弃。
// 不读环境变量：二进制路径、Clash API 地址都由调用方传入（main.go → internal/conf）。
func NewLocal(opts Options) *Local {
	l := &Local{Options: opts, args: append([]string(nil), opts.Args...)}
	if l.ClashAPI == "" {
		l.ClashAPI = defaultClashAPI
	}
	if l.FetchAddr == "" {
		l.FetchAddr = defaultFetchAddr(l.ClashAPI)
	}
	if l.ReadyWait <= 0 {
		l.ReadyWait = 10 * time.Second
	}
	if l.TestURL == "" {
		l.TestURL = "https://www.gstatic.com/generate_204"
	}
	if l.DelayMs <= 0 {
		l.DelayMs = 5000
	}
	if len(l.EchoAPIs) == 0 {
		// 两个服务互为备用：api.ip.sb 偶尔 403，ipinfo.io 免费额度按来源 IP 限流（429）
		l.EchoAPIs = []string{"https://api.ip.sb/geoip", "https://ipinfo.io/json"}
	}
	return l
}

func (l *Local) dir() string        { return filepath.Join(l.DataDir, "singbox") }
func (l *Local) configPath() string { return filepath.Join(l.dir(), "config.json") }
func (l *Local) pidPath() string    { return filepath.Join(l.dir(), "sing-box.pid") }

// ClashAPIAddr 返回 Clash API 地址：生成配置时写进 experimental.clash_api，重载后用它探测可用性。
func (l *Local) ClashAPIAddr() string { return l.ClashAPI }

// Version 返回内核版本（sing-box version 的第一行，带缓存）。
func (l *Local) Version(ctx context.Context) (string, error) {
	l.mu.Lock()
	if l.version != "" {
		defer l.mu.Unlock()
		return l.version, nil
	}
	l.mu.Unlock()
	bin, err := l.lookup()
	if err != nil {
		return "", err
	}
	out, err := l.runSimple(ctx, bin, "version")
	if err != nil {
		return "", fmt.Errorf("读取内核版本失败: %w", err)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	version := strings.TrimSpace(strings.TrimPrefix(line, "sing-box version"))
	l.mu.Lock()
	l.version = version
	l.mu.Unlock()
	return version, nil
}

// lookup 按 Options.Binary → PATH 的顺序找可执行文件。
func (l *Local) lookup() (string, error) {
	l.mu.Lock()
	if l.binary != "" {
		defer l.mu.Unlock()
		return l.binary, nil
	}
	l.mu.Unlock()
	bin := l.Binary
	if bin == "" {
		path, err := exec.LookPath("sing-box")
		if err != nil {
			return "", ErrUnavailable
		}
		bin = path
	}
	if _, err := os.Stat(bin); err != nil {
		return "", ErrUnavailable
	}
	l.mu.Lock()
	l.binary = bin
	l.mu.Unlock()
	return bin, nil
}

func (l *Local) Available() bool {
	_, err := l.lookup()
	return err == nil
}

// command 组装一条 sing-box 调用：参数数组，绝不经过 shell。
func (l *Local) command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	full := append(append([]string{}, l.args...), args...)
	return exec.CommandContext(ctx, bin, full...)
}

// SetArgsPrefix 在可执行文件与真实子命令之间插入额外参数。
// 只用于测试：Go 的替身进程模式需要 "-test.run=TestXxxHelper --" 这类前缀
// 才能把测试二进制本身当 sing-box 用；生产代码不应调用。
func (l *Local) SetArgsPrefix(args []string) {
	l.mu.Lock()
	l.args = args
	l.mu.Unlock()
}

// runSimple 执行子命令并返回合并输出。
func (l *Local) runSimple(ctx context.Context, bin string, args ...string) (string, error) {
	var buf bytes.Buffer
	cmd := l.command(ctx, bin, args...)
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if err != nil && strings.TrimSpace(buf.String()) == "" {
		// 进程没能启动（如 musl 系统上跑了 glibc 版本，报 no such file or directory）或被信号杀掉时
		// 没有任何输出；把系统错误当输出返回，否则界面上只剩一句空的“校验未通过”。
		return err.Error(), err
	}
	return buf.String(), err
}

// Check 把候选配置写进临时文件跑 `sing-box check -c`，输出原样返回（不截断），
// 临时文件随后删除。校验失败返回 ErrCheckFailed，输出里带 sing-box 的原因。
func (l *Local) Check(ctx context.Context, config []byte) (string, error) {
	bin, err := l.lookup()
	if err != nil {
		return "", err
	}
	dir := l.dir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, "check-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(config); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	out, err := l.runSimple(ctx, bin, "check", "-c", tmp.Name())
	if err != nil {
		return strings.TrimSpace(out), fmt.Errorf("%w: %s", ErrCheckFailed, strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}

// Running 报告内核子进程当前是否存活（只跟踪本进程启动的实例）。
func (l *Local) Running() bool {
	l.procMu.Lock()
	proc := l.proc
	l.procMu.Unlock()
	if proc == nil {
		return false
	}
	select {
	case <-proc.done:
		return false
	default:
		return true
	}
}

// StartedAt 返回当前实例的启动时间；未运行返回零值。
func (l *Local) StartedAt() time.Time {
	l.procMu.Lock()
	defer l.procMu.Unlock()
	return l.started
}

// Pid 返回当前内核进程号；未运行返回 0。
func (l *Local) Pid() int {
	l.procMu.Lock()
	defer l.procMu.Unlock()
	if l.proc == nil || l.proc.cmd.Process == nil {
		return 0
	}
	return l.proc.cmd.Process.Pid
}

// Restart 用当前活跃配置重启内核：配置文件不动，只结束旧进程并启动新实例。
// 没有活跃配置（从未应用过）返回错误——重启不存在的东西没有意义。
func (l *Local) Restart(ctx context.Context) error {
	bin, err := l.lookup()
	if err != nil {
		return err
	}
	l.procMu.Lock()
	defer l.procMu.Unlock()
	cfg, err := l.ActiveConfig(ctx)
	if err != nil {
		return err
	}
	if len(cfg) == 0 {
		return errors.New("没有已应用的配置，无法重启内核（请先在配置页应用）")
	}
	return l.startLocked(ctx, bin)
}

// MemoryBytes 读内核进程的常驻内存（Linux /proc）；不支持的平台或进程不在返回 0。
// 只用于面板展示，0 表示“未知”。
func (l *Local) MemoryBytes() uint64 {
	if runtime.GOOS != "linux" {
		return 0
	}
	pid := l.Pid()
	if pid == 0 {
		return 0
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * uint64(os.Getpagesize())
}

// ActiveConfig 读当前活跃配置原文；文件不存在返回 nil, nil（“从未应用过”）。
// ctx 参数与 Kernel 接口风格保持一致，读取本身不可中断。
func (l *Local) ActiveConfig(ctx context.Context) ([]byte, error) {
	data, err := os.ReadFile(l.configPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// writeAtomic 写临时文件 +  rename 替换，保证活跃配置不会出现半截文件。
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Windows 的 os.Rename 不能覆盖已存在文件：先把旧文件挪走再换入。
	backup := path + ".prev"
	os.Remove(backup)
	if _, err := os.Stat(path); err == nil {
		if err := os.Rename(path, backup); err != nil {
			return fmt.Errorf("备份旧配置失败: %w", err)
		}
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Rename(backup, path) // 尽力还原
		return fmt.Errorf("替换配置文件失败: %w", err)
	}
	os.Remove(backup)
	return nil
}

// Apply 原子写入活跃配置并重启内核：先结束旧实例（含上次面板遗留的 pid），
// 启动新进程，然后探测 Clash API 和进程存活。
// 失败时配置文件已替换但内核不可用——调用方（应用流水线）负责用旧配置重试。
// 整个换入过程持 procMu 串行：重启（Restart）和并发应用不会互相打断对方刚起的进程。
//
// 进程启动脱离请求级 ctx：客户端断开连接不该杀死刚启动的内核（那是半应用状态）。
// 超时上限由 waitReady 的 ReadyWait 兜底。
func (l *Local) Apply(ctx context.Context, config []byte) error {
	bin, err := l.lookup()
	if err != nil {
		return err
	}
	l.procMu.Lock()
	defer l.procMu.Unlock()
	if err := writeAtomic(l.configPath(), config); err != nil {
		return err
	}
	return l.startLocked(ctx, bin)
}

func (l *Local) startLocked(ctx context.Context, bin string) error {
	if err := l.stopLocked(); err != nil {
		return err
	}
	cmd := l.command(context.WithoutCancel(ctx), bin, "run", "-c", l.configPath(), "-D", l.dir())
	var mirror io.Writer
	if l.MirrorStderr {
		mirror = os.Stderr
	}
	logW := newSingboxLogWriter(l.LogSink, mirror)
	cmd.Stdout = logW
	cmd.Stderr = logW
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 sing-box 失败: %w", err)
	}
	proc := &procHandle{cmd: cmd, done: make(chan struct{})}
	go func() {
		proc.exitErr = cmd.Wait()
		// 子进程退出后排空日志缓冲里没有换行结尾的短尾行，避免最后一条错误 / 警告丢失。
		logW.Flush()
		close(proc.done)
	}()
	l.proc = proc
	l.started = time.Now()
	if err := os.WriteFile(l.pidPath(), []byte(strconv.Itoa(cmd.Process.Pid)), 0600); err != nil {
		return err
	}
	return l.waitReady(ctx, proc)
}

// waitReady 轮询直到进程退出（失败）、Clash API 应答（成功）或超时。
// Clash API 地址写进了配置；超时时间内未应答视为加载失败（超时可能真的在下载规则集，
// 此时进程仍在跑——错误如实返回，流水线决定回滚）。
func (l *Local) waitReady(ctx context.Context, proc *procHandle) error {
	deadline := time.Now().Add(l.ReadyWait)
	client := &http.Client{Timeout: 2 * time.Second}
	api := "http://" + l.ClashAPI
	for {
		select {
		case <-proc.done:
			return fmt.Errorf("sing-box 进程已退出（%v），未进入可用状态", proc.exitErr)
		default:
		}
		if l.probeOnce(client, api) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待内核就绪超时（%v 内 %s 未应答）", l.ReadyWait, api)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-proc.done:
			return fmt.Errorf("sing-box 进程已退出（%v），未进入可用状态", proc.exitErr)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// probeOnce 确认 Clash API 已经在应答 HTTP。不看状态码：用户可以用 override
// 给 API 配鉴权（401）或换路径（404），只要 HTTP 层有响应就说明监听器起来了；
// 连不上（连接拒绝/超时）才是未就绪。
func (l *Local) probeOnce(client *http.Client, api string) bool {
	resp, err := client.Get(api + "/version")
	if err != nil {
		return false
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()
	return true
}

// stopLocked 结束本进程托管的内核，并尝试结束 pid 文件里记录的遗留实例。
// 调用方必须持有 procMu（Apply / Stop）。
func (l *Local) stopLocked() error {
	proc := l.proc
	l.proc = nil
	if proc != nil {
		select {
		case <-proc.done: // 已经退出了
		default:
			_ = proc.cmd.Process.Kill()
		}
		<-proc.done // Wait 必须被等完，否则进程资源泄漏
	}
	if data, err := os.ReadFile(l.pidPath()); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			killStalePID(pid)
		}
		os.Remove(l.pidPath())
	}
	return nil
}

// killStalePID 结束上次面板遗留的内核。Windows 的 FindProcess 总是成功且无法可靠
// 探测进程是否存活，直接发 Kill 信号；Linux 下先核对 /proc/<pid>/cmdline 里确实是
// sing-box 再动手，避免 pid 复用后误杀其他进程。
func killStalePID(pid int) {
	if pid == os.Getpid() {
		return
	}
	if runtime.GOOS == "linux" {
		cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			return // 进程已经不在了
		}
		if !bytes.Contains(cmdline, []byte("sing-box")) && !bytes.Contains(cmdline, []byte("singbox")) {
			return
		}
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

// Stop 结束内核进程（面板关闭时调用），不删除配置文件。
func (l *Local) Stop() {
	l.procMu.Lock()
	defer l.procMu.Unlock()
	_ = l.stopLocked()
}

// clashRequest 执行一次 Clash API 调用；只在本机受控地址上，不做 TLS。
// clientTimeout 是 HTTP 层兜底，要比内核自身的测速超时略宽（含连接建立开销）。
func (l *Local) clashRequest(ctx context.Context, method, path string, clientTimeout time.Duration) (*http.Response, error) {
	if !l.Running() {
		return nil, ErrNotRunning
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+l.ClashAPI+path, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: clientTimeout}
	return client.Do(req)
}

// Delay 经 Clash API 测出站延迟：GET /proxies/{tag}/delay?url=…&timeout=…。
// testURL / timeoutMs 来自面板的常规设置（delayTestUrl / delayTimeoutMs）；
// 零值取内核默认（Options.TestURL / DelayMs）。返回 -1 表示超时（非 200 统一按超时处理）。
func (l *Local) Delay(ctx context.Context, tag, testURL string, timeoutMs int) (int64, error) {
	if testURL == "" {
		testURL = l.TestURL
	}
	if timeoutMs <= 0 {
		timeoutMs = l.DelayMs
	}
	q := url.Values{"url": {testURL}, "timeout": {strconv.Itoa(timeoutMs)}}
	clientTimeout := time.Duration(timeoutMs)*time.Millisecond + 5*time.Second
	resp, err := l.clashRequest(ctx, http.MethodGet, "/proxies/"+url.PathEscape(tag)+"/delay?"+q.Encode(), clientTimeout)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return -1, nil
	}
	var out struct {
		Delay int64 `json:"delay"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Delay <= 0 {
		return -1, nil
	}
	return out.Delay, nil
}

// Select 切换 selector 出站：PUT /proxies/{group} {"name": member}。
func (l *Local) Select(ctx context.Context, group, member string) error {
	if !l.Running() {
		return ErrNotRunning
	}
	payload, err := json.Marshal(map[string]string{"name": member})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		"http://"+l.ClashAPI+"/proxies/"+url.PathEscape(group), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("切换出站失败（Clash API 返回 %d）：组或成员不存在", resp.StatusCode)
	}
	return nil
}

// EgressIP 查询出口 IP 和地区。直连模式走默认网络；代理模式经本机 mixed 入站
// 作为 HTTP 代理发出，入站地址从活跃配置里读。依次尝试 EchoAPIs，全部失败才报错。
// country / countryCode 分开返回，前端分开渲染，不在服务端拼接。
const echoUserAgent = "Mozilla/5.0" // api.ip.sb 对 Go 默认 UA（Go-http-client）返回 403

// echoTryTimeout 是单个 echo 服务的超时；两个服务都超时也在 egress 接口的预算内。
const echoTryTimeout = 6 * time.Second

func (l *Local) EgressIP(ctx context.Context, viaProxy bool) (ip, country, countryCode string, err error) {
	transport := &http.Transport{}
	if viaProxy {
		addr, err := l.mixedInboundAddr()
		if err != nil {
			return "", "", "", err
		}
		u, err := url.Parse("http://" + addr)
		if err != nil {
			return "", "", "", err
		}
		transport.Proxy = http.ProxyURL(u)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: echoTryTimeout}
	var errs []string
	for _, api := range l.EchoAPIs {
		ip, country, countryCode, err := queryEcho(ctx, client, api)
		if err == nil {
			return ip, country, countryCode, nil
		}
		if ctx.Err() != nil {
			return "", "", "", ctx.Err()
		}
		host := api
		if u, perr := url.Parse(api); perr == nil {
			host = u.Host
		}
		errs = append(errs, host+": "+err.Error())
	}
	return "", "", "", fmt.Errorf("出口查询失败（%s）", strings.Join(errs, "；"))
}

// queryEcho 兼容两种响应：api.ip.sb/geoip（country 是国家名，country_code 是代码）
// 和 ipinfo.io/json（country 就是两位代码，没有国家名，用 region 兜底）。
func queryEcho(ctx context.Context, client *http.Client, api string) (ip, country, countryCode string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api, nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("User-Agent", echoUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("返回 %d", resp.StatusCode)
	}
	var out struct {
		IP          string `json:"ip"`
		Country     string `json:"country"`
		CountryCode string `json:"country_code"`
		Region      string `json:"region"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&out); err != nil {
		return "", "", "", fmt.Errorf("响应格式不正确: %w", err)
	}
	ip = strings.TrimSpace(out.IP)
	if net.ParseIP(ip) == nil {
		return "", "", "", fmt.Errorf("响应里没有有效 IP")
	}
	country = strings.TrimSpace(out.Country)
	countryCode = strings.ToUpper(strings.TrimSpace(out.CountryCode))
	if countryCode == "" && len(country) == 2 { // ipinfo 形态
		countryCode, country = strings.ToUpper(country), strings.TrimSpace(out.Region)
	}
	if country == "" {
		country = strings.TrimSpace(out.Region)
	}
	return ip, country, countryCode, nil
}

// DecompileRuleset 用 sing-box rule-set decompile 校验二进制规则集：
// 内容写进临时 .srs 文件，反编译成源 JSON 后统计规则条数，源 JSON 一并返回
// （面板缓存它做本地规则预演，sing-box 运行时仍自行下载二进制，面板不重实现二进制格式）。
// 版本不兼容（旧内核没有 rule-set 子命令）和格式非法一样如实返回错误。
func (l *Local) DecompileRuleset(ctx context.Context, content []byte) (int, []byte, string, error) {
	bin, err := l.lookup()
	if err != nil {
		return 0, nil, "", err
	}
	dir := l.dir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return 0, nil, "", err
	}
	in, err := os.CreateTemp(dir, "ruleset-*.srs")
	if err != nil {
		return 0, nil, "", err
	}
	defer os.Remove(in.Name())
	if _, err := in.Write(content); err != nil {
		in.Close()
		return 0, nil, "", err
	}
	if err := in.Close(); err != nil {
		return 0, nil, "", err
	}
	out, err := os.CreateTemp(dir, "ruleset-*.json")
	if err != nil {
		return 0, nil, "", err
	}
	outPath := out.Name()
	out.Close()
	os.Remove(outPath) // sing-box 要求自己创建输出文件；先占位拿到唯一名字再删掉
	defer os.Remove(outPath)
	text, err := l.runSimple(ctx, bin, "rule-set", "decompile", in.Name(), "-o", outPath)
	if err != nil {
		return 0, nil, strings.TrimSpace(text), fmt.Errorf("%w: %s", ErrCheckFailed, strings.TrimSpace(text))
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		return 0, nil, strings.TrimSpace(text), fmt.Errorf("读取反编译结果失败: %w", err)
	}
	var doc struct {
		Rules []map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Rules == nil {
		return 0, nil, strings.TrimSpace(text), fmt.Errorf("%w: 反编译结果不是合法规则集", ErrCheckFailed)
	}
	return countRuleEntries(doc.Rules), data, strings.TrimSpace(text), nil
}

// countRuleEntries 统计规则集的实际条目数。version 1 规则集的 rule 是头字段
// 平铺的对象（每个字段一个列表，如 domain_suffix 有数千条）——只数 len(rules)
// 对 geosite 这类只有一个复合 rule 的规则集会显示成 1 条，没有意义；
// version 2 以后每行是独立 rule。取「逐字段求和」兼容两种版本：v2 每行只有一个
// 字段时和 len(rules) 等价，v1 得到真实条目数。
func countRuleEntries(rules []map[string]json.RawMessage) int {
	total := 0
	for _, rule := range rules {
		for _, raw := range rule {
			var list []json.RawMessage
			if err := json.Unmarshal(raw, &list); err == nil && list != nil {
				total += len(list)
				continue
			}
			total++ // 标量字段（invert 之类）按一条算，不影响数量级
		}
	}
	return total
}

// mixedInboundAddr 从活跃配置读 mixed 入站的 listen:port；没有就用 settings 常见默认。
func (l *Local) mixedInboundAddr() (string, error) {
	data, err := l.ActiveConfig(context.Background())
	if err != nil || len(data) == 0 {
		return "", errors.New("没有活跃配置，无法确定代理入站地址")
	}
	var cfg struct {
		Inbounds []struct {
			Type   string `json:"type"`
			Listen string `json:"listen"`
			Port   int    `json:"listen_port"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", errors.New("活跃配置不是合法 JSON")
	}
	for _, in := range cfg.Inbounds {
		if in.Type == "mixed" && in.Port > 0 {
			listen := in.Listen
			if listen == "0.0.0.0" || listen == "::" || listen == "" {
				listen = "127.0.0.1"
			}
			return net.JoinHostPort(listen, strconv.Itoa(in.Port)), nil
		}
	}
	return "", errors.New("活跃配置里没有 mixed 入站")
}

// TProxyPort 返回活跃配置里 tproxy 入站的端口（nftables 必须指向正在运行的内核实际监听的端口，
// 不能用草稿设置）。没有活跃配置或没有 tproxy 入站时返回 0。
func (l *Local) TProxyPort() int {
	data, err := l.ActiveConfig(context.Background())
	if err != nil || len(data) == 0 {
		return 0
	}
	var cfg struct {
		Inbounds []struct {
			Type string `json:"type"`
			Port int    `json:"listen_port"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return 0
	}
	for _, in := range cfg.Inbounds {
		if in.Type == "tproxy" && in.Port > 0 {
			return in.Port
		}
	}
	return 0
}
