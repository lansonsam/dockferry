package sharelink

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

const testUUID = "a3e7c9d4-1234-4abc-8def-0123456789ab"

// 测试数据里密码统一用 p@ss / pw@ss（含必须百分号编码的字符），验证编解码往返。

func vmessLink(t *testing.T) string {
	t.Helper()
	payload := fmt.Sprintf(`{"v":"2","ps":"香港 01","add":"hk.example.com","port":"443","id":"%s","aid":"0","net":"ws","type":"none","host":"","path":"/ws","tls":"tls","sni":"hk.example.com"}`, testUUID)
	return "vmess://" + base64.StdEncoding.EncodeToString([]byte(payload))
}

func TestParseVMess(t *testing.T) {
	node, err := Parse(vmessLink(t))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	checks := map[string]any{
		"protocol": "vmess", "name": "香港 01", "server": "hk.example.com",
		"uuid": testUUID, "transport": "ws", "path": "/ws", "tls": true, "sni": "hk.example.com",
		"region": "HK",
	}
	for k, want := range checks {
		if node[k] != want {
			t.Errorf("%s = %v, want %v", k, node[k], want)
		}
	}
	if port, _ := node["port"].(int); port != 443 {
		t.Errorf("port = %v", node["port"])
	}

	// 反向生成后可以再解析，关键字段不变
	link, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !strings.HasPrefix(link, "vmess://") {
		t.Fatalf("link = %q", link)
	}
	again, err := Parse(link)
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if again["uuid"] != testUUID || again["server"] != "hk.example.com" || again["name"] != "香港 01" {
		t.Fatalf("roundtrip = %v", again)
	}
}

func TestParseVLESS(t *testing.T) {
	link := "vless://" + testUUID + "@hk.example.com:443?security=reality&sni=www.microsoft.com&flow=xtls-rprx-vision&pbk=PUBKEY&sid=ab12&fp=firefox&type=tcp#" +
		"%E9%A6%99%E6%B8%AF%2002"
	node, err := Parse(link)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if node["protocol"] != "vless" || node["uuid"] != testUUID || node["reality"] != true ||
		node["tls"] != true || node["publicKey"] != "PUBKEY" || node["shortId"] != "ab12" ||
		node["fingerprint"] != "firefox" || node["flow"] != "xtls-rprx-vision" || node["name"] != "香港 02" {
		t.Fatalf("node = %v", node)
	}

	roundtrip, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, err := Parse(roundtrip)
	if err != nil {
		t.Fatalf("re-parse %q: %v", roundtrip, err)
	}
	if again["reality"] != true || again["publicKey"] != "PUBKEY" || again["name"] != "香港 02" {
		t.Fatalf("roundtrip = %v", again)
	}

	// security 缺省：tls=false、reality=false，指纹缺省 chrome
	plain, err := Parse("vless://" + testUUID + "@example.com:443#x")
	if err != nil {
		t.Fatalf("plain parse: %v", err)
	}
	if plain["tls"] != false || plain["reality"] != false || plain["fingerprint"] != "chrome" || plain["transport"] != "tcp" {
		t.Fatalf("plain = %v", plain)
	}
}

func TestParseTrojan(t *testing.T) {
	// 密码 p@ss#w 含 @ 和 #，按规范百分号编码（p%40ss%23w）
	node, err := Parse("trojan://p%40ss%23w@example.com:8443?sni=example.com&allowInsecure=1#tj")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if node["password"] != "p@ss#w" || node["port"] != 8443 || node["insecure"] != true || node["sni"] != "example.com" {
		t.Fatalf("node = %v", node)
	}
	link, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, err := Parse(link)
	if err != nil {
		t.Fatalf("re-parse %q: %v", link, err)
	}
	if again["password"] != "p@ss#w" || again["insecure"] != true {
		t.Fatalf("roundtrip = %v", again)
	}
}

func TestParseSS(t *testing.T) {
	userinfo := base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:secret-pw"))
	link := "ss://" + userinfo + "@1.2.3.4:8388#ss-node"
	node, err := Parse(link)
	if err != nil {
		t.Fatalf("sip002 parse: %v", err)
	}
	if node["method"] != "aes-128-gcm" || node["password"] != "secret-pw" ||
		node["server"] != "1.2.3.4" || node["port"] != 8388 || node["name"] != "ss-node" {
		t.Fatalf("node = %v", node)
	}

	// 反向生成 → 再解析
	encoded, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, err := Parse(encoded)
	if err != nil {
		t.Fatalf("re-parse %q: %v", encoded, err)
	}
	if again["method"] != "aes-128-gcm" || again["password"] != "secret-pw" {
		t.Fatalf("roundtrip = %v", again)
	}

	// SIP002 明文用户信息（p@ss 百分号编码为 p%40ss）
	plain, err := Parse("ss://chacha20-ietf-poly1305:" + url.PathEscape("p@ss") + "@example.com:8388")
	if err != nil || plain["password"] != "p@ss" || plain["method"] != "chacha20-ietf-poly1305" {
		t.Fatalf("plain userinfo = %v, %v", plain, err)
	}

	// 旧版整体 base64
	legacy := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:pw@9.9.9.9:443"))
	lg, err := Parse("ss://" + legacy + "#legacy")
	if err != nil || lg["server"] != "9.9.9.9" || lg["password"] != "pw" || lg["name"] != "legacy" {
		t.Fatalf("legacy = %v, %v", lg, err)
	}

	// 插件参数原样保留（含 2022-blake3 方法）
	plugin := "ss://" + base64.RawURLEncoding.EncodeToString([]byte("2022-blake3-aes-128-gcm:key")) +
		"@example.com:8388/?plugin=" + "obfs-local%3Bobfs%3Dhttp#x"
	pn, err := Parse(plugin)
	if err != nil || pn["plugin"] != "obfs-local;obfs=http" || pn["method"] != "2022-blake3-aes-128-gcm" {
		t.Fatalf("plugin = %v, %v", pn, err)
	}

	// simple-obfs 旧名归一化成 sing-box 的 obfs-local；参数保持「k=v;k=v」。
	legacyPlugin := "ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:key")) +
		"@example.com:8388/?plugin=" + "simple-obfs%3Bobfs%3Dhttp%3Bobfs-host%3Dcdn.example.com#x"
	lp, err := Parse(legacyPlugin)
	if err != nil || lp["plugin"] != "obfs-local;obfs=http;obfs-host=cdn.example.com" {
		t.Fatalf("legacy plugin = %v, %v", lp, err)
	}
	// sing-box 不支持的插件在导入校验阶段就丢掉
	if err := validate(lp); err != nil {
		t.Fatalf("obfs-local should pass validation: %v", err)
	}
	bad := map[string]any{"protocol": "shadowsocks", "name": "x", "server": "a", "port": 8388,
		"method": "aes-256-gcm", "password": "p", "plugin": "kcptun;key=x"}
	if err := validate(bad); err == nil {
		t.Fatal("unsupported plugin should fail validation")
	}
}

func TestParseHysteria2(t *testing.T) {
	// 密码 pw@ss 编码为 pw%40ss
	node, err := Parse("hysteria2://pw%40ss@example.com:443?sni=x.example.com&insecure=1&obfs=salamander&obfs-password=obfs-pw#hy 节点")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if node["protocol"] != "hysteria2" || node["password"] != "pw@ss" || node["insecure"] != true ||
		node["obfsPassword"] != "obfs-pw" || node["sni"] != "x.example.com" {
		t.Fatalf("node = %v", node)
	}
	// hy2 别名
	alias, err := Parse("hy2://pw@example.com:443#alias")
	if err != nil || alias["protocol"] != "hysteria2" {
		t.Fatalf("hy2 alias = %v, %v", alias, err)
	}
	// 反向生成保留混淆密码
	link, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, err := Parse(link)
	if err != nil || again["obfsPassword"] != "obfs-pw" || again["insecure"] != true || again["password"] != "pw@ss" {
		t.Fatalf("roundtrip = %v, %v", again, err)
	}
}

func TestParseTUIC(t *testing.T) {
	link := "tuic://" + testUUID + ":pw%40ss@example.com:443?congestion_control=cubic&sni=t.example.com&alpn=h3#tuic 节点"
	node, err := Parse(link)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if node["uuid"] != testUUID || node["password"] != "pw@ss" || node["congestion"] != "cubic" ||
		node["sni"] != "t.example.com" || node["alpn"] != "h3" {
		t.Fatalf("node = %v", node)
	}
	encoded, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, err := Parse(encoded)
	if err != nil || again["password"] != "pw@ss" || again["congestion"] != "cubic" {
		t.Fatalf("roundtrip = %v, %v", again, err)
	}
}

func TestParseRejections(t *testing.T) {
	// 空输入不是错误：粘贴框为空时不该报错
	if nodes, errs := ParseLines(" \n\n"); len(nodes) != 0 || len(errs) != 0 {
		t.Errorf("empty input = %d nodes %v errs, want 0/0", len(nodes), errs)
	}
	for _, link := range []string{
		"not-a-link",
		"http://user@example.com:8080", // 不支持解析的协议
		"vmess://!!!not-base64!!!",
		"vmess://" + base64.StdEncoding.EncodeToString([]byte(`{"add":"x"}`)), // 缺 id/port
		"vless://@example.com:443",             // 缺 UUID
		"vless://not-a-uuid@example.com:443#x", // UUID 格式错误（validate 阶段）
		"trojan://@example.com:443",            // 缺密码
		"ss://***",                             // 无效 base64
		"ss://" + base64.RawURLEncoding.EncodeToString([]byte("unknown-method:pw@example.com:8388")),
		"tuic://" + testUUID + "@example.com:443", // 缺密码
		"anytls://@example.com:443",               // 缺密码
		"anytls://pw@example.com:443?fp=ie6#x",    // 指纹不支持（validate 阶段）
	} {
		nodes, errs := ParseLines(link)
		if len(nodes) != 0 || len(errs) != 1 {
			t.Errorf("ParseLines(%q) = %d nodes %v errs, want 0/1", link, len(nodes), errs)
		}
	}
}

func TestParseLinesContainer(t *testing.T) {
	links := vmessLink(t) + "\ntrojan://pw@example.com:443#tj\n"
	// 逐行明文
	nodes, errs := ParseLines(links)
	if len(nodes) != 2 || len(errs) != 0 {
		t.Fatalf("plain lines = %d nodes %v", len(nodes), errs)
	}
	// 整体 base64 容器（订阅的常见包装）
	container := base64.StdEncoding.EncodeToString([]byte(links))
	nodes, errs = ParseLines(container)
	if len(nodes) != 2 || len(errs) != 0 {
		t.Fatalf("container = %d nodes %v errs", len(nodes), errs)
	}
	// 空行和注释行被忽略；失败行不中断整批
	mixed := "# 注释\n\n" + vmessLink(t) + "\ngarbage-line\ntrojan://pw@example.com:443#tj\n"
	nodes, errs = ParseLines(mixed)
	if len(nodes) != 2 || len(errs) != 1 {
		t.Fatalf("mixed = %d nodes %v", len(nodes), errs)
	}
	if !strings.Contains(errs[0], "第 4 行") {
		t.Fatalf("error should name the line number: %v", errs)
	}
}

func TestParseLinesTruncatesLongNames(t *testing.T) {
	long := strings.Repeat("节", 100)
	link := "trojan://pw@example.com:443#" + long
	nodes, errs := ParseLines(link)
	if len(nodes) != 1 || len(errs) != 0 {
		t.Fatalf("nodes = %d errs %v", len(nodes), errs)
	}
	if name := nodes[0]["name"].(string); len([]rune(name)) != 64 {
		t.Fatalf("name length = %d runes", len([]rune(name)))
	}
}

func TestEncodeUnsupported(t *testing.T) {
	if _, err := Encode(map[string]any{"protocol": "wireguard"}); err == nil {
		t.Fatal("wireguard encode should fail")
	}
	if _, err := Encode(map[string]any{"protocol": "socks"}); err == nil {
		t.Fatal("socks encode should fail")
	}
}

func TestParseAnyTLS(t *testing.T) {
	link := "anytls://p%40ss@example.com:22001?sni=cdn.example.com&alpn=h2&fp=chrome&insecure=1#anytls 节点"
	node, err := Parse(link)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if node["protocol"] != "anytls" || node["password"] != "p@ss" || node["sni"] != "cdn.example.com" ||
		node["alpn"] != "h2" || node["fingerprint"] != "chrome" || node["insecure"] != true ||
		node["port"] != 22001 || node["name"] != "anytls 节点" {
		t.Fatalf("node = %v", node)
	}
	if err := validate(node); err != nil {
		t.Fatalf("validate: %v", err)
	}
	encoded, err := Encode(node)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, err := Parse(encoded)
	if err != nil || again["password"] != "p@ss" || again["fingerprint"] != "chrome" || again["insecure"] != true || again["alpn"] != "h2" {
		t.Fatalf("roundtrip = %v, %v", again, err)
	}
}

func TestGuessRegion(t *testing.T) {
	cases := map[string]string{
		"🇭🇰 香港 IEPL 01":    "HK",
		"🇫🇷 Paris 02":      "FR",
		"🇳🇱 阿姆斯特丹":         "NL",
		"土耳其低倍率":           "TR",
		"Canada Toronto":    "CA",
		"🇦🇷 阿根廷家宽":         "AR",
		"普通节点无地区":          "",
		"test-debug-server": "",
	}
	for name, want := range cases {
		if got := guessRegion(name); got != want {
			t.Errorf("guessRegion(%q) = %q, want %q", name, got, want)
		}
	}
	// 长词优先：印度尼西亚 / 印尼 必须先于「印度」匹配，不能误归 IN。
	for name, want := range map[string]string{
		"印度尼西亚 节点": "ID",
		"印尼 雅加达":   "ID",
		"印度 孟买":    "IN",
		"Indonesia 01": "ID",
		"India 01":     "IN",
	} {
		if got := guessRegion(name); got != want {
			t.Errorf("guessRegion(%q) = %q, want %q", name, got, want)
		}
	}
}
