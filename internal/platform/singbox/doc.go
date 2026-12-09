// Package singbox 是 sing-box 适配层（M2 起）：由草稿生成配置、调用 `sing-box check` 校验、
// 原子替换活跃配置、重载并确认可用；通过 Clash API 读取连接、流量、DNS 日志、切换 selector。
//
// 只供 Go 在受控网络内访问，不把控制端口暴露给浏览器。固定并记录受支持的内核版本。
// 调用外部程序一律用参数数组，不拼 Shell 命令。
package singbox
