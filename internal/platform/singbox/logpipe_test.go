package singbox

import "testing"

func TestParseSingboxLine(t *testing.T) {
	cases := []struct {
		in    string
		level string
		msg   string
	}{
		{"+0800 2026-12-14 10:00:00 \x1b[36mINFO\x1b[0m [1234 0ms] inbound/mixed[mixed-in]: inbound connection", "info", "[1234 0ms] inbound/mixed[mixed-in]: inbound connection"},
		{"2026-12-14 10:00:01 WARN router: fallback outbound", "warn", "router: fallback outbound"},
		{"\x1b[31mERROR\x1b[0m[0002] outbound/vless: dial timeout", "error", "outbound/vless: dial timeout"},
		{"DEBUG[0005] dns: cache hit example.com", "debug", "dns: cache hit example.com"},
		{"FATAL[0000] start service: bind address already in use", "error", "start service: bind address already in use"},
	}
	for _, c := range cases {
		lv, msg := parseSingboxLine(c.in)
		if lv != c.level || msg != c.msg {
			t.Fatalf("in=%q got=(%q,%q) want=(%q,%q)", c.in, lv, msg, c.level, c.msg)
		}
	}
}

func TestSingboxLogWriter(t *testing.T) {
	var got [][2]string
	w := newSingboxLogWriter(func(level, message string) {
		got = append(got, [2]string{level, message})
	}, nil)
	_, _ = w.Write([]byte("INFO[0000] sing-box started\nWARN[0001] slow "))
	_, _ = w.Write([]byte("upstream\n"))
	if len(got) != 2 || got[0] != [2]string{"info", "sing-box started"} || got[1] != [2]string{"warn", "slow upstream"} {
		t.Fatalf("got = %+v", got)
	}
}

// 子进程退出前的短尾行（没有换行结尾）应在 Flush 后进入日志，不丢失最后一条。
func TestSingboxLogWriterFlushTail(t *testing.T) {
	var got [][2]string
	w := newSingboxLogWriter(func(level, message string) {
		got = append(got, [2]string{level, message})
	}, nil)
	_, _ = w.Write([]byte("INFO[0000] started\nWARN[0001] short tail"))
	if len(got) != 1 {
		t.Fatalf("尾行在缓冲中: %+v", got)
	}
	w.Flush()
	if len(got) != 2 || got[1][0] != "warn" || got[1][1] != "short tail" {
		t.Fatalf("Flush 后尾行应进入日志: %+v", got)
	}
	// 再次 Flush 不重复输出
	w.Flush()
	if len(got) != 2 {
		t.Fatalf("重复 Flush 不应重复输出: %+v", got)
	}
}
