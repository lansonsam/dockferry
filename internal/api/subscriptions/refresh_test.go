package subscriptions

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"dockferry.local/core/internal/netfetch"
	"dockferry.local/core/internal/store"
)

func trojanLine(name, server string) string {
	return "trojan://pw@" + server + ":443#" + name
}

func TestParseSubscriptionNodesFilters(t *testing.T) {
	text := trojanLine("香港 01", "hk.example.com") + "\n" +
		trojanLine("日本 01", "jp.example.com") + "\n" +
		trojanLine("美国 01", "us.example.com") + "\n"

	// include 命中才保留
	sub := store.Subscription{IncludeFilter: "香港|日本"}
	nodes, _, _ := parseSubscriptionNodes([]byte(text), sub)
	if len(nodes) != 2 {
		t.Fatalf("include = %d nodes", len(nodes))
	}

	// exclude 命中丢弃
	sub = store.Subscription{IncludeFilter: "香港|日本", ExcludeFilter: "日本"}
	nodes, _, _ = parseSubscriptionNodes([]byte(text), sub)
	if len(nodes) != 1 || nodes[0].Name != "香港 01" {
		t.Fatalf("include+exclude = %+v", nodes)
	}

	// 只有 exclude：其余全保留
	sub = store.Subscription{ExcludeFilter: "美国"}
	nodes, _, _ = parseSubscriptionNodes([]byte(text), sub)
	if len(nodes) != 2 {
		t.Fatalf("exclude only = %d", len(nodes))
	}
}

func TestParseSubscriptionNodesRename(t *testing.T) {
	text := trojanLine("香港 01", "hk.example.com") + "\n" + trojanLine("香港 02", "hk2.example.com") + "\n"
	sub := store.Subscription{RenameRules: `香港=>HK
(\d+)=>[$1]`}
	nodes, _, _ := parseSubscriptionNodes([]byte(text), sub)
	if len(nodes) != 2 {
		t.Fatalf("renamed = %d", len(nodes))
	}
	if nodes[0].Name != "HK [01]" || nodes[1].Name != "HK [02]" {
		t.Fatalf("names = %q %q", nodes[0].Name, nodes[1].Name)
	}

	// 重命名后重名：只保留先出现的一条
	sub = store.Subscription{RenameRules: `.*=>同名`}
	nodes, _, _ = parseSubscriptionNodes([]byte(text), sub)
	if len(nodes) != 1 {
		t.Fatalf("collision dedupe = %d", len(nodes))
	}

	// 改名成空白：该节点丢弃
	sub = store.Subscription{RenameRules: `香港 01=>`}
	nodes, _, _ = parseSubscriptionNodes([]byte(text), sub)
	if len(nodes) != 1 || nodes[0].Name != "香港 02" {
		t.Fatalf("empty rename = %+v", nodes)
	}
}

func TestParseSubscriptionNodesBadLines(t *testing.T) {
	// 单行解析失败不进列表，整批继续
	text := trojanLine("香港 01", "hk.example.com") + "\nnot-a-link\n"
	nodes, errs, _ := parseSubscriptionNodes([]byte(text), store.Subscription{})
	if len(nodes) != 1 || len(errs) != 1 {
		t.Fatalf("nodes = %d errs = %v", len(nodes), errs)
	}

	// base64 整体容器
	container := base64.StdEncoding.EncodeToString([]byte(trojanLine("香港 01", "hk.example.com")))
	nodes, _, _ = parseSubscriptionNodes([]byte(container), store.Subscription{})
	if len(nodes) != 1 {
		t.Fatalf("container = %d", len(nodes))
	}
}

func TestValidateInputRegexAndRenameRules(t *testing.T) {
	base := `{"name":"测试","url":"https://example.com/sub","enabled":true,"autoUpdateHours":24,"include":"","exclude":"","renameRules":""}`
	if _, err := validateInput([]byte(base)); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	for _, tc := range []struct{ key, value, want string }{
		{"include", `[`, "包含规则"},
		{"exclude", `(`, "排除规则"},
		{"renameRules", `没有箭头`, "缺少 =>"},
		{"renameRules", `[=>x`, "有效正则"},
	} {
		body := fmt.Sprintf(`{"name":"测试","url":"https://example.com/sub","enabled":true,"autoUpdateHours":24,"include":"","exclude":"","renameRules":"","%s":%q}`,
			tc.key, tc.value)
		_, err := validateInput([]byte(body))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s = %q: err %v, want mention %q", tc.key, tc.value, err, tc.want)
		}
	}

	// 名称/地址/间隔的边界
	for _, body := range []string{
		`{"name":"","url":"https://x.co","enabled":true,"autoUpdateHours":24,"include":"","exclude":"","renameRules":""}`,
		`{"name":"x","url":"not a url","enabled":true,"autoUpdateHours":24,"include":"","exclude":"","renameRules":""}`,
		`{"name":"x","url":"https://x.co","enabled":true,"autoUpdateHours":721,"include":"","exclude":"","renameRules":""}`,
		`{"name":"x","url":"https://x.co","enabled":true,"autoUpdateHours":-1,"include":"","exclude":"","renameRules":""}`,
	} {
		if _, err := validateInput([]byte(body)); err == nil {
			t.Fatalf("%s should be rejected", body)
		}
	}

	// 未知字段拒绝（strict）
	strict := `{"name":"x","url":"https://x.co","enabled":true,"autoUpdateHours":24,"include":"","exclude":"","renameRules":"","extra":1}`
	if _, err := validateInput([]byte(strict)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestParseUsage(t *testing.T) {
	// 完整头：expire 秒转毫秒
	usage := parseUsage("upload=100; download=200; total=300; expire=1735689600")
	if usage == nil {
		t.Fatal("usage missing")
	}
	var doc struct {
		Upload   int64 `json:"upload"`
		Download int64 `json:"download"`
		Total    int64 `json:"total"`
		Expire   int64 `json:"expire"`
	}
	if err := json.Unmarshal(usage, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Upload != 100 || doc.Download != 200 || doc.Total != 300 || doc.Expire != 1735689600000 {
		t.Fatalf("usage = %+v", doc)
	}

	// 缺失或损坏：nil（usage 保留 null）
	for _, header := range []string{"", "garbage", "upload=abc"} {
		if u := parseUsage(header); u != nil {
			t.Fatalf("parseUsage(%q) = %s, want nil", header, u)
		}
	}
}

func TestSanitizeFetchError(t *testing.T) {
	// 政策拒绝原样归类
	if got := sanitizeFetchError(fmt.Errorf("%w: 目标是私网", netfetch.ErrPolicy)); got != "目标地址被出站安全策略拒绝" {
		t.Fatalf("policy = %q", got)
	}
	// 状态码透传（只有数字，无地址）
	if got := sanitizeFetchError(errors.New("远程返回 404")); got != "远程返回 404" {
		t.Fatalf("status = %q", got)
	}
	// 网络错误不携带原始文本：原始错误里可能拼有完整订阅地址（含凭据）
	leak := errors.New(`Get "https://sub.example.com/secret-token-123": dial tcp: timeout`)
	got := sanitizeFetchError(leak)
	if got == leak.Error() || strings.Contains(got, "secret-token") || strings.Contains(got, "sub.example.com") {
		t.Fatalf("sanitized message leaks the url: %q", got)
	}
}
