package strategy

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/scrape"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

const (
	pageMatchBudget  = 256
	maxScriptBytes   = 2 << 20
	scriptReqTimeout = 15 * time.Second
)

// pageResolver 实现统一的声明式页面流提取管线（取代旧 hls-sniff 与 packer）。
type pageResolver struct {
	site         profile.Site
	fetch        Fetcher
	cat          *profile.Catalog
	globalPolicy profile.StreamPolicy
	policy       profile.EffectiveStreamPolicy
	assetIDREs   []*regexp.Regexp
}

func newPageResolver(site profile.Site, fetch Fetcher, cat *profile.Catalog, globalPolicy profile.StreamPolicy) (*pageResolver, error) {
	eff, err := profile.MergeStreamPolicy(globalPolicy, site.Resolve.Streams)
	if err != nil {
		return nil, err
	}
	var idREs []*regexp.Regexp
	for _, pat := range site.Resolve.EffectiveAssetIDPatterns() {
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("asset_id_patterns 正则错误: %w", err)
		}
		idREs = append(idREs, re)
	}
	return &pageResolver{
		site:         site,
		fetch:        fetch,
		cat:          cat,
		globalPolicy: globalPolicy,
		policy:       eff,
		assetIDREs:   idREs,
	}, nil
}

func (p *pageResolver) ID() string {
	if p.site.ID == "" {
		return "page-sniff"
	}
	return p.site.ID
}

func (p *pageResolver) Name() string {
	if p.site.Name == "" {
		return "通用嗅探"
	}
	return p.site.Name
}

func (p *pageResolver) Score(rawURL string) int {
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return 0
	}
	if p.site.ID == "" {
		return 1
	}
	if urlMatchesSiteHost(p.site, rawURL) {
		return 60
	}
	if p.site.Resolve.PageMarker != "" {
		return 20
	}
	for _, step := range p.site.Resolve.EffectiveExtract() {
		if step.Type == profile.ExtractPacker && step.Marker != "" {
			return 20
		}
	}
	return 1
}

func (p *pageResolver) Resolve(ctx context.Context, in resolve.Input) (resolve.Media, error) {
	page, err := in.Fetch(ctx, in.URL)
	if err != nil {
		return resolve.Media{}, err
	}
	body := string(page.Body)
	if marker := p.site.Resolve.PageMarker; marker != "" && !strings.Contains(body, marker) {
		return resolve.Media{}, resolve.ErrNotMine
	}

	base := page.FinalURL
	if base == "" {
		base = in.URL
	}
	host := siteHost(p.site, base)
	slug := lastSegment(base)
	referer := refererFor(p.cat, p.site, in.URL)

	claimed := p.site.ID != "" && (urlMatchesSiteHost(p.site, in.URL) || p.site.Resolve.PageMarker != "")
	collector := newStreamCollector(p.policy, referer)
	budget := pageMatchBudget
	hitBudgetLimit := false
	rawFound := 0

	var decodedTexts []string
	var assetID string
	resolveAssetID := func() string {
		if assetID != "" {
			return assetID
		}
		texts := make([]string, 0, len(decodedTexts)+1)
		texts = append(texts, decodedTexts...)
		texts = append(texts, body)
		assetID = scrape.ExtractAssetID(texts, p.assetIDREs)
		return assetID
	}

	for _, step := range p.site.Resolve.EffectiveExtract() {
		if step.EffectiveWhen() == profile.WhenEmpty && collector.Len() > 0 {
			continue
		}
		switch step.Type {
		case profile.ExtractPacker:
			blocks, matched := scrape.DecodePackerAll(body, step.Marker, scrape.MaxPackerBlocks, scrape.MaxPackerOutputBytes)
			if matched && step.Marker != "" {
				claimed = true
			}
			for _, block := range blocks {
				decodedTexts = append(decodedTexts, block)
				found, hit := scrape.ExtractStreams(block, base, p.policy.MatchRE, profile.ExtractPacker, &budget)
				hitBudgetLimit = hitBudgetLimit || hit
				rawFound += len(found)
				for _, item := range found {
					collector.Add(item)
				}
			}
		case profile.ExtractHTML:
			found, hit := scrape.ExtractStreams(body, base, p.policy.MatchRE, profile.ExtractHTML, &budget)
			hitBudgetLimit = hitBudgetLimit || hit
			rawFound += len(found)
			for _, item := range found {
				collector.Add(item)
			}
		case profile.ExtractScripts:
			if p.fetch == nil {
				continue
			}
			for _, src := range scrape.FindScripts(body, base, step.EffectiveLimit()) {
				if ctx.Err() != nil {
					return resolve.Media{}, ctx.Err()
				}
				b, err := p.fetch.Get(ctx, src, transport.Request{
					Referer:  referer,
					Tries:    1,
					Timeout:  scriptReqTimeout,
					MaxBytes: maxScriptBytes,
				})
				if err != nil {
					continue
				}
				found, hit := scrape.ExtractStreams(string(b), src, p.policy.MatchRE, profile.ExtractScripts, &budget)
				hitBudgetLimit = hitBudgetLimit || hit
				rawFound += len(found)
				for _, item := range found {
					collector.Add(item)
				}
			}
		case profile.ExtractTemplate:
			id := resolveAssetID()
			if strings.Contains(step.URL, "{asset_id}") && id == "" {
				continue
			}
			rendered := render(p.cat, step.URL, map[string]string{
				"host":     host,
				"slug":     slug,
				"asset_id": id,
			})
			if u := scrape.ResolveURL(base, rendered); u != "" {
				rawFound++
				collector.Add(scrape.ExtractedStream{URL: u, Source: profile.ExtractTemplate})
			}
		}
	}

	// 即使 template 未执行，也独立提取 AssetID 供 assets 与 metadata.json 使用。
	id := resolveAssetID()
	streams := collector.Finalize()
	if len(streams) == 0 {
		if claimed {
			if rawFound > 0 || hitBudgetLimit {
				return resolve.Media{}, fmt.Errorf("页面候选流全部被规则过滤: %w", resolve.ErrFilteredEmpty)
			}
			return resolve.Media{}, fmt.Errorf("页面已匹配，但未找到播放地址: %w", resolve.ErrTerminal)
		}
		return resolve.Media{}, resolve.ErrNotMine
	}
	if p.policy.Select == profile.SelectFirst && len(streams) > 1 {
		streams = streams[:1]
	}

	title := scrape.PageTitle(body)
	if title == "" {
		title = slug
	}
	var info scrape.DetailInfo
	if p.cat != nil {
		labels := scrape.MergeLabels(p.cat.Languages.Labels, p.site.Resolve.Labels)
		info = scrape.ParseDetailInfo(body, labels, p.cat.LangLabelOrder())
	}
	var code string
	if p.site.ShouldExtractCode() {
		if c, _ := urltool.SplitCode(slug); c != "" && urltool.LooksLikeCode(c) {
			code = c
		}
		if code == "" {
			code = strings.TrimSpace(info.Code)
		}
		if code != "" && len(title) >= len(code) && strings.EqualFold(title[:len(code)], code) {
			title = strings.TrimLeft(title[len(code):], " -–—|·")
		}
	} else {
		code = ""
	}

	kv := map[string]string{"host": host, "slug": slug, "asset_id": id}
	ogCover := scrape.OGImage(body)
	cover := ogCover
	if cover == "" {
		cover = render(p.cat, p.site.Resolve.Assets.Cover, kv)
	}
	thumb := render(p.cat, p.site.Resolve.Assets.Thumb, kv)
	preview := render(p.cat, p.site.Resolve.Assets.Preview, kv)
	if ogCover != "" {
		if u := siblingCoverAsset(ogCover, thumb); u != "" {
			thumb = u
		}
		if u := siblingCoverAsset(ogCover, preview); u != "" {
			preview = u
		}
	}

	return resolve.Media{
		Provider:    p.ID(),
		Kind:        "single",
		URL:         in.URL,
		Slug:        slug,
		Code:        code,
		Title:       title,
		Cover:       cover,
		Thumb:       thumb,
		Preview:     preview,
		Site:        host,
		ReleaseDate: info.ReleaseDate,
		Cast:        scrape.CleanCast(info.Cast),
		Genres:      scrape.SplitList(info.Genres),
		Studio:      info.Studio,
		Director:    info.Director,
		Referer:     referer,
		AssetID:     id,
		StreamMode:  p.policy.Select,
		Streams:     streams,
	}, nil
}

func urlMatchesSiteHost(site profile.Site, rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range site.Search.Hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && (host == h || strings.HasSuffix(host, "."+h)) {
			return true
		}
	}
	if bh := strings.ToLower(profile.HostOfURL(site.Search.Base)); bh != "" {
		if host == bh || strings.HasSuffix(host, "."+bh) {
			return true
		}
	}
	return false
}

// siblingCoverAsset 在页面 og:image 指向与配置模板同目录结构的动态 CDN 封面时，
// 将 thumb/preview 改写为同一动态域名的兄弟资源，避免命中固定模板域名。
func siblingCoverAsset(ogCover, configured string) string {
	if ogCover == "" || configured == "" {
		return ""
	}
	og, err := url.Parse(ogCover)
	if err != nil || og.Scheme == "" || og.Host == "" {
		return ""
	}
	cfg, err := url.Parse(configured)
	if err != nil || cfg.Path == "" {
		return ""
	}
	ogDir, ogFile := path.Dir(og.Path), path.Base(og.Path)
	cfgDir, cfgFile := path.Dir(cfg.Path), path.Base(cfg.Path)
	if ogDir == "." || ogDir == "/" || cfgFile == "." || cfgFile == "/" || !strings.HasPrefix(strings.ToLower(ogFile), "cover") {
		return ""
	}
	if path.Base(ogDir) != path.Base(cfgDir) {
		return ""
	}
	cp := *og
	cp.Path = path.Join(ogDir, cfgFile)
	cp.RawQuery, cp.Fragment = "", ""
	return cp.String()
}
