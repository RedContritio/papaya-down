// Package resolve 定义解析器：一个页面/直链 → 一条可下载的 Media。
//
// 解析器不维护 host 白名单：先按 URL 特征打分，再拉页面用页面特征确认归属。
package resolve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// ErrNotMine 表示“这个页面不是我的”，注册表会静默尝试下一个解析器。
var ErrNotMine = errors.New("not my page")

// ErrTerminal 表示站点已认领该页面但无法产出有效流，注册表必须立即终止，禁止穿透到通用嗅探器。
var ErrTerminal = errors.New("terminal resolve error")

// ErrFilteredEmpty 表示页面提取到了候选流但全部被站点 include/exclude 过滤掉，镜像层也不应重试。
var ErrFilteredEmpty = fmt.Errorf("all streams filtered: %w", ErrTerminal)

// IsTerminal 判断错误是否为终止型解析错误。
func IsTerminal(err error) bool {
	return errors.Is(err, ErrTerminal)
}

// IsFilteredEmpty 判断错误是否为站点规则过滤归零错误。
func IsFilteredEmpty(err error) bool {
	return errors.Is(err, ErrFilteredEmpty)
}

// MaxAttempts 是一次解析最多尝试的解析器数量。
const MaxAttempts = 3

// Stream 是一条标准化的媒体流候选或已选流。
type Stream struct {
	ID      string `json:"id"`                // 快照内序号 "s1", "s2" ...
	Key     string `json:"key"`               // 纯函数稳定去重键（独立于同页其他候选）
	URL     string `json:"url"`               // 规范化流地址（http/https）
	Label   string `json:"label,omitempty"`   // 展示名
	Referer string `json:"referer,omitempty"` // 有效 Referer（空则继承 Media.Referer）
	Source  string `json:"source,omitempty"`  // packer | html | scripts | template | maccms | direct
}

// ComputeStreamKey 对单条流 URL 独立计算稳定去重键（纯函数）。
// 默认保留完整 query 与同名多值顺序；仅剔除显式声明的 ignoreQueryParams；query 解析失败时保留原始 query。
func ComputeStreamKey(rawURL string, ignoreQueryParams []string) string {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return ""
	}
	canonical := raw
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		scheme := strings.ToLower(u.Scheme)
		host := strings.ToLower(u.Hostname())
		port := u.Port()
		if port != "" && !((scheme == "http" && port == "80") || (scheme == "https" && port == "443")) {
			host = net.JoinHostPort(host, port)
		}
		path := u.EscapedPath()
		if path == "" {
			path = "/"
		}
		query := normalizeQueryPreservingOrder(u.RawQuery, ignoreQueryParams)
		canonical = scheme + "://" + host + path
		if query != "" {
			canonical += "?" + query
		}
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:8])
}

func normalizeQueryPreservingOrder(rawQuery string, ignore []string) string {
	if rawQuery == "" {
		return ""
	}
	ignoreSet := make(map[string]bool, len(ignore))
	for _, name := range ignore {
		if name = strings.TrimSpace(name); name != "" {
			ignoreSet[name] = true
		}
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		if ignoreSet[k] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		ek := url.QueryEscape(k)
		// 保留同名参数多值的原始顺序（不排序 vals[k]）
		for _, v := range vals[k] {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(ek)
			b.WriteByte('=')
			b.WriteString(url.QueryEscape(v))
		}
	}
	return b.String()
}

// Episode 是剧集条目。
type Episode struct {
	Index int    `json:"index"`
	Num   string `json:"num"`
	Name  string `json:"name"`
	URL   string `json:"url"`
}

// Media 是解析结果；核心流与归属字段为一等结构。
type Media struct {
	Provider    string         `json:"provider"`
	Kind        string         `json:"kind"` // single | series
	URL         string         `json:"url"`
	Slug        string         `json:"slug"`
	Title       string         `json:"title"`
	Code        string         `json:"code,omitempty"`
	Cover       string         `json:"cover,omitempty"`
	Thumb       string         `json:"thumb,omitempty"`
	Preview     string         `json:"preview,omitempty"`
	Site        string         `json:"site,omitempty"`
	ReleaseDate string         `json:"release_date,omitempty"`
	Cast        []string       `json:"cast,omitempty"`
	Genres      []string       `json:"genres,omitempty"`
	Studio      string         `json:"studio,omitempty"`
	Director    string         `json:"director,omitempty"`
	Referer     string         `json:"referer,omitempty"`
	AssetID     string         `json:"asset_id,omitempty"`
	StreamMode  string         `json:"stream_mode,omitempty"` // first | all
	Streams     []Stream       `json:"streams,omitempty"`
	Selected    *Stream        `json:"selected,omitempty"`
	Episodes    []Episode      `json:"episodes,omitempty"`
	Meta        map[string]any `json:"meta,omitempty"`
}

// EffectiveStream 返回任务/播放应使用的实际流（Selected > Streams[0] > 历史 Meta["sources"]["master"]）。
func (m Media) EffectiveStream() (Stream, bool) {
	if m.Selected != nil && strings.TrimSpace(m.Selected.URL) != "" {
		s := *m.Selected
		if s.Key == "" {
			s.Key = ComputeStreamKey(s.URL, nil)
		}
		if s.Referer == "" {
			s.Referer = m.EffectiveReferer()
		}
		return s, true
	}
	if len(m.Streams) > 0 && strings.TrimSpace(m.Streams[0].URL) != "" {
		s := m.Streams[0]
		if s.Key == "" {
			s.Key = ComputeStreamKey(s.URL, nil)
		}
		if s.Referer == "" {
			s.Referer = m.EffectiveReferer()
		}
		return s, true
	}
	if legacy := legacySourceMaster(m.Meta); legacy != "" {
		return Stream{
			ID:      "s1",
			Key:     ComputeStreamKey(legacy, nil),
			URL:     legacy,
			Referer: m.EffectiveReferer(),
		}, true
	}
	return Stream{}, false
}

// EffectiveReferer 返回媒体级有效 Referer。
func (m Media) EffectiveReferer() string {
	if m.Selected != nil && strings.TrimSpace(m.Selected.Referer) != "" {
		return strings.TrimSpace(m.Selected.Referer)
	}
	if strings.TrimSpace(m.Referer) != "" {
		return strings.TrimSpace(m.Referer)
	}
	if m.Meta != nil {
		if r, ok := m.Meta["referer"].(string); ok && strings.TrimSpace(r) != "" {
			return strings.TrimSpace(r)
		}
	}
	return ""
}

// StreamReferer 返回指定流的有效 Referer。
func (m Media) StreamReferer(s Stream) string {
	if strings.TrimSpace(s.Referer) != "" {
		return strings.TrimSpace(s.Referer)
	}
	return m.EffectiveReferer()
}

// EffectiveAssetID 返回提取到的资源 ID（兼容历史 Meta["stream_id"]）。
func (m Media) EffectiveAssetID() string {
	if strings.TrimSpace(m.AssetID) != "" {
		return strings.TrimSpace(m.AssetID)
	}
	if m.Meta != nil {
		if id, ok := m.Meta["stream_id"].(string); ok {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

func legacySourceMaster(meta map[string]any) string {
	if meta == nil {
		return ""
	}
	switch src := meta["sources"].(type) {
	case map[string]any:
		if v, ok := src["master"].(string); ok {
			return strings.TrimSpace(v)
		}
	case map[string]string:
		return strings.TrimSpace(src["master"])
	}
	return ""
}

// Page 是一次页面抓取的结果。
type Page struct {
	URL       string `json:"url"`
	FinalURL  string `json:"final_url"`
	Body      []byte `json:"-"`
	MediaType string `json:"media_type,omitempty"`
}

// Fetcher 由调用方提供（负责 Referer、重试、压缩等）。
type Fetcher func(ctx context.Context, url string) (Page, error)

// Input 是一次解析尝试的输入。
type Input struct {
	URL   string
	Hint  string // 搜索命中带来的 provider id；仅用于排序
	Fetch func(ctx context.Context, url string) (Page, error)
}

// Resolver 是一个解析器。
type Resolver interface {
	ID() string
	Name() string
	// Score 只看 URL；0 表示没有 URL 证据（仍可作为最后兜底）。
	Score(rawURL string) int
	Resolve(ctx context.Context, in Input) (Media, error)
}

// Attempt 记录一次失败的尝试。
type Attempt struct {
	Resolver string `json:"resolver"`
	Error    string `json:"error"`
	Cause    error  `json:"-"`
}

// Error 是所有解析器都失败时的汇总错误。
type Error struct {
	URL      string    `json:"url"`
	Attempts []Attempt `json:"attempts"`
}

func (e *Error) Error() string {
	parts := make([]string, 0, len(e.Attempts))
	for _, a := range e.Attempts {
		parts = append(parts, a.Resolver+": "+a.Error)
	}
	return "没有解析器能处理该链接: " + strings.Join(parts, "; ")
}

// Registry 是解析器注册表。
type Registry struct {
	resolvers []Resolver
}

// NewRegistry 按优先级顺序创建注册表。
func NewRegistry(resolvers []Resolver) *Registry {
	return &Registry{resolvers: resolvers}
}

// Resolvers 返回注册的解析器。
func (r *Registry) Resolvers() []Resolver {
	return append([]Resolver(nil), r.resolvers...)
}

// Resolve 依次尝试解析器。
//
// 排序：同名 hint 最优先；再按 URL 特征分降序；最后按注册顺序。
// 遇到 ErrTerminal 立即终止（禁止穿透到后续解析器/通用嗅探）；
// 最多尝试 MaxAttempts 个；同名 hint 失败（非终止）后照样落到其他解析器。
func (r *Registry) Resolve(ctx context.Context, rawURL, hint string, fetch Fetcher) (Media, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return Media{}, errors.New("链接为空")
	}
	type candidate struct {
		res   Resolver
		score int
		order int
	}
	items := make([]candidate, 0, len(r.resolvers))
	for i, res := range r.resolvers {
		items = append(items, candidate{res: res, score: res.Score(rawURL), order: i})
	}
	sort.SliceStable(items, func(i, j int) bool {
		hi := items[i].res.ID() == hint
		hj := items[j].res.ID() == hint
		if hi != hj {
			return hi
		}
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].order < items[j].order
	})

	cached := newPageCache(fetch)
	attempts := make([]Attempt, 0, MaxAttempts)
	for _, item := range items {
		if len(attempts) >= MaxAttempts {
			break
		}
		if err := ctx.Err(); err != nil {
			return Media{}, err
		}
		media, err := item.res.Resolve(ctx, Input{URL: rawURL, Hint: hint, Fetch: cached.get})
		if err == nil {
			if media.URL == "" {
				media.URL = rawURL
			}
			if media.Provider == "" {
				media.Provider = item.res.ID()
			}
			if media.Meta == nil {
				media.Meta = map[string]any{}
			}
			return media, nil
		}
		if errors.Is(err, ErrNotMine) {
			continue
		}
		if errors.Is(err, ErrTerminal) {
			return Media{}, err
		}
		attempts = append(attempts, Attempt{Resolver: item.res.ID(), Error: err.Error(), Cause: err})
	}
	return Media{}, &Error{URL: rawURL, Attempts: attempts}
}

// pageCache 保证同一 URL 在一次解析里只抓一次。
type pageCache struct {
	fetch Fetcher
	mu    sync.Mutex
	pages map[string]*pageEntry
}

type pageEntry struct {
	once sync.Once
	page Page
	err  error
}

func newPageCache(fetch Fetcher) *pageCache {
	return &pageCache{fetch: fetch, pages: map[string]*pageEntry{}}
}

func (c *pageCache) get(ctx context.Context, url string) (Page, error) {
	c.mu.Lock()
	e, ok := c.pages[url]
	if !ok {
		e = &pageEntry{}
		c.pages[url] = e
	}
	c.mu.Unlock()
	e.once.Do(func() {
		if c.fetch == nil {
			e.err = fmt.Errorf("没有提供页面抓取器")
			return
		}
		e.page, e.err = c.fetch(ctx, url)
	})
	return e.page, e.err
}
