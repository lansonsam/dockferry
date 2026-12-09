package httpx

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
)

// Origins 是允许访问面板的浏览器来源（逗号分隔的显式列表），用于写请求和 WebSocket 的 Origin 校验。
// 例如安装脚本写入的 "http://localhost:3088,http://192.168.1.10:3088"。
type Origins struct {
	spec  string
	exact map[string]bool
}

// ParseOrigins 解析来源列表。https 任意主机；http 只允许 localhost 和本机 / 内网 IP
// （10/8、172.16/12、192.168/16、fc00::/7、Tailscale 的 100.64/10），明文 HTTP 不应经过公网。
func ParseOrigins(spec string) (*Origins, error) {
	o := &Origins{exact: map[string]bool{}}
	var parts []string
	for p := range strings.SplitSeq(spec, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		u, err := url.Parse(p)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
			(u.Scheme != "http" && u.Scheme != "https") {
			return nil, errors.New("DOCKFERRY_WEB_ORIGIN 每一项必须是不带路径的浏览器 Origin：" + p)
		}
		if u.Scheme == "http" && !localHost(u.Hostname()) {
			return nil, errors.New("DOCKFERRY_WEB_ORIGIN 里本机和内网 IP 以外的地址必须用 HTTPS：" + p)
		}
		norm := u.Scheme + "://" + strings.ToLower(u.Host)
		if !o.exact[norm] {
			o.exact[norm] = true
			parts = append(parts, norm)
		}
	}
	if len(parts) == 0 {
		return nil, errors.New("DOCKFERRY_WEB_ORIGIN 不能为空")
	}
	o.spec = strings.Join(parts, ",")
	return o, nil
}

// MustParseOrigins 用于测试和常量配置。
func MustParseOrigins(spec string) *Origins {
	o, err := ParseOrigins(spec)
	if err != nil {
		panic(err)
	}
	return o
}

// Allow 判断请求头里的 Origin 是否在列表里（浏览器发的 Origin 已是小写规范形式）。
func (o *Origins) Allow(origin string) bool { return origin != "" && o.exact[origin] }

// Secure 表示所有来源都是 https，此时会话 Cookie 可以带 Secure；有 http 来源时不能带，否则 http 访问拿不到会话。
func (o *Origins) Secure() bool {
	for k := range o.exact {
		if !strings.HasPrefix(k, "https://") {
			return false
		}
	}
	return true
}

// String 返回规范化后的配置，用于日志和调试台展示。
func (o *Origins) String() string { return o.spec }

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func localHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || cgnat.Contains(ip)
}
