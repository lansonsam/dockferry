package nodes

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// 输入合同与 web/schemas/node.ts 的 nodeInputSchema 一一对应（discriminated union）。
// Go 侧按协议各一个结构体，用 DisallowUnknownFields 严格解码：类型不对、未知字段
// 都直接拒绝。范围、枚举、必填字符串在 validate 里按前端 Zod 同样的规则复核，
// 错误信息沿用前端的中文文案，界面提示一致。
//
// 数值字段用 json.Number 拒绝小数（Zod 的 .int()）；前端 PATCH 可能只发 {enabled}
// 或完整表单，合并逻辑在 nodes.go。

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

// commonInput 是所有协议共有的字段；protocol 作判别字段单独处理。
type commonInput struct {
	Name     string      `json:"name"`
	Server   string      `json:"server"`
	Port     json.Number `json:"port"`
	Region   string      `json:"region"`
	Enabled  *bool       `json:"enabled"`
	Protocol string      `json:"protocol"`
}

type vmessInput struct {
	commonInput
	UUID      string      `json:"uuid"`
	AlterID   json.Number `json:"alterId"`
	Security  string      `json:"security"`
	Transport string      `json:"transport"`
	Path      string      `json:"path"`
	TLS       bool        `json:"tls"`
	SNI       string      `json:"sni"`
}

type vlessInput struct {
	commonInput
	UUID        string `json:"uuid"`
	Flow        string `json:"flow"`
	Transport   string `json:"transport"`
	TLS         bool   `json:"tls"`
	SNI         string `json:"sni"`
	Reality     bool   `json:"reality"`
	PublicKey   string `json:"publicKey"`
	ShortID     string `json:"shortId"`
	Fingerprint string `json:"fingerprint"`
}

type trojanInput struct {
	commonInput
	Password  string `json:"password"`
	SNI       string `json:"sni"`
	Transport string `json:"transport"`
	Insecure  bool   `json:"insecure"`
}

type shadowsocksInput struct {
	commonInput
	Method   string `json:"method"`
	Password string `json:"password"`
	Plugin   string `json:"plugin"`
}

type hysteria2Input struct {
	commonInput
	Password     string      `json:"password"`
	SNI          string      `json:"sni"`
	UpMbps       json.Number `json:"upMbps"`
	DownMbps     json.Number `json:"downMbps"`
	ObfsPassword string      `json:"obfsPassword"`
	Insecure     bool        `json:"insecure"`
}

type tuicInput struct {
	commonInput
	UUID       string `json:"uuid"`
	Password   string `json:"password"`
	Congestion string `json:"congestion"`
	SNI        string `json:"sni"`
	ALPN       string `json:"alpn"`
}

type anytlsInput struct {
	commonInput
	Password    string `json:"password"`
	SNI         string `json:"sni"`
	ALPN        string `json:"alpn"`
	Fingerprint string `json:"fingerprint"`
	Insecure    bool   `json:"insecure"`
}

type wireguardInput struct {
	commonInput
	PrivateKey    string      `json:"privateKey"`
	PeerPublicKey string      `json:"peerPublicKey"`
	PreSharedKey  string      `json:"preSharedKey"`
	LocalAddress  string      `json:"localAddress"`
	MTU           json.Number `json:"mtu"`
}

type socksInput struct {
	commonInput
	Username string `json:"username"`
	Password string `json:"password"`
}

type httpInput struct {
	commonInput
	Username string `json:"username"`
	Password string `json:"password"`
	TLS      bool   `json:"tls"`
}

// 前端 Zod 里 transport 是 "tcp" | "ws" | "grpc" | "http"
var transports = []string{"tcp", "ws", "grpc", "http"}

var (
	vmessSecurity  = []string{"auto", "aes-128-gcm", "chacha20-poly1305", "none"}
	vlessFlow      = []string{"", "xtls-rprx-vision"}
	fingerprints   = []string{"chrome", "firefox", "safari", "edge", "random"}
	ssMethods      = []string{"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305"}
	tuicCongestion = []string{"bbr", "cubic", "new_reno"}
	// anytls 的指纹可空（不启用 uTLS），其余与 vless 一致
	anytlsFingerprints = []string{"", "chrome", "firefox", "safari", "edge", "random"}
)

func oneOf(v string, allowed []string) bool {
	return slices.Contains(allowed, v)
}

// validUUID 按 z.uuid() 的版本无关格式校验：8-4-4-4-12 小写/大写十六进制。
func validUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// intRange 校验 json.Number 是范围内的整数；缺失（空值）视为不合法——
// Zod 里这些字段没有默认值，前端表单总是全量提交。
func intRange(n json.Number, min, max int64, message string) error {
	v, err := n.Int64()
	if err != nil || v < min || v > max {
		return invalid(message)
	}
	return nil
}

// intMin 校验是整数且不小于 min；上限和前端 Zod 一致（.int().min(n)，没有上限）。
func intMin(n json.Number, min int64, message string) error {
	v, err := n.Int64()
	if err != nil || v < min {
		return invalid(message)
	}
	return nil
}

// validateCommon 复核公共字段，返回规范化后的端口。
func validateCommon(c commonInput) (int, error) {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return 0, invalid("请输入节点名称")
	}
	if utf8.RuneCountInString(name) > 64 {
		return 0, invalid("节点名称不能超过 64 个字符")
	}
	if strings.TrimSpace(c.Server) == "" {
		return 0, invalid("请输入服务器地址")
	}
	if err := intRange(c.Port, 1, 65535, "端口范围 1-65535"); err != nil {
		return 0, err
	}
	if utf8.RuneCountInString(c.Region) > 4 {
		return 0, invalid("地区代码不能超过 4 个字符")
	}
	port, _ := c.Port.Int64()
	return int(port), nil
}

// validateProtocol 按协议复核专属字段。
func validateProtocol(input nodeInput) error {
	switch v := input.body.(type) {
	case vmessInput:
		if !validUUID(v.UUID) {
			return invalid("UUID 格式不正确")
		}
		if err := intMin(v.AlterID, 0, "Alter ID 格式不正确"); err != nil {
			return err
		}
		if !oneOf(v.Security, vmessSecurity) || !oneOf(v.Transport, transports) {
			return invalid("传输参数不正确")
		}
	case vlessInput:
		if !validUUID(v.UUID) {
			return invalid("UUID 格式不正确")
		}
		if !oneOf(v.Flow, vlessFlow) || !oneOf(v.Transport, transports) || !oneOf(v.Fingerprint, fingerprints) {
			return invalid("传输参数不正确")
		}
	case trojanInput:
		if v.Password == "" {
			return invalid("请输入密码")
		}
		if !oneOf(v.Transport, transports) {
			return invalid("传输参数不正确")
		}
	case shadowsocksInput:
		if !oneOf(v.Method, ssMethods) {
			return invalid("加密方式不正确")
		}
		if v.Password == "" {
			return invalid("请输入密码")
		}
	case hysteria2Input:
		if v.Password == "" {
			return invalid("请输入密码")
		}
		if err := intMin(v.UpMbps, 0, "上行带宽格式不正确"); err != nil {
			return err
		}
		if err := intMin(v.DownMbps, 0, "下行带宽格式不正确"); err != nil {
			return err
		}
	case tuicInput:
		if !validUUID(v.UUID) {
			return invalid("UUID 格式不正确")
		}
		if v.Password == "" {
			return invalid("请输入密码")
		}
		if !oneOf(v.Congestion, tuicCongestion) {
			return invalid("拥塞控制参数不正确")
		}
	case anytlsInput:
		if v.Password == "" {
			return invalid("请输入密码")
		}
		if !oneOf(v.Fingerprint, anytlsFingerprints) {
			return invalid("传输参数不正确")
		}
	case wireguardInput:
		if v.PrivateKey == "" {
			return invalid("请输入私钥")
		}
		if v.PeerPublicKey == "" {
			return invalid("请输入对端公钥")
		}
		if v.LocalAddress == "" {
			return invalid("请输入本地地址")
		}
		if err := intRange(v.MTU, 576, 9000, "MTU 范围 576-9000"); err != nil {
			return err
		}
	case socksInput, httpInput:
		// 凭据可空，无额外约束
	default:
		return invalid("不支持的协议类型")
	}
	return nil
}

// nodeInput 是一次完整且通过校验的节点输入。
type nodeInput struct {
	body any // 某协议的输入结构体（值类型），按 Protocol 判别
}

func (in nodeInput) common() commonInput {
	switch v := in.body.(type) {
	case vmessInput:
		return v.commonInput
	case vlessInput:
		return v.commonInput
	case trojanInput:
		return v.commonInput
	case shadowsocksInput:
		return v.commonInput
	case hysteria2Input:
		return v.commonInput
	case tuicInput:
		return v.commonInput
	case anytlsInput:
		return v.commonInput
	case wireguardInput:
		return v.commonInput
	case socksInput:
		return v.commonInput
	case httpInput:
		return v.commonInput
	}
	return commonInput{}
}

// decodeNodeInput 严格解码一份完整节点输入：先取判别字段，再按协议解整个对象。
// body 必须是完整输入（创建表单，或 PATCH 合并后的结果）。
func decodeNodeInput(body []byte) (nodeInput, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nodeInput{}, invalid("请求参数不正确")
	}
	for key, raw := range fields {
		if bytes.Equal(raw, []byte("null")) {
			return nodeInput{}, invalid("该字段不能为 null")
		}
		// json.Number 本身也接受引号内的数字，按 JSON 令牌类型对齐前端数字字段。
		if len(raw) == 0 || raw[0] != '"' {
			continue
		}
		for _, numeric := range []string{"port", "alterId", "upMbps", "downMbps", "mtu"} {
			// encoding/json 的结构体字段匹配允许大小写不同的键。
			if strings.EqualFold(key, numeric) {
				return nodeInput{}, invalid("数字字段必须是 JSON 数字")
			}
		}
	}
	var protocol string
	if err := json.Unmarshal(fields["protocol"], &protocol); err != nil {
		return nodeInput{}, invalid("不支持的协议类型")
	}
	strict := func(dest any) error {
		d := json.NewDecoder(bytes.NewReader(body))
		d.DisallowUnknownFields()
		if err := d.Decode(dest); err != nil {
			return err
		}
		return nil
	}
	var in nodeInput
	var err error
	switch protocol {
	case "vmess":
		var v vmessInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "vless":
		var v vlessInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "trojan":
		var v trojanInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "shadowsocks":
		var v shadowsocksInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "hysteria2":
		var v hysteria2Input
		err = strict(&v)
		in = nodeInput{body: v}
	case "tuic":
		var v tuicInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "anytls":
		var v anytlsInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "wireguard":
		var v wireguardInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "socks":
		var v socksInput
		err = strict(&v)
		in = nodeInput{body: v}
	case "http":
		var v httpInput
		err = strict(&v)
		in = nodeInput{body: v}
	default:
		return nodeInput{}, invalid("不支持的协议类型")
	}
	if err != nil {
		return nodeInput{}, invalid("请求参数不正确")
	}
	if _, verr := validateCommon(in.common()); verr != nil {
		return nodeInput{}, verr
	}
	if err := validateProtocol(in); err != nil {
		return nodeInput{}, err
	}
	return in, nil
}

// 拆分输入时要从协议结构体里剥离的键：公共字段 + enabled + protocol。
var nonOptionKeys = map[string]bool{
	"protocol": true, "name": true, "server": true, "port": true, "region": true, "enabled": true,
}

// optionsJSON 提取协议专属字段（含密钥）作为 nodes.options 的内容。
// 中间经过一次 marshal/unmarshal，值类型保持不变（json.Number / bool / string）。
func optionsJSON(in nodeInput) (json.RawMessage, error) {
	full, err := json.Marshal(in.body)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(full, &m); err != nil {
		return nil, err
	}
	for k := range nonOptionKeys {
		delete(m, k)
	}
	out, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		out = []byte(`{}`)
	}
	return json.RawMessage(out), nil
}

// secretKeys 是各协议里属于凭据的字段：列表/详情响应里脱敏为空字符串，
// 编辑时提交空字符串表示“保留原值”，提交非空值表示更换。
var secretKeys = map[string][]string{
	"vmess":       {"uuid"},
	"vless":       {"uuid"},
	"trojan":      {"password"},
	"shadowsocks": {"password"},
	"hysteria2":   {"password", "obfsPassword"},
	"tuic":        {"uuid", "password"},
	"anytls":      {"password"},
	"wireguard":   {"privateKey", "preSharedKey"},
	"socks":       {"password"},
	"http":        {"password"},
}

// SecretKeys 返回某协议的凭据字段副本；backup 导出脱敏和导入保留原值时用（由 app 注入）。
func SecretKeys(protocol string) []string { return slices.Clone(secretKeys[protocol]) }

// 可选凭据允许用 PATCH 的 null 清除，存储与响应仍使用字符串。
var optionalSecretKey = map[string]string{
	"hysteria2": "obfsPassword",
	"wireguard": "preSharedKey",
	"socks":     "password",
	"http":      "password",
}

// commonKeys 是输入合同里的公共字段（与 nonOptionKeys 一致）。
var commonKeys = []string{"protocol", "name", "server", "port", "region", "enabled"}

// mergePatch 把 PATCH 的部分字段叠加到当前节点上，得到一份完整输入：
//   - 缺省沿用已保存的值（NodePatch 的所有字段都是可选的）；
//   - patch 里的 protocol 与已保存的不同 = 切换协议：丢弃旧协议的专属字段，
//     否则严格解码会把它们当未知字段拒掉；此时新协议字段必须随 patch 全量提交；
//   - 协议不变时，密钥字段提交空字符串表示保留原值（响应里它们是脱敏的空串）。
func mergePatch(current []byte, patch map[string]json.RawMessage) ([]byte, error) {
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(current, &base); err != nil {
		return nil, errors.New("已保存的节点数据损坏")
	}
	// 服务端生成的只读字段不是合法输入：剥掉后再合并，否则严格解码会拒收。
	for _, k := range []string{"id", "subscriptionId", "latency", "testedAt"} {
		delete(base, k)
	}
	var baseProtocol string
	if raw, ok := base["protocol"]; ok {
		_ = json.Unmarshal(raw, &baseProtocol)
	}
	switching := false
	if raw, ok := patch["protocol"]; ok {
		var p string
		if err := json.Unmarshal(raw, &p); err != nil || p == "" {
			return nil, invalid("不支持的协议类型")
		}
		switching = p != baseProtocol
	}
	if switching {
		// 切换协议：base 只保留公共字段，旧协议专属字段（uuid、密码……）全部丢弃。
		kept := map[string]json.RawMessage{}
		for _, k := range commonKeys {
			if v, ok := base[k]; ok {
				kept[k] = v
			}
		}
		base = kept
	}
	for k, raw := range patch {
		if bytes.Equal(raw, []byte("null")) {
			if switching || k != optionalSecretKey[baseProtocol] || k == "" {
				return nil, invalid("该字段不能为 null")
			}
			base[k] = json.RawMessage(`""`)
			continue
		}
		if !switching && slices.Contains(secretKeys[baseProtocol], k) && bytes.Equal(raw, []byte(`""`)) {
			continue
		}
		base[k] = raw
	}
	return json.Marshal(base)
}
