package singbox

import (
	"context"
	"errors"
)

// Kernel 是 sing-box 内核的能力抽象（M2 本地进程模式；容器模式 M3+ 复用同一接口）。
// 接口里不暴露进程概念：Apply 内部自行完成写配置和重载，调用方只关心结果。
//
// 配置文件路径：<DataDir>/singbox/config.json；二进制查找：Options.Binary（conf 的 singbox / DOCKFERRY_SINGBOX）→ PATH。
type Kernel interface {
	// Available 报告 sing-box 可执行文件是否存在；不存在时 Check/Apply 返回 ErrUnavailable。
	Available() bool
	// Check 对候选配置跑 sing-box check，返回合并输出；校验失败 err 非 nil，output 带原因。
	Check(ctx context.Context, config []byte) (output string, err error)
	// Apply 原子写入活跃配置并重启内核，确认可用后返回；失败时旧进程可能已被替换，调用方负责回滚。
	Apply(ctx context.Context, config []byte) error
	// Delay 经 Clash API 测量出站到测试地址的延迟；-1 表示超时。
	// testURL / timeoutMs 传空/零值时用内核默认；面板按常规设置传入。
	Delay(ctx context.Context, tag, testURL string, timeoutMs int) (ms int64, err error)
	// Select 切换 selector 类型出站的选中成员。
	Select(ctx context.Context, group, member string) error
	// EgressIP 查询直连/代理出口的 IP 和地区（best-effort，依赖外部 echo 服务）。
	EgressIP(ctx context.Context, viaProxy bool) (ip, country, countryCode string, err error)
	// DecompileRuleset 用 sing-box rule-set decompile 校验二进制（.srs）规则集内容，
	// 返回反编译出的规则条数和源 JSON（面板用它做本地规则预演，不必重实现二进制格式）；
	// 格式非法时 err 非空（ErrCheckFailed），output 带内核输出。
	DecompileRuleset(ctx context.Context, content []byte) (entries int, source []byte, output string, err error)
}

// ErrUnavailable 表示没有找到 sing-box 可执行文件。信息面向用户，用中文。
var ErrUnavailable = errors.New("未找到 sing-box 内核（请设置 DOCKFERRY_SINGBOX 或把 sing-box 加入 PATH）")

// ErrCheckFailed 表示 sing-box check 校验未通过；输出在返回值里，不带进错误链避免重复。
var ErrCheckFailed = errors.New("sing-box check 校验未通过")
