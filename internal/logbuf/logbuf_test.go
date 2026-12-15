package logbuf

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBufferLevelsAndWriter(t *testing.T) {
	b := New()
	b.Debug("core", "调试消息")
	b.Warn("gateway", "网络漂移")
	b.Error("sing-box", "启动失败")

	w := b.LineWriter("core")
	_, _ = w.Write([]byte("2026/12/14 10:00:00 \x1b[32mDockFerry 启动成功\x1b[0m\n"))
	_, _ = w.Write([]byte("2026/12/14 10:00:01 连接失败：timeout\n"))

	lines, _ := b.Since(0)
	if len(lines) != 5 {
		t.Fatalf("got %d lines, want 5", len(lines))
	}
	if lines[0].Level != "debug" || lines[1].Level != "warn" || lines[2].Level != "error" {
		t.Fatalf("unexpected levels: %+v", lines[:3])
	}
	if lines[3].Message != "DockFerry 启动成功" || lines[3].Level != "info" {
		t.Fatalf("line 3 = %+v", lines[3])
	}
	if lines[4].Message != "连接失败：timeout" || lines[4].Level != "error" {
		t.Fatalf("line 4 = %+v", lines[4])
	}
}

// Add 直接写入时也清理控制字符并限制长度（访问日志等来源可能带任意长路径）。
func TestAddSanitizesAndLimits(t *testing.T) {
	b := New()
	b.Add("info", "access", "GET /api/v1/unknown/"+strings.Repeat("a", 10000))
	b.Add("info", "access", "line1\r\nline2\x00\x1b[31mred")
	lines, _ := b.Since(0)
	if len(lines) != 2 {
		t.Fatalf("got %d lines", len(lines))
	}
	if len(lines[0].Message) > maxMessageBytes {
		t.Fatalf("超长消息未截断: %d", len(lines[0].Message))
	}
	if !strings.HasSuffix(lines[0].Message, "…") {
		t.Fatalf("截断应带省略标记: %q", lines[0].Message[:40])
	}
	if strings.ContainsAny(lines[1].Message, "\r\n\x00") {
		t.Fatalf("控制字符未清理: %q", lines[1].Message)
	}
	if lines[1].Message != "line1  line2[31mred" {
		t.Fatalf("转义结果不对: %q", lines[1].Message)
	}
}

// 关键词判级不应把 "0 errors"、"no error" 误标为 error；显式级别词优先。
func TestLineWriterLevels(t *testing.T) {
	b := New()
	w := b.LineWriter("sing-box")
	for _, s := range []string{
		"2026/12/14 10:00:00 0 errors, 0 warnings\n",
		"2026/12/14 10:00:01 no error found\n",
		"2026/12/14 10:00:02 INFO everything is fine\n",
		"2026/12/14 10:00:03 ERROR outbound failed\n",
		"2026/12/14 10:00:04 WARN upstream fallback\n",
	} {
		_, _ = w.Write([]byte(s))
	}
	lines, _ := b.Since(0)
	if len(lines) != 5 {
		t.Fatalf("got %d lines", len(lines))
	}
	want := []string{"info", "info", "info", "error", "warn"}
	for i, want := range want {
		if lines[i].Level != want {
			t.Fatalf("line %d = %q, want %q: %q", i, lines[i].Level, want, lines[i].Message)
		}
	}
}

func TestMessageBudgetAndCounts(t *testing.T) {
	b := New()
	for _, part := range []string{"汉", "\n"} {
		b.Info("core", "头"+strings.Repeat(part, maxMessageBytes)+"尾")
	}
	w := b.LineWriter("core")
	_, _ = w.Write([]byte("10 errors\n20 warnings\n"))
	rows, _ := b.Since(0)
	for _, r := range rows[:2] {
		if len(r.Message) > maxMessageBytes || !utf8.ValidString(r.Message) || !strings.HasSuffix(r.Message, "…") {
			t.Fatal("截断异常")
		}
	}
	if rows[2].Level != "error" || rows[3].Level != "warn" {
		t.Fatal("非零计数被降级")
	}
}
