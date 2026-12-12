// Package sharelink：分享链接（vmess/vless/trojan/ss/hysteria2/tuic/anytls）与节点输入之间的双向转换。
//
// 阶段：M2。输出形状对齐 web/schemas/node.ts 的 nodeInputSchema（map 形式，键名一致），
// 调用方再交给 api/nodes 的严格解码复核。逐行解析时单行失败不影响其它行。
// wireguard/socks/http 没有通用的分享链接格式，不在支持范围内。
package sharelink

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 解析错误的原因面向用户，但不携带链接原文（里面有密钥）。
var errUnsupported = errors.New("不支持的协议或格式")

// Parse 解析一条分享链接，返回 nodeInputSchema 形状的 map；无法识别返回错误。
func Parse(line string) (map[string]any, error) {
	line = strings.TrimSpace(line)
	scheme, _, ok := strings.Cut(line, "://")
	if !ok {
		return nil, errUnsupported
	}
	switch strings.ToLower(scheme) {
	case "vmess":
		return parseVMess(line)
	case "vless":
		return parseVLESS(line)
	case "trojan":
		return parseTrojan(line)
	case "ss":
		return parseSS(line)
	case "hysteria2", "hy2":
		return parseHysteria2(line)
	case "tuic":
		return parseTUIC(line)
	case "anytls":
		return parseAnyTLS(line)
	}
	return nil, errUnsupported
}

// Encode 从节点（nodeSchema 形状或输入形状，多出字段忽略）生成分享链接。
// 密钥取自传入值本身——导出本来就是给用户复制走，调用方负责提供未脱敏数据。
func Encode(node map[string]any) (string, error) {
	protocol, _ := node["protocol"].(string)
	switch protocol {
	case "vmess":
		return encodeVMess(node)
	case "vless":
		return encodeVLESS(node)
	case "trojan":
		return encodeTrojan(node)
	case "shadowsocks":
		return encodeSS(node)
	case "hysteria2":
		return encodeHysteria2(node)
	case "tuic":
		return encodeTUIC(node)
	case "anytls":
		return encodeAnyTLS(node)
	}
	return "", errUnsupported
}

// ParseLines 逐行解析订阅或粘贴文本：忽略空行和 # 开头的注释；
// 单行失败记入 errors（不中断整批）。全文没有链接行时，尝试把整体按 base64
// 订阅容器解码后再逐行解析（订阅的常见包装）。
// numberedLine 保留原文行号：错误提示要能对应用户粘贴/订阅的原始内容。
type numberedLine struct {
	no   int
	text string
}

func ParseLines(text string) (nodes []map[string]any, errs []string) {
	lines := splitLines(text)
	if !hasLinkLine(lines) && len(lines) > 0 {
		// 整体 base64 容器（订阅的常见包装，可能带折行）：解码后确实出现链接才替换，
		// 否则按原文逐行处理——乱码碰巧是合法 base64 字符时不能吞掉逐行的错误信息。
		var joined strings.Builder
		for _, l := range lines {
			joined.WriteString(l.text)
		}
		if decoded, err := decodeBase64(joined.String()); err == nil {
			if inner := splitLines(string(decoded)); hasLinkLine(inner) {
				lines = inner
			}
		}
	}
	for _, line := range lines {
		node, err := Parse(line.text)
		if err != nil {
			errs = append(errs, fmt.Sprintf("第 %d 行无法解析", line.no))
			continue
		}
		if verr := validate(node); verr != nil {
			errs = append(errs, fmt.Sprintf("第 %d 行：%s", line.no, verr.Error()))
			continue
		}
		// 节点名合同上限 64 字符；订阅里的超长名字截断保留，不因此丢掉整个节点。
		if name, _ := node["name"].(string); utf8.RuneCountInString(name) > 64 {
			runes := []rune(name)
			node["name"] = string(runes[:64])
		}
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 && len(errs) == 0 && len(lines) > 0 {
		errs = append(errs, "未识别到有效的节点链接")
	}
	return nodes, errs
}

func splitLines(text string) []numberedLine {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var out []numberedLine
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, numberedLine{no: i + 1, text: line})
	}
	return out
}

func hasLinkLine(lines []numberedLine) bool {
	for _, line := range lines {
		if strings.Contains(line.text, "://") {
			return true
		}
	}
	return false
}

// decodeBase64 依次尝试 URL 安全/标准、有无填充四种常见变体。
func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding, base64.URLEncoding, base64.StdEncoding, base64.RawStdEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("base64 解码失败")
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func boolean(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

// regionGuess 按节点名猜地区代码（订阅节点通常不带地区，界面按代码显示国旗）。
var regionGuess = []struct {
	re   *regexp.Regexp
	code string
}{
	{regexp.MustCompile(`(?i)香港|HK|Hong`), "HK"},
	{regexp.MustCompile(`(?i)日本|JP|Tokyo|东京|大阪`), "JP"},
	{regexp.MustCompile(`(?i)新加坡|SG|狮城`), "SG"},
	{regexp.MustCompile(`(?i)台湾|TW`), "TW"},
	{regexp.MustCompile(`(?i)美国|US|洛杉矶|圣何塞`), "US"},
	{regexp.MustCompile(`(?i)韩国|KR|首尔`), "KR"},
	{regexp.MustCompile(`(?i)德国|DE`), "DE"},
	{regexp.MustCompile(`(?i)英国|UK|GB|伦敦`), "GB"},
}

func guessRegion(name string) string {
	for _, g := range regionGuess {
		if g.re.MatchString(name) {
			return g.code
		}
	}
	return ""
}

// fillCommon 填公共字段：名称缺省用「协议-服务器」，地区按名字猜。
func fillCommon(node map[string]any, name, server string, port int) {
	if name == "" {
		name = str(node, "protocol") + "-" + server
	}
	node["name"] = name
	node["server"] = server
	node["port"] = port
	node["region"] = guessRegion(name)
}

// hostPort 从 authority（host:port，支持 IPv6 方括号）拆出主机和端口。
func hostPort(authority string) (string, int, error) {
	host, portStr, err := net.SplitHostPort(authority)
	if err != nil {
		// 无端口写法（host 末尾没有 :port）按 443 处理，宽松兼容不规范订阅。
		if strings.Count(authority, ":") == 0 {
			return authority, 443, nil
		}
		return "", 0, errors.New("服务器地址格式不正确")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "", 0, errors.New("端口格式不正确")
	}
	return host, port, nil
}

func joinHostPort(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func queryGet(q url.Values, keys ...string) string {
	for _, k := range keys {
		if v := q.Get(k); v != "" {
			return v
		}
	}
	return ""
}

func firstInt(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

// ---- vmess：v2rayN 的 base64 JSON 容器 ----

func parseVMess(line string) (map[string]any, error) {
	payload := strings.TrimPrefix(line, "vmess://")
	// 容器里可能还带 #名称 或尾部空白；JSON 里不会有 #，直接截掉。
	if i := strings.IndexByte(payload, '#'); i >= 0 {
		payload = payload[:i]
	}
	raw, err := decodeBase64(strings.TrimSpace(payload))
	if err != nil {
		return nil, errors.New("vmess 内容不是有效的 base64")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, errors.New("vmess 内容不是有效的 JSON")
	}
	port := firstInt(m, "port")
	server := str(m, "add")
	uuid := str(m, "id")
	if server == "" || uuid == "" || port == 0 {
		return nil, errors.New("vmess 缺少地址、端口或 UUID")
	}
	transport := str(m, "net")
	if transport == "h2" {
		transport = "http"
	}
	tlsOn := str(m, "tls") == "tls"
	sni := str(m, "sni")
	if sni == "" && tlsOn {
		sni = str(m, "host")
	}
	node := map[string]any{
		"protocol":  "vmess",
		"uuid":      uuid,
		"alterId":   firstInt(m, "aid"),
		"security":  "auto",
		"transport": transport,
		"path":      str(m, "path"),
		"tls":       tlsOn,
		"sni":       sni,
	}
	fillCommon(node, str(m, "ps"), server, int(port))
	return node, nil
}

func encodeVMess(node map[string]any) (string, error) {
	server, port := str(node, "server"), firstInt(node, "port")
	transport := str(node, "transport")
	if transport == "http" {
		transport = "h2"
	}
	tlsv := ""
	if boolean(node, "tls") {
		tlsv = "tls"
	}
	payload := map[string]any{
		"v": "2", "ps": str(node, "name"), "add": server,
		"port": strconv.FormatInt(port, 10), "id": str(node, "uuid"),
		"aid": strconv.FormatInt(firstInt(node, "alterId"), 10),
		"net": transport, "type": "none", "host": "",
		"path": str(node, "path"), "tls": tlsv, "sni": str(node, "sni"),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return "vmess://" + base64.StdEncoding.EncodeToString(raw), nil
}

// ---- vless / trojan / tuic / hysteria2：标准 URL 形态 ----

// parseURLish 用 net/url 解析；这类链接的用户信息按规范百分号编码。
func parseURLish(line string) (*url.URL, error) {
	u, err := url.Parse(line)
	if err != nil || u.Host == "" {
		return nil, errors.New("链接格式不正确")
	}
	return u, nil
}

func parseVLESS(line string) (map[string]any, error) {
	u, err := parseURLish(line)
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(u.Host)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	uuid := u.User.Username()
	if uuid == "" {
		return nil, errors.New("vless 缺少 UUID")
	}
	security := q.Get("security")
	reality := security == "reality"
	transport := q.Get("type")
	if transport == "" {
		transport = "tcp"
	}
	fp := q.Get("fp")
	if fp == "" {
		fp = "chrome"
	}
	node := map[string]any{
		"protocol":    "vless",
		"uuid":        uuid,
		"flow":        q.Get("flow"),
		"transport":   transport,
		"tls":         security == "tls" || reality,
		"sni":         q.Get("sni"),
		"reality":     reality,
		"publicKey":   queryGet(q, "pbk"),
		"shortId":     queryGet(q, "sid"),
		"fingerprint": fp,
	}
	fillCommon(node, u.Fragment, host, port)
	return node, nil
}

func encodeVLESS(node map[string]any) (string, error) {
	q := url.Values{}
	security := "none"
	switch {
	case boolean(node, "reality"):
		security = "reality"
	case boolean(node, "tls"):
		security = "tls"
	}
	q.Set("security", security)
	q.Set("type", str(node, "transport"))
	for _, kv := range [][2]string{
		{"sni", str(node, "sni")}, {"flow", str(node, "flow")},
		{"pbk", str(node, "publicKey")}, {"sid", str(node, "shortId")},
		{"fp", str(node, "fingerprint")},
	} {
		if kv[1] != "" {
			q.Set(kv[0], kv[1])
		}
	}
	return fmt.Sprintf("vless://%s@%s?%s#%s",
		url.PathEscape(str(node, "uuid")),
		joinHostPort(str(node, "server"), int(firstInt(node, "port"))),
		q.Encode(), url.PathEscape(str(node, "name"))), nil
}

func parseTrojan(line string) (map[string]any, error) {
	u, err := parseURLish(line)
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(u.Host)
	if err != nil {
		return nil, err
	}
	password := u.User.Username()
	if password == "" {
		return nil, errors.New("trojan 缺少密码")
	}
	q := u.Query()
	transport := queryGet(q, "type")
	if transport == "" {
		transport = "tcp"
	}
	node := map[string]any{
		"protocol":  "trojan",
		"password":  password,
		"sni":       queryGet(q, "sni", "peer"),
		"transport": transport,
		"insecure":  queryGet(q, "allowInsecure", "insecure") == "1" || queryGet(q, "allowInsecure", "insecure") == "true",
	}
	fillCommon(node, u.Fragment, host, port)
	return node, nil
}

func encodeTrojan(node map[string]any) (string, error) {
	q := url.Values{}
	if v := str(node, "sni"); v != "" {
		q.Set("sni", v)
	}
	if v := str(node, "transport"); v != "" && v != "tcp" {
		q.Set("type", v)
	}
	if boolean(node, "insecure") {
		q.Set("allowInsecure", "1")
	}
	suffix := ""
	if len(q) > 0 {
		suffix = "?" + q.Encode()
	}
	return fmt.Sprintf("trojan://%s@%s%s#%s",
		url.PathEscape(str(node, "password")),
		joinHostPort(str(node, "server"), int(firstInt(node, "port"))),
		suffix, url.PathEscape(str(node, "name"))), nil
}

func parseHysteria2(line string) (map[string]any, error) {
	u, err := parseURLish(line)
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(u.Host)
	if err != nil {
		return nil, err
	}
	password := u.User.Username()
	if password == "" {
		return nil, errors.New("hysteria2 缺少密码")
	}
	q := u.Query()
	obfsPassword := ""
	if queryGet(q, "obfs") == "salamander" || queryGet(q, "obfs-password") != "" {
		obfsPassword = queryGet(q, "obfs-password")
	}
	up, _ := strconv.ParseInt(strings.TrimSuffix(queryGet(q, "upmbps", "up"), " Mbps"), 10, 64)
	down, _ := strconv.ParseInt(strings.TrimSuffix(queryGet(q, "downmbps", "down"), " Mbps"), 10, 64)
	node := map[string]any{
		"protocol":     "hysteria2",
		"password":     password,
		"sni":          q.Get("sni"),
		"upMbps":       up,
		"downMbps":     down,
		"obfsPassword": obfsPassword,
		"insecure":     q.Get("insecure") == "1" || q.Get("insecure") == "true",
	}
	fillCommon(node, u.Fragment, host, port)
	return node, nil
}

func encodeHysteria2(node map[string]any) (string, error) {
	q := url.Values{}
	if v := str(node, "sni"); v != "" {
		q.Set("sni", v)
	}
	if boolean(node, "insecure") {
		q.Set("insecure", "1")
	}
	if v := str(node, "obfsPassword"); v != "" {
		q.Set("obfs", "salamander")
		q.Set("obfs-password", v)
	}
	suffix := ""
	if len(q) > 0 {
		suffix = "?" + q.Encode()
	}
	return fmt.Sprintf("hysteria2://%s@%s%s#%s",
		url.PathEscape(str(node, "password")),
		joinHostPort(str(node, "server"), int(firstInt(node, "port"))),
		suffix, url.PathEscape(str(node, "name"))), nil
}

func parseTUIC(line string) (map[string]any, error) {
	u, err := parseURLish(line)
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(u.Host)
	if err != nil {
		return nil, err
	}
	uuid := u.User.Username()
	password, hasPassword := u.User.Password()
	if !hasPassword {
		password = ""
	}
	if uuid == "" || password == "" {
		return nil, errors.New("tuic 缺少 UUID 或密码")
	}
	q := u.Query()
	congestion := queryGet(q, "congestion_control", "congestion")
	if congestion == "" {
		congestion = "bbr"
	}
	node := map[string]any{
		"protocol":   "tuic",
		"uuid":       uuid,
		"password":   password,
		"congestion": congestion,
		"sni":        q.Get("sni"),
		"alpn":       q.Get("alpn"),
	}
	fillCommon(node, u.Fragment, host, port)
	return node, nil
}

func encodeTUIC(node map[string]any) (string, error) {
	q := url.Values{}
	if v := str(node, "congestion"); v != "" {
		q.Set("congestion_control", v)
	}
	if v := str(node, "sni"); v != "" {
		q.Set("sni", v)
	}
	if v := str(node, "alpn"); v != "" {
		q.Set("alpn", v)
	}
	suffix := ""
	if len(q) > 0 {
		suffix = "?" + q.Encode()
	}
	return fmt.Sprintf("tuic://%s:%s@%s%s#%s",
		url.PathEscape(str(node, "uuid")), url.PathEscape(str(node, "password")),
		joinHostPort(str(node, "server"), int(firstInt(node, "port"))),
		suffix, url.PathEscape(str(node, "name"))), nil
}

// ---- shadowsocks：SIP002 与旧版整体 base64 两种形态 ----

// anytls://password@host:port?sni=&alpn=&fp=&insecure=1#name（mihomo / sing-box 通用形态）
func parseAnyTLS(line string) (map[string]any, error) {
	u, err := parseURLish(line)
	if err != nil {
		return nil, err
	}
	host, port, err := hostPort(u.Host)
	if err != nil {
		return nil, err
	}
	password := u.User.Username()
	if password == "" {
		return nil, errors.New("anytls 缺少密码")
	}
	q := u.Query()
	insecure := queryGet(q, "insecure", "allowInsecure")
	node := map[string]any{
		"protocol":    "anytls",
		"password":    password,
		"sni":         queryGet(q, "sni", "peer"),
		"alpn":        q.Get("alpn"),
		"fingerprint": queryGet(q, "fp", "fingerprint"),
		"insecure":    insecure == "1" || insecure == "true",
	}
	fillCommon(node, u.Fragment, host, port)
	return node, nil
}

func encodeAnyTLS(node map[string]any) (string, error) {
	q := url.Values{}
	if v := str(node, "sni"); v != "" {
		q.Set("sni", v)
	}
	if v := str(node, "alpn"); v != "" {
		q.Set("alpn", v)
	}
	if v := str(node, "fingerprint"); v != "" {
		q.Set("fp", v)
	}
	if boolean(node, "insecure") {
		q.Set("insecure", "1")
	}
	suffix := ""
	if len(q) > 0 {
		suffix = "?" + q.Encode()
	}
	return fmt.Sprintf("anytls://%s@%s%s#%s",
		url.PathEscape(str(node, "password")),
		joinHostPort(str(node, "server"), int(firstInt(node, "port"))),
		suffix, url.PathEscape(str(node, "name"))), nil
}

func parseSS(line string) (map[string]any, error) {
	body := strings.TrimPrefix(line, "ss://")
	name := ""
	if i := strings.IndexByte(body, '#'); i >= 0 {
		if decoded, err := url.PathUnescape(body[i+1:]); err == nil {
			name = decoded
		} else {
			name = body[i+1:]
		}
		body = body[:i]
	}
	plugin := ""
	if i := strings.IndexByte(body, '?'); i >= 0 {
		if q, err := url.ParseQuery(body[i+1:]); err == nil {
			if p := q.Get("plugin"); p != "" {
				plugin = p
			}
		}
		body = body[:i]
	}
	var userinfo, authority string
	if i := strings.LastIndexByte(body, '@'); i >= 0 {
		// SIP002：method:password 在用户信息里（明文百分号编码或 base64）。
		userinfo, authority = body[:i], body[i+1:]
	} else {
		// 旧版：method:password@host:port 整体 base64。
		raw, err := decodeBase64(body)
		if err != nil {
			return nil, errors.New("ss 内容不是有效的 base64")
		}
		decoded := string(raw)
		i := strings.LastIndexByte(decoded, '@')
		if i < 0 {
			return nil, errors.New("ss 缺少服务器地址")
		}
		userinfo, authority = decoded[:i], decoded[i+1:]
	}
	// SIP002 在 host:port 后带一个路径斜杠（/?plugin= 或 /#名称），不属于地址本身。
	authority = strings.TrimSuffix(authority, "/")
	host, port, err := hostPort(authority)
	if err != nil {
		return nil, err
	}
	cred := userinfo
	if !strings.Contains(cred, ":") {
		raw, err := decodeBase64(cred)
		if err != nil {
			return nil, errors.New("ss 缺少加密方式或密码")
		}
		cred = string(raw)
	} else if decoded, err := url.PathUnescape(cred); err == nil {
		cred = decoded
	}
	method, password, _ := strings.Cut(cred, ":")
	if method == "" || password == "" {
		return nil, errors.New("ss 缺少加密方式或密码")
	}
	node := map[string]any{
		"protocol": "shadowsocks",
		"method":   method,
		"password": password,
		"plugin":   normalizeSSPlugin(plugin),
	}
	fillCommon(node, name, host, port)
	return node, nil
}

// normalizeSSPlugin 归一化 SIP002 插件参数：simple-obfs 是广泛使用的旧名，
// sing-box 的内部实现叫 obfs-local（文档只支持 obfs-local / v2ray-plugin），
// 不转换会在内核校验阶段报 plugin not found。形态保持「名称;k=v;k=v」。
func normalizeSSPlugin(plugin string) string {
	if plugin == "" {
		return ""
	}
	name, rest, _ := strings.Cut(plugin, ";")
	if name == "simple-obfs" {
		name = "obfs-local"
	}
	if rest == "" {
		return name
	}
	return name + ";" + rest
}

func encodeSS(node map[string]any) (string, error) {
	cred := str(node, "method") + ":" + str(node, "password")
	userinfo := base64.RawURLEncoding.EncodeToString([]byte(cred))
	query := ""
	if p := str(node, "plugin"); p != "" {
		query = "/?plugin=" + url.QueryEscape(p)
	}
	return fmt.Sprintf("ss://%s@%s%s#%s", userinfo,
		joinHostPort(str(node, "server"), int(firstInt(node, "port"))),
		query, url.PathEscape(str(node, "name"))), nil
}

// ---- 解析结果的最低限度校验：明显的坏数据在这一步就丢掉 ----

var (
	validUUIDRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	transportSet = map[string]bool{"tcp": true, "ws": true, "grpc": true, "http": true}
	fpSet        = map[string]bool{"chrome": true, "firefox": true, "safari": true, "edge": true, "random": true}
	ssMethodSet  = map[string]bool{
		"2022-blake3-aes-128-gcm": true, "2022-blake3-aes-256-gcm": true,
		"aes-128-gcm": true, "aes-256-gcm": true, "chacha20-ietf-poly1305": true,
	}
	congestionSet = map[string]bool{"bbr": true, "cubic": true, "new_reno": true}
	anytlsFPSet   = map[string]bool{"": true, "chrome": true, "firefox": true, "safari": true, "edge": true, "random": true}
)

func validate(node map[string]any) error {
	if str(node, "name") == "" || str(node, "server") == "" {
		return errors.New("缺少名称或服务器地址")
	}
	port := firstInt(node, "port")
	if port < 1 || port > 65535 {
		return errors.New("端口范围 1-65535")
	}
	switch str(node, "protocol") {
	case "vmess":
		if !validUUIDRe.MatchString(str(node, "uuid")) {
			return errors.New("UUID 格式不正确")
		}
		if !transportSet[str(node, "transport")] {
			return errors.New("传输方式不支持")
		}
	case "vless":
		if !validUUIDRe.MatchString(str(node, "uuid")) {
			return errors.New("UUID 格式不正确")
		}
		if !transportSet[str(node, "transport")] || !fpSet[str(node, "fingerprint")] {
			return errors.New("传输参数不支持")
		}
	case "trojan":
		if !transportSet[str(node, "transport")] {
			return errors.New("传输方式不支持")
		}
	case "shadowsocks":
		if !ssMethodSet[str(node, "method")] {
			return errors.New("加密方式不支持")
		}
		// sing-box 只内置 obfs-local 和 v2ray-plugin 两种插件；其他名字内核起不来，
		// 在导入阶段就丢掉并说明，比应用配置时整批失败好排查。
		if plugin := str(node, "plugin"); plugin != "" {
			name, _, _ := strings.Cut(plugin, ";")
			if name != "obfs-local" && name != "v2ray-plugin" {
				return errors.New("插件不支持（仅 obfs-local / v2ray-plugin）")
			}
		}
	case "tuic":
		if !validUUIDRe.MatchString(str(node, "uuid")) || !congestionSet[str(node, "congestion")] {
			return errors.New("UUID 或拥塞控制参数不正确")
		}
	case "anytls":
		if !anytlsFPSet[str(node, "fingerprint")] {
			return errors.New("uTLS 指纹不支持")
		}
	case "hysteria2":
		// 必填项在解析时已检查
	}
	return nil
}
