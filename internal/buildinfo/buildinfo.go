// Package buildinfo 提供版本号和构建信息。
//
// 提交哈希和构建时间优先取 Go 在 `go build` 时自动嵌入的 git 信息；
// 没有 .git 的环境（例如 Docker 构建）可用 ldflags 注入：
//
//	go build -ldflags "-X dockferry.local/core/internal/buildinfo.Commit=$(git rev-parse HEAD) \
//	  -X dockferry.local/core/internal/buildinfo.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
package buildinfo

import (
	"runtime"
	"runtime/debug"
	"sync"
)

// Version 是 DockFerry 版本号，发版时修改；也可用 -ldflags -X 覆盖。
var Version = "1.0.0"

// 由 ldflags 注入；为空时回退到 Go 嵌入的 vcs 信息。
var (
	Commit    = ""
	BuildTime = ""
)

type Info struct {
	Version     string `json:"version"`
	Commit      string `json:"commit"`      // 完整哈希，未知时为 "unknown"
	CommitShort string `json:"commitShort"` // 前 8 位
	Dirty       bool   `json:"dirty"`       // 构建时工作区有未提交改动
	CommitTime  string `json:"commitTime"`  // 提交时间（Go 嵌入的 vcs.time），RFC 3339
	BuildTime   string `json:"buildTime"`   // 构建时间，仅 ldflags 注入时有值
	GoVersion   string `json:"goVersion"`
	Platform    string `json:"platform"` // GOOS/GOARCH
}

var (
	once   sync.Once
	cached Info
)

func Get() Info {
	once.Do(func() {
		cached = Info{
			Version: Version, Commit: Commit, BuildTime: BuildTime,
			GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		}
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					if cached.Commit == "" {
						cached.Commit = s.Value
					}
				case "vcs.time":
					cached.CommitTime = s.Value
				case "vcs.modified":
					cached.Dirty = s.Value == "true"
				}
			}
		}
		if cached.Commit == "" {
			cached.Commit = "unknown"
		}
		cached.CommitShort = cached.Commit
		if len(cached.CommitShort) > 8 {
			cached.CommitShort = cached.CommitShort[:8]
		}
	})
	return cached
}

// String 形如 "0.1.0 (bc33e7d1, dirty)"，用于启动日志。
func (i Info) String() string {
	s := i.Version + " (" + i.CommitShort
	if i.Dirty {
		s += ", dirty"
	}
	return s + ")"
}
