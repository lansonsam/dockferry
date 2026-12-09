// Package conf 读取启动配置：环境变量 > 配置文件（conf.yaml）> 默认值。
//
// 配置文件默认是当前目录下的 conf.yaml，可用 DOCKFERRY_CONFIG 指定其他路径；
// 默认路径不存在时直接用默认值，显式指定的文件不存在则报错。
// 文件里出现未知字段也报错，避免拼错字段名却以为配置生效了。
//
// 数据库连接（DOCKFERRY_DB_DRIVER / DOCKFERRY_DB_DSN）仍只从环境变量读，由 internal/store 处理：
// DSN 里可能有密码，不鼓励写进明文配置文件。
package conf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const DefaultPath = "conf.yaml"

// Config 是解析后的启动配置。
type Config struct {
	Addr    string `yaml:"addr"`     // 监听地址
	Origin  string `yaml:"origin"`   // 浏览器访问面板用的 Origin，逗号分隔多个
	DataDir string `yaml:"data_dir"` // 数据目录（绝对路径）
	Dev     bool   `yaml:"dev"`      // 开发模式：API 调试台 + 请求日志

	Singbox  string `yaml:"singbox"`   // sing-box 可执行文件；留空按 PATH 查找
	ClashAPI string `yaml:"clash_api"` // 写进生成配置的 Clash API 监听地址（host:port）

	// TrustedProxies 是受信的转发代理（Next、反向代理）的地址或网段。只有 TCP 对端在这里面时，
	// 访问控制才读取 X-Forwarded-For 判断真实客户端；默认为空，即不信任任何转发头。
	TrustedProxies []string `yaml:"trusted_proxies"`
	DNSListen      string   `yaml:"dns_listen"`  // core 内置 DNS 前端的监听地址（UDP+TCP）；空串表示不启用
	DNSInbound     string   `yaml:"dns_inbound"` // sing-box dns-in 的监听地址（前端转发目标，应只监听回环）

	File string `yaml:"-"` // 实际读取的配置文件（绝对路径）；没有读文件时为空
}

// Load 读取配置。getenv 一般传 os.Getenv，测试时可替换。
func Load(getenv func(string) string) (*Config, error) {
	c := &Config{Addr: "127.0.0.1:8080", Origin: "http://localhost:3000", DataDir: "data", ClashAPI: "127.0.0.1:9090",
		DNSListen: "0.0.0.0:1053", DNSInbound: "127.0.0.1:1054"}

	path, explicit := getenv("DOCKFERRY_CONFIG"), true
	if path == "" {
		path, explicit = DefaultPath, false
	}
	base, _ := os.Getwd() // 环境变量和默认值里的相对路径按启动目录解析
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := decode(data, c); err != nil {
			return nil, fmt.Errorf("配置文件 %s：%w", path, err)
		}
		if c.File, err = filepath.Abs(path); err != nil {
			return nil, err
		}
		// 配置文件里的相对 data_dir 按配置文件所在目录解析，换目录启动也指向同一份数据。
		if !filepath.IsAbs(c.DataDir) {
			c.DataDir = filepath.Join(filepath.Dir(c.File), c.DataDir)
		}
	case errors.Is(err, fs.ErrNotExist) && !explicit:
		// 没有 conf.yaml：用默认值。
	default:
		return nil, fmt.Errorf("读取配置文件 %s：%w", path, err)
	}

	if v := getenv("DOCKFERRY_ADDR"); v != "" {
		c.Addr = v
	}
	if v := getenv("DOCKFERRY_WEB_ORIGIN"); v != "" {
		c.Origin = v
	}
	if v := getenv("DOCKFERRY_DATA_DIR"); v != "" {
		c.DataDir = v
	}
	if v := getenv("DOCKFERRY_SINGBOX"); v != "" {
		c.Singbox = v
	}
	if v := getenv("DOCKFERRY_CLASH_API"); v != "" {
		c.ClashAPI = v
	}
	if v := getenv("DOCKFERRY_TRUSTED_PROXIES"); v != "" {
		c.TrustedProxies = nil
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.TrustedProxies = append(c.TrustedProxies, p)
			}
		}
	}
	if v, ok := lookup(getenv, "DOCKFERRY_DNS_LISTEN"); ok {
		c.DNSListen = v
	}
	if v := getenv("DOCKFERRY_DNS_INBOUND"); v != "" {
		c.DNSInbound = v
	}
	if c.DNSListen != "" {
		if err := checkHostPort(c.DNSListen); err != nil {
			return nil, fmt.Errorf("dns_listen %q 不正确：%w", c.DNSListen, err)
		}
	}
	if err := checkHostPort(c.DNSInbound); err != nil {
		return nil, fmt.Errorf("dns_inbound %q 不正确：%w", c.DNSInbound, err)
	}
	if c.DNSListen != "" && c.DNSListen == c.DNSInbound {
		return nil, fmt.Errorf("dns_listen 和 dns_inbound 不能是同一个地址（%s）", c.DNSListen)
	}
	if v := getenv("DOCKFERRY_DEV"); v != "" {
		dev, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("DOCKFERRY_DEV 只能是 1/0/true/false，当前是 %q", v)
		}
		c.Dev = dev
	}
	if !filepath.IsAbs(c.DataDir) {
		c.DataDir = filepath.Join(base, c.DataDir)
	}
	c.DataDir = filepath.Clean(c.DataDir)
	return c, nil
}

// lookup 读环境变量；值为 "off" 表示显式置空（例如 DOCKFERRY_DNS_LISTEN=off 关闭 DNS 前端）。
func lookup(getenv func(string) string, key string) (string, bool) {
	v := getenv(key)
	if v == "" {
		return "", false
	}
	if v == "off" {
		return "", true
	}
	return v, true
}

func checkHostPort(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("需要 host:port")
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		return errors.New("端口应在 1–65535")
	}
	return nil
}

func decode(data []byte, c *Config) error {
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(c); err != nil && !errors.Is(err, io.EOF) { // 空文件 = 全用默认值
		return err
	}
	return nil
}
