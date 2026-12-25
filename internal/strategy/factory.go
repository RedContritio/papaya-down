// Package strategy 实现站点无关的搜索/解析策略。
//
// 站点包只提供配置；这里的代码不含任何具体站点名。
package strategy

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/search"
	"github.com/redcontritio/papaya-down/internal/transport"
)

// Fetcher 是策略层需要的最小传输能力。
type Fetcher interface {
	Get(ctx context.Context, rawurl string, req transport.Request) ([]byte, error)
}

// Builder 根据站点包构造搜索源/解析器。
type Builder struct {
	Fetch         Fetcher
	Cat           *profile.Catalog
	GlobalStreams profile.StreamPolicy
}

// SearchProvider 构造搜索源；strategy=none 时返回 nil。
func (b *Builder) SearchProvider(s profile.Site) (search.Provider, error) {
	switch s.Search.Strategy {
	case profile.SearchNone:
		return nil, nil
	case profile.SearchHTML:
		return newHTMLSearch(s, b.Fetch, b.Cat, false), nil
	case profile.SearchMaccms:
		return newHTMLSearch(s, b.Fetch, b.Cat, true), nil
	default:
		return nil, fmt.Errorf("不支持的搜索策略: %s", s.Search.Strategy)
	}
}

// Resolver 构造解析器。
func (b *Builder) Resolver(s profile.Site) (resolve.Resolver, error) {
	switch s.Resolve.Strategy {
	case profile.ResolvePage, "":
		return newPageResolver(s, b.Fetch, b.Cat, b.GlobalStreams)
	case profile.ResolveMaccms:
		return newMaccms(s, b.Fetch, b.Cat, b.GlobalStreams)
	default:
		return nil, fmt.Errorf("不支持的解析策略: %s", s.Resolve.Strategy)
	}
}

// NewDirect 是内置的直链解析器。
func NewDirect() resolve.Resolver { return directResolver{} }

// NewGlobalSniffer 是内置的兜底嗅探器（无站点配置，使用全局默认流策略）。
func NewGlobalSniffer(fetch Fetcher, globalStreams profile.StreamPolicy) resolve.Resolver {
	r, err := newPageResolver(profile.Site{
		Resolve: profile.ResolveSpec{
			Strategy: profile.ResolvePage,
			Referer:  "https://{host}/",
		},
	}, fetch, nil, globalStreams)
	if err != nil {
		// globalStreams 已经过配置校验；兜底退回内置默认策略。
		r, _ = newPageResolver(profile.Site{
			Resolve: profile.ResolveSpec{
				Strategy: profile.ResolvePage,
				Referer:  "https://{host}/",
			},
		}, fetch, nil, profile.DefaultStreamPolicy())
	}
	return r
}

func siteBase(s profile.Site) string {
	if strings.TrimSpace(s.Search.Base) != "" {
		return strings.TrimRight(strings.TrimSpace(s.Search.Base), "/")
	}
	if len(s.Search.Hosts) > 0 {
		return "https://" + s.Search.Hosts[0]
	}
	return ""
}

func siteHost(s profile.Site, rawURL string) string {
	if h := profile.HostOfURL(rawURL); h != "" {
		return h
	}
	return profile.HostOfURL(siteBase(s))
}

func refererFor(cat *profile.Catalog, s profile.Site, rawURL string) string {
	tpl := strings.TrimSpace(s.Resolve.Referer)
	if tpl == "" {
		tpl = "https://{host}/"
	}
	kv := map[string]string{"host": siteHost(s, rawURL)}
	if cat != nil {
		return cat.Render(tpl, kv)
	}
	return strings.ReplaceAll(tpl, "{host}", kv["host"])
}

func render(cat *profile.Catalog, tpl string, kv map[string]string) string {
	if tpl == "" {
		return ""
	}
	if cat != nil {
		return cat.Render(tpl, kv)
	}
	out := tpl
	for k, v := range kv {
		out = strings.ReplaceAll(out, "{"+k+"}", v)
	}
	return out
}

func hostAllowed(s profile.Site, host, pageURL string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	pageHost := strings.ToLower(profile.HostOfURL(pageURL))
	if host == pageHost {
		return true
	}
	for _, allowed := range s.Search.Hosts {
		allowed = strings.ToLower(strings.TrimSpace(allowed))
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return true
		}
	}
	return len(s.Search.Hosts) == 0 && pageHost != "" && strings.HasSuffix(host, "."+pageHost)
}

func fetchPage(ctx context.Context, fetch Fetcher, opts transport.Request) ([]byte, *url.URL, error) {
	finalURL := opts.URL
	var body []byte
	var err error
	if redirected, ok := fetch.(interface {
		GetBytesWithURL(context.Context, transport.Request) ([]byte, string, error)
	}); ok {
		body, finalURL, err = redirected.GetBytesWithURL(ctx, opts)
	} else {
		body, err = fetch.Get(ctx, opts.URL, opts)
	}
	if err != nil {
		return nil, nil, err
	}
	final, err := url.Parse(finalURL)
	return body, final, err
}
