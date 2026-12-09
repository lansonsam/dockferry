// Package netfilter 是 Linux 路由与防火墙适配层（M3 起）：nftables、TPROXY、策略路由。
//
// 只增删项目自己的表和规则。不碰 Tailscale 的 ip rule 5210–5270 / 路由表 52，
// 不全局清理宿主机策略或防火墙。初版不为受管网络启用 IPv6。
package netfilter
