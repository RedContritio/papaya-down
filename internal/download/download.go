// Package download 把一条 Media 变成成品文件：分片下载、AES 解密、拼接、ffmpeg 封装、元数据。
package download

import (
	"bufio"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/ffmpeg"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/media"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

// ErrIncomplete 表示分片没下全，任务应标记为 paused（可续传）。
var ErrIncomplete = errors.New("分片未下完")

// Client 是下载器需要的传输能力。
type Client interface {
	Get(ctx context.Context, rawurl string, req transport.Request) ([]byte, error)
	ConsumeCtx(ctx context.Context, n int) error
}

// Request 是单次下载的参数。
type Request struct {
	PartsKey      string
	OutputKey     string
	TargetOut     string
	Limiter          *transport.RateLimiter
	Scheduler        *Scheduler
	WaitPriority     func(ctx context.Context) error
	IsPriorityActive func() bool
	ReadCache        func(segURL string) ([]byte, bool)
	OnLayoutReady func(*PartsLayout)
	OnStageReady  func(string)
	OnFinalized   func(string)
	OutDir        string
	Layout        string
	Quality       string
	StrictQuality bool
	Jobs          int
	Limit         int
	Remux         bool
	Metadata      bool
	NFO           bool
	Transcode     string
	KeepParts     bool
}

var (
	remuxSem     = make(chan struct{}, 1)
	transcodeSem = make(chan struct{}, 1)
)

// PartsLayout 描述某个下载任务解析后的播放列表与分片本地目录映射，
// 供 download.Run 与「边下边播」直播代理严格共享同一套 parts 目录路径。
type PartsLayout struct {
	Label    string
	Master   string
	Referer  string
	Playlist *hls.Playlist
	Segments []hls.Segment
	PartsDir string
	CacheDir string
	InitPath string
}

// ResolvePartsLayout 解析媒体流变体播放列表并计算与 download.Run 完全一致的分片目录布局。
func ResolvePartsLayout(ctx context.Context, client Client, m resolve.Media, req Request) (*PartsLayout, error) {
	if req.OutDir == "" {
		req.OutDir = "downloads"
	}
	stream, ok := m.EffectiveStream()
	if !ok || stream.URL == "" {
		return nil, fmt.Errorf("没有播放地址（stream 为空）")
	}
	master := stream.URL
	referer := m.StreamReferer(stream)
	variant, pl, err := resolveVariantPlaylist(ctx, client, master, referer, req.Quality, req.StrictQuality)
	if err != nil {
		return nil, err
	}
	label := variant.Label
	if label == "" || label == "auto" {
		label = fmt.Sprintf("%dp", variant.Height)
	}
	if label == "0p" {
		label = "auto"
	}
	segments := pl.Segments
	if req.Limit > 0 && req.Limit < len(segments) {
		segments = segments[:req.Limit]
	}
	layout := config.NormalizeLayout(req.Layout)
	root, _ := outputLocation(req.OutDir, layout, label, m)
	sum := sha1.Sum([]byte(master))
	partsRoot := filepath.Join(root, "parts")
	partsName := fmt.Sprintf("%s_%x", label, sum[:4])
	if req.PartsKey != "" {
		keyHash := sha1.Sum([]byte(req.PartsKey))
		partsName = fmt.Sprintf("task_%s_%x_%s_%x", safeName(req.PartsKey), keyHash[:12], label, sum[:12])
	}
	partsDir := filepath.Join(partsRoot, partsName)
	cacheDir := partsDir
	initPath := ""
	if pl.Init != "" {
		initHash := sha1.Sum([]byte(pl.Init))
		cacheDir = filepath.Join(partsDir, fmt.Sprintf("map_%x", initHash))
		initPath = filepath.Join(cacheDir, fmt.Sprintf("init_%x.mp4", initHash[:6]))
	}
	return &PartsLayout{
		Label:    label,
		Master:   master,
		Referer:  referer,
		Playlist: &pl,
		Segments: segments,
		PartsDir: partsDir,
		CacheDir: cacheDir,
		InitPath: initPath,
	}, nil
}

// SegmentPath 返回分片 i 在 cacheDir 中的落盘路径（与 download.Run 完全一致）。
func SegmentPath(cacheDir string, i int, segURL string) string {
	return filepath.Join(cacheDir, urltool.SegName(i, segURL))
}

// WritePart 原子写入单个解密分片文件到 parts 目录。
func WritePart(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writePart(path, data)
}

type Options = Request

// Progress 是一次进度快照。
type Progress struct {
	Phase   string
	Message string
	Done    int
	Total   int
	Cached  int
	Bytes   int64
	Speed   float64
	ETA     float64
	Out     string
}

// Result 是下载结果。
// MetaFiles 仅记录本次任务新建的 sidecar 文件（删任务时可清理）；
// RefMetaFiles 记录复用目录中已有 sidecar 文件（仅做引用保护，删任务时不删除）。
type Result struct {
	File         string   `json:"file"`
	Folder       string   `json:"folder"`
	Size         int64    `json:"size"`
	MetaFiles    []string `json:"meta_files"`
	RefMetaFiles []string `json:"ref_meta_files,omitempty"`
	Quality      string   `json:"quality"`
	Resolution   string   `json:"resolution"`
	Height       int      `json:"height"`
	Duration     float64  `json:"duration"`
	SkippedEmpty int      `json:"skipped_empty,omitempty"`
	Interrupted  bool     `json:"interrupted"`
}

type emitter struct {
	mu   sync.Mutex
	last time.Time
	fn   func(Progress)
}

func (e *emitter) emit(p Progress, force bool) {
	if e.fn == nil {
		return
	}
	e.mu.Lock()
	if !force && time.Since(e.last) < 400*time.Millisecond {
		e.mu.Unlock()
		return
	}
	e.last = time.Now()
	e.mu.Unlock()
	e.fn(p)
}

// Run 执行一次下载。
func Run(ctx context.Context, client Client, m resolve.Media, req Request, onProgress func(Progress)) (Result, error) {
	if req.Jobs <= 0 {
		req.Jobs = 16
	}
	if req.OutDir == "" {
		req.OutDir = "downloads"
	}
	if req.Transcode == "" {
		req.Transcode = ffmpeg.ModeOff
	}
	em := &emitter{fn: onProgress}
	limiter := client.ConsumeCtx
	if req.Limiter != nil {
		limiter = req.Limiter.ConsumeCtx
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	stream, ok := m.EffectiveStream()
	if !ok || stream.URL == "" {
		return Result{}, fmt.Errorf("没有播放地址（stream 为空）")
	}
	master := stream.URL
	referer := m.StreamReferer(stream)
	em.emit(Progress{Phase: "probe", Message: "正在解析播放列表…"}, true)
	variant, pl, err := resolveVariantPlaylist(ctx, client, master, referer, req.Quality, req.StrictQuality)
	if err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	label := variant.Label
	if label == "" || label == "auto" {
		label = fmt.Sprintf("%dp", variant.Height)
	}
	if label == "0p" {
		label = "auto"
	}

	playlistRequest := transport.Request{
		Referer:        referer,
		Tries:          4,
		BlockedTries:   3,
		RetryForbidden: true,
		IdleTimeout:    20 * time.Second,
		Timeout:        2 * time.Minute,
	}
	segments := pl.Segments
	if req.Limit > 0 && req.Limit < len(segments) {
		segments = segments[:req.Limit]
	}

	req.Layout = config.NormalizeLayout(req.Layout)
	root, baseName := outputLocation(req.OutDir, req.Layout, label, m)
	if req.Layout != "flat" && outputKey(req) == "" {
		req.OutputKey = master
	}
	sum := sha1.Sum([]byte(master))
	partsRoot := filepath.Join(root, "parts")
	partsName := fmt.Sprintf("%s_%x", label, sum[:4])
	if req.PartsKey != "" {
		keyHash := sha1.Sum([]byte(req.PartsKey))
		partsName = fmt.Sprintf("task_%s_%x_%s_%x", safeName(req.PartsKey), keyHash[:12], label, sum[:12])
	}
	partsDir := filepath.Join(partsRoot, partsName)
	parts, err := acquireParts(ctx, partsDir)
	if err != nil {
		return Result{}, err
	}
	defer parts.release(false)
	unsealPartsDir(partsDir)
	cacheDir := partsDir
	initPath := ""
	var initHash [sha1.Size]byte
	if pl.Init != "" {
		initHash = sha1.Sum([]byte(pl.Init))
		cacheDir = filepath.Join(partsDir, fmt.Sprintf("map_%x", initHash))
		initPath = filepath.Join(cacheDir, fmt.Sprintf("init_%x.mp4", initHash[:6]))
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("创建分片目录失败: %w", err)
	}
	if req.OnLayoutReady != nil {
		req.OnLayoutReady(&PartsLayout{
			Label:    label,
			Master:   master,
			Referer:  referer,
			Playlist: &pl,
			Segments: segments,
			PartsDir: partsDir,
			CacheDir: cacheDir,
			InitPath: initPath,
		})
	}

	sched := req.Scheduler
	sharedSched := sched != nil
	if sched == nil {
		sched = NewScheduler(req.Jobs)
		defer sched.Close()
	}
	taskKey := req.OutputKey
	if taskKey == "" {
		taskKey = req.PartsKey
	}
	if taskKey == "" {
		taskKey = partsDir
	}

	if pl.Init != "" {
		if req.PartsKey == "" {
			reuseLegacyParts(partsDir, initPath, segments)
		}
		if st, err := os.Lstat(initPath); err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			var b []byte
			var fromCache bool
			if req.ReadCache != nil {
				if raw, ok := req.ReadCache(pl.Init); ok && len(raw) > 0 {
					b = raw
					fromCache = true
				}
			}
			var initSlot *Slot
			if !fromCache {
				initHost := urltool.HostOf(pl.Init)
				for {
					if req.WaitPriority != nil {
						if err := req.WaitPriority(ctx); err != nil {
							return Result{}, err
						}
					}
					sl, err := sched.Acquire(ctx, taskKey, initHost, 0, func() {
						if ctx.Err() == nil {
							em.emit(Progress{Phase: "download", Message: "源站限流，重试中"}, true)
						}
					})
					if err != nil {
						return Result{}, err
					}
					if req.WaitPriority != nil && req.IsPriorityActive != nil && req.IsPriorityActive() {
						sl.Release(OutcomeNeutral)
						continue
					}
					initSlot = sl
					break
				}
				var streamLimited atomic.Bool
				initReq := playlistRequest
				initReq.DownloadPool = true
				initReq.RateLimiter = func(rctx context.Context, n int) error {
					streamLimited.Store(true)
					return limiter(rctx, n)
				}
				var err error
				b, err = client.Get(ctx, pl.Init, initReq)
				if err != nil {
					if ctx.Err() != nil {
						initSlot.Release(OutcomeNeutral)
						return Result{}, ctx.Err()
					}
					if isThrottleErr(err) {
						initSlot.Release(OutcomeThrottle)
					} else {
						initSlot.Release(OutcomeNeutral)
					}
					return Result{}, fmt.Errorf("下载 init 分片失败: %w", err)
				}
				if !streamLimited.Load() {
					if err := limiter(ctx, len(b)); err != nil {
						initSlot.Release(OutcomeNeutral)
						return Result{}, err
					}
				}
			}
			if len(b) == 0 {
				initSlot.Release(OutcomeNeutral)
				return Result{}, fmt.Errorf("init 分片为空")
			}
			if err := writePart(initPath, b); err != nil {
				initSlot.Release(OutcomeNeutral)
				return Result{}, err
			}
			initSlot.Release(OutcomeOK)
		}
	}
	isFMP4 := pl.Init != ""

	pathOf := func(i int) string {
		return filepath.Join(cacheDir, urltool.SegName(i, segments[i].URL))
	}

	total := len(segments)
	cleanupParts := func(removeParts bool) {
		if removeParts {
			st := partsDirStateFor(partsDir)
			st.mu.Lock()
			st.sealed = true
			st.sealedAt = time.Now()
			parts.cleanup(func() {
				_ = os.RemoveAll(partsDir)
				_ = os.Remove(partsRoot)
			})
			st.mu.Unlock()
		}
		parts.release(removeParts)
	}
	ff, hasFFmpeg := ffmpeg.Path()
	finalMP4 := filepath.Join(root, baseName+".mp4")
	progressive := isFMP4 && !ffmpeg.IsTranscode(req.Transcode) && req.OnStageReady != nil
	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var staging string
	var ready []chan struct{}
	var pumpDone chan error
	scanDone := make(chan struct{})
	var streamedBytes, inFlightBytes atomic.Int64
	state := struct {
		mu          sync.Mutex
		done        int
		cached      int
		freshDone   int
		cachedBytes int64
		bytes       int64
	}{}
	type byteSample struct {
		at    time.Time
		bytes int64
	}
	var started time.Time
	var samples []byteSample
	downloadProgress := func(now time.Time, current int64) Progress {
		cutoff := now.Add(-5 * time.Second)
		for len(samples) > 1 && !samples[1].at.After(cutoff) {
			samples = samples[1:]
		}
		oldest := samples[0]
		var speed, eta float64
		if dt := now.Sub(oldest.at).Seconds(); dt > 0 && current >= oldest.bytes {
			speed = float64(current-oldest.bytes) / dt
		}
		savedBytes := state.cachedBytes + state.bytes
		if speed > 0 && total > state.done {
			remaining := float64(total - state.done)
			if state.done > 0 && savedBytes > 0 {
				eta = (float64(savedBytes) / float64(state.done)) * remaining / speed
			} else if elapsed := now.Sub(started).Seconds(); state.freshDone > 0 && elapsed > 0 {
				eta = remaining * (elapsed / float64(state.freshDone))
			}
		}
		return Progress{
			Phase: "download", Done: state.done, Total: total, Cached: state.cached,
			Bytes: savedBytes + max(int64(0), inFlightBytes.Load()), Speed: speed, ETA: eta,
		}
	}

	var emptyMu sync.Mutex
	emptyHits := make([]int, total)
	confirmedEmpty := make([]bool, total)

	if progressive {
		f, err := os.CreateTemp(root, "."+baseName+"-*.tmp.mp4")
		if err != nil {
			return Result{}, err
		}
		staging = f.Name()
		defer os.Remove(staging)
		ready = make([]chan struct{}, total)
		for i := range ready {
			ready[i] = make(chan struct{})
		}
		pumpDone = make(chan error, 1)
		go func() {
			err := pumpFMP4(dlCtx, f, initPath, segments, confirmedEmpty, pathOf, ready, func() {
				<-scanDone
				if dlCtx.Err() != nil {
					return
				}
				if req.OnStageReady != nil {
					req.OnStageReady(staging)
				}
				state.mu.Lock()
				progress := downloadProgress(time.Now(), streamedBytes.Load())
				progress.Out = staging
				em.emit(progress, true)
				state.mu.Unlock()
			})
			if err != nil {
				cancel()
			}
			pumpDone <- err
		}()
	}

	initialPending := make([]int, 0, total)
	for i := 0; i < total; i++ {
		if !segments[i].Gap {
			st, err := os.Lstat(pathOf(i))
			if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
				initialPending = append(initialPending, i)
				continue
			}
			state.cached++
			state.cachedBytes += st.Size()
		}
		state.done++
		if progressive {
			close(ready[i])
		}
	}
	message := "开始下载 " + label
	if state.cached > 0 {
		message = fmt.Sprintf("继续下载 %s（已复用 %d 片）", label, state.cached)
	}
	em.emit(Progress{Phase: "download", Message: message, Done: state.done, Total: total, Cached: state.cached, Bytes: state.cachedBytes}, true)
	started = time.Now()
	samples = []byteSample{{at: started}}
	close(scanDone)

	var firstErr error
	var setError sync.Once
	fail := func(err error) {
		setError.Do(func() { firstErr = err })
		cancel()
	}

	emitCooldown := func() {
		if dlCtx.Err() != nil {
			return
		}
		state.mu.Lock()
		progress := downloadProgress(time.Now(), streamedBytes.Load())
		progress.Message = "源站限流，重试中"
		em.emit(progress, true)
		state.mu.Unlock()
	}
	acquireWithPriority := func(host string, localCap int) (*Slot, error) {
		for {
			if req.WaitPriority != nil {
				if err := req.WaitPriority(dlCtx); err != nil {
					fail(err)
					return nil, err
				}
			}
			slot, err := sched.Acquire(dlCtx, taskKey, host, localCap, emitCooldown)
			if err != nil {
				fail(err)
				return nil, err
			}
			if req.WaitPriority != nil && req.IsPriorityActive != nil && req.IsPriorityActive() {
				slot.Release(OutcomeNeutral)
				continue
			}
			return slot, nil
		}
	}

	type keyCall struct {
		done      chan struct{}
		key       []byte
		waveEpoch uint64
		err       error
	}
	var keyMu sync.Mutex
	keys := map[string][]byte{}
	keyCalls := map[string]*keyCall{}
	hasCachedKey := func(uri string) bool {
		keyMu.Lock()
		_, ok := keys[uri]
		keyMu.Unlock()
		return ok
	}
	getKey := func(uri string) ([]byte, uint64, error) {
		keyMu.Lock()
		if b, ok := keys[uri]; ok {
			keyMu.Unlock()
			return b, 0, nil
		}
		if call, ok := keyCalls[uri]; ok {
			keyMu.Unlock()
			select {
			case <-call.done:
				if call.err != nil {
					if dlCtx.Err() != nil {
						return nil, 0, dlCtx.Err()
					}
					return nil, call.waveEpoch, call.err
				}
				return call.key, 0, nil
			case <-dlCtx.Done():
				return nil, 0, dlCtx.Err()
			}
		}
		call := &keyCall{done: make(chan struct{})}
		keyCalls[uri] = call
		keyMu.Unlock()

		var b []byte
		var waveEpoch uint64
		var err error
		if req.ReadCache != nil {
			if raw, ok := req.ReadCache(uri); ok && len(raw) == 16 {
				b = raw
			}
		}
		if len(b) == 0 {
			var keySlot *Slot
			keySlot, err = acquireWithPriority(urltool.HostOf(uri), 0)
			if err == nil {
				b, err = client.Get(dlCtx, uri, playlistRequest)
				if err != nil {
					if dlCtx.Err() == nil && isThrottleErr(err) {
						waveEpoch = keySlot.Release(OutcomeThrottle)
					} else {
						keySlot.Release(OutcomeNeutral)
					}
				} else {
					keySlot.Release(OutcomeOK)
				}
			}
		}
		if err == nil && len(b) != 16 {
			err = apperr.New(apperr.CodeParse, fmt.Sprintf("AES key 长度异常: %d", len(b)))
		}
		call.key = b
		call.waveEpoch = waveEpoch
		call.err = err
		keyMu.Lock()
		if err == nil {
			keys[uri] = b
		}
		delete(keyCalls, uri)
		close(call.done)
		keyMu.Unlock()
		if err != nil {
			return nil, waveEpoch, err
		}
		return b, 0, nil
	}

	var consecutiveFails atomic.Int64
	var failureMu sync.Mutex
	var lastFailure error
	seenThrottleEpochs := make(map[uint64]struct{})
	var throttleWaves int
	const maxThrottleWaves = 4
	failed := make([]bool, total)
	breakerBase := req.Jobs
	if sharedSched {
		breakerBase = sched.Limit()
	}
	breakerThreshold := int64(max(16, breakerBase*2))
	fetchFailed := func(i int, err error, throttled bool, waveEpoch uint64) {
		if dlCtx.Err() != nil {
			return
		}
		if apperr.CodeOf(err) == apperr.CodeInvalidInput {
			fail(err)
			return
		}
		failed[i] = true
		failureMu.Lock()
		lastFailure = err
		if throttled {
			counted := waveEpoch == 0
			if !counted {
				if _, seen := seenThrottleEpochs[waveEpoch]; !seen {
					seenThrottleEpochs[waveEpoch] = struct{}{}
					counted = true
				}
			}
			if counted {
				throttleWaves++
				if throttleWaves >= maxThrottleWaves {
					fail(err)
				}
			}
		} else if consecutiveFails.Add(1) >= breakerThreshold {
			fail(err)
		}
		failureMu.Unlock()
	}
	resetFailureStreaks := func() {
		consecutiveFails.Store(0)
		failureMu.Lock()
		throttleWaves = 0
		failureMu.Unlock()
	}

	completeLocalPart := func(i int, cachedSize int64) {
		failed[i] = false
		if progressive {
			close(ready[i])
		}
		state.mu.Lock()
		state.done++
		state.cached++
		state.cachedBytes += cachedSize
		em.emit(downloadProgress(time.Now(), streamedBytes.Load()), state.done == total)
		state.mu.Unlock()
	}

	segmentRequest := transport.Request{
		Referer:        referer,
		Tries:          5,
		BlockedTries:   3,
		RetryForbidden: true,
		DownloadPool:   true,
		IdleTimeout:    20 * time.Second,
		Timeout:        10 * time.Minute,
	}
	downloadSegment := func(i int, slot *Slot, preloaded []byte, fromPreloadedCache bool) {
		seg := segments[i]
		path := pathOf(i)
		var cachedSize, savedSize int64
		if !fromPreloadedCache {
			if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
				slot.Release(OutcomeNeutral)
				completeLocalPart(i, st.Size())
				return
			}
		}
		b := preloaded
		fromSharedCache := fromPreloadedCache
		if !fromSharedCache && req.ReadCache != nil {
			if raw, ok := req.ReadCache(seg.URL); ok && len(raw) > 0 {
				b = raw
				fromSharedCache = true
				slot.Release(OutcomeNeutral)
			}
		}
		if !fromSharedCache {
			var attemptBytes atomic.Int64
			var streamLimited atomic.Bool
			opts := segmentRequest
			opts.OnBytes = func(n int) {
				attemptBytes.Add(int64(n))
				inFlightBytes.Add(int64(n))
				streamedBytes.Add(int64(n))
			}
			opts.RateLimiter = func(rctx context.Context, n int) error {
				streamLimited.Store(true)
				return limiter(rctx, n)
			}
			var err error
			b, err = client.Get(dlCtx, seg.URL, opts)
			inFlightBytes.Add(-attemptBytes.Swap(0))
			if err != nil {
				if dlCtx.Err() != nil {
					return
				}
				if isThrottleErr(err) {
					epoch := slot.Release(OutcomeThrottle)
					fetchFailed(i, err, true, epoch)
				} else {
					fetchFailed(i, err, false, 0)
					slot.Release(OutcomeNeutral)
				}
				return
			}
			if !streamLimited.Load() {
				if err := limiter(dlCtx, len(b)); err != nil {
					fail(err)
					return
				}
			}
		}
		if seg.Key != nil && len(b) > 0 {
			// 若运行期密钥未在派发前缓存（极少数边界），必须先释放分片槽位再调 getKey 避免持槽自死锁。
			if !hasCachedKey(seg.Key.URI) {
				slot.Release(OutcomeOK)
			}
			key, keyWaveEpoch, err := getKey(seg.Key.URI)
			if err != nil {
				if dlCtx.Err() != nil {
					return
				}
				if isThrottleErr(err) {
					fetchFailed(i, err, true, keyWaveEpoch)
				} else {
					fetchFailed(i, err, false, 0)
				}
				return
			}
			iv := seg.Key.IV
			if len(iv) == 0 {
				iv = hls.IVFromSeq(seg.Seq)
			}
			b, err = hls.DecryptAES128(b, key, iv)
			if err != nil {
				fail(err)
				return
			}
		}
		if dlCtx.Err() != nil {
			return
		}
		savedSize = int64(len(b))
		if savedSize == 0 {
			_ = os.Remove(path)
			emptyMu.Lock()
			emptyHits[i]++
			hits := emptyHits[i]
			if hits >= 2 {
				confirmedEmpty[i] = true
			}
			emptyMu.Unlock()
			if hits < 2 {
				fetchFailed(i, errors.New("分片为空"), false, 0)
				slot.Release(OutcomeNeutral)
				return
			}
			slot.Release(OutcomeOK)
			failed[i] = false
			if progressive {
				close(ready[i])
			}
			state.mu.Lock()
			state.done++
			em.emit(downloadProgress(time.Now(), streamedBytes.Load()), state.done == total)
			state.mu.Unlock()
			return
		}
		if err := writePart(path, b); err != nil {
			fail(err)
			return
		}
		if fromSharedCache {
			cachedSize = savedSize
			savedSize = 0
		} else {
			resetFailureStreaks()
		}
		// 写盘完成后释放槽位，确保慢盘场景下内存驻留分片数受全局并发上限背压约束。
		slot.Release(OutcomeOK)
		failed[i] = false
		if progressive {
			close(ready[i])
		}
		state.mu.Lock()
		state.done++
		if cachedSize > 0 {
			state.cached++
			state.cachedBytes += cachedSize
		} else {
			state.freshDone++
			state.bytes += savedSize
		}
		em.emit(downloadProgress(time.Now(), streamedBytes.Load()), state.done == total)
		state.mu.Unlock()
	}
	runPass := func(indices []int, localCap int) {
		var wg sync.WaitGroup
		for _, i := range indices {
			if dlCtx.Err() != nil {
				break
			}
			seg := segments[i]
			path := pathOf(i)
			if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
				completeLocalPart(i, st.Size())
				continue
			}
			if req.ReadCache != nil {
				if raw, ok := req.ReadCache(seg.URL); ok && len(raw) > 0 {
					downloadSegment(i, nil, raw, true)
					continue
				}
			}
			// 加密分片先确保 AES key 已就绪，再申请分片槽位下载分片体：
			// 防止密钥慢/限流时把大量未解密分片堆积在内存中导致 OOM 或整片重下。
			if seg.Key != nil && !hasCachedKey(seg.Key.URI) {
				if _, keyWaveEpoch, err := getKey(seg.Key.URI); err != nil {
					if dlCtx.Err() != nil {
						break
					}
					if isThrottleErr(err) {
						fetchFailed(i, err, true, keyWaveEpoch)
					} else {
						fetchFailed(i, err, false, 0)
					}
					continue
				}
			}
			slot, err := acquireWithPriority(urltool.HostOf(seg.URL), localCap)
			if err != nil {
				break
			}
			wg.Add(1)
			go func(idx int, sl *Slot) {
				defer wg.Done()
				defer sl.Release(OutcomeNeutral)
				downloadSegment(idx, sl, nil, false)
			}(i, slot)
		}
		wg.Wait()
	}

	tickerDone := make(chan struct{})
	var tickerWG sync.WaitGroup
	if len(initialPending) > 0 && onProgress != nil {
		tickerWG.Go(func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-tickerDone:
					return
				case <-ticker.C:
					state.mu.Lock()
					if state.done < total {
						now := time.Now()
						current := streamedBytes.Load()
						samples = append(samples, byteSample{at: now, bytes: current})
						em.emit(downloadProgress(now, current), true)
					}
					state.mu.Unlock()
				}
			}
		})
	}
	mainCap := req.Jobs
	retryCap := min(req.Jobs, 4)
	if sharedSched {
		mainCap = 0
		retryCap = 4
	}
	runPass(initialPending, mainCap)
	pending := initialPending[:0]
	for i, retry := range failed {
		if retry {
			pending = append(pending, i)
		}
	}
	for round := 1; round <= 2 && len(pending) > 0 && dlCtx.Err() == nil; round++ {
		timer := time.NewTimer(time.Duration(round) * 2 * time.Second)
		select {
		case <-dlCtx.Done():
			timer.Stop()
			continue
		case <-timer.C:
		}
		state.mu.Lock()
		progress := downloadProgress(time.Now(), streamedBytes.Load())
		progress.Message = fmt.Sprintf("补下重试 %d 个分片（第 %d 轮）", len(pending), round)
		em.emit(progress, true)
		state.mu.Unlock()
		runPass(pending, retryCap)
		pending = slices.DeleteFunc(pending, func(i int) bool { return !failed[i] })
	}
	close(tickerDone)
	tickerWG.Wait()
	if dlCtx.Err() == nil && len(pending) > 0 {
		fail(lastFailure)
	}
	if progressive {
		pumpErr := <-pumpDone
		if pumpErr != nil && !errors.Is(pumpErr, context.Canceled) && !errors.Is(pumpErr, context.DeadlineExceeded) {
			return Result{}, fmt.Errorf("写入 fMP4 失败: %w", pumpErr)
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if firstErr != nil {
		em.emit(Progress{Phase: "download", Done: state.done, Total: total, Cached: state.cached, Bytes: state.cachedBytes + state.bytes}, true)
		return Result{}, firstErr
	}
	if err := dlCtx.Err(); err != nil {
		return Result{}, err
	}

	missing := 0
	skippedEmpty := 0
	for i, seg := range segments {
		if seg.Gap {
			continue
		}
		if confirmedEmpty[i] {
			skippedEmpty++
			continue
		}
		if st, err := os.Stat(pathOf(i)); err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			missing++
		}
	}
	allowEmptySkip := missing == 0 && skippedEmpty < total && skippedEmpty*100 <= total
	if missing > 0 || (skippedEmpty > 0 && !allowEmptySkip) {
		incompleteCount := missing + skippedEmpty
		em.emit(Progress{Phase: "incomplete", Message: fmt.Sprintf("缺 %d 个分片，保留缓存可续传", incompleteCount), Done: total - incompleteCount, Total: total, Cached: state.cached, Bytes: state.cachedBytes + state.bytes}, true)
		return Result{Interrupted: true}, ErrIncomplete
	}

	publish := func(target string, write func(string) error) (string, error) {
		return publishOutput(req, target, write)
	}
	rename := func(source, target string) (string, error) {
		return publish(target, func(out string) error { return renameOutput(ctx, source, out) })
	}
	var out string
	if progressive {
		if out, err = rename(staging, finalMP4); err != nil {
			return Result{}, err
		}
	} else {
		ext := ".ts"
		if isFMP4 {
			ext = ".fmp4"
		}
		var ordered []string
		if initPath != "" {
			ordered = append(ordered, initPath)
		}
		for i, seg := range segments {
			if !seg.Gap && !confirmedEmpty[i] {
				ordered = append(ordered, pathOf(i))
			}
		}

		transcode := ffmpeg.IsTranscode(req.Transcode)
		needFFmpeg := hasFFmpeg && (transcode || !isFMP4 && req.Remux)
		concatToTemp := func() (string, error) {
			em.emit(Progress{Phase: "finalize", Message: "拼接分片"}, true)
			srcFile, err := os.CreateTemp(root, "."+baseName+"-*"+ext)
			if err != nil {
				return "", err
			}
			if err := concatFiles(ctx, ordered, srcFile); err != nil {
				_ = os.Remove(srcFile.Name())
				return "", fmt.Errorf("拼接失败: %w", err)
			}
			return srcFile.Name(), nil
		}

		switch {
		case needFFmpeg && !isFMP4:
			// TS 分片直接流式喂给 ffmpeg pipe:0，免去落盘巨大临时 .ts 的整轮读写与磁盘空间峰值。
			phase, msg := "finalize", "封装 MP4"
			sem := remuxSem
			if transcode {
				phase, msg = "transcode", "转码中"
				sem = transcodeSem
			}
			em.emit(Progress{Phase: phase, Message: msg}, true)
			select {
			case sem <- struct{}{}:
				out, err = publish(finalMP4, func(out string) error {
					return runFFmpegParts(ctx, ff, ordered, out, req.Transcode)
				})
				<-sem
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
			if err != nil {
				if ctx.Err() != nil {
					return Result{}, ctx.Err()
				}
				em.emit(Progress{Phase: "finalize", Message: "ffmpeg 失败，保留 " + ext + ": " + err.Error()}, true)
				srcPath, cerr := concatToTemp()
				if cerr != nil {
					return Result{}, cerr
				}
				defer os.Remove(srcPath)
				if out, err = rename(srcPath, filepath.Join(root, baseName+ext)); err != nil {
					return Result{}, err
				}
			}
		case needFFmpeg:
			phase, msg := "finalize", "封装 MP4"
			sem := remuxSem
			if transcode {
				phase, msg = "transcode", "转码中"
				sem = transcodeSem
			}
			em.emit(Progress{Phase: phase, Message: msg}, true)
			var srcPath string
			var cerr error
			select {
			case sem <- struct{}{}:
				srcPath, cerr = concatToTemp()
				if cerr == nil {
					em.emit(Progress{Phase: phase, Message: msg}, true)
					out, err = publish(finalMP4, func(out string) error {
						return runFFmpeg(ctx, ff, srcPath, out, req.Transcode)
					})
					if err == nil || ctx.Err() != nil {
						_ = os.Remove(srcPath)
						srcPath = ""
					}
				}
				<-sem
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
			if srcPath != "" {
				defer os.Remove(srcPath)
			}
			if cerr != nil {
				return Result{}, cerr
			}
			if err != nil {
				if ctx.Err() != nil {
					return Result{}, ctx.Err()
				}
				em.emit(Progress{Phase: "finalize", Message: "ffmpeg 失败，保留 " + ext + ": " + err.Error()}, true)
				if out, err = rename(srcPath, filepath.Join(root, baseName+ext)); err != nil {
					return Result{}, err
				}
			}
		case isFMP4:
			srcPath, cerr := concatToTemp()
			if cerr != nil {
				return Result{}, cerr
			}
			defer os.Remove(srcPath)
			if out, err = rename(srcPath, finalMP4); err != nil {
				return Result{}, fmt.Errorf("fMP4 重命名失败: %w", err)
			}
		default:
			srcPath, cerr := concatToTemp()
			if cerr != nil {
				return Result{}, cerr
			}
			defer os.Remove(srcPath)
			if out, err = rename(srcPath, filepath.Join(root, baseName+ext)); err != nil {
				return Result{}, err
			}
		}
	}

	st, err := os.Stat(out)
	if err != nil {
		return Result{}, fmt.Errorf("成品不存在: %w", err)
	}
	size := st.Size()
	removeParts := !req.KeepParts && strings.HasSuffix(out, ".mp4")
	if req.OnFinalized != nil {
		req.OnFinalized(out)
	}
	cleanupParts(removeParts)

	if req.Layout != "flat" {
		root = filepath.Dir(out)
	}
	metaFiles := []string{}
	refMetaFiles := []string{}
	if req.Metadata || req.NFO {
		em.emit(Progress{Phase: "meta", Message: "写入元数据", Done: total, Total: total, Cached: state.cached, Bytes: state.cachedBytes + state.bytes}, true)
		metaDir := filepath.Dir(out)
		unlockDir := lockMetaDir(metaDir)
		res, err := media.Save(ctx, client, m, metaDir, media.Options{Metadata: req.Metadata, NFO: req.NFO, Layout: req.Layout}, media.Extra{
			VideoFile:  filepath.Base(out),
			Quality:    label,
			Resolution: resolutionOf(variant),
			Duration:   variant.Duration,
			Size:       size,
		})
		unlockDir()
		if err == nil {
			createdSet := make(map[string]bool, len(res.Created))
			for _, file := range res.Created {
				createdSet[file] = true
				if path, err := filepath.Rel(root, filepath.Join(metaDir, file)); err == nil {
					metaFiles = append(metaFiles, path)
				}
			}
			for _, file := range res.Files {
				if createdSet[file] {
					continue
				}
				if path, err := filepath.Rel(root, filepath.Join(metaDir, file)); err == nil {
					refMetaFiles = append(refMetaFiles, path)
				}
			}
		}
	}

	if ctx.Err() == nil {
		doneMsg := "完成 " + filepath.Base(out)
		if skippedEmpty > 0 {
			doneMsg = fmt.Sprintf("完成 %s（跳过 %d 个源站空分片）", filepath.Base(out), skippedEmpty)
		}
		em.emit(Progress{Phase: "done", Message: doneMsg, Done: total, Total: total, Cached: state.cached, Bytes: size, Out: out}, true)
	}
	return Result{
		File: out, Folder: root, Size: size, MetaFiles: metaFiles, RefMetaFiles: refMetaFiles,
		Quality: label, Resolution: resolutionOf(variant), Height: variant.Height,
		Duration: variant.Duration, SkippedEmpty: skippedEmpty,
	}, ctx.Err()
}

func pickVariant(variants []hls.Variant, quality string) (hls.Variant, bool) {
	return pickVariantStrict(variants, quality, false)
}

func pickVariantStrict(variants []hls.Variant, quality string, strict bool) (hls.Variant, bool) {
	var ok []hls.Variant
	for _, v := range variants {
		if v.Error == "" && v.Segments > 0 {
			ok = append(ok, v)
		}
	}
	if len(ok) == 0 {
		return hls.Variant{}, false
	}
	hls.SortVariants(ok)
	want := strings.TrimSpace(quality)
	if want == "" || strings.EqualFold(want, "auto") {
		return ok[0], true
	}
	for _, v := range ok {
		if strings.EqualFold(v.Label, want) {
			return v, true
		}
	}
	for _, v := range ok {
		if strings.EqualFold(fmt.Sprintf("%dp", v.Height), want) {
			return v, true
		}
	}
	if strict {
		return hls.Variant{}, false
	}
	return ok[0], true
}

var metaDirLocks sync.Map

func lockMetaDir(dir string) func() {
	clean := filepath.Clean(dir)
	v, _ := metaDirLocks.LoadOrStore(clean, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func resolutionOf(v hls.Variant) string {
	if v.Width > 0 && v.Height > 0 {
		return fmt.Sprintf("%dx%d", v.Width, v.Height)
	}
	if v.Height > 0 {
		return fmt.Sprintf("%dp", v.Height)
	}
	return ""
}

func runFFmpeg(ctx context.Context, ff, src, out, mode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+"-*.tmp.mp4")
	if err != nil {
		return err
	}
	staging := f.Name()
	defer os.Remove(staging)
	if err := f.Close(); err != nil {
		return err
	}
	args := ffmpeg.BuildArgs(staging, mode, false, src, false)
	cmd := exec.CommandContext(ctx, ff, args...)
	stderr := newTailBuffer(8 << 10)
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		return fmt.Errorf("%v: %s", err, msg)
	}
	if st, err := os.Stat(staging); err != nil || st.Size() == 0 {
		return fmt.Errorf("ffmpeg 没有产出文件")
	}
	return renameOutput(ctx, staging, out)
}

func runFFmpegParts(ctx context.Context, ff string, paths []string, out, mode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+"-*.tmp.mp4")
	if err != nil {
		return err
	}
	staging := f.Name()
	defer os.Remove(staging)
	if err := f.Close(); err != nil {
		return err
	}
	args := ffmpeg.BuildArgs(staging, mode, true, "", false)
	cmd := exec.CommandContext(ctx, ff, args...)
	stderr := newTailBuffer(8 << 10)
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}
	feedErrCh := make(chan error, 1)
	go func() {
		bw := bufio.NewWriterSize(stdin, 2<<20)
		buf := make([]byte, 1<<20)
		var ferr error
		for _, p := range paths {
			if ctx.Err() != nil {
				ferr = ctx.Err()
				break
			}
			if _, err := copyPartBuf(bw, p, buf); err != nil {
				ferr = err
				break
			}
		}
		if ferr == nil {
			ferr = bw.Flush()
		}
		_ = stdin.Close()
		feedErrCh <- ferr
	}()
	waitErr := cmd.Wait()
	feedErr := <-feedErrCh
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		return fmt.Errorf("%v: %s", waitErr, msg)
	}
	if feedErr != nil {
		return fmt.Errorf("输送分片到 ffmpeg 失败: %w", feedErr)
	}
	if st, err := os.Stat(staging); err != nil || st.Size() == 0 {
		return fmt.Errorf("ffmpeg 没有产出文件")
	}
	return renameOutput(ctx, staging, out)
}

func outputKey(req Request) string {
	if req.PartsKey != "" {
		return req.PartsKey
	}
	return req.OutputKey
}

var embyOutputMu sync.Mutex

func reserveEmbyOutput(req Request, target string) (string, error) {
	embyOutputMu.Lock()
	defer embyOutputMu.Unlock()

	folder, name := filepath.Dir(target), filepath.Base(target)
	hash := sha1.Sum([]byte(outputKey(req)))
	suffix := fmt.Sprintf("%s_%x", folder, hash[:6])
	preferred := req.TargetOut != "" && filepath.Ext(req.TargetOut) == filepath.Ext(target)
	start := 0
	if preferred {
		start = -1
	}
	for i := start; ; i++ {
		out := target
		switch {
		case i < 0:
			out = req.TargetOut
		case i == 1:
			out = filepath.Join(suffix, name)
		case i > 1:
			out = filepath.Join(fmt.Sprintf("%s_%d", suffix, i), name)
		}
		dir := filepath.Dir(out)
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", err
		}
		occupied := slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
			return entry.Name() != "parts" && !strings.HasPrefix(entry.Name(), ".")
		})
		if occupied {
			continue
		}
		claimed, err := claimOutputPath(out, func(string) error { return nil })
		if claimed || err != nil {
			return out, err
		}
	}
}

func publishOutput(req Request, target string, write func(string) error) (string, error) {
	if req.Layout == "emby_code" || req.Layout == "emby_cast" {
		out, err := reserveEmbyOutput(req, target)
		if err != nil {
			return out, err
		}
		if err := write(out); err != nil {
			_ = os.Remove(out)
			return out, err
		}
		return out, nil
	}
	ext := filepath.Ext(target)
	key := outputKey(req)
	preferred := req.TargetOut != "" && filepath.Ext(req.TargetOut) == ext
	if key == "" && !preferred {
		return target, write(target)
	}

	hash := sha1.Sum([]byte(key))
	base := strings.TrimSuffix(target, ext)
	if preferred {
		claimed, err := claimOutputPath(req.TargetOut, write)
		if claimed || err != nil {
			return req.TargetOut, err
		}
	}
	for i := 0; ; i++ {
		out := target
		switch {
		case i == 1:
			out = fmt.Sprintf("%s_%x%s", base, hash[:6], ext)
		case i > 1:
			out = fmt.Sprintf("%s_%x_%d%s", base, hash[:6], i, ext)
		}
		claimed, err := claimOutputPath(out, write)
		if claimed || err != nil {
			return out, err
		}
	}
}

func claimOutputPath(out string, write func(string) error) (bool, error) {
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = f.Close()
	if err == nil {
		err = write(out)
	}
	if err != nil {
		_ = os.Remove(out)
	}
	return true, err
}

func renameOutput(ctx context.Context, staging, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_ = os.Chmod(staging, 0o644)
	return os.Rename(staging, target)
}

func pumpFMP4(ctx context.Context, f *os.File, initPath string, segments []hls.Segment, confirmedEmpty []bool, pathOf func(int) string, ready []chan struct{}, onReady func()) error {
	defer f.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := copyPart(f, initPath); err != nil {
		return err
	}
	stageReady := false
	for i, signal := range ready {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-signal:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if segments[i].Gap || confirmedEmpty[i] {
			continue
		}
		n, err := copyPart(f, pathOf(i))
		if err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		if !stageReady && n > 0 && ctx.Err() == nil {
			stageReady = true
			onReady()
		}
	}
	return f.Close()
}

func concatFiles(ctx context.Context, paths []string, f *os.File) error {
	defer f.Close()
	bw := bufio.NewWriterSize(f, 2<<20)
	buf := make([]byte, 1<<20)
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := copyPartBuf(bw, p, buf); err != nil {
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	return f.Close()
}

func copyPart(dst io.Writer, path string) (int64, error) {
	src, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	return io.Copy(dst, src)
}

func copyPartBuf(dst io.Writer, path string, buf []byte) (int64, error) {
	src, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	return io.CopyBuffer(dst, src, buf)
}

func reuseLegacyParts(partsDir, initPath string, segments []hls.Segment) {
	legacyInit := filepath.Join(partsDir, "00000_init.mp4")
	st, err := os.Stat(legacyInit)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return
	}

	cacheDir := filepath.Dir(initPath)
	mapName := filepath.Base(cacheDir)
	marker := filepath.Join(partsDir, ".init-map")
	if _, err := os.Stat(initPath); os.IsNotExist(err) {
		_ = os.Symlink(mapName, marker)
	}
	if target, err := os.Readlink(marker); err != nil || target != mapName {
		return
	}
	_ = os.Link(legacyInit, initPath)
	for i, segment := range segments {
		name := urltool.SegName(i, segment.URL)
		_ = os.Link(filepath.Join(partsDir, name), filepath.Join(cacheDir, name))
	}
}

func writePart(path string, body []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.part")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// OutputLocation 根据归档模式计算成品目录与无后缀文件名。
func OutputLocation(outDir, layout, quality string, m resolve.Media) (folder, stem string) {
	return outputLocation(outDir, layout, quality, m)
}

func outputLocation(outDir, layout, quality string, m resolve.Media) (folder, stem string) {
	if layout == "flat" {
		slug := safeName(m.Slug)
		if slug == "" {
			slug = "video"
		}
		return filepath.Join(outDir, slug), slug + "_" + quality
	}

	code := safeLayoutName(m.Code)
	if code == "" {
		code = safeLayoutName(m.Slug)
	}
	if code == "" {
		code = "video"
	}
	if layout == "emby_cast" {
		person := ""
		if len(m.Cast) > 0 {
			person = safeLayoutName(m.Cast[0])
		}
		if person == "" {
			person = "未分类"
		}
		outDir = filepath.Join(outDir, person)
	}
	return filepath.Join(outDir, code), code
}

func safeLayoutName(name string) string {
	name = strings.Trim(strings.TrimSpace(name), ".")
	name = safeName(strings.ReplaceAll(name, "..", "_"))
	return strings.TrimRight(strings.ToValidUTF8(name, ""), ". ")
}

var unsafeName = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

func safeName(s string) string {
	s = unsafeName.ReplaceAllString(strings.TrimSpace(s), "_")
	s = strings.Trim(s, ". ")
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

// isThrottleErr 判断分片/密钥拉取错误是否属于源站风控限流或超时类抖动，
// 这类错误应触发 Host 级 AIMD 降并发与共享冷却，而非被多并发瞬间打穿熔断器。
func isThrottleErr(err error) bool {
	if err == nil {
		return false
	}
	code := apperr.CodeOf(err)
	if code == apperr.CodeBlocked || code == transport.CodeTimeout {
		return true
	}
	if transport.IsTimeout(err) {
		return true
	}
	return errChainContains(err, "HTTP 403", "HTTP 429", "HTTP 503")
}
