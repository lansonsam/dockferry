package app

import (
	"net"
	"strings"
	"testing"
)

// 端口被占用时环境检查必须 fail 并指出改端口的位置（NAS 实测：宿主机上另一个代理占着 7890，sing-box 起不来）。
func TestCheckPorts(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	freeL, _ := net.Listen("tcp", "127.0.0.1:0")
	free := freeL.Addr().String()
	freeL.Close()

	c := checkPorts([]portUse{
		{"混合代理（mixed）", "tcp", busy.Addr().String(), "设置 → 常规 → mixed 端口"},
		{"Clash API", "tcp", free, "环境变量 DOCKFERRY_CLASH_API"},
	})
	if c.Status != "fail" || !strings.Contains(c.Detail, busy.Addr().String()) || strings.Contains(c.Detail, free) {
		t.Fatalf("占用检查 = %+v", c)
	}
	if c.Fix == nil || !strings.Contains(*c.Fix, "mixed 端口") || strings.Contains(*c.Fix, "CLASH_API") {
		t.Fatalf("修复提示 = %v", c.Fix)
	}

	ok := checkPorts([]portUse{{"Clash API", "tcp", free, "x"}})
	if ok.Status != "pass" || ok.Fix != nil {
		t.Fatalf("空闲端口 = %+v", ok)
	}
}
