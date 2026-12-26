package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
)

var batchHostMinGap = 250 * time.Millisecond

const batchHostMaxConsecutiveBlocks = 2

var batchTrackingParams = map[string]struct{}{
	"fbclid":   {},
	"gclid":    {},
	"igshid":   {},
	"mc_cid":   {},
	"mc_eid":   {},
	"ref":      {},
	"spm":      {},
	"spm_id_from": {},
}

func canonicalBatchURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	if u.RawQuery != "" {
		q := u.Query()
		changed := false
		for k := range q {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "utm_") {
				q.Del(k)
				changed = true
				continue
			}
			if _, drop := batchTrackingParams[lk]; drop {
				q.Del(k)
				changed = true
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}

type batchHostLimiter struct {
	enabled  bool
	lastAt   map[string]time.Time
	blocks   map[string]int
	tripped  map[string]bool
}

func newBatchHostLimiter(enabled bool) *batchHostLimiter {
	return &batchHostLimiter{
		enabled: enabled,
		lastAt:  make(map[string]time.Time),
		blocks:  make(map[string]int),
		tripped: make(map[string]bool),
	}
}

func batchHostKey(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func (l *batchHostLimiter) checkTripped(rawURL string) string {
	if !l.enabled {
		return ""
	}
	host := batchHostKey(rawURL)
	if host != "" && l.tripped[host] {
		return "站点限流或触发校验，已跳过同站后续链接"
	}
	return ""
}

func (l *batchHostLimiter) pace(ctx context.Context, rawURL string) error {
	if !l.enabled || batchHostMinGap <= 0 {
		return nil
	}
	host := batchHostKey(rawURL)
	if host == "" {
		return nil
	}
	if prev, ok := l.lastAt[host]; ok {
		wait := batchHostMinGap - time.Since(prev)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	l.lastAt[host] = time.Now()
	return nil
}

func (l *batchHostLimiter) recordOK(rawURL string) {
	if !l.enabled {
		return
	}
	if host := batchHostKey(rawURL); host != "" {
		l.blocks[host] = 0
	}
}

func (l *batchHostLimiter) recordErr(rawURL string, err error) {
	if !l.enabled || err == nil {
		return
	}
	host := batchHostKey(rawURL)
	if host == "" {
		return
	}
	if isRateLimitOrBlockErr(err) {
		l.blocks[host]++
		if l.blocks[host] >= batchHostMaxConsecutiveBlocks {
			l.tripped[host] = true
		}
		return
	}
	l.blocks[host] = 0
}

func isRateLimitOrBlockErr(err error) bool {
	if err == nil {
		return false
	}
	var resErr *resolve.Error
	if errors.As(err, &resErr) {
		for _, att := range resErr.Attempts {
			if isRateLimitOrBlockErr(att.Cause) {
				return true
			}
			msg := strings.ToLower(att.Error)
			if strings.Contains(msg, "429") || strings.Contains(msg, "cloudflare") || strings.Contains(msg, "too many requests") || strings.Contains(msg, "rate limit") {
				return true
			}
		}
	}
	for cur := err; cur != nil; cur = errors.Unwrap(cur) {
		if apperr.CodeOf(cur) == apperr.CodeBlocked {
			return true
		}
		msg := strings.ToLower(cur.Error())
		if strings.Contains(msg, "429") ||
			strings.Contains(msg, "too many requests") ||
			strings.Contains(msg, "cloudflare") ||
			strings.Contains(msg, "rate limit") {
			return true
		}
	}
	return false
}

var genericDirectSlugs = map[string]struct{}{
	"":         {},
	"video":    {},
	"index":    {},
	"playlist": {},
	"master":   {},
	"stream":   {},
	"media":    {},
	"manifest": {},
}

func applyDirectBatchDefaults(media *resolve.Media, rawURL, referer string) {
	if media == nil {
		return
	}
	if referer != "" && media.Provider == "direct" {
		if media.Selected != nil && media.Selected.Referer == "" {
			media.Selected.Referer = referer
		}
		for i := range media.Streams {
			if media.Streams[i].Referer == "" {
				media.Streams[i].Referer = referer
			}
		}
	}
	if media.Provider != "direct" {
		return
	}
	titleLower := strings.ToLower(strings.TrimSpace(media.Title))
	titleStem := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(titleLower, ".m3u8"), ".mp4"), ".ts")
	if _, generic := genericDirectSlugs[titleStem]; !generic {
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := len(parts) - 2; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" {
			continue
		}
		if _, g := genericDirectSlugs[strings.ToLower(seg)]; !g {
			media.Title = seg
			return
		}
	}
	if u.Hostname() != "" {
		media.Title = u.Hostname()
	}
}

func findExistingDiskVideo(outDir, layout, quality string, media resolve.Media) string {
	outDir = strings.TrimSpace(outDir)
	if outDir == "" {
		return ""
	}
	folder, stem := download.OutputLocation(outDir, layout, quality, media)
	if folder == "" {
		return ""
	}
	targetStreamKey := ""
	if s, ok := media.EffectiveStream(); ok {
		targetStreamKey = strings.TrimSpace(s.Key)
	}
	isSelectAll := media.StreamMode == profile.SelectAll
	if stem != "" && !isSelectAll {
		for _, ext := range []string{".mp4", ".ts", ".mkv"} {
			p := filepath.Join(folder, stem+ext)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() > 0 {
				return p
			}
		}
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return ""
	}
	targetURL := favoriteURL(media.URL)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), "metadata.json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(folder, entry.Name()))
		if err != nil {
			continue
		}
		var meta sidecarMetaFile
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		urlMatch := targetURL != "" && favoriteURL(meta.URL) == targetURL
		slugMatch := media.Slug != "" && strings.EqualFold(strings.TrimSpace(meta.Slug), strings.TrimSpace(media.Slug))
		if !urlMatch && !slugMatch {
			continue
		}
		metaStreamKey := strings.TrimSpace(meta.StreamKey)
		if isSelectAll {
			if targetStreamKey == "" || metaStreamKey == "" || metaStreamKey != targetStreamKey {
				continue
			}
		} else if targetStreamKey != "" && metaStreamKey != "" && metaStreamKey != targetStreamKey {
			continue
		}
		if meta.Video != "" {
			vp := filepath.Join(folder, filepath.Base(meta.Video))
			if st, err := os.Stat(vp); err == nil && !st.IsDir() && st.Size() > 0 {
				return vp
			}
		}
	}
	return ""
}
