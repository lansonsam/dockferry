package conf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func writeConf(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "conf.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultsWithoutFile(t *testing.T) {
	t.Chdir(t.TempDir())
	c, err := Load(envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	if c.File != "" || c.Dev || c.Addr != "127.0.0.1:8080" || c.Origin != "http://localhost:3000" ||
		c.DataDir != filepath.Join(wd, "data") {
		t.Fatalf("defaults: %+v", c)
	}
}

func TestFileValues(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeConf(t, dir, "dev: true\naddr: 127.0.0.1:9090\norigin: http://localhost:3001\ndata_dir: ./mydata\n")
	c, err := Load(envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Dev || c.Addr != "127.0.0.1:9090" || c.Origin != "http://localhost:3001" || !strings.HasSuffix(c.File, "conf.yaml") {
		t.Fatalf("file values: %+v", c)
	}
	// 相对 data_dir 按配置文件所在目录解析。
	if want := filepath.Join(filepath.Dir(c.File), "mydata"); c.DataDir != want {
		t.Fatalf("data_dir %q, want %q", c.DataDir, want)
	}
}

func TestTrustedProxies(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeConf(t, dir, "trusted_proxies:\n  - 127.0.0.1/32\n")
	c, err := Load(envOf(nil))
	if err != nil || len(c.TrustedProxies) != 1 || c.TrustedProxies[0] != "127.0.0.1/32" {
		t.Fatalf("file: %+v %v", c, err)
	}
	// 环境变量整体覆盖文件，逗号分隔、忽略空项。
	c, err = Load(envOf(map[string]string{"DOCKFERRY_TRUSTED_PROXIES": " 10.0.0.0/8, ,172.17.0.1"}))
	if err != nil || strings.Join(c.TrustedProxies, "|") != "10.0.0.0/8|172.17.0.1" {
		t.Fatalf("env: %+v %v", c, err)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeConf(t, dir, "dev: true\naddr: 127.0.0.1:9090\n")
	c, err := Load(envOf(map[string]string{"DOCKFERRY_DEV": "false", "DOCKFERRY_ADDR": "127.0.0.1:7070"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Dev || c.Addr != "127.0.0.1:7070" {
		t.Fatalf("env should win: %+v", c)
	}
	if c, _ = Load(envOf(map[string]string{"DOCKFERRY_DEV": "1"})); !c.Dev {
		t.Fatal("DOCKFERRY_DEV=1 should enable dev")
	}
}

func TestExplicitPath(t *testing.T) {
	t.Chdir(t.TempDir())
	other := t.TempDir()
	p := writeConf(t, other, "dev: true\n")
	c, err := Load(envOf(map[string]string{"DOCKFERRY_CONFIG": p}))
	if err != nil || !c.Dev {
		t.Fatalf("explicit path: %+v %v", c, err)
	}
	// 显式指定的文件不存在要报错，不能悄悄回退到默认值。
	if _, err := Load(envOf(map[string]string{"DOCKFERRY_CONFIG": filepath.Join(other, "missing.yaml")})); err == nil {
		t.Fatal("missing explicit config should fail")
	}
}

func TestRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, body := range []string{"devv: true\n", "dev: maybe\n", "dev: [\n"} {
		writeConf(t, dir, body)
		if _, err := Load(envOf(nil)); err == nil {
			t.Fatalf("%q should fail", body)
		}
	}
	writeConf(t, dir, "")
	if _, err := Load(envOf(nil)); err != nil {
		t.Fatalf("empty file should use defaults: %v", err)
	}
	if _, err := Load(envOf(map[string]string{"DOCKFERRY_DEV": "yes"})); err == nil {
		t.Fatal("DOCKFERRY_DEV=yes should fail")
	}
}

// sing-box 路径和 Clash API 地址：默认值 → 文件 → 环境变量，和其他字段同一优先级。
func TestSingboxSettings(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Load(envOf(nil))
	if err != nil || c.Singbox != "" || c.ClashAPI != "127.0.0.1:9090" {
		t.Fatalf("defaults: %+v, %v", c, err)
	}
	writeConf(t, dir, "singbox: /opt/sing-box\nclash_api: 127.0.0.1:9191\n")
	if c, err = Load(envOf(nil)); err != nil || c.Singbox != "/opt/sing-box" || c.ClashAPI != "127.0.0.1:9191" {
		t.Fatalf("file: %+v, %v", c, err)
	}
	c, err = Load(envOf(map[string]string{"DOCKFERRY_SINGBOX": "/usr/bin/sing-box", "DOCKFERRY_CLASH_API": "127.0.0.1:9292"}))
	if err != nil || c.Singbox != "/usr/bin/sing-box" || c.ClashAPI != "127.0.0.1:9292" {
		t.Fatalf("env should win: %+v, %v", c, err)
	}
}

// DNS 前端与 sing-box DNS 入站：默认值、文件、环境变量、关闭和非法值。
func TestDNSSettings(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	c, err := Load(envOf(nil))
	if err != nil || c.DNSListen != "0.0.0.0:1053" || c.DNSInbound != "127.0.0.1:1054" {
		t.Fatalf("defaults: %+v, %v", c, err)
	}
	writeConf(t, dir, "dns_listen: 127.0.0.1:5353\ndns_inbound: 127.0.0.1:6054\n")
	if c, err = Load(envOf(nil)); err != nil || c.DNSListen != "127.0.0.1:5353" || c.DNSInbound != "127.0.0.1:6054" {
		t.Fatalf("file: %+v, %v", c, err)
	}
	c, err = Load(envOf(map[string]string{"DOCKFERRY_DNS_LISTEN": "off", "DOCKFERRY_DNS_INBOUND": "127.0.0.1:7054"}))
	if err != nil || c.DNSListen != "" || c.DNSInbound != "127.0.0.1:7054" {
		t.Fatalf("env: %+v, %v", c, err)
	}
	writeConf(t, dir, "dns_listen: \"\"\n")
	if c, err = Load(envOf(nil)); err != nil || c.DNSListen != "" {
		t.Fatalf("empty listen disables: %+v, %v", c, err)
	}
	for _, body := range []string{"dns_listen: 1053\n", "dns_inbound: localhost\n", "dns_listen: 127.0.0.1:1054\n"} {
		writeConf(t, dir, body)
		if _, err := Load(envOf(nil)); err == nil {
			t.Fatalf("%q should fail", body)
		}
	}
}
