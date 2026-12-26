package strategy

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/search"
	"github.com/redcontritio/papaya-down/internal/transport"
)

type fakeFetch struct {
	pages map[string]string
}

func (f fakeFetch) Get(ctx context.Context, url string, req transport.Request) ([]byte, error) {
	if body, ok := f.pages[url]; ok {
		return []byte(body), nil
	}
	return nil, fmt.Errorf("fake 404: %s", url)
}

func inputFor(url string, f fakeFetch) resolve.Input {
	return resolve.Input{URL: url, Fetch: func(ctx context.Context, raw string) (resolve.Page, error) {
		body, err := f.Get(ctx, raw, transport.Request{})
		if err != nil {
			return resolve.Page{}, err
		}
		return resolve.Page{URL: raw, FinalURL: raw, Body: body}, nil
	}}
}

func TestHTMLSearch(t *testing.T) {
	site := profile.Site{
		ID: "demo", Name: "Demo", Group: "video",
		Search: profile.SearchSpec{
			Strategy: profile.SearchHTML,
			Hosts:    []string{"demo.test"},
			Base:     "https://demo.test",
			Path:     "/search/{query}",
			Card: profile.Card{
				Split: "<article>",
				Link:  `href="([^"]+)"`,
				Title: `<h2>(.*?)</h2>`,
				Cover: `src="([^"]+)"`,
			},
		},
	}
	page := `<article><a href="/v/one"><img src="/c/1.jpg"></a><h2>One</h2></article>
<article><a href="https://other.test/v/two"><h2>Two</h2></a></article>`
	s := newHTMLSearch(site, fakeFetch{pages: map[string]string{
		"https://demo.test/search/foo": page,
	}}, nil, false)
	hits, err := s.Search(context.Background(), search.Query{Text: "foo"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %+v", hits)
	}
	h := hits[0]
	if h.URL != "https://demo.test/v/one" || h.Title != "One" || h.Provider != "demo" || h.Group != "video" {
		t.Fatalf("hit = %+v", h)
	}
	if h.Cover != "https://demo.test/c/1.jpg" {
		t.Fatalf("cover = %q", h.Cover)
	}
}

func TestHTMLSearchCardPreviewAndDuration(t *testing.T) {
	site := profile.Site{
		Search: profile.SearchSpec{Hosts: []string{"demo.test"}, Card: profile.Card{
			Split:    "<article>",
			Link:     `href="([^"]+)"`,
			Title:    `<h2>(.*?)</h2>`,
			Preview:  `(?s)class="preview[^"]*"[^>]*data-src="([^"]+)"`,
			Duration: `(?s)<span[^>]*bottom-1 right-1[^>]*>\s*([0-9:]+)\s*</span>`,
		}},
		Resolve: profile.ResolveSpec{Assets: profile.Assets{Preview: "https://{host}/clips/{slug}.mp4"}},
	}
	page := `<article><a href="/v/abc-123"><h2>One</h2></a>
		<video class="preview hidden" data-src="../clips/one.mp4"></video>
		<span class="absolute bottom-1 right-1"> 01:23:45 </span></article>
		<article><a href="/v/abc-124"><h2>Two</h2></a></article>`
	hits := newHTMLSearch(site, nil, nil, false).parse(page, "https://demo.test/search/foo")
	if len(hits) != 2 || hits[0].Preview != "https://demo.test/clips/one.mp4" || hits[0].Duration != "01:23:45" ||
		hits[1].Preview != "https://demo.test/clips/abc-124.mp4" || hits[1].Duration != "" {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestHTMLSearchKeepsCardsAndVersions(t *testing.T) {
	site := profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Hosts: []string{"mirror.test"}, Path: "/search/{query}",
		Card: profile.Card{
			Split: `class="thumbnail group"`,
			Link:  `href="([^"]+)"`,
			Title: `<h2>(.*?)</h2>`,
			Cover: `data-src="([^"]+)"`,
		},
	}}
	var page strings.Builder
	for i := 1; i <= 42; i++ {
		fmt.Fprintf(&page, `<div class='extra group thumbnail'><div><a href="/real-%d"><h2>Result</h2></a></div></div>`, i)
	}
	page.WriteString(`<div class="thumbnail group"><a href="/real1"><h2>Duplicate</h2></a></div>
<div class="thumbnail group"><a href="/real-1-hd"><h2>Version</h2></a></div>
<div class="thumbnail group"><a href="https://foreign.test/real-99"><h2>External</h2></a></div>
<div class="thumbnail group"><a href="/search/REAL?page=2"><h2>Next page</h2></a></div>
<div class="thumbnail group"><a href="/real-90"></a></div><footer><h2>Footer</h2></footer>
<a href="?page=2">2</a>`)
	s := newHTMLSearch(site, fakeFetch{pages: map[string]string{
		"https://demo.test/search/REAL":   page.String(),
		"https://mirror.test/search/REAL": `<div class="thumbnail group"><a href="/real_1"><img data-src="/cover.jpg"><h2>Mirror</h2></a></div>`,
	}}, nil, false)
	result, err := s.SearchPage(context.Background(), search.Query{Text: "REAL"})
	hits, more := result.Hits, result.HasMore
	if err != nil || !more || len(hits) != 43 {
		t.Fatalf("hits = %d, has_more = %v, error = %v", len(hits), more, err)
	}
	if first := hits[0]; first.Code != "REAL-1" || first.Cover != "" || len(first.AlsoOn) != 0 {
		t.Fatalf("first hit = %+v", first)
	}
	if last := hits[len(hits)-1]; last.Code != "REAL-1" || last.Version != "hd" {
		t.Fatalf("last hit = %+v", last)
	}
}

func TestCardBlocksWithOmittedListItemEndTags(t *testing.T) {
	page := `<ul><li class="result"><a href="/first">First</a><li class="result"><a href="/second">Second</a></ul>`
	blocks := cardBlocks(page, `class="result"`)
	if len(blocks) != 2 ||
		blocks[0] != `<li class="result"><a href="/first">First</a></li>` ||
		blocks[1] != `<li class="result"><a href="/second">Second</a></li>` {
		t.Fatalf("blocks = %q", blocks)
	}
}

func TestHTMLSearchAcceptsEmptyMirrorPage(t *testing.T) {
	s := newHTMLSearch(profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Hosts: []string{"mirror.test"}, Path: "/search/{query}",
	}}, fakeFetch{pages: map[string]string{
		"https://mirror.test/search/REAL?page=2": "",
	}}, nil, false)

	result, err := s.SearchPage(t.Context(), search.Query{Text: "REAL", Page: 2})

	hits, more := result.Hits, result.HasMore
	if len(hits) != 0 || more || err != nil {
		t.Fatalf("hits = %+v, has_more = %v, error = %v", hits, more, err)
	}
}

type redirectFetch struct {
	fakeFetch
	getWithURL func(transport.Request) ([]byte, string, error)
}

func (f redirectFetch) GetBytesWithURL(_ context.Context, req transport.Request) ([]byte, string, error) {
	return f.getWithURL(req)
}

func TestHTMLSearchRestoresPageAfterRedirect(t *testing.T) {
	const original = "https://demo.test/search/REAL?page=2"
	const redirected = "https://demo.test/en/search/REAL?sort=new"
	const restored = "https://demo.test/en/search/REAL?page=2&sort=new"
	var requests []string
	fetch := redirectFetch{getWithURL: func(req transport.Request) ([]byte, string, error) {
		requests = append(requests, req.URL)
		switch req.URL {
		case original:
			return []byte(`<article><a href="/first"><h2>First</h2></a></article>`), redirected, nil
		case restored:
			return []byte(`<article><a href="/second"><h2>Second</h2></a></article><a href="?page=3&amp;sort=new">3</a>`), restored, nil
		default:
			return nil, "", fmt.Errorf("unexpected request: %s", req.URL)
		}
	}}
	s := newHTMLSearch(profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Path: "/search/{query}",
		Card: profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
	}}, fetch, nil, false)

	result, err := s.SearchPage(t.Context(), search.Query{Text: "REAL", Page: 2})

	hits, more := result.Hits, result.HasMore
	if err != nil || !more || len(hits) != 1 || hits[0].Title != "Second" {
		t.Fatalf("hits = %+v, has_more = %v, error = %v", hits, more, err)
	}
	if len(requests) != 2 || requests[0] != original || requests[1] != restored {
		t.Fatalf("requests = %q", requests)
	}
}

func TestHTMLSearchPageLinks(t *testing.T) {
	s := newHTMLSearch(profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Path: "/search/{query}",
	}}, nil, nil, false)
	if got := s.urlFor(s.site.Search.Base, search.Query{Text: "A / B", Page: 2}, "").String(); got != "https://demo.test/search/A%20%2F%20B?page=2" {
		t.Fatalf("search URL = %s", got)
	}
	current := "https://demo.test/search?keyword=REAL&page=2"
	for _, tc := range []struct {
		name string
		html string
		more bool
	}{
		{"numeric", `<a href="?keyword=REAL&amp;page=3">3</a>`, true},
		{"rel next", `<link rel="next" href="/search?page=3&amp;keyword=REAL">`, true},
		{"terminal", `<a href="?keyword=REAL&amp;page=1">1</a><span>Next</span>`, false},
		{"different query", `<a href="?keyword=other&amp;page=3">Next</a>`, false},
		{"foreign", `<a href="https://foreign.test/search?keyword=REAL&amp;page=3">Next</a>`, false},
		{"script", `<script>const link = '<a href="?keyword=REAL&amp;page=3">'</script>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := parsePagination(tc.html, current, 2); got != tc.more {
				t.Fatalf("has_more = %v, want %v", got, tc.more)
			}
		})
	}
}

func TestMaccmsSearch(t *testing.T) {
	site := profile.Site{
		ID: "cms", Name: "CMS", Group: "anime",
		Search: profile.SearchSpec{
			Strategy: profile.SearchMaccms,
			Base:     "https://cms.test",
		},
	}
	page := `<ul><li><a href="/vod/123.html" title="Show A"><img src="/cover/1.jpg"></a></li>
<li><a href="/vod/456.html" title="Show B"></a></li></ul>`
	s := newHTMLSearch(site, fakeFetch{pages: map[string]string{
		"https://cms.test/search?wd=foo": page,
	}}, nil, true)
	hits, err := s.Search(context.Background(), search.Query{Text: "foo"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 2 || hits[0].Slug != "123" || hits[0].Title != "Show A" {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestDirect(t *testing.T) {
	d := NewDirect()
	if d.Score("https://cdn.test/v.m3u8?t=1") != 100 {
		t.Fatalf("score")
	}
	m, err := d.Resolve(context.Background(), resolve.Input{URL: "https://cdn.test/v.m3u8"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if m.Provider != "direct" || sourceMasterTest(m) != "https://cdn.test/v.m3u8" {
		t.Fatalf("media = %+v", m)
	}
}

func TestPageSniff(t *testing.T) {
	site := profile.Site{
		ID: "demo", Name: "Demo",
		Search:  profile.SearchSpec{Hosts: []string{"demo.test"}},
		Resolve: profile.ResolveSpec{Strategy: profile.ResolvePage, Referer: "https://{host}/"},
	}
	f := fakeFetch{pages: map[string]string{
		"https://demo.test/page": `<html><title>Demo</title><script>source: "https://cdn.test/v.m3u8"</script></html>`,
	}}
	r, err := newPageResolver(site, f, nil, profile.DefaultStreamPolicy())
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Resolve(context.Background(), inputFor("https://demo.test/page", f))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if sourceMasterTest(m) != "https://cdn.test/v.m3u8" || m.Title != "Demo" {
		t.Fatalf("media = %+v", m)
	}
}

func TestPagePackerAndTemplateFallback(t *testing.T) {
	uuid := "123e4567-e89b-12d3-a456-426614174000"
	idPats := []string{`cdn\.test/([0-9a-f-]{36})/`}
	steps := []profile.ExtractStep{
		{Type: profile.ExtractPacker, Marker: "cdn.test"},
		{Type: profile.ExtractTemplate, URL: "https://cdn.test/{asset_id}/playlist.m3u8", When: profile.WhenEmpty},
	}
	site := profile.Site{
		ID: "pack", Name: "Pack",
		Search: profile.SearchSpec{Hosts: []string{"pack.test"}},
		Resolve: profile.ResolveSpec{
			Strategy:        profile.ResolvePage,
			PageMarker:      "pack.test",
			AssetIDPatterns: &idPats,
			Extract:         &steps,
			Referer:         "https://{host}/",
		},
	}
	page := `<html><head><meta name="generator" content="pack.test"><title>Pack Show</title></head><body>
<script>return p}('0',10,1,'https://cdn.test/` + uuid + `/x'.split('|'))</script>
</body></html>`
	f := fakeFetch{pages: map[string]string{"https://pack.test/p": page}}
	r, err := newPageResolver(site, f, nil, profile.DefaultStreamPolicy())
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Resolve(context.Background(), inputFor("https://pack.test/p", f))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := "https://cdn.test/" + uuid + "/playlist.m3u8"
	if sourceMasterTest(m) != want || m.AssetID != uuid {
		t.Fatalf("master = %q asset_id = %q, want %q / %q", sourceMasterTest(m), m.AssetID, want, uuid)
	}
}

func TestPagePackerPrefersDecodedSubdomainM3U8(t *testing.T) {
	uuid := "681f4c1c-4b68-46e6-85b0-b0f83f1024db"
	idPats := []string{`cdn\.example/([0-9a-f-]{36})/`}
	steps := []profile.ExtractStep{
		{Type: profile.ExtractPacker, Marker: "cdn"},
		{Type: profile.ExtractTemplate, URL: "https://cdn.example/{asset_id}/playlist.m3u8", When: profile.WhenEmpty},
	}
	site := profile.Site{
		ID: "demo", Name: "Demo",
		Search: profile.SearchSpec{Hosts: []string{"media.example"}},
		Resolve: profile.ResolveSpec{
			Strategy:        profile.ResolvePage,
			PageMarker:      "cdn",
			AssetIDPatterns: &idPats,
			Extract:         &steps,
			Referer:         "https://{host}/",
		},
	}
	// 子清晰度写在前面、master playlist.m3u8 写在后面，且带动态子域名 c.cdn.example
	page := `<html><title>DEMO-101</title><body><script>` +
		`return p}('0=\'1://2.3.4/5/720p/6.7\';8=\'1://2.3.4/5/9.7\';',10,10,'source842|https|c|cdn|example|` + uuid + `|video|m3u8|source|playlist'.split('|'))` +
		`</script></body></html>`
	f := fakeFetch{pages: map[string]string{"https://media.example/cn/demo-101": page}}
	r, err := newPageResolver(site, f, nil, profile.DefaultStreamPolicy())
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Resolve(context.Background(), inputFor("https://media.example/cn/demo-101", f))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := "https://c.cdn.example/" + uuid + "/playlist.m3u8"
	if got := sourceMasterTest(m); got != want || m.AssetID != uuid {
		t.Fatalf("master = %q asset_id = %q, want %q (must keep decoded subdomain, prefer playlist.m3u8, and extract AssetID independently)", got, m.AssetID, want)
	}
}

func TestPageDerivesSiblingAssetsFromOGImage(t *testing.T) {
	uuid := "681f4c1c-4b68-46e6-85b0-b0f83f1024db"
	idPats := []string{`cdn\.example/([0-9a-f-]{36})/`}
	steps := []profile.ExtractStep{
		{Type: profile.ExtractPacker, Marker: "cdn"},
		{Type: profile.ExtractTemplate, URL: "https://cdn.example/{asset_id}/playlist.m3u8", When: profile.WhenEmpty},
	}
	site := profile.Site{
		ID: "demo", Name: "Demo",
		Search: profile.SearchSpec{Hosts: []string{"media.example"}},
		Resolve: profile.ResolveSpec{
			Strategy:        profile.ResolvePage,
			PageMarker:      "cdn",
			AssetIDPatterns: &idPats,
			Extract:         &steps,
			Referer:         "https://{host}/",
			Assets: profile.Assets{
				Cover:   "https://assets.example/{slug}/cover-n.jpg",
				Thumb:   "https://assets.example/{slug}/cover-t.jpg",
				Preview: "https://assets.example/{slug}/preview.mp4",
			},
		},
	}
	slug := "demo-114-hd"
	makePage := func(og string) string {
		meta := ""
		if og != "" {
			meta = `<meta property="og:image" content="` + og + `">`
		}
		return `<html><head>` + meta + `<title>DEMO-114</title></head><body><script>` +
			`return p}('0',10,1,'https://cdn.example/` + uuid + `/x'.split('|'))` +
			`</script></body></html>`
	}
	urlStr := "https://media.example/cn/" + slug

	t.Run("derives from cover og:image", func(t *testing.T) {
		f := fakeFetch{pages: map[string]string{
			urlStr: makePage("https://d.cdn.example/" + slug + "/cover-n.jpg"),
		}}
		r, err := newPageResolver(site, f, nil, profile.DefaultStreamPolicy())
		if err != nil {
			t.Fatal(err)
		}
		m, err := r.Resolve(context.Background(), inputFor(urlStr, f))
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if m.Code != "DEMO-114" ||
			m.Cover != "https://d.cdn.example/"+slug+"/cover-n.jpg" ||
			m.Thumb != "https://d.cdn.example/"+slug+"/cover-t.jpg" ||
			m.Preview != "https://d.cdn.example/"+slug+"/preview.mp4" {
			t.Fatalf("assets = code:%q cover:%q thumb:%q preview:%q", m.Code, m.Cover, m.Thumb, m.Preview)
		}
	})

	for _, tc := range []struct{ name, og, wantCover string }{
		{"unrelated og:image", "https://cdn.example/banner.png", "https://cdn.example/banner.png"},
		{"empty og:image", "", "https://assets.example/" + slug + "/cover-n.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeFetch{pages: map[string]string{urlStr: makePage(tc.og)}}
			r, err := newPageResolver(site, f, nil, profile.DefaultStreamPolicy())
			if err != nil {
				t.Fatal(err)
			}
			m, err := r.Resolve(context.Background(), inputFor(urlStr, f))
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if m.Cover != tc.wantCover ||
				m.Thumb != "https://assets.example/"+slug+"/cover-t.jpg" ||
				m.Preview != "https://assets.example/"+slug+"/preview.mp4" {
				t.Fatalf("assets = cover:%q thumb:%q preview:%q", m.Cover, m.Thumb, m.Preview)
			}
		})
	}
}

func TestPageMultiStreamFilterOrderAndTerminal(t *testing.T) {
	excl := []string{`(?i)ads|preview`}
	pref := []string{`(?i)master\.m3u8`}
	selAll := profile.SelectAll
	maxC := 2
	steps := []profile.ExtractStep{
		{Type: profile.ExtractHTML, When: profile.WhenAlways},
		{Type: profile.ExtractScripts, When: profile.WhenEmpty},
	}
	site := profile.Site{
		ID: "multi", Name: "Multi",
		Search: profile.SearchSpec{Hosts: []string{"multi.test"}},
		Resolve: profile.ResolveSpec{
			Strategy: profile.ResolvePage,
			Extract:  &steps,
			Streams: profile.StreamPolicy{
				Exclude:       &excl,
				Prefer:        &pref,
				Select:        &selAll,
				MaxCandidates: &maxC,
			},
		},
	}

	// Case 1: HTML only has excluded ad -> when: empty MUST still run scripts!
	// Scripts has 3 valid streams, 3rd is master.m3u8 -> prefer sort runs BEFORE max_candidates=2 truncation!
	f := fakeFetch{pages: map[string]string{
		"https://multi.test/v1": `<html><script src="/player.js"></script><script>src="https://cdn.test/ads/pre.m3u8"</script></html>`,
		"https://multi.test/player.js": `
			a="https://cdn.test/line1.m3u8";
			b="https://cdn.test/line2.m3u8";
			c="https://cdn.test/master.m3u8";
		`,
	}}
	r, err := newPageResolver(site, f, nil, profile.DefaultStreamPolicy())
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Resolve(context.Background(), inputFor("https://multi.test/v1", f))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if m.StreamMode != profile.SelectAll || len(m.Streams) != 2 {
		t.Fatalf("streams = %+v", m.Streams)
	}
	if m.Streams[0].URL != "https://cdn.test/master.m3u8" || m.Streams[1].URL != "https://cdn.test/line1.m3u8" {
		t.Fatalf("prefer sort before truncate failed: %+v", m.Streams)
	}

	// Case 2: Claimed site has all candidates excluded -> MUST return ErrTerminal (not ErrNotMine)
	f2 := fakeFetch{pages: map[string]string{
		"https://multi.test/v2": `<html><script>src="https://cdn.test/ads/only.m3u8"</script></html>`,
	}}
	r2, _ := newPageResolver(site, f2, nil, profile.DefaultStreamPolicy())
	_, err = r2.Resolve(context.Background(), inputFor("https://multi.test/v2", f2))
	if !resolve.IsTerminal(err) {
		t.Fatalf("expected ErrTerminal when claimed site filters all streams, got %v", err)
	}
}

func TestMaccms(t *testing.T) {
	site := profile.Site{
		ID: "cms", Name: "CMS",
		Search:  profile.SearchSpec{Strategy: profile.SearchMaccms, Base: "https://cms.test"},
		Resolve: profile.ResolveSpec{Strategy: profile.ResolveMaccms, Referer: "https://{host}/"},
	}
	detail := `<html><title>Show</title><img data-original="/cover/1.jpg">
<a href="/vod-play/123/ep2.html">第2集</a><a href="/vod-play/123/ep1.html">第1集</a></html>`
	plays := `{"video_plays":[{"play_data":"https://cdn.test/ep1.m3u8"}]}`
	f := fakeFetch{pages: map[string]string{
		"https://cms.test/vod/123.html":       detail,
		"https://cms.test/_get_plays/123/ep1": plays,
		"https://cdn.test/ep1.m3u8":           "#EXTM3U\n#EXTINF:4,\nseg.ts",
	}}
	r, err := newMaccms(site, f, nil, profile.DefaultStreamPolicy())
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Resolve(context.Background(), inputFor("https://cms.test/vod/123.html", f))
	if err != nil {
		t.Fatalf("detail resolve: %v", err)
	}
	if m.Kind != "series" || len(m.Episodes) != 2 || m.Episodes[0].Num != "1" {
		t.Fatalf("series = %+v", m)
	}
	m2, err := r.Resolve(context.Background(), inputFor("https://cms.test/vod-play/123/ep1.html", f))
	if err != nil {
		t.Fatalf("play resolve: %v", err)
	}
	if sourceMasterTest(m2) != "https://cdn.test/ep1.m3u8" || m2.Slug != "vod-123-ep1" {
		t.Fatalf("media = %+v", m2)
	}
}

func sourceMasterTest(m resolve.Media) string {
	s, ok := m.EffectiveStream()
	if !ok {
		return ""
	}
	return s.URL
}

func TestDirectSlugUsesCanonicalURL(t *testing.T) {
	d := NewDirect()
	resolveURL := func(raw string) resolve.Media {
		t.Helper()
		m, err := d.Resolve(context.Background(), resolve.Input{URL: raw})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := resolveURL("https://cdn.test/one/index.m3u8")
	second := resolveURL("https://cdn.test/two/index.m3u8")
	same := resolveURL("https://CDN.test/one/index.m3u8#player")
	if first.Title != "index.m3u8" || second.Title != first.Title ||
		first.Slug != same.Slug || first.Slug == second.Slug ||
		len(first.Slug) != len(first.Title)+9 || first.Slug[:len(first.Title)+1] != first.Title+"-" {
		t.Fatalf("direct URLs resolved to %+v, %+v, %+v", first, second, same)
	}
}

func TestPageSniffUsesRedirectedPageURL(t *testing.T) {
	r, err := newPageResolver(profile.Site{}, fakeFetch{}, nil, profile.DefaultStreamPolicy())
	if err != nil {
		t.Fatal(err)
	}
	const original = "https://demo.test/start"
	const final = "https://cdn.test/pages/player.html"
	m, err := r.Resolve(context.Background(), resolve.Input{
		URL: original,
		Fetch: func(_ context.Context, raw string) (resolve.Page, error) {
			return resolve.Page{URL: raw, FinalURL: final, Body: []byte(`<script>source: "streams/index.m3u8"</script>`)}, nil
		},
	})
	if err != nil || sourceMasterTest(m) != "https://cdn.test/pages/streams/index.m3u8" {
		t.Fatalf("Resolve = %+v, %v", m, err)
	}
}

func TestHTMLSearchTaxonomy(t *testing.T) {
	cat, err := profile.Load("")
	if err != nil {
		t.Fatal(err)
	}
	site := profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Path: "{prefix}search/{query}", QueryParam: "q",
		Languages: []string{"zh-Hans"},
		Paths: map[string]string{
			"genre": "{prefix}genres/{query}", "studio": "{prefix}studios/{query}",
			"cast": "{prefix}people/{query}", "director": "{prefix}directors/{query}",
		},
		Card: profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
	}}
	for _, tc := range []struct{ kind, query, path, href string }{
		{"genre", "制服", "/cn/genres/%E5%88%B6%E6%9C%8D", "/cn/genres/制服?page=2"},
		{" STUDIO ", "Real Works", "/cn/studios/Real%20Works", "/cn/studios/Real%20Works?page=2"},
		{"cast", "Example Name", "/cn/people/Example%20Name", "?page=2"},
		{"director", "Example", "/cn/directors/Example", "/cn/directors/Example/?page=2"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			first := `<article><a href="/tags/video/real-101"><h2>First</h2></a></article>
<article><a href="/cn/directors"><h2>Directors</h2></a></article>
<article><a href="/cn/genres/制服"><h2>Genre</h2></a></article>`
			for _, category := range []string{"people", "genres", "studios", "directors", "labels", "tags"} {
				first += fmt.Sprintf(`<article><a href="/cn/%s/real-900"><h2>Sidebar</h2></a></article>`, category)
			}
			first += fmt.Sprintf(`<a href="%s">2</a>`, tc.href)
			u := site.Search.Base + tc.path
			s := newHTMLSearch(site, fakeFetch{pages: map[string]string{
				u:             first,
				u + "?page=2": `<article><a href="/cn/real-102"><h2>Second</h2></a></article><a href="?page=1">1</a>`,
			}}, cat, false)
			for page, slug := range []string{"real-101", "real-102"} {
				result, err := s.SearchPage(t.Context(), search.Query{Text: tc.query, Kind: tc.kind, Page: page + 1})
				hits, more := result.Hits, result.HasMore
				if err != nil || more != (page == 0) || len(hits) != 1 || hits[0].Slug != slug {
					t.Fatalf("page %d: hits = %+v, has_more = %v, error = %v", page+1, hits, more, err)
				}
			}
		})
	}
}

func TestHTMLSearchTaxonomyFallback(t *testing.T) {
	const base = "https://demo.test"
	for _, tc := range []struct{ name, path, param, want string }{
		{"path", "/search/{query}", "", "/search/Real%20Works?page=2"},
		{"query parameter", "/search", "q", "/search?page=2&q=Real+Works"},
		{"mixed template", "/search/{query}?q={query}", "", "/search/Real%20Works?page=2&q=Real+Works"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHTMLSearch(profile.Site{Search: profile.SearchSpec{
				Path: tc.path, QueryParam: tc.param, Paths: map[string]string{"genre": "/genres/{query}", "series": ""},
			}}, nil, nil, false)
			for _, kind := range []string{"", "keyword", "studio", "series"} {
				if got := s.urlFor(base, search.Query{Text: "Real Works", Kind: kind, Page: 2}, "").String(); got != base+tc.want {
					t.Errorf("kind %q: URL = %q, want %q", kind, got, base+tc.want)
				}
			}
		})
	}
}

func TestHTMLSearchLanguageBeforeMirror(t *testing.T) {
	cat, err := profile.Load("")
	if err != nil {
		t.Fatal(err)
	}
	site := profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Hosts: []string{"mirror.test", "other.test"},
		Path: "{prefix}search/{query}", Languages: []string{"en", "zh-Hans"},
		Card: profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
	}}
	pages := map[string]string{}
	for _, page := range []int{1, 2, 5, 100} {
		suffix := ""
		if page > 1 {
			suffix = fmt.Sprintf("?page=%d", page)
		}
		var cards strings.Builder
		for i := 1; i <= 12; i++ {
			fmt.Fprintf(&cards, `<article><a href="/cn/real-%d"><h2>简体</h2></a></article>`, (page-1)*12+i)
		}
		pages["https://mirror.test/cn/search/REAL"+suffix] = cards.String()
		pages["https://demo.test/en/search/REAL"+suffix] = `<article><a href="/en/real-9000"><h2>English</h2></a></article>`
		pages["https://other.test/cn/search/REAL"+suffix] = `<article><a href="/cn/real-9001"><h2>Other mirror</h2></a></article>`
	}
	s := newHTMLSearch(site, fakeFetch{pages: pages}, cat, false)
	for _, page := range []int{1, 2, 5, 100} {
		result, err := s.SearchPage(t.Context(), search.Query{Text: "REAL", Page: page, Languages: []string{"ja", "zh-Hans", "en"}})
		if err != nil || result.Lang != "zh-Hans" || len(result.Hits) != 12 {
			t.Fatalf("page %d: result = %+v, err = %v", page, result, err)
		}
		for i, hit := range result.Hits {
			if hit.Lang != result.Lang || hit.Site != "mirror.test" || hit.Slug != fmt.Sprintf("real-%d", (page-1)*12+i+1) {
				t.Fatalf("page %d: unexpected hit %+v", page, hit)
			}
		}
	}
	pages["https://demo.test/en/search/EMPTY"] = pages["https://demo.test/en/search/REAL"]
	pages["https://mirror.test/cn/search/EMPTY"] = ""
	pages["https://demo.test/en/search/FALLBACK"] = pages["https://demo.test/en/search/REAL"]
	for _, tc := range []struct {
		query, lang string
		hits        int
	}{{"EMPTY", "zh-Hans", 0}, {"FALLBACK", "en", 1}} {
		result, err := s.SearchPage(t.Context(), search.Query{Text: tc.query, Languages: []string{"zh-Hans", "en"}})
		if err != nil || result.Lang != tc.lang || len(result.Hits) != tc.hits {
			t.Fatalf("%s: result = %+v, err = %v", tc.query, result, err)
		}
	}
	result, err := s.SearchPage(t.Context(), search.Query{Text: "REAL", Lang: "en", Languages: []string{"zh-Hans"}})
	if err != nil || result.Lang != "en" || len(result.Hits) != 1 || result.Hits[0].Title != "English" {
		t.Fatalf("explicit language: result = %+v, err = %v", result, err)
	}
}

func TestParsePaginationTotalPages(t *testing.T) {
	const base = "https://demo.test/cn/genres/example?sort=views"
	const links = `<a href="?sort=views&amp;page=1">1</a>
<a href="?sort=views&amp;page=2">2</a>
<link rel="next" href="?page=3&amp;sort=views">
<a href="/cn/genres/example?page=186&amp;sort=views">186</a>
<a href="?sort=saved&amp;page=999">Different sort</a>`
	for _, page := range []int{1, 186} {
		more, total := parsePagination(links, fmt.Sprintf("%s&page=%d", base, page), page)
		if total != 186 || more != (page < 186) {
			t.Fatalf("page %d: more = %v, total = %d", page, more, total)
		}
	}
}

func TestHTMLSearchCastSortFilterAndRedirect(t *testing.T) {
	cat, err := profile.Load("")
	if err != nil {
		t.Fatal(err)
	}
	site := profile.Site{Search: profile.SearchSpec{
		Base: "https://demo.test", Path: "{prefix}search/{query}", PageMarker: "results",
		Languages: []string{"zh-Hans", "en"},
		SortParam: "order", Sorts: map[string]string{"views": "popular", "saved": "bookmarks"},
		Filters: map[string]profile.FilterSpec{"hd": {Label: "HD", Value: "hd-only"}},
		Paths:   map[string]string{"cast": "{prefix}people/{query}"},
		Card:    profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
	}}
	const want = "https://demo.test/en/people/Alice?filters=hd-only&order=popular&page=2"
	const cards = `results<article><a href="/en/demo-101"><h2>Result</h2></a></article>`
	q := search.Query{Kind: "cast", Text: "Alice", Page: 2, Lang: "en", Sort: "views", Filter: "hd"}
	s := newHTMLSearch(site, fakeFetch{pages: map[string]string{want: cards}}, cat, false)
	result, err := s.SearchPage(t.Context(), q)
	if err != nil || !result.ServerFiltered || len(result.Hits) != 1 ||
		strings.Join(result.AvailableSorts, ",") != "saved,views" ||
		len(result.AvailableFilters) != 1 || result.AvailableFilters[0].ID != "hd" || result.AvailableFilters[0].Label != "HD" {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	fetch := redirectFetch{getWithURL: func(req transport.Request) ([]byte, string, error) {
		if req.URL != want && req.URL != "https://demo.test/en/people/Missing?page=2" {
			return nil, "", fmt.Errorf("unexpected URL %s", req.URL)
		}
		return []byte(cards), "https://demo.test/en/", nil
	}}
	s = newHTMLSearch(site, fetch, cat, false)
	for _, q := range []search.Query{q, {Kind: "cast", Text: "Missing", Page: 2, Lang: "en"}} {
		result, err := s.SearchPage(t.Context(), q)
		if err != nil || len(result.Hits) != 0 || result.ServerFiltered {
			t.Fatalf("redirect result = %+v, err = %v", result, err)
		}
	}
}

func TestHTMLSearchPreservesYAMLSortAndFilterOrder(t *testing.T) {
	cat, err := profile.Load("")
	if err != nil {
		t.Fatal(err)
	}
	site, err := profile.ParseSite([]byte(`id: demo
name: Demo
group: video
search:
  strategy: html
  base: https://demo.test
  path: "/search/{query}"
  sorts:
    released_at: released_at
    published_at: published_at
    today_views: today_views
    weekly_views: weekly_views
    monthly_views: monthly_views
    views: views
    saved: saved
  filters:
    uncensored:
      label: 无码
      value: uncensored-leak
    subtitled:
      label: 中字
      value: chinese-subtitle
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
    title: '<h2>(.*?)</h2>'
resolve:
  strategy: page
`))
	if err != nil {
		t.Fatalf("ParseSite: %v", err)
	}
	s := newHTMLSearch(site, fakeFetch{pages: map[string]string{
		"https://demo.test/search/test": `<article><a href="/demo-1"><h2>Item</h2></a></article>`,
	}}, cat, false)
	result, err := s.SearchPage(t.Context(), search.Query{Text: "test"})
	if err != nil {
		t.Fatalf("SearchPage: %v", err)
	}
	wantSorts := "released_at,published_at,today_views,weekly_views,monthly_views,views,saved"
	if got := strings.Join(result.AvailableSorts, ","); got != wantSorts {
		t.Fatalf("AvailableSorts = %q, want %q", got, wantSorts)
	}
	var gotFilters []string
	for _, f := range result.AvailableFilters {
		gotFilters = append(gotFilters, f.ID)
	}
	if got := strings.Join(gotFilters, ","); got != "uncensored,subtitled" {
		t.Fatalf("AvailableFilters = %q, want %q", got, "uncensored,subtitled")
	}
}

func TestHTMLSearchKindNotFoundFallsBackToKeywordSearch(t *testing.T) {
	cat, err := profile.Load("")
	if err != nil {
		t.Fatal(err)
	}
	site := profile.Site{Search: profile.SearchSpec{
		Base:      "https://m1.test",
		Hosts:     []string{"m1.test", "m2.test"},
		Path:      "{prefix}search/{query}",
		Paths:     map[string]string{"cast": "{prefix}actresses/{query}"},
		Languages: []string{"zh-Hans", "en"},
		Card:      profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
	}}
	const cards = `<article><a href="/cn/ebwh-285"><h2>EBWH-285 设乐夕日</h2></a></article>`
	var seen []string
	fetch := redirectFetch{getWithURL: func(req transport.Request) ([]byte, string, error) {
		seen = append(seen, req.URL)
		if strings.Contains(req.URL, "/actresses/") {
			return nil, "", apperr.Wrap(apperr.CodeHTTPStatus, "请求失败: "+req.URL, fmt.Errorf("HTTP 404"))
		}
		if req.URL == "https://m1.test/cn/search/%E8%AE%BE%E4%B9%90%E5%A4%95%E6%97%A5" {
			return []byte(cards), req.URL, nil
		}
		return nil, "", apperr.Wrap(apperr.CodeHTTPStatus, "请求失败: "+req.URL, fmt.Errorf("HTTP 404"))
	}}
	s := newHTMLSearch(site, fetch, cat, false)
	res, err := s.SearchPage(t.Context(), search.Query{Kind: "cast", Text: "设乐夕日", Languages: []string{"zh-Hans", "en"}})
	if err != nil {
		t.Fatalf("SearchPage fallback err = %v", err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Code != "EBWH-285" {
		t.Fatalf("unexpected fallback hits: %+v", res.Hits)
	}
	// Verify 404 broke mirror loop (never hit m2.test for actresses).
	for _, u := range seen {
		if strings.Contains(u, "m2.test") {
			t.Fatalf("should not probe secondary mirror after 404: %v", seen)
		}
	}

	// If both taxonomy and fallback return 404, return empty hits with nil error.
	resEmpty, err := s.SearchPage(t.Context(), search.Query{Kind: "cast", Text: "NobodyHere", Languages: []string{"zh-Hans"}})
	if err != nil || len(resEmpty.Hits) != 0 {
		t.Fatalf("all-404 result = %+v, err = %v; want empty nil error", resEmpty, err)
	}
}

func TestHTMLSearchMultiMirrorBudgetPreferredHostAndEmptyStop(t *testing.T) {
	t.Run("single mirror keeps default tries and timeout", func(t *testing.T) {
		var gotReq transport.Request
		fetch := redirectFetch{getWithURL: func(req transport.Request) ([]byte, string, error) {
			gotReq = req
			return []byte(`<article><a href="/v/demo-1"><h2>One</h2></a></article>`), req.URL, nil
		}}
		s := newHTMLSearch(profile.Site{
			ID: "single-budget-test",
			Search: profile.SearchSpec{
				Base: "https://only.test",
				Path: "/search/{query}",
				Card: profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
			},
		}, fetch, nil, false)
		if _, err := s.SearchPage(t.Context(), search.Query{Text: "demo"}); err != nil {
			t.Fatalf("SearchPage: %v", err)
		}
		if gotReq.Tries != 3 || gotReq.Timeout != 30*time.Second {
			t.Fatalf("single-mirror req = (Tries=%d, Timeout=%v), want (3, 30s)", gotReq.Tries, gotReq.Timeout)
		}
	})

	t.Run("multi mirror uses Tries=1 Timeout=10s remembers preferred host and stops on empty 200 OK", func(t *testing.T) {
		var reqs []transport.Request
		fetch := redirectFetch{getWithURL: func(req transport.Request) ([]byte, string, error) {
			reqs = append(reqs, req)
			switch {
			case strings.HasPrefix(req.URL, "https://m1.multi.test/"):
				return nil, "", apperr.Wrap(apperr.CodeHTTPStatus, "503", fmt.Errorf("HTTP 503"))
			case req.URL == "https://m2.multi.test/search/hit":
				return []byte(`MARKER<article><a href="/v/demo-1"><h2>Hit</h2></a></article>`), req.URL, nil
			case req.URL == "https://m2.multi.test/search/empty":
				return []byte(`MARKER<div>no results</div>`), req.URL, nil
			case strings.HasPrefix(req.URL, "https://m3.multi.test/"):
				return []byte(`MARKER<article><a href="/v/demo-3"><h2>ShouldNotHit</h2></a></article>`), req.URL, nil
			default:
				return nil, "", fmt.Errorf("unexpected %s", req.URL)
			}
		}}
		site := profile.Site{
			ID: "multi-budget-pref-test",
			Search: profile.SearchSpec{
				Base:       "https://m1.multi.test",
				Hosts:      []string{"m1.multi.test", "m2.multi.test", "m3.multi.test"},
				Path:       "/search/{query}",
				PageMarker: "MARKER",
				Card:       profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
			},
		}
		s := newHTMLSearch(site, fetch, nil, false)

		// 1st search: m1 fails (503) -> falls back to m2 (succeeds) and remembers m2.
		res, err := s.SearchPage(t.Context(), search.Query{Text: "hit"})
		if err != nil || len(res.Hits) != 1 || res.Hits[0].Site != "m2.multi.test" {
			t.Fatalf("first SearchPage = (%+v, %v)", res, err)
		}
		if len(reqs) != 2 {
			t.Fatalf("first search requests = %d, want 2", len(reqs))
		}
		for _, r := range reqs {
			if r.Tries != 1 || r.Timeout != 10*time.Second {
				t.Fatalf("multi-mirror req = (Tries=%d, Timeout=%v), want (1, 10s)", r.Tries, r.Timeout)
			}
		}

		// 2nd search (empty valid 200 OK with marker): hits preferred host m2 FIRST and stops without probing m1 or m3!
		reqs = nil
		resEmpty, err := s.SearchPage(t.Context(), search.Query{Text: "empty"})
		if err != nil || len(resEmpty.Hits) != 0 {
			t.Fatalf("empty SearchPage = (%+v, %v)", resEmpty, err)
		}
		if len(reqs) != 1 || reqs[0].URL != "https://m2.multi.test/search/empty" {
			t.Fatalf("second search requests = %+v, want only m2.multi.test", reqs)
		}
	})

	t.Run("missing PageMarker fails over to backup mirror", func(t *testing.T) {
		var urls []string
		fetch := redirectFetch{getWithURL: func(req transport.Request) ([]byte, string, error) {
			urls = append(urls, req.URL)
			if strings.HasPrefix(req.URL, "https://parked.test/") {
				return []byte(`<html>parked domain</html>`), req.URL, nil
			}
			return []byte(`MARKER<article><a href="/v/demo-2"><h2>Good</h2></a></article>`), req.URL, nil
		}}
		s := newHTMLSearch(profile.Site{
			ID: "marker-failover-test",
			Search: profile.SearchSpec{
				Base:       "https://parked.test",
				Hosts:      []string{"parked.test", "healthy.test"},
				Path:       "/search/{query}",
				PageMarker: "MARKER",
				Card:       profile.Card{Split: "<article>", Link: `href="([^"]+)"`, Title: `<h2>(.*?)</h2>`},
			},
		}, fetch, nil, false)
		res, err := s.SearchPage(t.Context(), search.Query{Text: "q"})
		if err != nil || len(res.Hits) != 1 || res.Hits[0].Site != "healthy.test" {
			t.Fatalf("marker failover = (%+v, %v)", res, err)
		}
		if len(urls) != 2 {
			t.Fatalf("expected 2 requests (parked -> healthy), got %v", urls)
		}
	})
}
