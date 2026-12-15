// Package groupfilter 统一配置生成、面板选路与测速的成员计算。
package groupfilter

import "regexp"

// Members 仅收敛全量 urltest 的自动候选，显式成员和精确正则不受上限影响。
func Members(kind, include, exclude string, manual, enabled []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, name := range manual {
		if name != "" && !seen[name] {
			out = append(out, name)
			seen[name] = true
		}
	}
	if include == "" {
		return out
	}
	match, err := regexp.Compile("(?i)" + include)
	if err != nil {
		return out
	}
	omit, err := regexp.Compile("(?i)" + exclude)
	if err != nil {
		return out
	}
	count := 0
	for _, name := range enabled {
		if seen[name] || !match.MatchString(name) || (exclude != "" && omit.MatchString(name)) {
			continue
		}
		out = append(out, name)
		seen[name] = true
		count++
		if kind == "urltest" && include == ".*" && count == 24 {
			break
		}
	}
	return out
}
