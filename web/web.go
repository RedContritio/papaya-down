// Package web 提供前端静态资源：优先用构建产物，其次磁盘目录，最后占位页。
package web

import (
	"embed"
	"io/fs"
	"os"
)

//go:embed placeholder/index.html
var placeholderFS embed.FS

// distFS 由 embed_on.go 在 -tags embedweb 构建时填充。
var distFS fs.FS

// Content 返回可直接挂到 http.FileServerFS 的只读文件系统。
//
// 优先级：
//  1. -tags embedweb 构建时嵌入的 web/dist
//  2. 工作目录下的 web/dist（开发机）
//  3. 内置占位页（还没构建前端时）
func Content() fs.FS {
	if distFS != nil {
		return distFS
	}
	if st, err := os.Stat("web/dist/index.html"); err == nil && !st.IsDir() {
		return os.DirFS("web/dist")
	}
	sub, err := fs.Sub(placeholderFS, "placeholder")
	if err != nil {
		return nil
	}
	return sub
}
