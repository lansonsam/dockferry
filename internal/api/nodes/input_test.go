package nodes

import (
	"encoding/json"
	"strings"
	"testing"

	"dockferry.local/core/internal/store"
)

const validVLESS = `{
	"protocol": "vless", "name": "香港 01", "server": "hk.example.com", "port": 443, "region": "HK",
	"uuid": "a3e7c9d4-1234-4abc-8def-0123456789ab", "flow": "xtls-rprx-vision", "transport": "tcp",
	"tls": true, "sni": "", "reality": true, "publicKey": "abc", "shortId": "", "fingerprint": "chrome"
}`

func mustDecode(t *testing.T, body string) nodeInput {
	t.Helper()
	in, err := decodeNodeInput([]byte(body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return in
}

func TestDecodeValidInput(t *testing.T) {
	in := mustDecode(t, validVLESS)
	if in.common().Protocol != "vless" || in.common().Name != "香港 01" {
		t.Fatalf("common = %+v", in.common())
	}
	options, err := optionsJSON(in)
	if err != nil {
		t.Fatalf("options: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(options, &m); err != nil {
		t.Fatalf("options unmarshal: %v", err)
	}
	// 协议字段在 options 里，公共字段不在
	if m["uuid"] != "a3e7c9d4-1234-4abc-8def-0123456789ab" || m["tls"] != true {
		t.Fatalf("options = %v", m)
	}
	for _, k := range []string{"name", "server", "port", "region", "protocol", "enabled"} {
		if _, ok := m[k]; ok {
			t.Fatalf("options must not contain %q: %v", k, m)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	cases := map[string]string{
		"未知协议":           `{"protocol":"shadowtls","name":"x","server":"s","port":1}`,
		"缺协议":            `{"name":"x","server":"s","port":1}`,
		"未知字段":           strings_replace(validVLESS, `"fingerprint": "chrome"`, `"fingerprint": "chrome", "extra": 1`),
		"空名称":            strings_replace(validVLESS, `"香港 01"`, `"  "`),
		"空服务器":           strings_replace(validVLESS, `"hk.example.com"`, `""`),
		"端口超界":           strings_replace(validVLESS, `"port": 443`, `"port": 70000`),
		"端口小数":           strings_replace(validVLESS, `"port": 443`, `"port": 443.5`),
		"端口数字字符串":        strings_replace(validVLESS, `"port": 443`, `"Port": "443"`),
		"vmess Alter ID": `{"protocol":"vmess","name":"x","server":"s","port":443,"uuid":"a3e7c9d4-1234-4abc-8def-0123456789ab","alterId":"0","security":"auto","transport":"tcp"}`,
		"hysteria2 上行":   `{"protocol":"hysteria2","name":"x","server":"s","port":443,"password":"fixture","upMbps":"10","downMbps":20}`,
		"hysteria2 下行":   `{"protocol":"hysteria2","name":"x","server":"s","port":443,"password":"fixture","upMbps":10,"downMbps":"20"}`,
		"wg MTU 字符串":     `{"protocol":"wireguard","name":"x","server":"s","port":443,"privateKey":"k","peerPublicKey":"p","localAddress":"10.0.0.2/32","mtu":"1400"}`,
		"非法 UUID":        strings_replace(validVLESS, `"a3e7c9d4-1234-4abc-8def-0123456789ab"`, `"not-a-uuid"`),
		"非法枚举":           strings_replace(validVLESS, `"transport": "tcp"`, `"transport": "kcp"`),
		"字段类型错":          strings_replace(validVLESS, `"tls": true`, `"tls": "yes"`),
		"trojan 空密码":     `{"protocol":"trojan","name":"x","server":"s","port":443,"password":"","sni":"","transport":"tcp","insecure":false}`,
		"anytls 空密码":     `{"protocol":"anytls","name":"x","server":"s","port":443,"password":"","sni":"","alpn":"","fingerprint":"chrome","insecure":false}`,
		"anytls 非法指纹":    `{"protocol":"anytls","name":"x","server":"s","port":443,"password":"p","sni":"","alpn":"","fingerprint":"ie6","insecure":false}`,
		"anytls 缺字段类型错":  `{"protocol":"anytls","name":"x","server":"s","port":443,"password":"p","sni":"","alpn":"","fingerprint":"","insecure":"no"}`,
		"wg MTU 超界":      `{"protocol":"wireguard","name":"x","server":"s","port":443,"privateKey":"k","peerPublicKey":"p","preSharedKey":"","localAddress":"10.0.0.2/32","mtu":100}`,
	}
	for name, body := range cases {
		if _, err := decodeNodeInput([]byte(body)); err == nil {
			t.Errorf("%s: 应该被拒绝", name)
		} else if _, ok := err.(*validationError); !ok {
			t.Errorf("%s: 错误类型应为 validationError, 得到 %T (%v)", name, err, err)
		}
	}
}

func strings_replace(s, old, new string) string {
	return strings.Replace(s, old, new, 1)
}

func TestMergePatchEnabledOnly(t *testing.T) {
	current := json.RawMessage(validVLESS[:len(validVLESS)-1] + `, "id": "n1", "enabled": true, "subscriptionId": null, "latency": null, "testedAt": null}`)
	merged, err := mergePatch(current, map[string]json.RawMessage{"enabled": json.RawMessage(`false`)})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err := decodeNodeInput(merged)
	if err != nil {
		t.Fatalf("decode merged: %v", err)
	}
	if in.common().Enabled == nil || *in.common().Enabled != false {
		t.Fatalf("enabled after merge = %v", in.common().Enabled)
	}
}

// PATCH 任意字段子集都应该能合并（NodePatch 的合同）；缺省的键沿用已保存的值。
func TestMergePatchPartialFields(t *testing.T) {
	merged, err := mergePatch(
		json.RawMessage(validVLESS),
		map[string]json.RawMessage{"name": json.RawMessage(`"新名字"`)},
	)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err := decodeNodeInput(merged)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if in.common().Name != "新名字" || in.common().Protocol != "vless" {
		t.Fatalf("merged = %+v", in.common())
	}
	// 未提交的 uuid 沿用原值
	body := in.body.(vlessInput)
	if body.UUID != "a3e7c9d4-1234-4abc-8def-0123456789ab" {
		t.Fatalf("uuid = %q, want preserved", body.UUID)
	}
}

// 切换协议时丢弃旧协议的专属字段：vless 的 uuid/flow 不能带进 http 的严格解码。
func TestMergePatchProtocolSwitch(t *testing.T) {
	patch := map[string]json.RawMessage{
		"protocol": json.RawMessage(`"http"`),
		"username": json.RawMessage(`""`),
		"password": json.RawMessage(`""`),
		"tls":      json.RawMessage(`false`),
	}
	merged, err := mergePatch(json.RawMessage(validVLESS), patch)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err := decodeNodeInput(merged)
	if err != nil {
		t.Fatalf("decode after switch: %v", err)
	}
	c := in.common()
	if c.Protocol != "http" || c.Name != "香港 01" || c.Server != "hk.example.com" {
		t.Fatalf("common fields must survive switch: %+v", c)
	}
	// 旧协议字段不在 options 里
	options, err := optionsJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(options), "uuid") || strings.Contains(string(options), "flow") {
		t.Fatalf("stale vless fields leaked into http options: %s", options)
	}
}

// 协议不变时密钥字段提交空串 = 保留原值。
func TestMergePatchSecretKeep(t *testing.T) {
	trojan := `{"protocol":"trojan","name":"x","server":"s.example.com","port":443,"region":"",
		"password":"real-secret","sni":"","transport":"tcp","insecure":false}`
	merged, err := mergePatch(json.RawMessage(trojan), map[string]json.RawMessage{
		"name":     json.RawMessage(`"改名"`),
		"password": json.RawMessage(`""`), // 脱敏后的空串：保留
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err := decodeNodeInput(merged)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if in.body.(trojanInput).Password != "real-secret" {
		t.Fatalf("password = %q, want preserved", in.body.(trojanInput).Password)
	}
	// 提交非空值 = 更换
	merged, err = mergePatch(json.RawMessage(trojan), map[string]json.RawMessage{
		"password": json.RawMessage(`"new-secret"`),
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err = decodeNodeInput(merged)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if in.body.(trojanInput).Password != "new-secret" {
		t.Fatalf("password = %q, want replaced", in.body.(trojanInput).Password)
	}
}

// 完整表单（前端编辑场景）合并后正常。
func TestMergePatchFullForm(t *testing.T) {
	patch := map[string]json.RawMessage{}
	var full map[string]json.RawMessage
	if err := json.Unmarshal([]byte(validVLESS), &full); err != nil {
		t.Fatal(err)
	}
	full["name"] = json.RawMessage(`"改名后"`)
	full["port"] = json.RawMessage(`8443`)
	for k, v := range full {
		patch[k] = v
	}
	merged, err := mergePatch(json.RawMessage(validVLESS), patch)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	in, err := decodeNodeInput(merged)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	c := in.common()
	if c.Name != "改名后" {
		t.Fatalf("name = %q", c.Name)
	}
	port, _ := c.Port.Int64()
	if port != 8443 {
		t.Fatalf("port = %d", port)
	}
}

func TestToNewNode(t *testing.T) {
	in := mustDecode(t, validVLESS)
	n, err := in.toNewNode(true)
	if err != nil {
		t.Fatal(err)
	}
	if !n.Enabled || n.Port != 443 || n.Protocol != "vless" || n.SubscriptionID != nil {
		t.Fatalf("NewNode = %+v", n)
	}
	// 创建时显式 enabled=false 也要生效
	in2 := mustDecode(t, strings_replace(validVLESS, `"tls": true`, `"tls": true, "enabled": false`))
	n2, _ := in2.toNewNode(true)
	if n2.Enabled {
		t.Fatal("explicit enabled=false must be honored")
	}
}

func TestNodeJSONShape(t *testing.T) {
	lat := int64(123)
	tested := int64(1733000000000)
	n := store.Node{
		ID: "abc123", Position: 1, Name: "香港 01", Protocol: "vless", Server: "hk.example.com",
		Port: 443, Region: "HK", Enabled: true,
		Options:   json.RawMessage(`{"uuid":"u","tls":true}`),
		LatencyMs: &lat, TestedAt: &tested,
	}
	out := nodeJSON(n, true)
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("nodeJSON not valid object: %v\n%s", err, out)
	}
	for _, k := range []string{"id", "name", "server", "port", "region", "protocol", "enabled", "latency", "testedAt", "uuid", "tls", "subscriptionId"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %q in %v", k, m)
		}
	}
	if m["testedAt"] != "2024-11-30T20:53:20Z" {
		t.Errorf("testedAt = %v", m["testedAt"])
	}
	if m["subscriptionId"] != nil {
		t.Errorf("subscriptionId = %v, want null", m["subscriptionId"])
	}
	if m["uuid"] != "" {
		t.Error("VLESS UUID must be masked")
	}
	// 无测速结果时是 null
	n2 := n
	n2.LatencyMs, n2.TestedAt = nil, nil
	out2 := nodeJSON(n2, true)
	var m2 map[string]any
	if err := json.Unmarshal(out2, &m2); err != nil {
		t.Fatal(err)
	}
	if v, ok := m2["latency"]; !ok || v != nil {
		t.Errorf("latency = %v (present %v), want null", v, ok)
	}
}

// 响应脱敏：凭据字段变空串；内部版本保留真实值用于 PATCH。
func TestNodeJSONMasksSecrets(t *testing.T) {
	n := store.Node{
		ID: "x", Name: "n", Protocol: "trojan", Server: "s", Port: 443, Enabled: true,
		Options: json.RawMessage(`{"password":"real-secret","sni":"a.com","transport":"tcp","insecure":false}`),
	}
	masked := map[string]any{}
	if err := json.Unmarshal(nodeJSON(n, true), &masked); err != nil {
		t.Fatal(err)
	}
	if masked["password"] != "" {
		t.Fatalf("password must be masked, got %v", masked["password"])
	}
	if masked["sni"] != "a.com" {
		t.Fatalf("non-secret sni must survive, got %v", masked["sni"])
	}
	internal := map[string]any{}
	if err := json.Unmarshal(nodeJSON(n, false), &internal); err != nil {
		t.Fatal(err)
	}
	if internal["password"] != "real-secret" {
		t.Fatalf("internal version must keep the secret, got %v", internal["password"])
	}

	// wireguard 两个密钥都脱敏
	wg := store.Node{ID: "x", Name: "n", Protocol: "wireguard", Server: "s", Port: 443, Enabled: true,
		Options: json.RawMessage(`{"privateKey":"pk","peerPublicKey":"pub","preSharedKey":"psk","localAddress":"10.0.0.2/32","mtu":1408}`)}
	m := map[string]any{}
	if err := json.Unmarshal(nodeJSON(wg, true), &m); err != nil {
		t.Fatal(err)
	}
	if m["privateKey"] != "" || m["preSharedKey"] != "" {
		t.Fatalf("wireguard secrets must be masked: %v", m)
	}
	if m["peerPublicKey"] != "pub" {
		t.Fatalf("peer public key is not a secret: %v", m)
	}
}

func TestDecodeAnyTLS(t *testing.T) {
	body := `{"protocol":"anytls","name":"日本 01","server":"jp.example.com","port":22001,"region":"JP",
		"password":"secret","sni":"cdn.example.com","alpn":"h2","fingerprint":"","insecure":true}`
	in := mustDecode(t, body)
	options, err := optionsJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(options, &m); err != nil {
		t.Fatal(err)
	}
	if m["password"] != "secret" || m["alpn"] != "h2" || m["fingerprint"] != "" || m["insecure"] != true {
		t.Fatalf("options = %v", m)
	}
	// 响应里密码脱敏
	n := store.Node{ID: "x", Name: "n", Protocol: "anytls", Server: "s", Port: 443, Enabled: true, Options: options}
	masked := map[string]any{}
	if err := json.Unmarshal(nodeJSON(n, true), &masked); err != nil {
		t.Fatal(err)
	}
	if masked["password"] != "" || masked["sni"] != "cdn.example.com" {
		t.Fatalf("masked = %v", masked)
	}
}
