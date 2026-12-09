package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

// —— 通用的请求解析与错误映射 ——

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

// decodeStrict 严格解码完整输入：未知字段、null、缺少必填字段都拒绝。
func decodeStrict(body []byte, v any, required []string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return invalid("请求参数不正确")
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return invalid("该字段不能为 null")
		}
	}
	for _, k := range required {
		if _, ok := fields[k]; !ok {
			return invalid("缺少字段 " + k)
		}
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("请求参数不正确")
	}
	return nil
}

// mergePatch 把 PATCH 的字段叠加到当前输入上；服务端字段出现在 patch 里直接拒绝。
func mergePatch(current []byte, patch map[string]json.RawMessage, readonly []string) ([]byte, error) {
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(current, &base); err != nil {
		return nil, errors.New("已保存的数据损坏")
	}
	for k, raw := range patch {
		for _, ro := range readonly {
			if k == ro {
				return nil, invalid("该字段为只读")
			}
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, invalid("该字段不能为 null")
		}
		base[k] = raw
	}
	return json.Marshal(base)
}

func writeValidationError(w http.ResponseWriter, err error) {
	if ve, ok := errors.AsType[*validationError](err); ok {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", ve.msg)
		return
	}
	httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
}

func writeStoreError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", "DNS 规则不存在")
	case errors.Is(err, store.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, store.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "NOT_INITIALIZED", "面板尚未完成初始化")
	default:
		httpx.WriteError(w, http.StatusInternalServerError, "INTERNAL", "DNS 规则操作失败")
	}
	return false
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		writeValidationError(w, invalid("请求参数不正确"))
		return nil, false
	}
	return body, true
}
