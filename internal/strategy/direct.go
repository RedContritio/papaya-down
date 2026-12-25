package strategy

import (
	"context"
	"crypto/sha1"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

// directResolver 处理 .m3u8 直链。
type directResolver struct{}

func (directResolver) ID() string   { return "direct" }
func (directResolver) Name() string { return "直链" }

func (directResolver) Score(rawURL string) int {
	if isM3U8(rawURL) {
		return 100
	}
	return 0
}

func (directResolver) Resolve(ctx context.Context, in resolve.Input) (resolve.Media, error) {
	if !isM3U8(in.URL) {
		return resolve.Media{}, resolve.ErrNotMine
	}
	canonical := strings.TrimSpace(in.URL)
	base := lastSegment(canonical)
	if u, err := url.Parse(canonical); err == nil {
		u.Host = strings.ToLower(u.Host)
		u.Fragment, u.RawFragment = "", ""
		canonical = u.String()
		base = path.Base(u.EscapedPath())
	}
	title, err := url.PathUnescape(base)
	if err != nil {
		title = base
	}
	if len(base) > 111 {
		base = base[:111]
	}
	hash := sha1.Sum([]byte(canonical))
	return resolve.Media{
		Provider:   "direct",
		Kind:       "single",
		URL:        in.URL,
		Slug:       fmt.Sprintf("%s-%x", base, hash[:4]),
		Title:      title,
		StreamMode: "first",
		Streams: []resolve.Stream{{
			ID:     "s1",
			Key:    resolve.ComputeStreamKey(in.URL, nil),
			URL:    in.URL,
			Label:  title,
			Source: "direct",
		}},
	}, nil
}

func isM3U8(raw string) bool {
	s := strings.ToLower(raw)
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	return strings.HasSuffix(s, ".m3u8")
}

func lastSegment(raw string) string {
	parts := urltool.PathParts(raw)
	if len(parts) == 0 {
		return "video"
	}
	return parts[len(parts)-1]
}
