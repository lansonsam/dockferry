package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// 输入合同与 web/schemas/rule.ts 的 ruleInputSchema 一一对应，包括 superRefine：
// logical 至少两个条件且每个条件至少一个值；非 logical 的 values 至少一个。
// 数组字段不允许 null（合同要求 []）；匹配值是否合法（正则、CIDR 写法）不在创建时校验——
// 与前端一致：无效正则由 test 视为不匹配，config 生成时统一核对。

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

func invalid(msg string) error { return &validationError{msg: msg} }

var ruleTypes = []string{
	"domain", "domain_suffix", "domain_keyword", "domain_regex",
	"geosite", "geoip", "ip_cidr", "source_ip_cidr", "port", "rule_set", "logical",
}

func inList(v string, allowed []string) bool {
	for _, a := range allowed {
		if a == v {
			return true
		}
	}
	return false
}

type conditionInput struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
}

// ruleInput 是完整且通过校验的一份规则输入。无指针字段：表单总是全量提交（mergePatch 后同理）。
type ruleInput struct {
	Type        string           `json:"type"`
	Values      []string         `json:"values"`
	LogicalMode string           `json:"logicalMode"`
	Conditions  []conditionInput `json:"conditions"`
	Invert      bool             `json:"invert"`
	Outbound    string           `json:"outbound"`
	Note        string           `json:"note"`
	Enabled     bool             `json:"enabled"`
}

// decodeRuleInput 严格解码一份完整输入：未知字段、null 字段都拒绝；数组元素里的 null 也会拒绝。
func decodeRuleInput(body []byte) (ruleInput, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return ruleInput{}, invalid("请求参数不正确")
	}
	for _, raw := range fields {
		if bytes.Equal(raw, []byte("null")) {
			return ruleInput{}, invalid("该字段不能为 null")
		}
	}
	var in ruleInput
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return ruleInput{}, invalid("请求参数不正确")
	}
	// 数组缺省（未提交）时 Go 是 nil，归一为空数组再按 superRefine 规则校验
	if in.Values == nil {
		in.Values = []string{}
	}
	if in.Conditions == nil {
		in.Conditions = []conditionInput{}
	}
	if err := in.validate(); err != nil {
		return ruleInput{}, err
	}
	return in, nil
}

func (in ruleInput) validate() error {
	if !inList(in.Type, ruleTypes) {
		return invalid("不支持的规则类型")
	}
	if in.LogicalMode != "and" && in.LogicalMode != "or" {
		return invalid("逻辑方式只能是 and 或 or")
	}
	if strings.TrimSpace(in.Outbound) == "" {
		return invalid("请选择出站")
	}
	if utf8.RuneCountInString(in.Note) > 80 {
		return invalid("备注不能超过 80 个字符")
	}
	if in.Type == "logical" {
		if len(in.Conditions) < 2 {
			return invalid("逻辑组合至少需要两个条件")
		}
		for _, c := range in.Conditions {
			if c.Type == "logical" || !inList(c.Type, ruleTypes) {
				return invalid("不支持的规则类型")
			}
			if len(c.Values) == 0 {
				return invalid("至少一个值")
			}
			for _, v := range c.Values {
				if strings.TrimSpace(v) == "" {
					return invalid("匹配值不能为空")
				}
			}
		}
		return nil
	}
	if len(in.Values) == 0 {
		return invalid("至少填写一个匹配值")
	}
	for _, v := range in.Values {
		if strings.TrimSpace(v) == "" {
			return invalid("匹配值不能为空")
		}
	}
	return nil
}

func trimAll(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = strings.TrimSpace(v)
	}
	return out
}

// mergePatch 把 PATCH 的部分字段叠加到当前规则上，得到完整输入再统一校验。
// 服务端字段（id/hits）剥掉；null 一律拒绝。
func mergePatch(current []byte, patch map[string]json.RawMessage) ([]byte, error) {
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(current, &base); err != nil {
		return nil, errors.New("已保存的规则数据损坏")
	}
	for _, k := range []string{"id", "hits"} {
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
