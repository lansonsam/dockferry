package httpx

import "testing"

func TestOriginsList(t *testing.T) {
	o, err := ParseOrigins(" http://localhost:3088 , http://192.168.1.10:3088,https://Panel.Example.com ")
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"http://localhost:3088", "http://192.168.1.10:3088", "https://panel.example.com"} {
		if !o.Allow(ok) {
			t.Errorf("应允许 %s", ok)
		}
	}
	// 只认列表里的地址：同网段其他 IP、换端口、换协议都不行。
	for _, bad := range []string{"", "null", "http://192.168.1.11:3088", "http://192.168.1.10:3000", "https://192.168.1.10:3088", "http://panel.example.com"} {
		if o.Allow(bad) {
			t.Errorf("不应允许 %q", bad)
		}
	}
	if o.Secure() {
		t.Error("有 http 来源时 Cookie 不能带 Secure")
	}
	if got := o.String(); got != "http://localhost:3088,http://192.168.1.10:3088,https://panel.example.com" {
		t.Errorf("String() = %q", got)
	}
	if !MustParseOrigins("https://a.example").Secure() {
		t.Error("全部 https 时应带 Secure")
	}
}

func TestOriginsReject(t *testing.T) {
	for _, bad := range []string{
		"", " , ", "http://panel.example.com", "http://8.8.8.8:3088", "http://172.32.0.1", "http://nas.local:3088",
		"https://a.example/path", "panel", "ws://localhost",
	} {
		if _, err := ParseOrigins(bad); err == nil {
			t.Errorf("应拒绝 %q", bad)
		}
	}
	for _, ok := range []string{"http://10.0.0.2:3088", "http://100.101.102.103:3088", "http://[fd00::1]:3088", "http://127.0.0.1:3088"} {
		if _, err := ParseOrigins(ok); err != nil {
			t.Errorf("内网 http 来源应接受 %q：%v", ok, err)
		}
	}
}
