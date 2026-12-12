package config

import "context"

// rollback 用旧配置重载内核。失败时返回写进 apply_jobs 的降级说明并记日志。
func (m *Module) rollback(ctx context.Context, oldConfig []byte, cause string) (note string, ok bool) {
	if len(oldConfig) == 0 {
		note = cause + "且无法回滚（这是首次应用，没有旧配置可回滚）"
	} else if err := m.kernel.Apply(context.WithoutCancel(ctx), oldConfig); err != nil {
		note = cause + "且无法回滚（回滚错误: " + firstLine(err.Error()) + "）"
	} else {
		return "", true
	}
	m.logf("config", "内核进入降级状态：%s", note)
	return note, false
}
