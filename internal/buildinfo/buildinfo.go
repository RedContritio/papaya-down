// Package buildinfo 保存编译期注入的版本信息。
package buildinfo

var (
	Version = "0.1.0-dev"
	Commit  = "local"
	Date    = "unknown"
)

// Info 是给 /api/v1/bootstrap 用的只读快照。
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
}

// Get 返回当前构建信息。
func Get() Info {
	return Info{Version: Version, Commit: Commit, Date: Date}
}
