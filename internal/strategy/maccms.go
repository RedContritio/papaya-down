package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/scrape"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

var (
	maccmsVodRe   = regexp.MustCompile(`/vod/(\d+)\.html`)
	maccmsEpRe    = regexp.MustCompile(`/vod-play/(\d+)/ep([0-9A-Za-z]+)\.html`)
	maccmsEpLink  = regexp.MustCompile(`href=['"]/vod-play/(\d+)/ep([0-9A-Za-z]+)\.html['"]`)
	maccmsCoverRe = regexp.MustCompile(`(?:data-original|src)=["'](/cover[^"']+)["']`)
)

// maccmsResolver 处理苹果CMS/MacCMS 系站点：详情、选集、_get_plays。
type maccmsResolver struct {
	site   profile.Site
	fetch  Fetcher
	cat    *profile.Catalog
	policy profile.EffectiveStreamPolicy
}

func newMaccms(site profile.Site, fetch Fetcher, cat *profile.Catalog, globalPolicy profile.StreamPolicy) (*maccmsResolver, error) {
	eff, err := profile.MergeStreamPolicy(globalPolicy, site.Resolve.Streams)
	if err != nil {
		return nil, err
	}
	return &maccmsResolver{site: site, fetch: fetch, cat: cat, policy: eff}, nil
}

func (m *maccmsResolver) ID() string   { return m.site.ID }
func (m *maccmsResolver) Name() string { return m.site.Name }

func (m *maccmsResolver) Score(rawURL string) int {
	p := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		p = u.Path
	}
	if strings.Contains(p, "/vod/") || strings.Contains(p, "/vod-play/") {
		return 60
	}
	return 0
}

func (m *maccmsResolver) Resolve(ctx context.Context, in resolve.Input) (resolve.Media, error) {
	base := originOf(in.URL)
	if base == "" {
		base = siteBase(m.site)
	}
	if base == "" {
		return resolve.Media{}, fmt.Errorf("站点 %s 没有可用地址", m.site.ID)
	}
	if mm := maccmsEpRe.FindStringSubmatch(in.URL); mm != nil {
		return m.streamFromEp(ctx, base, mm[1], mm[2], in.URL)
	}
	mm := maccmsVodRe.FindStringSubmatch(in.URL)
	if mm == nil {
		return resolve.Media{}, resolve.ErrNotMine
	}
	vod := mm[1]
	body, err := m.get(ctx, in.URL, in.URL)
	if err != nil {
		return resolve.Media{}, err
	}
	page := string(body)
	title := scrape.PageTitle(page)
	if title == "" {
		title = "vod-" + vod
	}
	cover := ""
	if c := maccmsCoverRe.FindStringSubmatch(page); c != nil {
		cover = scrape.ResolveURL(in.URL, c[1])
	}
	if cover == "" {
		cover = scrape.OGImage(page)
	}
	episodes := m.parseEpisodes(page, base, vod)
	var info scrape.DetailInfo
	if m.cat != nil {
		labels := scrape.MergeLabels(m.cat.Languages.Labels, m.site.Resolve.Labels)
		info = scrape.ParseDetailInfo(page, labels, m.cat.LangLabelOrder())
	}
	host := siteHost(m.site, in.URL)
	slug := "vod-" + vod
	if len(episodes) > 0 {
		return resolve.Media{
			Provider:    m.site.ID,
			Kind:        "series",
			URL:         in.URL,
			Slug:        slug,
			Code:        m.extractCode(info.Code, title, slug),
			Title:       title,
			Cover:       cover,
			Site:        host,
			ReleaseDate: info.ReleaseDate,
			Cast:        scrape.CleanCast(info.Cast),
			Genres:      scrape.SplitList(info.Genres),
			Studio:      info.Studio,
			Director:    info.Director,
			Referer:     refererFor(m.cat, m.site, in.URL),
			Episodes:    episodes,
		}, nil
	}
	// 没有选集时按单片处理：尝试 ep1 的取流接口。
	media, err := m.streamFromEp(ctx, base, vod, "1", in.URL)
	if err != nil {
		return resolve.Media{}, fmt.Errorf("详情页没有选集，且取流失败: %w", err)
	}
	media.Title = title
	media.Cover = cover
	media.Slug = slug
	media.Code = m.extractCode(info.Code, title, slug)
	return media, nil
}

func (m *maccmsResolver) parseEpisodes(page, base, vod string) []resolve.Episode {
	seen := map[string]bool{}
	eps := make([]resolve.Episode, 0, 24)
	for _, mm := range maccmsEpLink.FindAllStringSubmatch(page, -1) {
		v, n := mm[1], mm[2]
		if v != vod || seen[n] {
			continue
		}
		seen[n] = true
		eps = append(eps, resolve.Episode{
			Num:  n,
			Name: "第" + n + "集",
			URL:  strings.TrimRight(base, "/") + "/vod-play/" + v + "/ep" + n + ".html",
		})
	}
	sort.SliceStable(eps, func(i, j int) bool { return epNum(eps[i].Num) < epNum(eps[j].Num) })
	for i := range eps {
		eps[i].Index = i + 1
	}
	return eps
}

func (m *maccmsResolver) streamFromEp(ctx context.Context, base, vod, ep, pageURL string) (resolve.Media, error) {
	referer := refererFor(m.cat, m.site, pageURL)
	api := strings.TrimRight(base, "/") + "/_get_plays/" + vod + "/ep" + ep
	raw, err := m.get(ctx, api, pageURL)
	if err != nil {
		return resolve.Media{}, err
	}
	var resp struct {
		VideoPlays []struct {
			PlayData string `json:"play_data"`
		} `json:"video_plays"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return resolve.Media{}, fmt.Errorf("解析 _get_plays 失败: %w", err)
	}
	collector := newStreamCollector(m.policy, referer)
	for _, p := range resp.VideoPlays {
		if u := scrape.ResolveURL(base, p.PlayData); u != "" {
			collector.Add(scrape.ExtractedStream{URL: u, Source: profile.ResolveMaccms})
		}
	}
	streams := collector.Finalize()
	if len(streams) == 0 {
		return resolve.Media{}, fmt.Errorf("_get_plays 没有符合条件的播放地址: %w", resolve.ErrTerminal)
	}
	host := siteHost(m.site, pageURL)
	slug := "vod-" + vod + "-ep" + ep
	epTitle := "第" + ep + "集"
	code := m.extractCode("", epTitle, slug)
	if m.policy.Select == profile.SelectAll {
		return resolve.Media{
			Provider:   m.site.ID,
			Kind:       "single",
			URL:        pageURL,
			Slug:       slug,
			Code:       code,
			Title:      epTitle,
			Site:       host,
			Referer:    referer,
			AssetID:    vod + "-" + ep,
			StreamMode: profile.SelectAll,
			Streams:    streams,
		}, nil
	}
	for _, cand := range streams {
		body, err := m.fetch.Get(ctx, cand.URL, transport.Request{
			Referer:  referer,
			Tries:    1,
			Timeout:  15 * time.Second,
			MaxBytes: 1 << 20,
		})
		if err != nil {
			continue
		}
		if !strings.Contains(string(body), "#EXTM3U") {
			continue
		}
		cand.ID = "s1"
		return resolve.Media{
			Provider:   m.site.ID,
			Kind:       "single",
			URL:        pageURL,
			Slug:       slug,
			Code:       code,
			Title:      epTitle,
			Site:       host,
			Referer:    referer,
			AssetID:    vod + "-" + ep,
			StreamMode: profile.SelectFirst,
			Streams:    []resolve.Stream{cand},
		}, nil
	}
	return resolve.Media{}, fmt.Errorf("所有线路都没有返回 #EXTM3U: %w", resolve.ErrTerminal)
}

func (m *maccmsResolver) extractCode(labelCode, title, slug string) string {
	if !m.site.ShouldExtractCode() {
		return ""
	}
	if c := strings.TrimSpace(labelCode); c != "" {
		return c
	}
	if c, _ := urltool.SplitCode(title); c != "" && urltool.LooksLikeCode(c) {
		return c
	}
	if c, _ := urltool.SplitCode(slug); c != "" && urltool.LooksLikeCode(c) {
		return c
	}
	return ""
}

func (m *maccmsResolver) get(ctx context.Context, rawURL, pageURL string) ([]byte, error) {
	return m.fetch.Get(ctx, rawURL, transport.Request{
		Referer: refererFor(m.cat, m.site, pageURL),
		Tries:   3,
		Timeout: 30 * time.Second,
	})
}

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func epNum(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
