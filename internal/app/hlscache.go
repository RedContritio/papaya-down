package app

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxSingleHLSSegmentCacheBytes int64 = 32 << 20 // 32 MiB 单分片上限

func hlsSegmentCacheKey(rawURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawURL)))
	return hex.EncodeToString(sum[:16]) + ".seg"
}

func (a *App) hlsCacheDir() string {
	cfg := a.configSnapshot()
	return filepath.Join(cfg.CacheDir(a.StateDir()), "hls")
}

func (a *App) hlsCacheMaxBytes() int64 {
	cfg := a.configSnapshot()
	if cfg.Cache.HLSMaxGB <= 0 {
		return 0
	}
	return int64(cfg.Cache.HLSMaxGB) << 30
}

func (a *App) hlsCacheTTL() time.Duration {
	cfg := a.configSnapshot()
	if cfg.Cache.HLSTTLDays <= 0 {
		return 0
	}
	return time.Duration(cfg.Cache.HLSTTLDays) * 24 * time.Hour
}

// ReadHLSCache 从共享 S3-FIFO HLS 缓存读取原始分片字节（供下载器与边下边播复用）。
func (a *App) ReadHLSCache(rawURL string) ([]byte, bool) {
	if a == nil || a.hlsCache == nil || a.hlsCacheMaxBytes() <= 0 {
		return nil, false
	}
	key := hlsSegmentCacheKey(rawURL)
	dir := a.hlsCacheDir()
	if !a.hlsCache.Touch(dir, key, a.hlsCacheTTL()) {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil || len(b) == 0 {
		a.hlsCache.Delete(dir, key)
		return nil, false
	}
	return b, true
}

func (a *App) openHLSCacheFile(rawURL string) (*os.File, int64, bool) {
	if a == nil || a.hlsCache == nil || a.hlsCacheMaxBytes() <= 0 {
		return nil, 0, false
	}
	key := hlsSegmentCacheKey(rawURL)
	dir := a.hlsCacheDir()
	if !a.hlsCache.Touch(dir, key, a.hlsCacheTTL()) {
		return nil, 0, false
	}
	f, err := os.Open(filepath.Join(dir, key))
	if err != nil {
		a.hlsCache.Delete(dir, key)
		return nil, 0, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
		_ = f.Close()
		a.hlsCache.Delete(dir, key)
		return nil, 0, false
	}
	return f, st.Size(), true
}

// hlsCacheWriter 在向播放器流式回传分片的同时零延迟顺手落盘，仅在完整读到 EOF 时原子提交进 S3-FIFO。
type hlsCacheWriter struct {
	src     io.Reader
	closer  io.Closer
	release func()

	app       *App
	dir       string
	key       string
	tmp       *os.File
	tmpPath   string
	written   int64
	eof       bool
	aborted   bool
	closeOnce sync.Once
}

func (a *App) wrapHLSCacheStream(src io.Reader, closer io.Closer, release func(), rawURL string) io.ReadCloser {
	w := &hlsCacheWriter{
		src:     src,
		closer:  closer,
		release: release,
		app:     a,
	}
	if a != nil && a.hlsCache != nil && a.hlsCacheMaxBytes() > 0 {
		dir := a.hlsCacheDir()
		if err := os.MkdirAll(dir, 0o755); err == nil {
			if tmp, err := os.CreateTemp(dir, ".hls-seg-*.tmp"); err == nil {
				w.dir = dir
				w.key = hlsSegmentCacheKey(rawURL)
				w.tmp = tmp
				w.tmpPath = tmp.Name()
			}
		}
	}
	return w
}

func (w *hlsCacheWriter) Read(p []byte) (int, error) {
	n, err := w.src.Read(p)
	if n > 0 && w.tmp != nil && !w.aborted {
		if w.written+int64(n) > maxSingleHLSSegmentCacheBytes {
			w.abortTmp()
		} else if _, werr := w.tmp.Write(p[:n]); werr != nil {
			w.abortTmp()
		} else {
			w.written += int64(n)
		}
	}
	if err == io.EOF {
		w.eof = true
		w.commitTmp()
	} else if err != nil {
		w.abortTmp()
	}
	return n, err
}

func (w *hlsCacheWriter) abortTmp() {
	if w.aborted {
		return
	}
	w.aborted = true
	if w.tmp != nil {
		_ = w.tmp.Close()
		w.tmp = nil
	}
	if w.tmpPath != "" {
		_ = os.Remove(w.tmpPath)
		w.tmpPath = ""
	}
}

func (w *hlsCacheWriter) commitTmp() {
	if w.tmp == nil || w.aborted || !w.eof || w.written <= 0 {
		w.abortTmp()
		return
	}
	tmp := w.tmp
	tmpPath := w.tmpPath
	w.tmp = nil
	w.tmpPath = ""
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if w.app.hlsCacheMaxBytes() <= 0 {
		_ = os.Remove(tmpPath)
		return
	}
	dst := filepath.Join(w.dir, w.key)
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	w.app.hlsCache.Put(w.dir, w.key, w.written, w.app.hlsCacheTTL())
}

func (w *hlsCacheWriter) Close() error {
	var err error
	w.closeOnce.Do(func() {
		if w.eof && !w.aborted {
			w.commitTmp()
		} else {
			w.abortTmp()
		}
		if w.closer != nil {
			err = w.closer.Close()
		}
		if w.release != nil {
			w.release()
		}
	})
	return err
}
