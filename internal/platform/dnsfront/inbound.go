package dnsfront

import (
	"fmt"
	"net"
	"strconv"
)

// sing-box 侧的 DNS 入站约定（config 生成器和 DNS 前端共用，两边必须一致）：
//
//	dns-in          监听 Options.Upstream（默认 127.0.0.1:1054），前端默认把查询转发到这里；
//	dns-in-src-<k>  第 k 条启用的 source_ip_cidr DNS 规则专用入站，端口 = Upstream 端口 + k。
//
// 为什么要专用入站：查询经前端转发后，sing-box 看到的来源都是 127.0.0.1，
// source_ip_cidr 规则失效。前端按原始客户端 IP 判断命中哪条来源规则，转发到对应入站；
// 生成器把这条规则写成 “source_ip_cidr 或 inbound=dns-in-src-<k>”，
// 容器经 tproxy 被 hijack-dns 的查询仍按真实来源匹配。
// 某个客户端命中多条来源规则时只取第一条——来源规则只有来源一个条件，第一条命中后后面的来源规则不会被走到。

const (
	InboundTag       = "dns-in"
	sourceInboundTag = "dns-in-src-"
)

// DefaultUpstream 是 sing-box DNS 入站的默认地址（只监听回环）。
const DefaultUpstream = "127.0.0.1:1054"

// SourceInboundTag 返回第 k（从 1 开始）条来源规则专用入站的 tag。
func SourceInboundTag(k int) string { return sourceInboundTag + strconv.Itoa(k) }

// SourceInboundAddr 返回第 k 条来源规则专用入站的监听地址：主入站端口 + k。
func SourceInboundAddr(upstream string, k int) (string, error) {
	host, portText, err := net.SplitHostPort(upstream)
	if err != nil {
		return "", err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port+k > 65535 {
		return "", fmt.Errorf("DNS 入站端口 %q 无效", portText)
	}
	return net.JoinHostPort(host, strconv.Itoa(port+k)), nil
}
