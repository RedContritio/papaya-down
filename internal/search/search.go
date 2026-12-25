// Package search 定义搜索源：关键词 → 多条命中。
//
// 搜索源只负责“这个站点怎么搜、结果怎么解析”，不关心后续下载。
package search

import (
	"context"
	"regexp"
	"strings"
	"time"
)

// Query 是一次搜索请求。
type Query struct {
	Sort      string   `json:"sort,omitempty"`
	Filter    string   `json:"filter,omitempty"`
	Lang      string   `json:"lang,omitempty"`
	Languages []string `json:"-"`
	Kind      string   `json:"kind,omitempty"`
	Text      string   `json:"q"`
	Group     string   `json:"group"` // 空 = 全部启用搜索源
	Page      int      `json:"page"`
}

// Hit 是一条搜索结果。
type Hit struct {
	Provider string   `json:"provider"`
	Group    string   `json:"group"`
	URL      string   `json:"url"`
	Slug     string   `json:"slug"`
	Code     string   `json:"code,omitempty"`
	Title    string   `json:"title"`
	Cover    string   `json:"cover,omitempty"`
	Preview  string   `json:"preview,omitempty"`
	Site     string   `json:"site,omitempty"`
	Lang     string   `json:"lang,omitempty"`
	Cast     string   `json:"cast,omitempty"`
	Duration string   `json:"duration,omitempty"`
	Badge          string   `json:"badge,omitempty"`
	Version        string   `json:"version,omitempty"`
	AlsoOn         []string `json:"also_on,omitempty"`
	MatchedFilters []string `json:"matched_filters,omitempty"`
}

// Provider 是一个搜索源。
type Provider interface {
	ID() string
	Name() string
	Group() string
	Search(ctx context.Context, q Query) ([]Hit, error)
}

type PagedProvider interface {
	Provider
	SearchPage(ctx context.Context, q Query) (PageResult, error)
}

// FilterOption 描述一个站点声明的筛选选项。
type FilterOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Match string `json:"match,omitempty"`
}

type PageResult struct {
	Hits             []Hit
	HasMore          bool
	TotalPages       int
	Lang             string
	ServerFiltered   bool
	AvailableSorts   []string
	AvailableFilters []FilterOption
}

// Section 是一个搜索源的结果段；单站失败只影响自己。
type Section struct {
	Page             int            `json:"page"`
	TotalPages       int            `json:"total_pages,omitempty"`
	Lang             string         `json:"lang,omitempty"`
	ServerFiltered   bool           `json:"server_filtered,omitempty"`
	AvailableSorts   []string       `json:"available_sorts,omitempty"`
	AvailableFilters []FilterOption `json:"available_filters,omitempty"`
	Provider         string   `json:"provider"`
	Group            string   `json:"group"`
	Name             string   `json:"name"`
	ElapsedMS        int64    `json:"elapsed_ms"`
	Results          []Hit    `json:"results"`
	HasMore          bool     `json:"has_more"`
	Error            string   `json:"error,omitempty"`
}

// Registry 按注册顺序并行搜索。
type Registry struct {
	providers []Provider
}

// NewRegistry 创建搜索源注册表。
func NewRegistry(providers []Provider) *Registry {
	return &Registry{providers: providers}
}

// Providers 返回注册的搜索源。
func (r *Registry) Providers() []Provider {
	return append([]Provider(nil), r.providers...)
}

// Search 并行跑所有搜索源；deadline > 0 时作为整体上限。
// 返回的 section 顺序与注册顺序一致，便于前端稳定展示。
func (r *Registry) Search(ctx context.Context, q Query, deadline time.Duration) []Section {
	if len(r.providers) == 0 {
		return nil
	}
	if deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deadline)
		defer cancel()
	}

	q.Page = max(1, q.Page)
	results := make(chan Section, len(r.providers))
	for _, p := range r.providers {
		go func(p Provider) {
			start := time.Now()
			var page PageResult
			var err error
			if paged, ok := p.(PagedProvider); ok {
				page, err = paged.SearchPage(ctx, q)
			} else {
				page.Hits, err = p.Search(ctx, q)
			}
			sec := Section{
				Provider:         p.ID(),
				Group:            p.Group(),
				Name:             p.Name(),
				ElapsedMS:        time.Since(start).Milliseconds(),
				Results:          page.Hits,
				Page:             q.Page,
				HasMore:          page.HasMore && err == nil,
				TotalPages:       page.TotalPages,
				Lang:             page.Lang,
				ServerFiltered:   page.ServerFiltered,
				AvailableSorts:   page.AvailableSorts,
				AvailableFilters: page.AvailableFilters,
			}
			if err != nil {
				sec.Error = err.Error()
				sec.Results = nil
			} else if sec.Results == nil {
				sec.Results = []Hit{}
			} else {
				TagLocalFilters(sec.Results, sec.AvailableFilters)
			}
			results <- sec
		}(p)
	}

	byProvider := make(map[string]Section, len(r.providers))
	for range r.providers {
		sec := <-results
		byProvider[sec.Provider] = sec
	}
	out := make([]Section, 0, len(r.providers))
	for _, p := range r.providers {
		if sec, ok := byProvider[p.ID()]; ok {
			out = append(out, sec)
		}
	}
	return out
}

// TagLocalFilters 使用 Go 原生 RE2 正则为每条搜索结果预打本地筛选标签。
// 匹配字段为 version / slug / title / url，默认忽略大小写，完整支持 RE2 语法（如 (?i)/(?-i)/(?s)/(?m)）。
// 若筛选正则非法，按 fail-closed 跳过，不匹配任何结果。
func TagLocalFilters(hits []Hit, options []FilterOption) {
	if len(hits) == 0 || len(options) == 0 {
		return
	}
	type compiled struct {
		id string
		re *regexp.Regexp
	}
	rules := make([]compiled, 0, len(options))
	for _, opt := range options {
		pattern := strings.TrimSpace(opt.Match)
		if opt.ID == "" || pattern == "" {
			continue
		}
		if _, err := regexp.Compile(pattern); err != nil {
			continue
		}
		re, err := regexp.Compile("(?i:" + pattern + ")")
		if err != nil {
			continue
		}
		rules = append(rules, compiled{id: opt.ID, re: re})
	}
	if len(rules) == 0 {
		return
	}
	for i := range hits {
		h := &hits[i]
		parts := make([]string, 0, 4)
		for _, s := range []string{h.Version, h.Slug, h.Title, h.URL} {
			if s != "" {
				parts = append(parts, s)
			}
		}
		text := strings.Join(parts, " ")
		var matched []string
		for _, rule := range rules {
			if rule.re.MatchString(text) {
				matched = append(matched, rule.id)
			}
		}
		h.MatchedFilters = matched
	}
}
