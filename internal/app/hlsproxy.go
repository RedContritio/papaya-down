package app

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/transport"
)

var hlsURIAttrRe = regexp.MustCompile(`URI="([^"]+)"`)

// HLSStream 是一段正在代理回传的上游或本地缓存 HLS 分片或密钥流。
type HLSStream struct {
	File          *os.File
	ModTime       time.Time
	Upstream      *http.Response
	Reader        io.Reader
	Closer        io.Closer
	ContentType   string
	ContentLength int64
}

func (s *HLSStream) Close() error {
	if s == nil {
		return nil
	}
	if s.Closer != nil {
		return s.Closer.Close()
	}
	if s.File != nil {
		return s.File.Close()
	}
	if s.Upstream == nil {
		return nil
	}
	return s.Upstream.Body.Close()
}

func sanitizeReferer(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

func hlsProxyRef(endpoint, target, referer string) string {
	q := url.Values{}
	q.Set("url", target)
	if referer != "" {
		q.Set("referer", referer)
	}
	return endpoint + "?" + q.Encode()
}

// ProxyHLSPlaylist 拉取上游 m3u8 并将子播放列表/分片/密钥 URI 重写为本机相对代理路径。
func (a *App) ProxyHLSPlaylist(ctx context.Context, rawURL, referer string) ([]byte, error) {
	rawURL = strings.TrimSpace(rawURL)
	ctx, err := mediaTarget(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if a.opts.Client == nil {
		return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	release := a.playback.Enter()
	defer release()
	ref := sanitizeReferer(referer)
	body, finalURL, err := a.opts.Client.GetTextWithURL(ctx, transport.Request{
		URL: rawURL, Referer: ref, Tries: 3, IdleTimeout: 15 * time.Second, Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, mediaFetchError("获取播放列表失败", err)
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body), "\ufeff"))
	if !strings.HasPrefix(trimmed, "#EXTM3U") {
		return nil, apperr.New(apperr.CodeNetwork, "源站未返回有效播放列表")
	}
	if finalURL == "" {
		finalURL = rawURL
	}
	return []byte(rewriteHLSPlaylist(body, finalURL, ref)), nil
}

func rewriteHLSPlaylist(body, baseURL, referer string) string {
	isMaster := strings.Contains(body, "#EXT-X-STREAM-INF")
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			out = append(out, "")
		case strings.HasPrefix(trimmed, "#EXT-X-MEDIA:"):
			out = append(out, hlsURIAttrRe.ReplaceAllStringFunc(line, func(m string) string {
				sub := hlsURIAttrRe.FindStringSubmatch(m)
				if len(sub) < 2 {
					return m
				}
				return `URI="` + hlsProxyRef("playlist", hls.Resolve(baseURL, sub[1]), referer) + `"`
			}))
		case strings.HasPrefix(trimmed, "#EXT-X-KEY:") || strings.HasPrefix(trimmed, "#EXT-X-MAP:"):
			out = append(out, hlsURIAttrRe.ReplaceAllStringFunc(line, func(m string) string {
				sub := hlsURIAttrRe.FindStringSubmatch(m)
				if len(sub) < 2 {
					return m
				}
				return `URI="` + hlsProxyRef("segment", hls.Resolve(baseURL, sub[1]), referer) + `"`
			}))
		case strings.HasPrefix(trimmed, "#"):
			out = append(out, line)
		default:
			resolved := hls.Resolve(baseURL, trimmed)
			endpoint := "segment"
			if isMaster || strings.Contains(strings.ToLower(strings.SplitN(trimmed, "?", 2)[0]), ".m3u8") {
				endpoint = "playlist"
			}
			out = append(out, hlsProxyRef(endpoint, resolved, referer))
		}
	}
	return strings.Join(out, "\n")
}

// OpenHLSSegment 优先从共享 S3-FIFO HLS 缓存读取分片；未命中时以播放最高优先级代理上游并流式回填缓存。
func (a *App) OpenHLSSegment(ctx context.Context, rawURL, referer, rangeHeader string) (*HLSStream, error) {
	rawURL = strings.TrimSpace(rawURL)
	ctx, err := mediaTarget(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	if f, size, modTime, ok := a.openHLSCacheFile(rawURL); ok {
		var head [16]byte
		n, readErr := f.ReadAt(head[:min(16, int(size))], 0)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			_ = f.Close()
			return nil, apperr.Wrap(apperr.CodeIO, "读取缓存分片失败", readErr)
		}
		ctype := sniffHLSSegmentType(head[:n], "")
		return &HLSStream{
			File:          f,
			ModTime:       modTime,
			Reader:        f,
			Closer:        f,
			ContentType:   ctype,
			ContentLength: size,
		}, nil
	}
	if a.opts.Client == nil {
		return nil, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	release := a.playback.Enter()
	headers := map[string]string{"Accept-Encoding": "identity"}
	if rangeHeader != "" {
		headers["Range"] = rangeHeader
	}
	resp, err := a.opts.Client.DoStream(ctx, transport.Request{
		URL: rawURL, Referer: sanitizeReferer(referer), Headers: headers, Tries: 2, Timeout: 60 * time.Second,
	})
	if err != nil {
		release()
		return nil, mediaFetchError("读取分片失败", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		release()
		return nil, apperr.New(apperr.CodeNetwork, "分片源站返回异常")
	}
	var body io.ReadCloser
	if rangeHeader == "" && resp.StatusCode == http.StatusOK {
		body = a.wrapHLSCacheStream(resp.Body, resp.Body, release, rawURL)
	} else {
		body = &releaseReadCloser{ReadCloser: resp.Body, release: release}
	}
	reader := bufio.NewReader(body)
	peekSize := 16
	if resp.ContentLength >= 0 && int64(peekSize) > resp.ContentLength {
		peekSize = int(resp.ContentLength)
	}
	var head []byte
	if peekSize > 0 {
		var peekErr error
		head, peekErr = reader.Peek(peekSize)
		if peekErr != nil && !errors.Is(peekErr, io.EOF) {
			_ = body.Close()
			return nil, mediaFetchError("读取分片失败", peekErr)
		}
	}
	ctype := sniffHLSSegmentType(head, resp.Header.Get("Content-Type"))
	return &HLSStream{Upstream: resp, Reader: reader, Closer: body, ContentType: ctype, ContentLength: resp.ContentLength}, nil
}

type releaseReadCloser struct {
	io.ReadCloser
	release func()
	once    bool
}

func (r *releaseReadCloser) Close() error {
	err := r.ReadCloser.Close()
	if !r.once {
		r.once = true
		if r.release != nil {
			r.release()
		}
	}
	return err
}

func sniffHLSSegmentType(head []byte, fallback string) string {
	if len(head) >= 1 && head[0] == 0x47 {
		return "video/mp2t"
	}
	if len(head) >= 8 {
		box := string(head[4:8])
		if box == "ftyp" || box == "moof" || box == "styp" {
			return "video/mp4"
		}
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(fallback, ";")[0]))
	switch mediaType {
	case "video/mp2t", "video/mp4", "audio/mp4", "audio/aac", "audio/mpeg", "application/octet-stream":
		return mediaType
	}
	return "application/octet-stream"
}
