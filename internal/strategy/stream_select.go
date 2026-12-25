package strategy

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/scrape"
)

// streamCollector 对候选流执行即时白/黑名单过滤、按有效 stream_key 去重、按 prefer 稳定排序并截断。
type streamCollector struct {
	policy  profile.EffectiveStreamPolicy
	referer string
	seen    map[string]int // stream_key -> index in items
	items   []resolve.Stream
}

func newStreamCollector(policy profile.EffectiveStreamPolicy, referer string) *streamCollector {
	return &streamCollector{
		policy:  policy,
		referer: referer,
		seen:    make(map[string]int, 8),
	}
}

func (c *streamCollector) Len() int { return len(c.items) }

func (c *streamCollector) Add(raw scrape.ExtractedStream) {
	u := strings.TrimSpace(raw.URL)
	if u == "" || (!strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://")) {
		return
	}
	if len(c.policy.IncludeRE) > 0 && !matchesAny(c.policy.IncludeRE, u) {
		return
	}
	if matchesAny(c.policy.ExcludeRE, u) {
		return
	}
	key := resolve.ComputeStreamKey(u, c.policy.IgnoreQueryParams)
	if key == "" {
		return
	}
	if idx, exists := c.seen[key]; exists {
		if c.items[idx].Label == "" && raw.Label != "" {
			c.items[idx].Label = raw.Label
		}
		return
	}
	c.seen[key] = len(c.items)
	c.items = append(c.items, resolve.Stream{
		Key:     key,
		URL:     u,
		Label:   strings.TrimSpace(raw.Label),
		Referer: c.referer,
		Source:  raw.Source,
	})
}

// Finalize 先按 prefer 稳定排序，再截断至 max_candidates，最后分配稳定序号与默认展示名。
func (c *streamCollector) Finalize() []resolve.Stream {
	if len(c.items) == 0 {
		return nil
	}
	out := append([]resolve.Stream(nil), c.items...)
	if len(c.policy.PreferRE) > 0 {
		slices.SortStableFunc(out, func(a, b resolve.Stream) int {
			return preferRank(c.policy.PreferRE, a.URL) - preferRank(c.policy.PreferRE, b.URL)
		})
	}
	if c.policy.MaxCandidates > 0 && len(out) > c.policy.MaxCandidates {
		out = out[:c.policy.MaxCandidates]
	}

	// 自动推导默认展示名（若文件名无歧义则保留，否则回退「流 1」「流 2」）
	derived := make([]string, len(out))
	counts := make(map[string]int, len(out))
	for i, s := range out {
		if s.Label != "" {
			continue
		}
		if name := deriveStreamLabel(s.URL); name != "" {
			derived[i] = name
			counts[name]++
		}
	}
	for i := range out {
		out[i].ID = fmt.Sprintf("s%d", i+1)
		if out[i].Label == "" {
			if name := derived[i]; name != "" && counts[name] == 1 {
				out[i].Label = name
			} else {
				out[i].Label = fmt.Sprintf("流 %d", i+1)
			}
		}
	}
	return out
}

func matchesAny(res []*regexp.Regexp, s string) bool {
	for _, re := range res {
		if re != nil && re.MatchString(s) {
			return true
		}
	}
	return false
}

func preferRank(res []*regexp.Regexp, s string) int {
	for i, re := range res {
		if re != nil && re.MatchString(s) {
			return i
		}
	}
	return len(res)
}

func deriveStreamLabel(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	base := path.Base(strings.TrimSuffix(u.Path, "/"))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	lower := strings.ToLower(base)
	switch lower {
	case "index.m3u8", "master.m3u8", "playlist.m3u8", "video.m3u8":
		dir := path.Base(path.Dir(strings.TrimSuffix(u.Path, "/")))
		if dir != "" && dir != "." && dir != "/" && len(dir) <= 24 {
			return dir
		}
		return ""
	}
	if len(base) > 32 {
		base = base[:32]
	}
	return base
}
