// Package logbuf 是进程内日志环形缓冲：任何模块写入，/ws/logs 读取并推送。
package logbuf

import (
	"crypto/rand"
	"sync"
	"time"
)

const limit = 200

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

// Info 记一条 info 日志；source 是模块名，如 "core"。
func (b *Buffer) Info(source, message string) { b.add("info", source, message) }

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
