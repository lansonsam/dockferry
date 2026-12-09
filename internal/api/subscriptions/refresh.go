package subscriptions

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/sharelink"
	"dockferry.local/core/internal/store"
)

// 订阅过滤与刷新（subscriptions.go 的处理流程之外的部分）：
// include 命中才保留、exclude 命中即丢弃、renameRules 每行「正则=>替换」按顺序应用。
// 正则错误在创建/更新时就拒绝（validateInput），这里假定规则合法。

type renameRule struct {
	re   *regexp.Regexp
	repl string
}

// compileFilters 复核 include/exclude 两个正则；错误信息指明是哪个。
func compileFilters(include, exclude string) error {
	if include != "" {
		if _, err := regexp.Compile(include); err != nil {
			return fmt.Errorf("包含规则不是有效正则")
		}
	}
	if exclude != "" {
		if _, err := regexp.Compile(exclude); err != nil {
			return fmt.Errorf("排除规则不是有效正则")
		}
	}
	return nil
}

// parseRenameRules 解析「每行 正则=>替换」；行内没有 => 或正则无效视为配置错误，
// 在创建/更新时 400，而不是刷新时静默跳过——用户以为自己配了规则，实际没生效更难排查。
// 替换文本支持 Go 的 $1 分组引用（regexp.ReplaceAllString 的展开语义）。
func parseRenameRules(text string) ([]renameRule, error) {
	var out []renameRule
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		pattern, repl, ok := strings.Cut(line, "=>")
		if !ok {
			return nil, fmt.Errorf("重命名规则第 %d 行缺少 =>", i+1)
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("重命名规则第 %d 行不是有效正则", i+1)
		}
		out = append(out, renameRule{re: re, repl: repl})
	}
	return out, nil
}

// parseSubscriptionNodes 解析订阅文本并应用过滤、重命名：
//   - 单行解析失败不进节点列表（整批不失败），错误细节不进历史记录——链接里有密钥；
//   - 过滤和重命名都作用于节点名（先过滤、后改名，和用户阅读配置的顺序一致）；
//   - 改名后重名的节点保留先出现的一条——同一订阅里的重名节点本来也无法共存。
// 第三个返回值是过滤前成功解析的条数：过滤后剩零条是合法结果（用户配置的过滤生效），
// 和“整份内容解析不出任何节点”的失败必须区分开。
func parseSubscriptionNodes(body []byte, sub store.Subscription) ([]store.NewNode, []string, int) {
	parsed, errs := sharelink.ParseLines(string(body))
	var include, exclude *regexp.Regexp
	if sub.IncludeFilter != "" {
		include = regexp.MustCompile(sub.IncludeFilter) // validateInput 已保证可编译
	}
	if sub.ExcludeFilter != "" {
		exclude = regexp.MustCompile(sub.ExcludeFilter)
	}
	rules, _ := parseRenameRules(sub.RenameRules)
	seen := map[string]bool{}
	out := []store.NewNode{}
	for _, node := range parsed {
		name, _ := node["name"].(string)
		if include != nil && !include.MatchString(name) {
			continue
		}
		if exclude != nil && exclude.MatchString(name) {
			continue
		}
		for _, rule := range rules {
			name = rule.re.ReplaceAllString(name, rule.repl)
		}
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		node["name"] = name
		nn, err := nodeToNewNode(node)
		if err != nil {
			continue
		}
		out = append(out, nn)
	}
	return out, errs, len(parsed)
}

// nodeToNewNode 把 sharelink 的 map 转成仓库写入结构。sharelink.ParseLines 已做
// 协议级校验，这里只做类型搬运；意外形状（缺字段、类型不符）返回错误，调用方跳过该行。
func nodeToNewNode(node map[string]any) (store.NewNode, error) {
	raw, err := json.Marshal(node)
	if err != nil {
		return store.NewNode{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return store.NewNode{}, err
	}
	var common struct {
		Name     string      `json:"name"`
		Protocol string      `json:"protocol"`
		Server   string      `json:"server"`
		Port     json.Number `json:"port"`
		Region   string      `json:"region"`
	}
	if err := json.Unmarshal(raw, &common); err != nil {
		return store.NewNode{}, err
	}
	port, err := common.Port.Int64()
	if err != nil || common.Name == "" || common.Server == "" {
		return store.NewNode{}, errors.New("节点缺少必填字段")
	}
	for _, k := range []string{"protocol", "name", "server", "port", "region", "enabled"} {
		delete(fields, k)
	}
	options, err := json.Marshal(fields)
	if err != nil {
		return store.NewNode{}, err
	}
	return store.NewNode{
		Name: common.Name, Protocol: common.Protocol, Server: common.Server,
		Port: int(port), Region: common.Region, Options: json.RawMessage(options), Enabled: true,
	}, nil
}

// parseUsage 解析 subscription-userinfo 响应头（upload=…; download=…; total=…; expire=…）。
// expire 是秒级 Unix 时间戳，存储统一用毫秒。无法解析或完全缺失返回 nil——usage 保留为 null。
func parseUsage(header string) json.RawMessage {
	if header == "" {
		return nil
	}
	values := map[string]int64{}
	for _, part := range strings.Split(header, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			continue
		}
		values[strings.TrimSpace(strings.ToLower(key))] = n
	}
	if len(values) == 0 {
		return nil
	}
	doc := map[string]any{
		"upload": values["upload"], "download": values["download"], "total": values["total"], "expire": nil,
	}
	if expire := values["expire"]; expire > 0 {
		doc["expire"] = expire * 1000
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil
	}
	return json.RawMessage(raw)
}

// validSubURL 与前端 z.url() 对齐：要求是绝对 URL（有 scheme 和主机），不限定 http——
// 拉取时 netfetch 的出站政策会拒绝非 http/https，创建阶段不重复造一套校验。
func validSubURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// sanitizeFetchError 把拉取失败归类成不携带地址和密钥的中文说明：
// 原始错误（net/url 包装）里可能拼有完整订阅地址，而地址本身常常带凭据，
// 不能出现在历史记录和接口响应里。
func sanitizeFetchError(err error) string {
	if errors.Is(err, netfetch.ErrPolicy) {
		return "目标地址被出站安全策略拒绝"
	}
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "远程返回 "):
		return msg // 仅状态码，无敏感信息
	case strings.Contains(msg, "response too large"):
		return "订阅内容超过大小上限"
	case strings.Contains(msg, "certificate"):
		return "TLS 证书校验失败"
	case strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "Client.Timeout"):
		return "连接订阅服务器超时"
	}
	return "网络错误或超时"
}
