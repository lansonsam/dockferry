package singbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHelperProcess 是 sing-box 替身进程：复用测试二进制，靠环境变量激活。
// 行为由配置文件内容驱动：
//   - 含 "__check_fail__" → check 非零退出并打印错误（模拟校验失败）
//   - 含 "__crash__"      → run 立即退出（模拟加载崩溃）
//   - 含 "__noapi__"      → run 常驻但不起 Clash API（模拟就绪超时）
//   - 否则 run 解析配置里的 experimental.clash_api.external_controller，
//     自己监听并应答 /version（和真实 sing-box 一样 API 随进程存亡），然后常驻。
func TestHelperProcess(t *testing.T) {
	if os.Getenv("DOCKFERRY_FAKE_SINGBOX") != "1" {
		return
	}
	args := os.Args
	cmd := ""
	var rest []string
	for i, a := range args {
		if a == "check" || a == "run" || a == "version" || a == "rule-set" {
			cmd = a
			rest = args[i+1:]
			break
		}
	}
	if cmd == "" {
		fmt.Fprintln(os.Stderr, "fake sing-box: 未知调用")
		os.Exit(2)
	}
	cfgPath := ""
	for i, a := range rest {
		if a == "-c" && i+1 < len(rest) {
			cfgPath = rest[i+1]
		}
	}
	readCfg := func() string {
		data, _ := os.ReadFile(cfgPath)
		return string(data)
	}
	switch cmd {
	case "version":
		fmt.Println("sing-box version 9.9.9-test")
	case "check":
		if strings.Contains(readCfg(), "__check_fail__") {
			fmt.Fprintln(os.Stderr, "FATAL parse config: invalid outbound tag")
			os.Exit(1)
		}
		fmt.Println("check ok")
	case "rule-set":
		inPath, outPath := "", ""
		for i, a := range rest {
			if a == "decompile" && i+1 < len(rest) {
				inPath = rest[i+1]
			}
			if a == "-o" && i+1 < len(rest) {
				outPath = rest[i+1]
			}
		}
		content, _ := os.ReadFile(inPath)
		if !strings.HasPrefix(string(content), "SRS") {
			fmt.Fprintln(os.Stderr, "FATAL decode rule-set: invalid magic")
			os.Exit(1)
		}
		if err := os.WriteFile(outPath, []byte(`{"version":3,"rules":[{"domain":["a"],"domain_suffix":["b","c"]}]}`), 0600); err != nil {
			os.Exit(1)
		}
		fmt.Println("decompile ok")
	case "run":
		content := readCfg()
		if strings.Contains(content, "__crash__") {
			fmt.Fprintln(os.Stderr, "FATAL start service: listen tcp :7890 bind error")
			os.Exit(1)
		}
		if !strings.Contains(content, "__noapi__") {
			var cfg struct {
				Experimental struct {
					ClashAPI struct {
						Addr string `json:"external_controller"`
					} `json:"clash_api"`
				} `json:"experimental"`
			}
			if json.Unmarshal([]byte(content), &cfg) == nil && cfg.Experimental.ClashAPI.Addr != "" {
				ln, err := net.Listen("tcp", cfg.Experimental.ClashAPI.Addr)
				if err != nil {
					fmt.Fprintln(os.Stderr, "FATAL clash api listen: "+err.Error())
					os.Exit(1)
				}
				go func() {
					_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/version" {
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"version":"fake"}`))
							return
						}
						// 替身测速：tag 含 "down" 超时（非 200），其余 42ms；查询串里的
						// url/timeout 不校验（真实内核原样转发）。
						if strings.HasPrefix(r.URL.Path, "/proxies/") && strings.HasSuffix(r.URL.Path, "/delay") {
							tag := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
							if strings.Contains(tag, "down") {
								w.WriteHeader(http.StatusBadGateway)
								return
							}
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"delay":42}`))
							return
						}
						w.WriteHeader(http.StatusNotFound)
					}))
				}()
			}
		}
		for {
			time.Sleep(time.Hour)
		}
	}
	os.Exit(0)
}

// fakeKernel 返回指向替身内核的 Local：可执行文件是测试二进制自身，
// 额外参数前缀让它进入 TestHelperProcess。Clash API 地址用随机空闲端口，
// 避免并行测试互相干扰。
func fakeKernel(t *testing.T) *Local {
	t.Helper()
	if os.Getenv("DOCKFERRY_FAKE_SINGBOX") == "1" {
		t.Skip("替身进程内部不创建替身")
	}
	t.Setenv("DOCKFERRY_FAKE_SINGBOX", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l := NewLocal(Options{DataDir: t.TempDir(), Binary: exe, ClashAPI: freeAddr(t), ReadyWait: 3 * time.Second})
	l.SetArgsPrefix([]string{"-test.run=^TestHelperProcess$", "--"})
	return l
}

// freeAddr 拿一个空闲回环端口后立即释放；替身进程随后绑定同一端口。
// 理论上存在竞态，但测试机器的 ephemeral 端口范围内撞车概率可以忽略。
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func TestUnavailableKernel(t *testing.T) {
	l := NewLocal(Options{DataDir: t.TempDir(), Binary: filepathMissing(t)})
	if l.Available() {
		t.Fatal("missing binary reported available")
	}
	_, err := l.Check(context.Background(), []byte(`{}`))
	if err != ErrUnavailable {
		t.Fatalf("Check err = %v, want ErrUnavailable", err)
	}
	if err := l.Apply(context.Background(), []byte(`{}`)); err != ErrUnavailable {
		t.Fatalf("Apply err = %v, want ErrUnavailable", err)
	}
}

func filepathMissing(t *testing.T) string {
	t.Helper()
	return t.TempDir() + string(os.PathSeparator) + "no-such-binary"
}

func TestCheckPassAndFail(t *testing.T) {
	l := fakeKernel(t)
	ctx := context.Background()

	out, err := l.Check(ctx, []byte(`{"ok":true}`))
	if err != nil {
		t.Fatalf("check valid config: %v", err)
	}
	if !strings.Contains(out, "check ok") {
		t.Fatalf("check output = %q", out)
	}

	out, err = l.Check(ctx, []byte(`{"why":"__check_fail__"}`))
	if err == nil {
		t.Fatal("check failing config succeeded")
	}
	if !strings.Contains(out, "invalid outbound tag") {
		t.Fatalf("check output = %q", out)
	}
}

func TestApplyWritesConfigAndStaysAlive(t *testing.T) {
	l := fakeKernel(t)
	t.Cleanup(l.Stop)
	ctx := context.Background()
	config := []byte(`{"log":{"level":"info"},"experimental":{"clash_api":{"external_controller":"` + l.ClashAPI + `"}}}`)
	if err := l.Apply(ctx, config); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !l.Running() || l.Pid() == 0 {
		t.Fatal("kernel not running after apply")
	}
	active, err := l.ActiveConfig(ctx)
	if err != nil || string(active) != string(config) {
		t.Fatalf("active config = %q err %v", active, err)
	}
	// 再应用一次：旧进程被替换
	first := l.Pid()
	if err := l.Apply(ctx, config); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if l.Pid() == first {
		t.Fatal("pid unchanged after re-apply")
	}
	l.Stop()
	if l.Running() {
		t.Fatal("kernel still running after Stop")
	}
}

func TestApplyCrashReportsError(t *testing.T) {
	l := fakeKernel(t)
	t.Cleanup(l.Stop)
	config := []byte(`{"__crash__":true,"experimental":{"clash_api":{"external_controller":"` + l.ClashAPI + `"}}}`)
	err := l.Apply(context.Background(), config)
	if err == nil {
		t.Fatal("apply crashing config succeeded")
	}
	if !strings.Contains(err.Error(), "退出") {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyReadyTimeout(t *testing.T) {
	l := fakeKernel(t)
	t.Cleanup(l.Stop)
	l.ReadyWait = 600 * time.Millisecond
	config := []byte(`{"__noapi__":true,"experimental":{"clash_api":{"external_controller":"` + l.ClashAPI + `"}}}`)
	err := l.Apply(context.Background(), config)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("err = %v, want timeout", err)
	}
	// 超时但进程没死：进程仍在跑（真实场景可能在下载规则集）。
	if !l.Running() {
		t.Fatal("process died during noapi run")
	}
}

func TestWriteAtomicOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := dir + string(os.PathSeparator) + "config.json"
	if err := writeAtomic(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(path, []byte("two")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "two" {
		t.Fatalf("content = %q", data)
	}
}

func TestDelay(t *testing.T) {
	l := fakeKernel(t)
	defer l.Stop()
	ctx := context.Background()
	if err := l.Apply(ctx, []byte(`{"experimental":{"clash_api":{"external_controller":"`+l.ClashAPI+`"}}}`)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	ms, err := l.Delay(ctx, "香港 01", "https://example.com/generate_204", 3000)
	if err != nil || ms != 42 {
		t.Fatalf("delay = %d, %v", ms, err)
	}
	if ms, err := l.Delay(ctx, "down-node", "", 0); err != nil || ms != -1 {
		t.Fatalf("down delay = %d, %v, want -1", ms, err)
	}
}

func TestDecompileRuleset(t *testing.T) {
	l := fakeKernel(t)
	ctx := context.Background()
	entries, source, _, err := l.DecompileRuleset(ctx, []byte("SRS-fake-binary"))
	if err != nil || entries != 3 {
		t.Fatalf("decompile = %d, %v", entries, err)
	}
	// 源 JSON 一并返回：面板靠它做本地预演，不重实现二进制格式。
	if !strings.Contains(string(source), `"domain_suffix":["b","c"]`) {
		t.Fatalf("source json = %s", source)
	}
	if _, _, out, err := l.DecompileRuleset(ctx, []byte("garbage")); err == nil {
		t.Fatal("bad ruleset passed decompile")
	} else if out == "" {
		t.Fatal("decompile error output empty")
	}
}

func TestRestartWithoutConfig(t *testing.T) {
	l := fakeKernel(t)
	if err := l.Restart(context.Background()); err == nil {
		t.Fatal("restart without active config succeeded")
	}
}

// 进程根本没启动（可执行文件不存在 / 架构或 libc 不匹配）时没有任何输出，
// runSimple 必须把系统错误当输出返回，否则应用配置只报一句空的“校验未通过”。
func TestRunSimpleReportsExecError(t *testing.T) {
	l := &Local{}
	out, err := l.runSimple(context.Background(), filepathMissing(t))
	if err == nil || strings.TrimSpace(out) == "" {
		t.Fatalf("启动失败应返回非空输出: out=%q err=%v", out, err)
	}
}
