// Package storage 定义成品媒体包的最终投递接口（Sink）。
// 本地默认直通；后续可扩展 WebDAV / SFTP / FTP / 外部命令等远端目标。
package storage

import "context"

// Bundle 描述已打包完成、待投递的媒体成品及 sidecar 文件。
type Bundle struct {
	OutDir    string
	Folder    string
	File      string
	MetaFiles []string
	Size      int64
}

// DeliverResult 描述一次投递完成后的目标位置。
type DeliverResult struct {
	Location string
	Folder   string
	File     string
	Size     int64
	Local    bool
}

// ProgressFunc 上报投递字节进度与瞬时速率（B/s）。
type ProgressFunc func(done, total int64, speed float64)

// Sink 定义一个媒体成品投递目标。
type Sink interface {
	Name() string
	Deliver(ctx context.Context, b Bundle, onProgress ProgressFunc) (DeliverResult, error)
}

// LocalSink 是默认本地直通目标，保留产物在工作目录不产生额外复制。
type LocalSink struct{}

func (LocalSink) Name() string { return "local" }

func (LocalSink) Deliver(ctx context.Context, b Bundle, _ ProgressFunc) (DeliverResult, error) {
	if err := ctx.Err(); err != nil {
		return DeliverResult{}, err
	}
	return DeliverResult{
		Location: b.File,
		Folder:   b.Folder,
		File:     b.File,
		Size:     b.Size,
		Local:    true,
	}, nil
}
