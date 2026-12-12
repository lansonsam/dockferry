package config

import (
	"context"
	"errors"

	"dockferry.local/core/internal/platform/singbox"
)

// 手动检查与实际应用使用相同的内核检查和错误优先级。
func (m *Module) validateConfig(ctx context.Context, config []byte) (string, bool) {
	if m.kernel == nil || !m.kernel.Available() {
		return unavailableMessage, false
	}
	output, err := m.kernel.Check(ctx, config)
	switch {
	case err == nil:
		return output, true
	case errors.Is(err, singbox.ErrUnavailable) || errors.Is(err, errKernelUnavailable):
		return unavailableMessage, false
	case output != "":
		return output, false
	default:
		return err.Error(), false
	}
}
