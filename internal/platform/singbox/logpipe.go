package singbox

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"sync"
)

var (
	sbAnsiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	// 匹配 sing-box 带时间戳的输出，例如：
	//   +0800 2026-12-14 10:00:00 INFO [1234 0ms] ...
	//   2026-12-14 10:00:00 WARN ...
	sbStampedRe = regexp.MustCompile(`^(?:[+-]\d{4}\s+)?\d{4}-\d{2}-\d{2}[T\s]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\s+(TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL|PANIC)\s+(.*)$`)
	// 匹配 sing-box 无时间戳输出，例如：
	//   INFO[0001] sing-box started (0.12s)
	//   ERROR[0000] start service: ...
	sbBracketRe = regexp.MustCompile(`^(TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL|PANIC)\[\d+\]\s+(.*)$`)
)

// parseSingboxLine 清洗 ANSI 转义码、识别 sing-box 日志级别并剥离重复时间戳前缀。
func parseSingboxLine(raw string) (level, msg string) {
	clean := strings.TrimSpace(sbAnsiRe.ReplaceAllString(raw, ""))
	if clean == "" {
		return "", ""
	}
	if m := sbStampedRe.FindStringSubmatch(clean); m != nil {
		return mapSingboxLevel(m[1]), strings.TrimSpace(m[2])
	}
	if m := sbBracketRe.FindStringSubmatch(clean); m != nil {
		return mapSingboxLevel(m[1]), strings.TrimSpace(m[2])
	}
	lower := strings.ToLower(clean)
	switch {
	case strings.HasPrefix(lower, "fatal") || strings.HasPrefix(lower, "error") || strings.Contains(lower, "panic:"):
		return "error", clean
	case strings.HasPrefix(lower, "warn"):
		return "warn", clean
	case strings.HasPrefix(lower, "debug") || strings.HasPrefix(lower, "trace"):
		return "debug", clean
	default:
		return "info", clean
	}
}

func mapSingboxLevel(lv string) string {
	switch strings.ToUpper(lv) {
	case "TRACE", "DEBUG":
		return "debug"
	case "WARN", "WARNING":
		return "warn"
	case "ERROR", "FATAL", "PANIC":
		return "error"
	default:
		return "info"
	}
}

// singboxLogWriter 按行解析 sing-box 子进程的 stdout/stderr，同时可选镜像到宿主机 stderr（docker logs）。
type singboxLogWriter struct {
	mu     sync.Mutex
	sink   func(level, message string)
	mirror io.Writer
	rem    []byte
}

// sinkWriter 是 singboxLogWriter 暴露给 Local 的可选能力（排空尾行）。
type sinkWriter interface {
	io.Writer
	Flush()
}

func newSingboxLogWriter(sink func(level, message string), mirror io.Writer) sinkWriter {
	if sink == nil && mirror == nil {
		return discardSink{}
	}
	return &singboxLogWriter{sink: sink, mirror: mirror}
}

// discardSink 是 sink / mirror 都为空时的空实现。
type discardSink struct{}

func (discardSink) Write(p []byte) (int, error) { return len(p), nil }
func (discardSink) Flush()                      {}

func (w *singboxLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mirror != nil {
		_, _ = w.mirror.Write(p)
	}
	if w.sink == nil {
		return len(p), nil
	}
	w.rem = append(w.rem, p...)
	for {
		i := bytes.IndexByte(w.rem, '\n')
		if i < 0 {
			if len(w.rem) > 16<<10 {
				w.emit(string(w.rem))
				w.rem = w.rem[:0]
			}
			break
		}
		line := string(w.rem[:i])
		w.rem = append(w.rem[:0], w.rem[i+1:]...)
		w.emit(line)
	}
	return len(p), nil
}

func (w *singboxLogWriter) emit(raw string) {
	level, msg := parseSingboxLine(raw)
	if msg != "" {
		w.sink(level, msg)
	}
}

// Flush 把缓冲里最后一段没有换行结尾的输出（进程退出前的短尾行）排空；子进程 Wait 之后调用。
func (w *singboxLogWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sink == nil || len(w.rem) == 0 {
		w.rem = w.rem[:0]
		return
	}
	rest := string(w.rem)
	w.rem = w.rem[:0]
	w.emit(rest)
}
