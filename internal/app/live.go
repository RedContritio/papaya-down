package app

import (
	"os"
	"strings"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/task"
)

func (a *App) TaskLivePlaylist(id string) ([]byte, error) {
	unavailable := apperr.New(apperr.CodeNotFound, "任务暂无可播放分片")
	if a.opts.Tasks == nil {
		return nil, unavailable
	}
	// 未转封装的 .ts 成品在 Chrome 等浏览器无法直连 <video src="/stream"> 播放，
	// 提供单段完结 HLS 播放列表包装同路径下的 stream 供 hls.js / Safari 播放。
	t, ok := a.opts.Tasks.Get(id)
	if !ok || t.Status != task.StatusDone || !strings.HasSuffix(strings.ToLower(t.Out), ".ts") {
		return nil, unavailable
	}
	if _, err := os.Stat(t.Out); err != nil {
		return nil, unavailable
	}
	dur := float64(max(t.Total*4, 1))
	return hls.MarshalEventPlaylist([]hls.LiveSegment{{URI: "stream", Duration: dur}}, "", true)
}
