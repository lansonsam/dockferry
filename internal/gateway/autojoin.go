package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"dockferry.local/core/internal/store"
)

// —— 自动加入（settings key "autojoin"）——

type AutoJoin struct {
	Enabled         bool   `json:"enabled"`
	LabelSelector   string `json:"labelSelector"`
	NameRegex       string `json:"nameRegex"`
	DefaultOutbound string `json:"defaultOutbound"`
	RestartOnJoin   bool   `json:"restartOnJoin"`
}

func DefaultAutoJoin() AutoJoin {
	return AutoJoin{LabelSelector: "dockferry.proxy=true", DefaultOutbound: "rule"}
}

func (s *Service) AutoJoin(ctx context.Context) (AutoJoin, error) {
	a := DefaultAutoJoin()
	st, err := s.db()
	if err != nil {
		return a, err
	}
	raw, err := st.GetSettings(ctx, "autojoin")
	if errors.Is(err, store.ErrSettingsMissing) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return DefaultAutoJoin(), fmt.Errorf("自动加入设置已损坏: %w", err)
	}
	return a, nil
}

func (s *Service) SetAutoJoin(ctx context.Context, a AutoJoin) (AutoJoin, error) {
	if a.NameRegex != "" {
		if _, err := regexp.Compile(a.NameRegex); err != nil {
			return AutoJoin{}, fail(ErrInvalid, "名称正则不合法：%s", err.Error())
		}
	}
	if _, err := parseSelector(a.LabelSelector); err != nil {
		return AutoJoin{}, err
	}
	if a.Enabled && a.LabelSelector == "" && a.NameRegex == "" {
		return AutoJoin{}, fail(ErrInvalid, "开启自动加入时至少填写标签选择器或名称正则（否则所有新容器都会被加入）")
	}
	if a.DefaultOutbound == "" {
		a.DefaultOutbound = "rule"
	}
	if err := s.validOutbound(ctx, a.DefaultOutbound); err != nil {
		return AutoJoin{}, err
	}
	st, err := s.db()
	if err != nil {
		return AutoJoin{}, err
	}
	raw, _ := json.Marshal(a)
	if err := st.PutSetting(ctx, "autojoin", raw); err != nil {
		return AutoJoin{}, err
	}
	return a, nil
}

// parseSelector 解析 "k=v,k2" 形式的标签选择器（全部满足才算匹配）。
func parseSelector(sel string) (map[string]*string, error) {
	out := map[string]*string{}
	for _, part := range strings.Split(sel, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, has := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			return nil, fail(ErrInvalid, "标签选择器格式为 key=value，多个用逗号分隔")
		}
		if has {
			v = strings.TrimSpace(v)
			out[k] = &v
		} else {
			out[k] = nil
		}
	}
	return out, nil
}

// Matches 判断容器是否命中自动加入条件（标签和名称正则同时填写时两者都要满足）。
func (a AutoJoin) Matches(name string, labels map[string]string) bool {
	if !a.Enabled {
		return false
	}
	sel, err := parseSelector(a.LabelSelector)
	if err != nil || (len(sel) == 0 && a.NameRegex == "") {
		return false
	}
	for k, want := range sel {
		got, ok := labels[k]
		if !ok || (want != nil && got != *want) {
			return false
		}
	}
	if a.NameRegex != "" {
		re, err := regexp.Compile(a.NameRegex)
		if err != nil || !re.MatchString(name) {
			return false
		}
	}
	return true
}
