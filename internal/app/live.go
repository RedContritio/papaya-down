package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

const (
	liveSessionTTL = 15 * time.Minute
	maxLiveSessions = 32
)

type liveSession struct {
	fingerprint string
	layout      *download.PartsLayout
	lastUsed    time.Time

	keyMu sync.Mutex
	keys  map[string][]byte

	initMu   sync.Mutex
	segMu    sync.Mutex
	segLocks map[int]*sync.Mutex
}

func (s *liveSession) lockForSegment(index int) *sync.Mutex {
	s.segMu.Lock()
	defer s.segMu.Unlock()
	if s.segLocks == nil {
		s.segLocks = make(map[int]*sync.Mutex)
	}
	mu := s.segLocks[index]
	if mu == nil {
		mu = &sync.Mutex{}
		s.segLocks[index] = mu
	}
	return mu
}

func (s *liveSession) getKey(ctx context.Context, a *App, uri string) ([]byte, error) {
	s.keyMu.Lock()
	if key, ok := s.keys[uri]; ok {
		s.keyMu.Unlock()
		return key, nil
	}
	s.keyMu.Unlock()

	if cached, ok := a.ReadHLSCache(uri); ok && len(cached) > 0 {
		s.keyMu.Lock()
		if s.keys == nil {
			s.keys = make(map[string][]byte)
		}
		s.keys[uri] = cached
		s.keyMu.Unlock()
		return cached, nil
	}
	if a.opts.Client == nil {
		return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	ctx, err := mediaTarget(ctx, uri)
	if err != nil {
		return nil, err
	}
	raw, err := a.opts.Client.Get(ctx, uri, transport.Request{
		Referer:     s.layout.Referer,
		Tries:       3,
		IdleTimeout: 15 * time.Second,
		Timeout:     30 * time.Second,
	})
	if err != nil {
		return nil, mediaFetchError("获取解密密钥失败", err)
	}
	s.keyMu.Lock()
	if s.keys == nil {
		s.keys = make(map[string][]byte)
	}
	s.keys[uri] = raw
	s.keyMu.Unlock()
	return raw, nil
}

func taskLiveFingerprint(t *task.Task, targetDir string) string {
	return strings.Join([]string{
		t.PartsKey,
		targetDir,
		t.Layout,
		t.Quality,
		strconv.FormatBool(t.StrictQuality),
		strconv.Itoa(t.Limit),
	}, "|")
}

func (a *App) taskTargetDir(t *task.Task) string {
	if t != nil && strings.TrimSpace(t.OutDir) != "" {
		return t.OutDir
	}
	if out := a.OutDirAbs(); out != "" {
		return out
	}
	return "downloads"
}

func (a *App) evictLiveSession(id string) {
	a.liveMu.Lock()
	delete(a.liveSessions, id)
	a.liveMu.Unlock()
}

func (a *App) getOrCreateLiveSession(ctx context.Context, t *task.Task) (*liveSession, error) {
	targetDir := a.taskTargetDir(t)
	fp := taskLiveFingerprint(t, targetDir)
	now := time.Now()

	a.liveMu.Lock()
	if sess, ok := a.liveSessions[t.ID]; ok && sess.fingerprint == fp && now.Sub(sess.lastUsed) < liveSessionTTL {
		sess.lastUsed = now
		a.liveMu.Unlock()
		return sess, nil
	}
	a.liveMu.Unlock()

	if len(t.Media) == 0 {
		return nil, apperr.New(apperr.CodeNotFound, "任务暂无可播放分片")
	}
	var m resolve.Media
	if err := json.Unmarshal(t.Media, &m); err != nil {
		return nil, apperr.Wrap(apperr.CodeParse, "任务媒体信息无效", err)
	}
	if a.opts.Client == nil {
		return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	stream, ok := m.EffectiveStream()
	if !ok || strings.TrimSpace(stream.URL) == "" {
		return nil, apperr.New(apperr.CodeNotFound, "任务暂无可播放分片")
	}
	ctx, err := mediaTarget(ctx, stream.URL)
	if err != nil {
		return nil, err
	}

	release := a.playback.Enter()
	layout, err := download.ResolvePartsLayout(ctx, a.opts.Client, m, download.Request{
		PartsKey:      t.PartsKey,
		OutDir:        targetDir,
		Layout:        t.Layout,
		Quality:       t.Quality,
		StrictQuality: t.StrictQuality,
		Limit:         t.Limit,
	})
	release()
	if err != nil {
		return nil, mediaFetchError("解析任务播放列表失败", err)
	}

	sess := &liveSession{
		fingerprint: fp,
		layout:      layout,
		lastUsed:    time.Now(),
		keys:        make(map[string][]byte),
		segLocks:    make(map[int]*sync.Mutex),
	}

	a.liveMu.Lock()
	if a.liveSessions == nil {
		a.liveSessions = make(map[string]*liveSession)
	}
	for id, existing := range a.liveSessions {
		if now.Sub(existing.lastUsed) >= liveSessionTTL {
			delete(a.liveSessions, id)
		}
	}
	if len(a.liveSessions) >= maxLiveSessions {
		var oldestID string
		var oldestAt time.Time
		for id, existing := range a.liveSessions {
			if oldestID == "" || existing.lastUsed.Before(oldestAt) {
				oldestID = id
				oldestAt = existing.lastUsed
			}
		}
		if oldestID != "" {
			delete(a.liveSessions, oldestID)
		}
	}
	a.liveSessions[t.ID] = sess
	a.liveMu.Unlock()
	return sess, nil
}

func isLivePlayableStatus(st task.Status) bool {
	return st == task.StatusRunning || st == task.StatusQueued || st == task.StatusPaused
}

func isPostDownloadPhaseName(phase string) bool {
	switch phase {
	case "finalize", "remux", "transcode", "meta", "upload":
		return true
	default:
		return false
	}
}

func (a *App) canWriteTaskParts(id string) bool {
	if a == nil || a.opts.Tasks == nil {
		return false
	}
	cur, ok := a.opts.Tasks.Get(id)
	if !ok {
		return false
	}
	return isLivePlayableStatus(cur.Status) && !isPostDownloadPhaseName(cur.Phase)
}

func openLocalPartStream(path, fallbackType string) (*HLSStream, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
		_ = f.Close()
		return nil, false
	}
	reader := bufio.NewReader(f)
	peekSize := min(16, int(st.Size()))
	head, _ := reader.Peek(peekSize)
	return &HLSStream{
		Reader:        reader,
		Closer:        f,
		ContentType:   sniffHLSSegmentType(head, fallbackType),
		ContentLength: st.Size(),
	}, true
}

// TaskLivePlaylist 为已完成 .ts 任务提供单段 HLS 包装，并为进行中/排队/暂停任务提供直连 parts/ 的解密 VOD 播放列表。
func (a *App) TaskLivePlaylist(ctx context.Context, id string) ([]byte, error) {
	unavailable := apperr.New(apperr.CodeNotFound, "任务暂无可播放分片")
	if a.opts.Tasks == nil {
		return nil, unavailable
	}
	t, ok := a.opts.Tasks.Get(id)
	if !ok {
		a.evictLiveSession(id)
		return nil, unavailable
	}
	if t.Status == task.StatusDone {
		a.evictLiveSession(id)
		if !strings.HasSuffix(strings.ToLower(t.Out), ".ts") {
			return nil, unavailable
		}
		if _, err := os.Stat(t.Out); err != nil {
			return nil, unavailable
		}
		dur := float64(max(t.Total*4, 1))
		return hls.MarshalEventPlaylist([]hls.LiveSegment{{URI: "stream", Duration: dur}}, "", true)
	}
	if !isLivePlayableStatus(t.Status) {
		return nil, unavailable
	}
	sess, err := a.getOrCreateLiveSession(ctx, &t)
	if err != nil {
		return nil, err
	}
	segs := make([]hls.LiveSegment, 0, len(sess.layout.Segments))
	for i, seg := range sess.layout.Segments {
		dur := seg.Duration
		if dur <= 0 {
			dur = 4
		}
		segs = append(segs, hls.LiveSegment{
			URI:           fmt.Sprintf("live-seg/%d", i),
			Duration:      dur,
			Discontinuity: seg.Discontinuity,
			Gap:           seg.Gap,
		})
	}
	initURI := ""
	if sess.layout.Playlist.Init != "" {
		initURI = "live-init"
	}
	return hls.MarshalVODPlaylist(segs, initURI)
}

func (a *App) resolveLiveSessionForMedia(ctx context.Context, id string) (*liveSession, error) {
	unavailable := apperr.New(apperr.CodeNotFound, "任务暂无可播放分片")
	if a.opts.Tasks == nil {
		return nil, unavailable
	}
	a.liveMu.Lock()
	cached := a.liveSessions[id]
	if cached != nil {
		cached.lastUsed = time.Now()
	}
	a.liveMu.Unlock()

	t, ok := a.opts.Tasks.Get(id)
	if !ok {
		a.evictLiveSession(id)
		return nil, unavailable
	}
	if !isLivePlayableStatus(t.Status) {
		// 任务刚完成而播放器仍在切换前的宽限期：允许沿用内存会话完成当前分片读取
		if t.Status == task.StatusDone && cached != nil {
			return cached, nil
		}
		return nil, unavailable
	}
	return a.getOrCreateLiveSession(ctx, &t)
}

// OpenTaskLiveInit 返回 fMP4 任务的 init 分片：优先直读 parts/，未命中时以播放最高优先级拉取并写回 parts/。
func (a *App) OpenTaskLiveInit(ctx context.Context, id string) (*HLSStream, error) {
	sess, err := a.resolveLiveSessionForMedia(ctx, id)
	if err != nil {
		return nil, err
	}
	initURL := sess.layout.Playlist.Init
	initPath := sess.layout.InitPath
	if initURL == "" || initPath == "" {
		return nil, apperr.New(apperr.CodeNotFound, "任务不包含 init 分片")
	}
	if stream, ok := openLocalPartStream(initPath, "video/mp4"); ok {
		return stream, nil
	}
	sess.initMu.Lock()
	defer sess.initMu.Unlock()
	if stream, ok := openLocalPartStream(initPath, "video/mp4"); ok {
		return stream, nil
	}

	release := a.playback.Enter()
	defer release()

	var raw []byte
	if cached, ok := a.ReadHLSCache(initURL); ok && len(cached) > 0 {
		raw = cached
	} else {
		if a.opts.Client == nil {
			return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
		}
		targetCtx, err := mediaTarget(ctx, initURL)
		if err != nil {
			return nil, err
		}
		raw, err = a.opts.Client.Get(targetCtx, initURL, transport.Request{
			Referer:     sess.layout.Referer,
			Tries:       3,
			IdleTimeout: 15 * time.Second,
			Timeout:     30 * time.Second,
		})
		if err != nil {
			return nil, mediaFetchError("读取 init 分片失败", err)
		}
	}
	if len(raw) == 0 {
		return nil, apperr.New(apperr.CodeNetwork, "init 分片为空")
	}
	if a.canWriteTaskParts(id) {
		_ = download.WritePart(initPath, raw)
	}
	return &HLSStream{
		Reader:        bytes.NewReader(raw),
		ContentType:   "video/mp4",
		ContentLength: int64(len(raw)),
	}, nil
}

// OpenTaskLiveSegment 返回任务第 index 个解密分片：优先零拷贝直读 parts/；
// 未命中时以播放最高优先级拉取、解密并原子写入 parts/，供后台下载直接复用零双写。
func (a *App) OpenTaskLiveSegment(ctx context.Context, id string, index int) (*HLSStream, error) {
	sess, err := a.resolveLiveSessionForMedia(ctx, id)
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= len(sess.layout.Segments) {
		return nil, apperr.New(apperr.CodeNotFound, "分片索引超出范围")
	}
	seg := sess.layout.Segments[index]
	segPath := download.SegmentPath(sess.layout.CacheDir, index, seg.URL)
	fallbackType := "video/mp2t"
	if sess.layout.Playlist.Init != "" {
		fallbackType = "video/mp4"
	}

	if stream, ok := openLocalPartStream(segPath, fallbackType); ok {
		return stream, nil
	}

	mu := sess.lockForSegment(index)
	mu.Lock()
	defer mu.Unlock()

	if stream, ok := openLocalPartStream(segPath, fallbackType); ok {
		return stream, nil
	}

	release := a.playback.Enter()
	defer release()

	var raw []byte
	if cached, ok := a.ReadHLSCache(seg.URL); ok && len(cached) > 0 {
		raw = cached
	} else {
		if a.opts.Client == nil {
			return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
		}
		targetCtx, err := mediaTarget(ctx, seg.URL)
		if err != nil {
			return nil, err
		}
		raw, err = a.opts.Client.Get(targetCtx, seg.URL, transport.Request{
			Referer:     sess.layout.Referer,
			Tries:       3,
			IdleTimeout: 15 * time.Second,
			Timeout:     45 * time.Second,
		})
		if err != nil {
			return nil, mediaFetchError("读取分片失败", err)
		}
	}

	plain := raw
	if seg.Key != nil {
		key, err := sess.getKey(ctx, a, seg.Key.URI)
		if err != nil {
			return nil, err
		}
		iv := seg.Key.IV
		if len(iv) == 0 {
			iv = hls.IVFromSeq(seg.Seq)
		}
		plain, err = hls.DecryptAES128(raw, key, iv)
		if err != nil {
			return nil, err
		}
	}
	if len(plain) == 0 {
		return nil, apperr.New(apperr.CodeNetwork, "分片内容为空")
	}
	if a.canWriteTaskParts(id) {
		_ = download.WritePart(segPath, plain)
	}
	head := plain
	if len(head) > 16 {
		head = head[:16]
	}
	return &HLSStream{
		Reader:        bytes.NewReader(plain),
		ContentType:   sniffHLSSegmentType(head, fallbackType),
		ContentLength: int64(len(plain)),
	}, nil
}
