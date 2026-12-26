package strategy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/scrape"
	"github.com/redcontritio/papaya-down/internal/search"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/internal/urltool"
	xhtml "golang.org/x/net/html"
)

var preferredSearchHosts = struct {
	mu    sync.RWMutex
	hosts map[string]string
}{hosts: map[string]string{}}

func getPreferredSearchHost(key string) string {
	preferredSearchHosts.mu.RLock()
	host := preferredSearchHosts.hosts[key]
	preferredSearchHosts.mu.RUnlock()
	return host
}

func setPreferredSearchHost(key, host string) {
	if key == "" || host == "" {
		return
	}
	preferredSearchHosts.mu.Lock()
	preferredSearchHosts.hosts[key] = host
	preferredSearchHosts.mu.Unlock()
}

type htmlSearch struct {
	site       profile.Site
	fetch      Fetcher
	cat        *profile.Catalog
	maccms     bool
	path       string
	queryParam string
	card       profile.Card
}

func newHTMLSearch(site profile.Site, fetch Fetcher, cat *profile.Catalog, maccms bool) *htmlSearch {
	h := &htmlSearch{
		site:       site,
		fetch:      fetch,
		cat:        cat,
		maccms:     maccms,
		path:       site.Search.Path,
		queryParam: site.Search.QueryParam,
		card:       site.Search.Card,
	}
	if maccms {
		if h.path == "" {
			h.path = "/search"
		}
		if h.queryParam == "" {
			h.queryParam = "wd"
		}
		if h.card.Split == "" {
			h.card.Split = "<li>"
		}
		if h.card.Link == "" {
			h.card.Link = `href=["']([^"']+)["']`
		}
		if h.card.Title == "" {
			h.card.Title = `title=["']([^"']+)["']`
		}
		if h.card.Cover == "" {
			h.card.Cover = `(?:data-original|src)=["'](/cover[^"']+)["']`
		}
	}
	return h
}

func (h *htmlSearch) ID() string    { return h.site.ID }
func (h *htmlSearch) Name() string  { return h.site.Name }
func (h *htmlSearch) Group() string { return h.site.Group }

func (h *htmlSearch) Search(ctx context.Context, q search.Query) ([]search.Hit, error) {
	page, err := h.SearchPage(ctx, q)
	return page.Hits, err
}

func (h *htmlSearch) SearchPage(ctx context.Context, q search.Query) (search.PageResult, error) {
	q.Text = strings.TrimSpace(q.Text)
	q.Kind = strings.ToLower(strings.TrimSpace(q.Kind))
	q.Page = max(1, q.Page)
	result := search.PageResult{
		AvailableSorts:   optionKeys(h.site.Search.Sorts, h.site.Search.SortOrder),
		AvailableFilters: filterOptions(h.site.Search.Filters, h.site.Search.FilterOrder),
	}
	if q.Text == "" {
		return result, nil
	}
	bases, prefKey := h.basesWithKey()
	if len(bases) == 0 {
		return result, fmt.Errorf("站点 %s 没有 base 或 hosts", h.site.ID)
	}
	page, sawNotFound, err := h.searchPageOnce(ctx, bases, prefKey, q, result)
	if err == nil {
		return page, nil
	}
	if sawNotFound {
		// 站内分类专题页（如 /actresses/{query}）返回 404 代表词条不存在，
		// 自动回退到常规全文搜索路径（如 /search/{query}）以兼容简繁/别名查询。
		if q.Kind != "" && q.Kind != "keyword" && h.pathForKind(q.Kind) != "" && h.path != "" {
			fallbackQ := q
			fallbackQ.Kind = ""
			fbPage, fbNotFound, fbErr := h.searchPageOnce(ctx, bases, prefKey, fallbackQ, result)
			if fbErr == nil {
				return fbPage, nil
			}
			if fbNotFound {
				return result, nil
			}
			return result, fbErr
		}
		return result, nil
	}
	return result, err
}

func (h *htmlSearch) searchPageOnce(ctx context.Context, bases []string, prefKey string, q search.Query, result search.PageResult) (search.PageResult, bool, error) {
	var lastErr error
	sawNotFound := false
	multiMirror := len(bases) > 1
	for _, lang := range h.languages(q) {
		for _, base := range bases {
			if err := ctx.Err(); err != nil {
				return result, false, err
			}
			page, err := h.searchBase(ctx, base, multiMirror, q, lang, result)
			if err != nil {
				if isHTTPNotFound(err) {
					sawNotFound = true
					lastErr = err
					// 同站点各镜像共享词条路径，404 说明该语言下无此词条，无需继续轮询其他镜像。
					break
				}
				lastErr = err
				continue
			}
			setPreferredSearchHost(prefKey, profile.HostOfURL(base))
			// 有效 200 OK 响应（含 PageMarker 校验通过的空结果页）不再继续轮询其他镜像。
			return page, false, nil
		}
	}
	return result, sawNotFound, lastErr
}

func isHTTPNotFound(err error) bool {
	if apperr.CodeOf(err) != apperr.CodeHTTPStatus {
		return false
	}
	for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(cause) {
		if cause.Error() == "HTTP 404" {
			return true
		}
	}
	return false
}

func orderedKeys[V any](options map[string]V, order []string, include func(V) bool) []string {
	if len(options) == 0 {
		return nil
	}
	out := make([]string, 0, len(options))
	seen := make(map[string]bool, len(options))
	for _, key := range order {
		if seen[key] {
			continue
		}
		if value, ok := options[key]; ok && include(value) {
			seen[key] = true
			out = append(out, key)
		}
	}
	var rest []string
	for key, value := range options {
		if !seen[key] && include(value) {
			rest = append(rest, key)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

func filterOptions(options map[string]profile.FilterSpec, order []string) []search.FilterOption {
	keys := orderedKeys(options, order, func(spec profile.FilterSpec) bool {
		return spec.Value != "" || spec.Match != ""
	})
	if len(keys) == 0 {
		return nil
	}
	out := make([]search.FilterOption, 0, len(keys))
	for _, key := range keys {
		spec := options[key]
		label := spec.Label
		if label == "" {
			label = key
		}
		out = append(out, search.FilterOption{ID: key, Label: label, Match: spec.Match})
	}
	return out
}

func (h *htmlSearch) pathForKind(kind string) string {
	return h.site.Search.Paths[kind]
}

func optionKeys(options map[string]string, order []string) []string {
	return orderedKeys(options, order, func(value string) bool {
		return value != ""
	})
}

func (h *htmlSearch) bases() []string {
	bases, _ := h.basesWithKey()
	return bases
}

func (h *htmlSearch) basesWithKey() ([]string, string) {
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	add := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), "/")
		if u == "" {
			return
		}
		host := profile.HostOfURL(u)
		if host == "" || seen[host] {
			return
		}
		seen[host] = true
		out = append(out, u)
	}
	add(siteBase(h.site))
	for _, host := range h.site.Search.Hosts {
		add("https://" + strings.TrimSpace(host))
	}
	prefKey := "bases:" + strings.Join(out, "|")
	if h.site.ID != "" {
		prefKey = "id:" + h.site.ID
	}
	if len(out) > 1 {
		if pref := getPreferredSearchHost(prefKey); pref != "" {
			for i := 1; i < len(out); i++ {
				if strings.EqualFold(profile.HostOfURL(out[i]), pref) {
					preferred := out[i]
					copy(out[1:i+1], out[0:i])
					out[0] = preferred
					break
				}
			}
		}
	}
	return out, prefKey
}

func (h *htmlSearch) languages(q search.Query) []string {
	if h.maccms {
		return []string{""}
	}
	if lang := strings.TrimSpace(q.Lang); lang != "" {
		return []string{lang}
	}
	supported := h.site.Search.Languages
	preferred := q.Languages
	if len(preferred) == 0 && h.cat != nil {
		preferred = h.cat.DefaultLanguages()
	}
	var langs []string
	for _, lang := range preferred {
		if (len(supported) == 0 || slices.Contains(supported, lang)) && !slices.Contains(langs, lang) {
			langs = append(langs, lang)
		}
	}
	if len(langs) > 0 {
		return langs
	}
	if len(supported) > 0 {
		return supported
	}
	return []string{""}
}

func (h *htmlSearch) langPrefix(lang string) string {
	if h.cat != nil {
		return h.cat.LangPrefix(lang)
	}
	return (&profile.Catalog{}).LangPrefix(lang)
}

var cachePrefixRe = regexp.MustCompile(`^dm\d+$`)

func (h *htmlSearch) splitLanguage(path string) (string, string) {
	trimmed := strings.TrimPrefix(path, "/")
	first, afterFirst, hasAfterFirst := strings.Cut(trimmed, "/")
	if cachePrefixRe.MatchString(first) && hasAfterFirst {
		trimmed = afterFirst
		path = "/" + afterFirst
	}
	prefix, rest, _ := strings.Cut(trimmed, "/")
	if h.cat != nil {
		if _, ok := h.cat.PrefixLang(prefix); ok {
			return prefix, "/" + rest
		}
	}
	if prefix != "" && slices.ContainsFunc(h.site.Search.Languages, func(lang string) bool {
		return prefix == h.langPrefix(lang)
	}) {
		return prefix, "/" + rest
	}
	return "", path
}

func (h *htmlSearch) searchBase(ctx context.Context, base string, multiMirror bool, q search.Query, lang string, result search.PageResult) (search.PageResult, error) {
	u := h.urlFor(base, q, lang)
	if u == nil {
		return result, fmt.Errorf("无效的搜索路径: %s", base)
	}
	params := u.Query()
	sortParam := optionParam(h.site.Search.SortParam, "sort")
	filterParam := optionParam(h.site.Search.FilterParam, "filters")
	tries := 3
	timeout := 30 * time.Second
	if multiMirror {
		tries = 1
		timeout = 10 * time.Second
	}
	opts := transport.Request{URL: u.String(), Referer: refererFor(h.cat, h.site, base), Tries: tries, Timeout: timeout}
	body, final, err := fetchPage(ctx, h.fetch, opts)
	if err != nil {
		return result, err
	}
	result.Lang = lang

	prefix, path := h.splitLanguage(u.Path)
	taxonomy := ""
	if q.Kind != "" && q.Kind != "keyword" && h.pathForKind(q.Kind) != "" {
		taxonomy, _, _ = strings.Cut(strings.TrimPrefix(path, "/"), "/")
	}
	checkFinal := func() (bool, error) {
		if !hostAllowed(h.site, profile.HostOfURL(final.String()), u.String()) {
			return false, fmt.Errorf("搜索页重定向到其他站点: %s", final)
		}
		finalPrefix, finalPath := h.splitLanguage(final.Path)
		segment, _, _ := strings.Cut(strings.TrimPrefix(finalPath, "/"), "/")
		if taxonomy != "" && segment != taxonomy {
			return false, nil
		}
		if lang != "" && (prefix != "" || finalPrefix != "") && finalPrefix != h.langPrefix(lang) {
			return false, fmt.Errorf("搜索页重定向到其他语言: %s", final)
		}
		return true, nil
	}
	if valid, err := checkFinal(); !valid {
		return result, err
	}
	finalParams := final.Query()
	for _, key := range []string{"page", sortParam, filterParam} {
		if params.Has(key) && finalParams.Get(key) != params.Get(key) {
			finalParams.Set(key, params.Get(key))
		}
	}
	if finalParams.Encode() != final.Query().Encode() {
		final.RawQuery = finalParams.Encode()
		opts.URL = final.String()
		body, final, err = fetchPage(ctx, h.fetch, opts)
		if err != nil {
			return result, err
		}
		if valid, err := checkFinal(); !valid {
			return result, err
		}
		for _, key := range []string{"page", sortParam, filterParam} {
			if params.Has(key) && final.Query().Get(key) != params.Get(key) {
				return result, fmt.Errorf("搜索页重定向丢失查询参数 %s: %s", key, opts.URL)
			}
		}
	}
	pageText := string(body)
	if marker := h.site.Search.PageMarker; marker != "" && !strings.Contains(pageText, marker) {
		return result, fmt.Errorf("搜索页缺少标记: %s", u)
	}
	result.Hits = h.parse(pageText, final.String())
	for i := range result.Hits {
		result.Hits[i].Lang = lang
	}
	result.HasMore, result.TotalPages = parsePagination(pageText, final.String(), q.Page)
	result.ServerFiltered = h.site.Search.Filters[q.Filter].Value != ""
	return result, nil
}

func optionParam(configured, fallback string) string {
	if configured != "" {
		return configured
	}
	return fallback
}

func (h *htmlSearch) urlFor(base string, q search.Query, lang string) *url.URL {
	template := h.path
	native := h.pathForKind(q.Kind)
	if native != "" {
		template = native
	}
	if template == "" {
		template = "/search"
	}
	prefix := h.langPrefix(lang)
	if prefix != "" {
		prefix += "/"
	}
	pathTemplate, queryTemplate, _ := strings.Cut(template, "?")
	values := map[string]string{
		"host": profile.HostOfURL(base), "prefix": prefix, "query": url.PathEscape(q.Text),
	}
	path, _ := url.Parse("/" + strings.TrimLeft(render(h.cat, pathTemplate, values), "/"))
	if path == nil {
		return nil
	}
	values["query"] = url.QueryEscape(q.Text)
	params, _ := url.ParseQuery(render(h.cat, queryTemplate, values))
	if native == "" && h.queryParam != "" {
		params.Set(h.queryParam, q.Text)
	}
	if q.Page > 1 {
		params.Set("page", strconv.Itoa(q.Page))
	}
	if value := h.site.Search.Sorts[q.Sort]; value != "" {
		params.Set(optionParam(h.site.Search.SortParam, "sort"), value)
	}
	if value := h.site.Search.Filters[q.Filter].Value; value != "" {
		params.Set(optionParam(h.site.Search.FilterParam, "filters"), value)
	}
	path.RawQuery = params.Encode()
	origin, err := url.Parse(base)
	if err != nil {
		return nil
	}
	origin.RawPath = strings.TrimRight(origin.EscapedPath(), "/") + path.EscapedPath()
	origin.Path = strings.TrimRight(origin.Path, "/") + path.Path
	origin.RawQuery = path.RawQuery
	return origin
}

func parsePagination(page, pageURL string, current int) (hasMore bool, totalPages int) {
	base, err := url.Parse(pageURL)
	if err != nil {
		return false, 0
	}
	maxPage := 0
	path, _ := url.PathUnescape(strings.TrimRight(base.EscapedPath(), "/"))
	query := base.Query()
	query.Del("page")
	tokens := xhtml.NewTokenizer(strings.NewReader(page))
	for {
		switch tokens.Next() {
		case xhtml.ErrorToken:
			if maxPage == 0 {
				return false, 0
			}
			return maxPage > current, max(maxPage, current)
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			tag := tokens.Token()
			if tag.Data != "a" && tag.Data != "link" {
				continue
			}
			var href string
			for _, attr := range tag.Attr {
				if attr.Key == "href" {
					href = attr.Val
					break
				}
			}
			ref, err := url.Parse(href)
			if err != nil {
				continue
			}
			next := base.ResolveReference(ref)
			nextPath, _ := url.PathUnescape(strings.TrimRight(next.EscapedPath(), "/"))
			if !strings.EqualFold(next.Host, base.Host) || next.Scheme != base.Scheme || nextPath != path {
				continue
			}
			params := next.Query()
			number, err := strconv.Atoi(params.Get("page"))
			params.Del("page")
			if err == nil && params.Encode() == query.Encode() {
				maxPage = max(maxPage, number)
			}
		}
	}
}

func cardBlocks(page, split string) []string {
	if split == "" {
		return nil
	}
	class, isClass := strings.CutPrefix(split, `class="`)
	class, closed := strings.CutSuffix(class, `"`)
	if !isClass || !closed {
		return strings.Split(page, split)[1:]
	}
	required := strings.Fields(class)
	doc, err := xhtml.Parse(strings.NewReader(page))
	if err != nil {
		return nil
	}
	var blocks []string
	var buf bytes.Buffer
	for node := range doc.Descendants() {
		if node.Type != xhtml.ElementNode {
			continue
		}
		for _, attr := range node.Attr {
			if attr.Key != "class" {
				continue
			}
			classes := strings.Fields(attr.Val)
			if !slices.ContainsFunc(required, func(class string) bool {
				return !slices.Contains(classes, class)
			}) {
				buf.Reset()
				if xhtml.Render(&buf, node) == nil {
					blocks = append(blocks, buf.String())
				}
			}
			break
		}
	}
	return blocks
}

func isTaxonomyPath(rawPath string) bool {
	parts := strings.Split(strings.Trim(rawPath, "/"), "/")
	for i, part := range parts[:min(len(parts), 2)] {
		if len(parts)-i > 2 {
			continue
		}
		switch strings.ToLower(part) {
		case "search", "cast", "genres", "studios", "directors", "labels", "tags", "people":
			return true
		}
	}
	return false
}

func (h *htmlSearch) parse(page, pageURL string) []search.Hit {
	seen := map[string]bool{}
	out := make([]search.Hit, 0, 24)
	var searchPath string
	if u, err := url.Parse(pageURL); err == nil {
		searchPath = strings.TrimRight(u.Path, "/")
	}
	linkPattern, _ := regexp.Compile(h.card.Link)
	titlePattern, _ := regexp.Compile(h.card.Title)
	coverPattern, _ := regexp.Compile(h.card.Cover)
	previewPattern, _ := regexp.Compile(h.card.Preview)
	durationPattern, _ := regexp.Compile(h.card.Duration)
	for _, blk := range cardBlocks(page, h.card.Split) {
		href := capture(linkPattern, blk)
		if !looksLikeHref(href) {
			continue
		}
		full := scrape.ResolveURL(pageURL, href)
		if !urltool.IsHTTP(full) || seen[full] {
			continue
		}
		target, err := url.Parse(full)
		if err != nil || strings.EqualFold(strings.TrimRight(target.Path, "/"), searchPath) {
			continue
		}
		if isTaxonomyPath(target.EscapedPath()) {
			continue
		}
		host := profile.HostOfURL(full)
		if !hostAllowed(h.site, host, pageURL) {
			continue
		}
		if h.maccms && !strings.Contains(target.Path, "/vod/") {
			continue
		}
		parts := urltool.PathParts(target.EscapedPath())
		if len(parts) == 0 {
			continue
		}
		slug := parts[len(parts)-1]
		slug = strings.TrimSuffix(slug, ".html")
		if h.maccms {
			// MacCMS 的 vod id 通常是 1~5 位数字，不能套用 slug 长度规则。
			if slug == "" || strings.ContainsAny(slug, " ()") {
				continue
			}
		} else if !urltool.LooksLikeSlug(slug) {
			continue
		}
		title := capture(titlePattern, blk)
		cover := scrape.ResolveURL(pageURL, capture(coverPattern, blk))
		if title == "" && cover == "" && h.card.Cover != "" && !h.maccms {
			continue
		}
		if title == "" {
			title = scrape.CleanText(blk)
		}
		title = strings.TrimSpace(title)
		if title == "" || len([]rune(title)) > 300 || strings.Contains(title, "itemUrl(") || strings.Contains(title, "{{") {
			continue
		}
		var code, version string
		if h.site.ShouldExtractCode() {
			var suffix string
			code, suffix = urltool.SplitCode(slug)
			version = strings.Trim(strings.ToLower(suffix), "-_ ")
			if code == "" && h.maccms {
				if c, _ := urltool.SplitCode(title); c != "" && urltool.LooksLikeCode(c) {
					code = c
				}
			}
		}
		if seen[slug] || (code != "" && seen[code+"|"+version]) {
			continue
		}
		seen[slug] = true
		if code != "" {
			seen[code+"|"+version] = true
		}
		seen[full] = true
		preview := capture(previewPattern, blk)
		if preview == "" && h.site.Resolve.Assets.Preview != "" {
			kv := map[string]string{"slug": slug, "host": host}
			preview = render(h.cat, h.site.Resolve.Assets.Preview, kv)
		}
		out = append(out, search.Hit{
			Provider: h.site.ID,
			Group:    h.site.Group,
			URL:      full,
			Slug:     slug,
			Code:     code,
			Version:  version,
			Title:    title,
			Cover:    cover,
			Preview:  scrape.ResolveURL(pageURL, preview),
			Duration: capture(durationPattern, blk),
			Site:     host,
		})
	}
	return out
}

func looksLikeHref(href string) bool {
	href = strings.TrimSpace(href)
	if href == "" || href == "#" {
		return false
	}
	low := strings.ToLower(href)
	if strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "mailto:") {
		return false
	}
	if strings.ContainsAny(href, " \t\r\n") || strings.Contains(href, "{{") || strings.Contains(href, "}}") {
		return false
	}
	if strings.Contains(low, "item.") || strings.Contains(low, "itemurl(") {
		return false
	}
	return true
}

func capture(re *regexp.Regexp, text string) string {
	if re == nil || re.String() == "" {
		return ""
	}
	m := re.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	v := m[0]
	if len(m) > 1 {
		v = m[1]
	}
	return html.UnescapeString(strings.TrimSpace(v))
}
