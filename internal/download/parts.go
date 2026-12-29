package download

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/transport"
)

var partsRuns = struct {
	sync.Mutex
	runs map[string]*partsRun
}{runs: make(map[string]*partsRun)}

type partsRun struct {
	dir  string
	done chan struct{}
}

type partsDirState struct {
	mu       sync.Mutex
	sealed   bool
	sealedAt time.Time
}

var partsAccess = struct {
	mu     sync.Mutex
	states map[string]*partsDirState
}{states: make(map[string]*partsDirState)}

func cleanPartsDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return filepath.Clean(dir)
}

func partsDirStateFor(dir string) *partsDirState {
	key := cleanPartsDir(dir)
	partsAccess.mu.Lock()
	defer partsAccess.mu.Unlock()
	if st, ok := partsAccess.states[key]; ok {
		return st
	}
	if len(partsAccess.states) > 2048 {
		cutoff := time.Now().Add(-10 * time.Minute)
		for k, s := range partsAccess.states {
			if s.mu.TryLock() {
				if s.sealed && !s.sealedAt.IsZero() && s.sealedAt.Before(cutoff) {
					delete(partsAccess.states, k)
				}
				s.mu.Unlock()
			}
		}
	}
	st := &partsDirState{}
	partsAccess.states[key] = st
	return st
}

func unsealPartsDir(partsDir string) {
	if strings.TrimSpace(partsDir) == "" {
		return
	}
	st := partsDirStateFor(partsDir)
	st.mu.Lock()
	st.sealed = false
	st.sealedAt = time.Time{}
	st.mu.Unlock()
}

// SealPartsDir 封存指定 partsDir，阻止并发 WritePartIfActive 在清理后重建该目录。
// 调用时会等待正在进行中的 WritePartIfActive 写完再返回。
func SealPartsDir(partsDir string) {
	if strings.TrimSpace(partsDir) == "" {
		return
	}
	st := partsDirStateFor(partsDir)
	st.mu.Lock()
	st.sealed = true
	st.sealedAt = time.Now()
	st.mu.Unlock()
}

// WritePartIfActive 仅在 partsDir 未封存时原子写入分片，避免与清理并发导致已删目录被重建。
// 若目录已封存则返回 (false, nil)。
func WritePartIfActive(partsDir, segPath string, data []byte) (bool, error) {
	return WritePartInRoot(partsDir, partsDir, segPath, data)
}

func WritePartInRoot(outDir, partsDir, segPath string, data []byte) (bool, error) {
	if outDir == "" || segPath == "" {
		return false, nil
	}
	if partsDir == "" {
		partsDir = filepath.Dir(segPath)
	}
	rel, err := filepath.Rel(outDir, segPath)
	sub, subErr := filepath.Rel(partsDir, segPath)
	if err != nil || subErr != nil || !filepath.IsLocal(rel) || !filepath.IsLocal(sub) || sub == "." {
		return false, os.ErrInvalid
	}
	st := partsDirStateFor(partsDir)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sealed {
		return false, nil
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return false, err
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	dir := filepath.Dir(rel)
	if err := root.MkdirAll(dir, 0755); err != nil {
		return false, err
	}
	tmp := filepath.Join(dir, "."+rand.Text()+".part")
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false, err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(tmp, rel)
	}
	return err == nil, err
}

func acquireParts(ctx context.Context, dir string) (*partsRun, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		partsRuns.Lock()
		previous := partsRuns.runs[dir]
		if previous == nil || previous.done == nil {
			run := &partsRun{dir: dir, done: make(chan struct{})}
			partsRuns.runs[dir] = run
			partsRuns.Unlock()
			return run, nil
		}
		done := previous.done
		partsRuns.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return nil, ctx.Err()
}

func (r *partsRun) release(retain bool) {
	partsRuns.Lock()
	defer partsRuns.Unlock()
	if r.done == nil {
		return
	}
	if !retain {
		delete(partsRuns.runs, r.dir)
	}
	close(r.done)
	r.done = nil
}

func (r *partsRun) cleanup(remove func()) {
	partsRuns.Lock()
	defer partsRuns.Unlock()
	if partsRuns.runs[r.dir] == r {
		remove()
		delete(partsRuns.runs, r.dir)
	}
}

func fetchText(ctx context.Context, client Client, req transport.Request) (string, string, error) {
	if getter, ok := client.(interface {
		GetTextWithURL(context.Context, transport.Request) (string, string, error)
	}); ok {
		return getter.GetTextWithURL(ctx, req)
	}
	body, err := client.Get(ctx, req.URL, req)
	return string(body), req.URL, err
}

func fetchPlaylist(ctx context.Context, client Client, req transport.Request) (hls.Playlist, error) {
	text, finalURL, err := fetchText(ctx, client, req)
	if err != nil {
		return hls.Playlist{}, err
	}
	pl := hls.ParsePlaylist(text, finalURL)
	return pl, pl.Err
}

func playlistDuration(pl hls.Playlist) float64 {
	var total float64
	for _, seg := range pl.Segments {
		total += seg.Duration
	}
	return total
}

func resolveVariantPlaylist(ctx context.Context, client Client, master, referer, quality string, strict bool) (hls.Variant, hls.Playlist, error) {
	req := transport.Request{
		URL:            master,
		Referer:        referer,
		Tries:          4,
		BlockedTries:   3,
		RetryForbidden: true,
		IdleTimeout:    20 * time.Second,
		Timeout:        2 * time.Minute,
	}
	txt, finalURL, err := fetchText(ctx, client, req)
	if err != nil {
		return hls.Variant{}, hls.Playlist{}, fmt.Errorf("获取清晰度失败: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return hls.Variant{}, hls.Playlist{}, err
	}
	want := strings.TrimSpace(quality)
	variants := hls.ParseMaster(txt, finalURL)
	if len(variants) == 0 {
		pl := hls.ParseMediaPlaylist(txt, finalURL)
		if pl.Err != nil {
			return hls.Variant{}, hls.Playlist{}, fmt.Errorf("获取清晰度失败: %w", pl.Err)
		}
		if len(pl.Segments) == 0 {
			return hls.Variant{}, hls.Playlist{}, fmt.Errorf("播放列表没有分片")
		}
		if strict && want != "" && !strings.EqualFold(want, "auto") {
			return hls.Variant{}, hls.Playlist{}, fmt.Errorf("指定的清晰度 %s 不可用", quality)
		}
		v := hls.Variant{
			URL:       finalURL,
			Label:     "auto",
			Segments:  len(pl.Segments),
			ProbeOK:   true,
			Encrypted: pl.FirstKey != nil,
			Duration:  playlistDuration(pl),
		}
		return v, pl, nil
	}
	const maxVariants = 16
	if len(variants) > maxVariants {
		variants = variants[:maxVariants]
	}
	hls.SortVariants(variants)

	var candidates []hls.Variant
	if want == "" || strings.EqualFold(want, "auto") {
		candidates = variants
	} else {
		var matched, rest []hls.Variant
		for _, v := range variants {
			if strings.EqualFold(v.Label, want) || strings.EqualFold(fmt.Sprintf("%dp", v.Height), want) {
				matched = append(matched, v)
			} else {
				rest = append(rest, v)
			}
		}
		if strict {
			if len(matched) == 0 {
				return hls.Variant{}, hls.Playlist{}, fmt.Errorf("指定的清晰度 %s 不可用", quality)
			}
			candidates = matched
		} else {
			candidates = append(matched, rest...)
		}
	}

	var firstErr error
	sawEmpty := false
	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return hls.Variant{}, hls.Playlist{}, err
		}
		vReq := req
		vReq.URL = cand.URL
		pl, err := fetchPlaylist(ctx, client, vReq)
		if err != nil {
			if ctx.Err() != nil {
				return hls.Variant{}, hls.Playlist{}, ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if len(pl.Segments) == 0 {
			sawEmpty = true
			continue
		}
		cand.Segments = len(pl.Segments)
		cand.ProbeOK = true
		cand.Encrypted = pl.FirstKey != nil
		cand.Duration = playlistDuration(pl)
		br := cand.AvgBandwidth
		if br == 0 {
			br = cand.Bandwidth
		}
		if br > 0 && cand.Duration > 0 {
			cand.SizeEst = int64(float64(br) / 8 * cand.Duration)
		}
		return cand, pl, nil
	}
	if err := ctx.Err(); err != nil {
		return hls.Variant{}, hls.Playlist{}, err
	}
	if strict && want != "" && !strings.EqualFold(want, "auto") {
		if firstErr != nil {
			if isPlaylistMissingErr(firstErr) {
				return hls.Variant{}, hls.Playlist{}, fmt.Errorf("指定的清晰度 %s 不可用: %w", quality, firstErr)
			}
			return hls.Variant{}, hls.Playlist{}, fmt.Errorf("获取 %s 播放列表失败: %w", quality, firstErr)
		}
		return hls.Variant{}, hls.Playlist{}, fmt.Errorf("指定的清晰度 %s 不可用", quality)
	}
	if firstErr != nil {
		return hls.Variant{}, hls.Playlist{}, fmt.Errorf("播放列表不可用: %w", firstErr)
	}
	if sawEmpty {
		return hls.Variant{}, hls.Playlist{}, fmt.Errorf("播放列表没有分片")
	}
	return hls.Variant{}, hls.Playlist{}, fmt.Errorf("没有可用的清晰度")
}

// isPlaylistMissingErr 判断子播放列表拉取失败是否明确源于源站无该清晰度（如 HTTP 404/410），
// 而非网络超时、连接中断或风控限流。
func isPlaylistMissingErr(err error) bool {
	if err == nil || apperr.CodeOf(err) != apperr.CodeHTTPStatus {
		return false
	}
	return errChainContains(err, "HTTP 404", "HTTP 410")
}

func errChainContains(err error, subs ...string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, sub := range subs {
		if strings.Contains(msg, sub) {
			return true
		}
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range multi.Unwrap() {
			if errChainContains(child, subs...) {
				return true
			}
		}
		return false
	}
	if single, ok := err.(interface{ Unwrap() error }); ok {
		return errChainContains(single.Unwrap(), subs...)
	}
	return false
}

type tailBuffer struct {
	limit int
	buf   []byte
}

func newTailBuffer(limit int) *tailBuffer {
	if limit <= 0 {
		limit = 8 << 10
	}
	return &tailBuffer{limit: limit}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= b.limit {
		b.buf = append(b.buf[:0], p[n-b.limit:]...)
		return n, nil
	}
	if excess := len(b.buf) + n - b.limit; excess > 0 {
		copy(b.buf, b.buf[excess:])
		b.buf = b.buf[:len(b.buf)-excess]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) String() string {
	return string(b.buf)
}
