package httpx

import "time"

// BatchOptions 的零值表示立即推送所有新记录。
type BatchOptions struct {
	MaxBatch int           // 积压时只保留最新的 N 条
	Coalesce time.Duration // 收到通知后稍等，让高频日志合并成一帧
}

// StreamBatches 先回放，再按游标推送。since 在同一把锁下取出记录和下次唤醒通道，
// 因此写帧期间追加的日志也能在下一轮读到。
func StreamBatches[T interface{ Seq() uint64 }](conn *WSConn, since func(uint64) ([]T, <-chan struct{}), done <-chan struct{}, opts BatchOptions) {
	heartbeat := time.NewTicker(WSHeartbeat)
	defer heartbeat.Stop()
	var cursor uint64
	for {
		items, wake := since(cursor)
		if len(items) > 0 {
			if opts.MaxBatch > 0 && len(items) > opts.MaxBatch {
				items = items[len(items)-opts.MaxBatch:]
			}
			if err := conn.Send(items); err != nil {
				return
			}
			cursor = items[len(items)-1].Seq()
		}
		select {
		case <-conn.Gone():
			return
		case <-done:
			conn.CloseWith(WSCloseShutdown, "shutdown")
			return
		case <-wake:
			if opts.Coalesce > 0 {
				select {
				case <-time.After(opts.Coalesce):
				case <-conn.Gone():
					return
				case <-done:
					conn.CloseWith(WSCloseShutdown, "shutdown")
					return
				}
			}
		case <-heartbeat.C:
			if err := conn.Ping(); err != nil {
				return
			}
		}
	}
}
