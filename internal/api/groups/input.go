package groups

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 输入合同与 web/schemas/group.ts 的 groupInputSchema 一一对应：
// tag 1-32 字符且不能用保留名 direct/block，type 是四个枚举之一，
// intervalSec 10-86400，toleranceMs 0-2000。数组字段不允许 null（合同要求 []）。
// members 的引用是否存在不在创建时校验——订阅刷新随时会产生悬空引用，统一在应用时检查。

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

// groupInput 是完整且通过校验的一份策略组输入。
type groupInput struct {
	ExcludeFilter string      `json:"excludeFilter"`
	Tag           string      `json:"tag"`
	Type          string      `json:"type"`
	Members       []string    `json:"members"`
	Filter        string      `json:"filter"`
	TestURL       string      `json:"testUrl"`
	IntervalSec   json.Number `json:"intervalSec"`
	ToleranceMs   json.Number `json:"toleranceMs"`
}

var groupTypes = []string{"selector", "urltest", "fallback", "loadbalance"}

func inList(v string, allowed []string) bool {
	for _, a := range allowed {
		if a == v {
			return true
		}
	}
	return false
}

// decodeGroupInput 严格解码一份完整输入：未知字段、null 字段、类型不对都拒绝。
func decodeGroupInput(body []byte) (groupInput, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return groupInput{}, invalid("请求参数不正确")
	}
	for _, raw := range fields {
		if bytes.Equal(raw, []byte("null")) {
			return groupInput{}, invalid("该字段不能为 null")
		}
	}
	var in groupInput
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return groupInput{}, invalid("请求参数不正确")
	}
	if err := in.validate(); err != nil {
		return groupInput{}, err
	}
	return in, nil
}

func (in groupInput) validate() error {
	for _, pattern := range []string{in.Filter, in.ExcludeFilter} {
		if len(pattern) > 4096 {
			return invalid("正则表达式过长")
		}
		if _, err := regexp.Compile("(?i)" + pattern); err != nil {
			return invalid("节点正则表达式无效")
		}
	}
	tag := strings.TrimSpace(in.Tag)
	if tag == "" {
		return invalid("请输入组名")
	}
	if utf8.RuneCountInString(tag) > 32 {
		return invalid("组名不能超过 32 个字符")
	}
	if tag == "direct" || tag == "block" {
		return invalid("不能使用保留名称")
	}
	if !inList(in.Type, groupTypes) {
		return invalid("策略组类型不正确")
	}
	interval, err := in.IntervalSec.Int64()
	if err != nil || interval < 10 || interval > 86400 {
		return invalid("测速间隔范围 10-86400 秒")
	}
	tolerance, err := in.ToleranceMs.Int64()
	if err != nil || tolerance < 0 || tolerance > 2000 {
		return invalid("容差范围 0-2000 毫秒")
	}
	if utf8.RuneCountInString(in.TestURL) > 256 {
		return invalid("测速地址过长")
	}
	for _, m := range in.Members {
		if strings.TrimSpace(m) == "" {
			return invalid("成员名称不能为空")
		}
	}
	return nil
}

func (in groupInput) members() []string {
	out := make([]string, len(in.Members))
	for i, m := range in.Members {
		out[i] = strings.TrimSpace(m)
	}
	return out
}

// mergePatch 把 PATCH 的部分字段叠加到当前策略组上，得到完整输入再统一校验。
// 服务端字段（id/selected）不是合法输入，剥掉后再合并；null 一律拒绝。
func mergePatch(current []byte, patch map[string]json.RawMessage) ([]byte, error) {
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(current, &base); err != nil {
		return nil, errors.New("已保存的策略组数据损坏")
	}
	for _, k := range []string{"id", "selected"} {
		delete(base, k)
	}
	for k, raw := range patch {
		if bytes.Equal(raw, []byte("null")) {
			return nil, invalid("该字段不能为 null")
		}
		base[k] = raw
	}
	return json.Marshal(base)
}
