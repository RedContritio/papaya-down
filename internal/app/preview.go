package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/transport"
)

const (
	maxPreviewCacheBytes = 64 << 20
	maxPreviewSpoolBytes = 256 << 20
)

type Preview struct {
	File         *os.File
	ModTime      time.Time
	ContentType  string
	Upstream     *http.Response
	Status       int
	ContentRange string

	tempPath  string
	reader    io.Reader
	cachePath string
	cacheMu   *sync.Mutex
	cache     *diskCache
	cacheTTL  time.Duration
}

func (a *App) OpenPreview(ctx context.Context, rawURL, slug, pageURL, rangeHeader, ifRange string) (*Preview, error) {
	rawURL = strings.TrimSpace(rawURL)
	ctx, err := mediaTarget(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	safe := safeFile(strings.TrimSpace(slug))
	if safe == "" {
		safe = "preview"
	}
	cfg := a.configSnapshot()
	path := filepath.Join(cfg.CacheDir(a.StateDir()), "preview", urlCacheKey(rawURL)+"-"+safe+".mp4")
	ttl := a.previewCacheTTL()
	if p := a.cachedPreview(path, ttl); p != nil {
		return p, nil
	}
	if a.opts.Client == nil {
		return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	headers := map[string]string{"Accept-Encoding": "identity"}
	if rangeHeader != "" {
		headers["Range"] = rangeHeader
	}
	if ifRange != "" {
		headers["If-Range"] = ifRange
	}
	var ref string
	if page, err := url.Parse(strings.TrimSpace(pageURL)); err == nil && page.Hostname() != "" &&
		page.User == nil && (page.Scheme == "http" || page.Scheme == "https") {
		ref = (&url.URL{Scheme: page.Scheme, Host: page.Host, Path: "/"}).String()
	}
	req := transport.Request{URL: rawURL, Referer: ref, Headers: headers, Timeout: 180 * time.Second}
	p, retry, err := a.openPreviewAttempt(ctx, req, path, ttl)
	if !retry {
		return p, err
	}
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, apperr.Wrap(apperr.CodeCanceled, "请求已取消", ctx.Err())
	case <-timer.C:
	}
	p, _, err = a.openPreviewAttempt(ctx, req, path, ttl)
	return p, err
}

func (a *App) openPreviewAttempt(ctx context.Context, req transport.Request, path string, ttl time.Duration) (*Preview, bool, error) {
	resp, err := a.opts.Client.DoStream(ctx, req)
	if err != nil {
		code := apperr.CodeOf(err)
		return nil, code == apperr.CodeNetwork || code == transport.CodeTimeout, mediaFetchError("抓取试看片失败", err)
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		p := &Preview{Status: resp.StatusCode}
		if value := resp.Header.Get("Content-Range"); value != "" {
			if length, ok := strings.CutPrefix(value, "bytes */"); ok {
				if _, err := strconv.ParseUint(length, 10, 64); err == nil {
					p.ContentRange = value
				}
			}
		}
		return p, false, nil
	}
	p := &Preview{Upstream: resp, reader: resp.Body}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		p.Close()
		status := resp.StatusCode
		return nil, status == http.StatusTooManyRequests || status >= 500 && status < 600, invalidPreview()
	}

	rawCT := resp.Header.Get("Content-Type")
	ctype, _, parseErr := mime.ParseMediaType(rawCT)
	if parseErr != nil {
		mediaType, _, _ := strings.Cut(rawCT, ";")
		ctype = strings.ToLower(strings.TrimSpace(mediaType))
	}
	allowedCT, declaredVideo := allowedPreviewVideoMIME(ctype)
	isOctetStream := ctype == "application/octet-stream"
	if !declaredVideo && !isOctetStream {
		p.Close()
		return nil, false, invalidPreview()
	}

	contentRange := resp.Header.Get("Content-Range")
	end, startsAtZero := strings.CutPrefix(contentRange, "bytes 0-")
	if resp.StatusCode == http.StatusPartialContent && !startsAtZero {
		if !declaredVideo {
			p.Close()
			return nil, false, invalidPreview()
		}
		p.ContentType = allowedCT
		return p, false, nil
	}

	reader := bufio.NewReader(resp.Body)
	p.reader = reader
	size := int64(16)
	if resp.ContentLength >= 0 {
		size = min(size, resp.ContentLength)
	}
	if resp.StatusCode == http.StatusPartialContent {
		last, _, _ := strings.Cut(end, "/")
		if n, err := strconv.ParseUint(last, 10, 64); err == nil && n < uint64(size) {
			size = int64(n) + 1
		}
	}
	head, err := reader.Peek(int(size))
	if err != nil && err != io.EOF {
		p.Close()
		return nil, true, mediaFetchError("读取试看片失败", err)
	}
	if len(head) == 0 || bytes.HasPrefix(bytes.TrimSpace(head), []byte("<")) {
		p.Close()
		return nil, false, invalidPreview()
	}

	container := videoContainer(head)
	if container == "" {
		if resp.StatusCode == http.StatusOK || len(head) >= 12 {
			p.Close()
			return nil, false, invalidPreview()
		}
		prefixCT := videoContainerPrefix(head)
		if prefixCT == "" {
			p.Close()
			return nil, false, invalidPreview()
		}
		if declaredVideo {
			p.ContentType = allowedCT
		} else {
			p.ContentType = prefixCT
		}
		return p, false, nil
	}

	if declaredVideo {
		p.ContentType = allowedCT
	} else {
		p.ContentType = container
	}
	if resp.StatusCode == http.StatusOK && req.Headers["Range"] != "" && req.Headers["If-Range"] == "" {
		return a.spoolPreview(ctx, p, path, p.ContentType, ttl)
	}
	if resp.StatusCode == http.StatusOK && contentRange == "" &&
		resp.ContentLength <= maxPreviewCacheBytes {
		p.cachePath = path
		p.cacheMu = &a.previewCacheMu
		p.cache = a.previewCache
		p.cacheTTL = ttl
	}
	return p, false, nil
}

func (a *App) spoolPreview(ctx context.Context, p *Preview, path, contentType string, ttl time.Duration) (*Preview, bool, error) {
	defer p.Close()
	size := p.Upstream.ContentLength
	if size > maxPreviewSpoolBytes {
		return nil, false, invalidPreview()
	}
	var f *os.File
	if size <= maxPreviewCacheBytes && os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		f, _ = os.CreateTemp(filepath.Dir(path), ".preview-*.tmp")
	}
	if f == nil {
		var err error
		f, err = os.CreateTemp("", "papaya-down-preview-*.tmp")
		if err != nil {
			return nil, false, apperr.Wrap(apperr.CodeInternal, "创建试看片临时文件失败", err)
		}
	}

	spooled := &Preview{File: f, ContentType: contentType, tempPath: f.Name()}
	n, err := io.Copy(f, io.LimitReader(p.reader, maxPreviewSpoolBytes+1))
	if ctx.Err() != nil {
		spooled.Close()
		return nil, false, apperr.Wrap(apperr.CodeCanceled, "请求已取消", ctx.Err())
	}
	if err != nil {
		spooled.Close()
		var fileErr *os.PathError
		if errors.As(err, &fileErr) {
			return nil, false, apperr.Wrap(apperr.CodeInternal, "写入试看片临时文件失败", err)
		}
		return nil, true, mediaFetchError("读取试看片失败", err)
	}
	if n > maxPreviewSpoolBytes || size >= 0 && size != n {
		spooled.Close()
		return nil, false, invalidPreview()
	}
	if n <= maxPreviewCacheBytes && filepath.Dir(f.Name()) == filepath.Dir(path) {
		a.previewCacheMu.Lock()
		if ctx.Err() == nil && os.Rename(f.Name(), path) == nil {
			spooled.tempPath = ""
			if st, err := f.Stat(); err == nil {
				spooled.ModTime = st.ModTime()
			}
			a.previewCache.Put(filepath.Dir(path), filepath.Base(path), n, ttl)
		}
		a.previewCacheMu.Unlock()
	}
	return spooled, false, nil
}

func invalidPreview() error {
	return apperr.New(apperr.CodeNetwork, "试看片来源未返回有效视频")
}

func allowedPreviewVideoMIME(mediaType string) (string, bool) {
	switch mediaType {
	case "video/mp4", "video/webm", "video/mp2t", "video/quicktime", "video/x-matroska":
		return mediaType, true
	default:
		return "", false
	}
}

func videoContainer(head []byte) string {
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		return "video/mp4"
	}
	if len(head) >= 4 && bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return "video/webm"
	}
	if isMPEGTS(head) {
		return "video/mp2t"
	}
	return ""
}

func videoContainerPrefix(head []byte) string {
	if len(head) == 0 {
		return ""
	}
	ebml := []byte{0x1a, 0x45, 0xdf, 0xa3}
	if len(head) <= len(ebml) && bytes.HasPrefix(ebml, head) {
		return "video/webm"
	}
	if head[0] == 0x00 {
		if len(head) <= 4 || bytes.HasPrefix([]byte("ftyp"), head[4:min(len(head), 8)]) {
			return "video/mp4"
		}
	}
	if head[0] == 0x47 {
		if len(head) == 1 || (head[1]&0x80 == 0 && !bytes.HasPrefix(head, []byte("GIF8"))) {
			if len(head) < 4 || isMPEGTS(head) {
				return "video/mp2t"
			}
		}
	}
	return ""
}

func isMPEGTS(head []byte) bool {
	if len(head) >= 189 {
		return head[0] == 0x47 && head[188] == 0x47
	}
	if len(head) < 4 || head[0] != 0x47 || head[1]&0x80 != 0 {
		return false
	}
	if bytes.HasPrefix(head, []byte("GIF8")) {
		return false
	}
	for _, b := range head[:4] {
		if b < 0x20 || b >= 0x7f {
			return true
		}
	}
	return false
}

func (a *App) cachedPreview(path string, ttl time.Duration) *Preview {
	a.previewCacheMu.Lock()
	defer a.previewCacheMu.Unlock()
	dir, key := filepath.Dir(path), filepath.Base(path)
	if a.previewCache != nil && !a.previewCache.Touch(dir, key, ttl) {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	st, err := f.Stat()
	if err == nil && st.Mode().IsRegular() {
		var head [16]byte
		n, readErr := f.ReadAt(head[:], 0)
		if ctype := videoContainer(head[:n]); ctype != "" && (readErr == nil || readErr == io.EOF) {
			return &Preview{File: f, ModTime: st.ModTime(), ContentType: ctype}
		}
		_ = f.Close()
		if a.previewCache != nil {
			a.previewCache.Delete(dir, key)
		} else {
			_ = os.Remove(path)
		}
		return nil
	}
	_ = f.Close()
	return nil
}

func (p *Preview) Close() {
	if p.File != nil {
		_ = p.File.Close()
		if p.tempPath != "" {
			_ = os.Remove(p.tempPath)
		}
	} else if p.Upstream != nil {
		_ = p.Upstream.Body.Close()
	}
}

func (p *Preview) Stream(ctx context.Context, dst io.Writer) {
	if p.cachePath == "" || os.MkdirAll(filepath.Dir(p.cachePath), 0o755) != nil {
		_, _ = io.Copy(dst, p.reader)
		return
	}
	f, err := os.CreateTemp(filepath.Dir(p.cachePath), ".preview-*.tmp")
	if err != nil {
		_, _ = io.Copy(dst, p.reader)
		return
	}
	defer os.Remove(f.Name())
	cache := &previewCacheWriter{file: f, remaining: maxPreviewCacheBytes}
	n, err := io.Copy(io.MultiWriter(dst, cache), p.reader)
	closeErr := f.Close()
	if err == nil && closeErr == nil && !cache.failed && ctx.Err() == nil &&
		(p.Upstream.ContentLength < 0 || n == p.Upstream.ContentLength) {
		p.cacheMu.Lock()
		defer p.cacheMu.Unlock()
		if ctx.Err() == nil && os.Rename(f.Name(), p.cachePath) == nil {
			if p.cache != nil {
				p.cache.Put(filepath.Dir(p.cachePath), filepath.Base(p.cachePath), n, p.cacheTTL)
			} else {
				pruneCacheDir(filepath.Dir(p.cachePath), maxPreviewCacheTotalBytes)
			}
		}
	}
}

type previewCacheWriter struct {
	file      *os.File
	remaining int
	failed    bool
}

func (w *previewCacheWriter) Write(p []byte) (int, error) {
	if !w.failed {
		if len(p) > w.remaining {
			w.failed = true
		} else {
			n, err := w.file.Write(p)
			w.remaining -= n
			w.failed = err != nil || n != len(p)
		}
	}
	return len(p), nil
}
