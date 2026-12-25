package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	liveSessionTTL  = 15 * time.Minute
	maxLiveSessions = 32
)

type liveSessionCall struct {
	done chan struct{}
	sess *liveSession
	err  error
}

type liveKeyCall struct {
	done chan struct{}
	key  []byte
	err  error
}

type liveSession struct {
	targetDir   string
	fingerprint string
	layout      *download.PartsLayout
	lastUsed    time.Time

	keyMu       sync.Mutex
	keys        map[string][]byte
	keyInflight map[string]*liveKeyCall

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
	for {
		s.keyMu.Lock()
		if key, ok := s.keys[uri]; ok {
			s.keyMu.Unlock()
			return key, nil
		}
		if call := s.keyInflight[uri]; call != nil {
			s.keyMu.Unlock()
			select {
			case <-call.done:
				if call.err != nil && ctx.Err() == nil && errors.Is(call.err, context.Canceled) {
					continue
				}
				return call.key, call.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if s.keyInflight == nil {
			s.keyInflight = make(map[string]*liveKeyCall)
		}
		call := &liveKeyCall{done: make(chan struct{})}
		s.keyInflight[uri] = call
		s.keyMu.Unlock()

		key, err := s.fetchKey(ctx, a, uri)

		s.keyMu.Lock()
		delete(s.keyInflight, uri)
		if err == nil {
			if s.keys == nil {
				s.keys = make(map[string][]byte)
			}
			s.keys[uri] = key
		}
		call.key = key
		call.err = err
		close(call.done)
		s.keyMu.Unlock()
		return key, err
	}
}

func (s *liveSession) fetchKey(ctx context.Context, a *App, uri string) ([]byte, error) {
	if cached, ok := a.ReadHLSCache(uri); ok && len(cached) == 16 {
		return cached, nil
	}
	if a.opts.Client == nil {
		return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	targetCtx, err := mediaTarget(ctx, uri)
	if err != nil {
		return nil, err
	}
	raw, err := a.opts.Client.Get(targetCtx, uri, transport.Request{
		Referer:     s.layout.Referer,
		Tries:       3,
		IdleTimeout: 15 * time.Second,
		Timeout:     30 * time.Second,
	})
	if err != nil {
		return nil, mediaFetchError("获取解密密钥失败", err)
	}
	if len(raw) != 16 {
		return nil, apperr.New(apperr.CodeNetwork, fmt.Sprintf("解密密钥长度异常: %d", len(raw)))
	}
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

// SetActivePartsLayout 注册正在运行的 download.Run 布局，使边下边播复用同一份签名分片 URL 与 parts 目录。
func (a *App) SetActivePartsLayout(taskID string, layout *download.PartsLayout) {
	if a == nil || taskID == "" || layout == nil {
		return
	}
	a.liveMu.Lock()
	if a.activeLayouts == nil {
		a.activeLayouts = make(map[string]*download.PartsLayout)
	}
	a.activeLayouts[taskID] = layout
	if sess, ok := a.liveSessions[taskID]; ok && sess.layout != layout {
		delete(a.liveSessions, taskID)
	}
	a.liveMu.Unlock()
}

// ClearActivePartsLayout 清除任务的活跃下载分片布局注册。
func (a *App) ClearActivePartsLayout(taskID string) {
	if a == nil || taskID == "" {
		return
	}
	a.liveMu.Lock()
	delete(a.activeLayouts, taskID)
	a.liveMu.Unlock()
}

func (a *App) evictLiveSession(id string) {
	if a == nil || id == "" {
		return
	}
	a.liveMu.Lock()
	delete(a.liveSessions, id)
	delete(a.liveInflight, id)
	delete(a.activeLayouts, id)
	a.liveMu.Unlock()
}

func (a *App) clearAllLiveSessions() {
	if a == nil {
		return
	}
	a.liveMu.Lock()
	a.liveSessions = make(map[string]*liveSession)
	clear(a.liveInflight)
	a.activeLayouts = make(map[string]*download.PartsLayout)
	a.liveMu.Unlock()
}

func (a *App) storeLiveSessionLocked(id string, sess *liveSession, now time.Time) {
	if a.liveSessions == nil {
		a.liveSessions = make(map[string]*liveSession)
	}
	for existingID, existing := range a.liveSessions {
		if now.Sub(existing.lastUsed) >= liveSessionTTL {
			delete(a.liveSessions, existingID)
		}
	}
	if len(a.liveSessions) >= maxLiveSessions {
		var oldestID string
		var oldestAt time.Time
		for existingID, existing := range a.liveSessions {
			if oldestID == "" || existing.lastUsed.Before(oldestAt) {
				oldestID = existingID
				oldestAt = existing.lastUsed
			}
		}
		if oldestID != "" {
			delete(a.liveSessions, oldestID)
		}
	}
	a.liveSessions[id] = sess
}

func (a *App) getOrCreateLiveSession(ctx context.Context, t *task.Task) (*liveSession, error) {
	targetDir := a.taskTargetDir(t)
	fp := taskLiveFingerprint(t, targetDir)

	for {
		now := time.Now()
		a.liveMu.Lock()
		if active := a.activeLayouts[t.ID]; active != nil {
			if sess, ok := a.liveSessions[t.ID]; ok && sess.layout == active {
				sess.lastUsed = now
				a.liveMu.Unlock()
				return sess, nil
			}
			sess := &liveSession{
				fingerprint: fp, targetDir: targetDir,
				layout:   active,
				lastUsed: now,
				keys:     make(map[string][]byte),
				segLocks: make(map[int]*sync.Mutex),
			}
			a.storeLiveSessionLocked(t.ID, sess, now)
			a.liveMu.Unlock()
			return sess, nil
		}
		if sess, ok := a.liveSessions[t.ID]; ok && sess.fingerprint == fp && now.Sub(sess.lastUsed) < liveSessionTTL {
			sess.lastUsed = now
			a.liveMu.Unlock()
			return sess, nil
		}
		if call := a.liveInflight[t.ID]; call != nil {
			a.liveMu.Unlock()
			select {
			case <-call.done:
				if call.err != nil && ctx.Err() == nil && errors.Is(call.err, context.Canceled) {
					continue
				}
				return call.sess, call.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if a.liveInflight == nil {
			a.liveInflight = make(map[string]*liveSessionCall)
		}
		call := &liveSessionCall{done: make(chan struct{})}
		a.liveInflight[t.ID] = call
		a.liveMu.Unlock()

		sess, err := a.buildLiveSession(ctx, t, targetDir, fp)

		a.liveMu.Lock()
		if a.liveInflight[t.ID] != call {
			sess, err = nil, apperr.New(apperr.CodeNotFound, "任务已变更")
		} else {
			delete(a.liveInflight, t.ID)
		}
		if err == nil {
			if active := a.activeLayouts[t.ID]; active != nil {
				sess.layout = active
			}
			if !a.isTaskPartsSealed(t.ID) {
				a.storeLiveSessionLocked(t.ID, sess, time.Now())
			}
		}
		call.sess = sess
		call.err = err
		close(call.done)
		a.liveMu.Unlock()
		return sess, err
	}
}

func (a *App) buildLiveSession(ctx context.Context, t *task.Task, targetDir, fp string) (*liveSession, error) {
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
	targetCtx, err := mediaTarget(ctx, stream.URL)
	if err != nil {
		return nil, err
	}

	release := a.playback.Enter()
	layout, err := download.ResolvePartsLayout(targetCtx, a.opts.Client, m, download.Request{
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

	return &liveSession{
		fingerprint: fp, targetDir: targetDir,
		layout:   layout,
		lastUsed: time.Now(),
		keys:     make(map[string][]byte),
		segLocks: make(map[int]*sync.Mutex),
	}, nil
}

func (a *App) taskPartsLock(id string) *sync.Mutex {
	a.partsGuardMu.Lock()
	defer a.partsGuardMu.Unlock()
	if a.partsLocks == nil {
		a.partsLocks = make(map[string]*sync.Mutex)
	}
	mu := a.partsLocks[id]
	if mu == nil {
		mu = &sync.Mutex{}
		a.partsLocks[id] = mu
	}
	return mu
}

func (a *App) isTaskPartsSealed(id string) bool {
	if a == nil || id == "" {
		return false
	}
	a.partsGuardMu.Lock()
	sealed := a.sealedParts[id] > 0
	a.partsGuardMu.Unlock()
	return sealed
}

func (a *App) sealTaskParts(id string) {
	if a == nil || id == "" {
		return
	}
	mu := a.taskPartsLock(id)
	mu.Lock()
	a.partsGuardMu.Lock()
	if a.sealedParts == nil {
		a.sealedParts = make(map[string]int)
	}
	a.sealedParts[id]++
	a.partsGuardMu.Unlock()
	mu.Unlock()
}

func (a *App) unsealTaskParts(id string, removed bool) {
	if a == nil || id == "" {
		return
	}
	a.partsGuardMu.Lock()
	if n := a.sealedParts[id]; n > 1 {
		a.sealedParts[id] = n - 1
	} else {
		delete(a.sealedParts, id)
		if removed {
			delete(a.partsLocks, id)
		}
	}
	a.partsGuardMu.Unlock()
}

func (a *App) writeTaskPartIfAllowed(id string, sess *liveSession, path string, data []byte) {
	if a == nil || id == "" || path == "" || len(data) == 0 {
		return
	}
	mu := a.taskPartsLock(id)
	mu.Lock()
	defer mu.Unlock()
	if a.isTaskPartsSealed(id) || !a.canWriteTaskParts(id) {
		return
	}
	a.liveMu.Lock()
	current := a.liveSessions[id] == sess
	a.liveMu.Unlock()
	if !current {
		return
	}
	_, _ = download.WritePartInRoot(sess.targetDir, sess.layout.PartsDir, path, data)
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

func (s *liveSession) openLocalPartStream(path, fallbackType string) (*HLSStream, bool) {
	rel, ok := insideTaskDir(s.targetDir, path)
	if !ok {
		return nil, false
	}
	f, err := os.OpenInRoot(s.targetDir, rel)
	if err != nil {
		return nil, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
		_ = f.Close()
		return nil, false
	}
	var head [16]byte
	n, readErr := f.ReadAt(head[:min(16, int(st.Size()))], 0)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		_ = f.Close()
		return nil, false
	}
	return &HLSStream{
		File:          f,
		ModTime:       st.ModTime(),
		Reader:        f,
		Closer:        f,
		ContentType:   sniffHLSSegmentType(head[:n], fallbackType),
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
	if stream, ok := sess.openLocalPartStream(initPath, "video/mp4"); ok {
		return stream, nil
	}
	sess.initMu.Lock()
	defer sess.initMu.Unlock()
	if stream, ok := sess.openLocalPartStream(initPath, "video/mp4"); ok {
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
	a.writeTaskPartIfAllowed(id, sess, initPath, raw)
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

	if stream, ok := sess.openLocalPartStream(segPath, fallbackType); ok {
		return stream, nil
	}

	mu := sess.lockForSegment(index)
	mu.Lock()
	defer mu.Unlock()

	if stream, ok := sess.openLocalPartStream(segPath, fallbackType); ok {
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
	a.writeTaskPartIfAllowed(id, sess, segPath, plain)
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
