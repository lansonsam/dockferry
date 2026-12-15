// Package logbuf 是进程内日志环形缓冲：任何模块写入，/ws/logs 读取并推送。
package logbuf

import (
	"bytes"
	"crypto/rand"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	limit = 2000
	// maxMessageBytes 是单条消息的字节上限：访问日志等直接 Add 的来源可能带很长的路径，
	// 不限制的话一条就能占满缓冲、拖垮导出。截断时追加省略标记。
	maxMessageBytes = 4096
)

type Line struct {
	seq     uint64
	ID      string `json:"id"`
	Time    int64  `json:"time"`
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

func (l Line) Seq() uint64 { return l.seq }

type Buffer struct {
	mu    sync.Mutex
	lines []Line
	wake  chan struct{}
	stop  chan struct{}
	once  sync.Once
}

func New() *Buffer {
	return &Buffer{wake: make(chan struct{}), stop: make(chan struct{})}
}

// Add 按指定级别和来源记一条日志；非法级别回落为 info，空白消息跳过。
// 统一在这里清理控制字符并限制单条消息长度，任何来源都不会绕过。
func (b *Buffer) Add(level, source, message string) {
	message = sanitizeMessage(message)
	if message == "" {
		return
	}
	if source == "" {
		source = "core"
	}
	b.add(NormalizeLevel(level), source, message)
}

// sanitizeMessage 去掉 \r/\n 等控制字符（避免换行扰乱日志导出），并限制字节长度。
// 保留 \t 之外的可打印内容；超长时按 UTF-8 边界截断并加省略号。
func sanitizeMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(message), maxMessageBytes))
	for _, r := range message {
		if r == '\n' || r == '\r' {
			r = ' '
		}
		if r == 0x1b {
			continue // ANSI 转义序列的控制字符一并去掉（交给 LineWriter 的清洗规则之外的直接 Add 来源）
		}
		if r < 0x20 && r != '\t' {
			continue // 其它控制字符直接丢弃
		}
		if r == 0x7f {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxMessageBytes {
			// 按 UTF-8 边界截断：超出部分不再写，追加省略标记
			text := b.String()
			for len(text)+len("…") > maxMessageBytes {
				_, size := utf8.DecodeLastRuneInString(text)
				text = text[:len(text)-size]
			}
			return text + "…"
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Debug / Info / Warn / Error 便捷写入方法；source 是模块名，如 "core"、"sing-box"、"access"、"dns"、"gateway"。
func (b *Buffer) Debug(source, message string) { b.Add("debug", source, message) }
func (b *Buffer) Info(source, message string)  { b.Add("info", source, message) }
func (b *Buffer) Warn(source, message string)  { b.Add("warn", source, message) }
func (b *Buffer) Error(source, message string) { b.Add("error", source, message) }

// NormalizeLevel 把各种日志级别文案归并到前端约定的四种：debug / info / warn / error。
func NormalizeLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "trace", "debug":
		return "debug"
	case "warn", "warning":
		return "warn"
	case "error", "err", "fatal", "panic", "dpanic":
		return "error"
	default:
		return "info"
	}
}

func (b *Buffer) add(level, source, message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	seq := uint64(1)
	if n := len(b.lines); n > 0 {
		seq = b.lines[n-1].seq + 1
	}
	if len(b.lines) == limit {
		copy(b.lines, b.lines[1:])
		b.lines = b.lines[:limit-1]
	}
	b.lines = append(b.lines, Line{seq: seq, ID: rand.Text(), Time: time.Now().UnixMilli(), Level: level, Source: source, Message: message})
	close(b.wake)
	b.wake = make(chan struct{})
}

// Since 返回 seq 大于 cursor 的日志，以及下一次有新日志时会关闭的通道。
func (b *Buffer) Since(cursor uint64) ([]Line, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Line
	for _, l := range b.lines {
		if l.seq > cursor {
			out = append(out, l)
		}
	}
	return out, b.wake
}

// Done 在服务关闭时关闭，长连接据此退出。
func (b *Buffer) Done() <-chan struct{} { return b.stop }

func (b *Buffer) Close() { b.once.Do(func() { close(b.stop) }) }

var (
	ansiRe       = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	stdLogDateRe = regexp.MustCompile(`^\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}\s+`)
)

// LineWriter 返回一个按行写入日志缓冲的 io.Writer，适合承接标准库 log.SetOutput 或子进程输出。
// 会自动剥离 ANSI 颜色码与 Go 标准库 log 的日期时间前缀，避免界面上出现重复时间。
func (b *Buffer) LineWriter(source string) io.Writer {
	return &lineWriter{buf: b, source: source}
}

type lineWriter struct {
	mu     sync.Mutex
	buf    *Buffer
	source string
	rem    []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rem = append(w.rem, p...)
	for {
		i := bytes.IndexByte(w.rem, '\n')
		if i < 0 {
			// 单行过长（超过 16 KiB）直接截断刷出，防止内存无限增长。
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

func (w *lineWriter) emit(raw string) {
	clean := strings.TrimSpace(ansiRe.ReplaceAllString(raw, ""))
	clean = stdLogDateRe.ReplaceAllString(clean, "")
	if clean == "" {
		return
	}
	w.buf.Add(guessLevel(clean), w.source, clean)
}

// guessLevel 从无显式级别前缀的日志行猜级别。优先采用显式级别词（例如 "INFO ..."）；
// 关键词判级时避免把 "0 errors"、"no error" 之类否定 / 计数说法误标为 error。
func guessLevel(clean string) string {
	lower := strings.ToLower(clean)
	if lv, ok := explicitLevel(lower); ok {
		return lv
	}
	switch {
	case hasErrorKeyword(lower) || strings.Contains(clean, "失败") || strings.Contains(clean, "错误"):
		return "error"
	case hasWarnKeyword(lower) || strings.Contains(clean, "警告"):
		return "warn"
	}
	return "info"
}

// hasWarnKeyword 判断是否真的在报告警告：排除 "0 warnings"、"no warning" 这类否定 / 计数表达。
var zeroWarnings = regexp.MustCompile(`\b(?:(?:no|0)\s+warn(?:ings?)?|warn(?:ings?)?[:=]\s*0)\b`)
var zeroErrors = regexp.MustCompile(`\b(?:(?:no|without|zero|0)\s+errors?|errors?[:=]\s*0)\b`)

func hasWarnKeyword(lower string) bool {
	return strings.Contains(zeroWarnings.ReplaceAllString(lower, ""), "warn")
}

// explicitLevel 识别行首的显式级别前缀，如 "info"、"warn"、"error"、"debug"、"fatal"。
func explicitLevel(lower string) (string, bool) {
	for _, p := range []struct{ prefix, level string }{
		{"trace", "debug"}, {"debug", "debug"}, {"info", "info"},
		{"warn", "warn"}, {"warning", "warn"},
		{"error", "error"}, {"fatal", "error"}, {"panic", "error"},
	} {
		if strings.HasPrefix(lower, p.prefix) {
			rest := lower[len(p.prefix):]
			if rest == "" || rest[0] == ' ' || rest[0] == ':' || rest[0] == '[' || rest[0] == '\t' {
				return p.level, true
			}
		}
	}
	return "", false
}

var errorWordRe = regexp.MustCompile(`\b(error|errors|fatal|panic|failed|failure)\b`)

// hasErrorKeyword 判断一行是否真的在报告错误：排除 "0 errors"、"no error"、"without error" 这类否定 / 计数表达。
func hasErrorKeyword(lower string) bool {
	return errorWordRe.MatchString(zeroErrors.ReplaceAllString(lower, ""))
}
