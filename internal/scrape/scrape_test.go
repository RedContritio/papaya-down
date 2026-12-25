package scrape

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestDecodePacker(t *testing.T) {
	page := `<script>eval(function(p,a,c,k,e,d){return p}('0',10,1,'https://cdn.test/a.m3u8'.split('|'),0,{}))</script>`
	got := DecodePacker(page, "cdn.test")
	if got != "https://cdn.test/a.m3u8" {
		t.Fatalf("decoded = %q", got)
	}
	if DecodePacker(page, "not-there") != "" {
		t.Fatalf("marker should filter blocks")
	}
}

func TestExtractStreamID(t *testing.T) {
	uuid := "123e4567-e89b-12d3-a456-426614174000"
	page := `{"m3u8":"https://cdn.test/` + uuid + `/playlist.m3u8"}`
	got := ExtractStreamID(page, "", []string{`cdn\.test/([0-9a-f-]{36})/`})
	if got != uuid {
		t.Fatalf("stream id = %q", got)
	}
	if ExtractStreamID("no id here", "", nil) != "" {
		t.Fatalf("unexpected stream id")
	}
}

func TestFindM3U8AndTitle(t *testing.T) {
	page := `<html><head><title>  Demo &amp; Show </title>
	<meta property="og:image" content="https://img.test/c.jpg"></head>
	<body><script>source: "https://cdn.test/v.m3u8"</script></body></html>`
	if got := FindM3U8(page, nil, "https://demo.test/page"); got != "https://cdn.test/v.m3u8" {
		t.Fatalf("m3u8 = %q", got)
	}
	if got := PageTitle(page); got != "Demo & Show" {
		t.Fatalf("title = %q", got)
	}
	if got := OGImage(page); got != "https://img.test/c.jpg" {
		t.Fatalf("og image = %q", got)
	}
}

func TestExtractStreamsNamedGroupsAndBudget(t *testing.T) {
	re := regexp.MustCompile(`(?:(?P<label>线路\d+)[^"'<>]{0,20}["'](?P<url>(?:https?:)?//[^"'<>]+\.m3u8)["']|NOURL_BRANCH)`)
	text := `NOURL_BRANCH 线路1:"https://a.test/1.m3u8" 线路2:"//b.test/2.m3u8"`
	budget := 10
	got, hitLimit := ExtractStreams(text, "https://site.test/watch", []*regexp.Regexp{re}, "html", &budget)
	if hitLimit || len(got) != 2 {
		t.Fatalf("got=%+v hitLimit=%v", got, hitLimit)
	}
	if got[0].Label != "线路1" || got[0].URL != "https://a.test/1.m3u8" ||
		got[1].Label != "线路2" || got[1].URL != "https://b.test/2.m3u8" {
		t.Fatalf("extracted = %+v", got)
	}

	// Shared budget cap
	smallBudget := 1
	got2, hit2 := ExtractStreams(`"https://a.test/1.m3u8" "https://a.test/2.m3u8"`, "https://site.test/", nil, "html", &smallBudget)
	if !hit2 || len(got2) != 1 {
		t.Fatalf("budget cap failed: got=%+v hit=%v", got2, hit2)
	}
}

func TestParseDetailInfoCustomLanguage(t *testing.T) {
	labels := map[string]map[string]string{
		"ko": {"release_date": "개봉일", "code": "품번", "title": "제목"},
	}
	page := `<div>개봉일: 2026-01-02</div><div>품번: KO-001</div><div>제목: 테스트</div>`
	got := ParseDetailInfo(page, labels, []string{"zh-Hans", "en"})
	if got.ReleaseDate != "2026-01-02" || got.Code != "KO-001" || got.Title != "테스트" {
		t.Fatalf("custom lang DetailInfo = %+v", got)
	}
}

func TestResolveURL(t *testing.T) {
	cases := map[string]string{
		"/a/b":         "https://demo.test/a/b",
		"//cdn.test/x": "https://cdn.test/x",
		"rel":          "https://demo.test/dir/rel",
	}
	base := "https://demo.test/dir/page"
	for ref, want := range cases {
		if got := ResolveURL(base, ref); got != want {
			t.Fatalf("ResolveURL(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestCleanCast(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  []string
	}{
		{"Alex Chen (Chen Alex), Lin Wei (Wei Lin), Sam Park", []string{"Chen Alex", "Wei Lin", "Sam Park"}},
		{"Alice (1998)", []string{"Alice"}},
		{"Bob (alias: Old)", []string{"Bob"}},
		{"Mina（ Mina Lee ）、Alice｜Mina Lee, Alice (1998), Bob（alias：Old）", []string{"Mina Lee", "Alice", "Bob"}},
	} {
		if got := CleanCast(tc.input); !slices.Equal(got, tc.want) {
			t.Errorf("CleanCast(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestParseDetailInfoStopsAtBlockBoundaryAndMarkers(t *testing.T) {
	labels := map[string]map[string]string{
		"zh-Hans": {
			"release_date": "发行日期",
			"code":         "编号",
			"title":        "标题",
			"cast":         "演员",
			"genres":       "类型",
			"studio":       "发行商",
			"director":     "导演",
		},
		"en": {
			"release_date": "Release date",
			"code":         "Code",
			"title":        "Title",
			"cast":         "Cast",
			"genres":       "Genre",
			"studio":       "Studio",
			"director":     "Director",
		},
	}
	order := []string{"zh-Hans", "en"}

	t.Run("missing director row", func(t *testing.T) {
		page := `
<div class="text-secondary">
  <span>发行日期:</span>
  <time datetime="2025-02-27T00:00:00+08:00" class="font-medium">2025-02-27</time>
</div>
<div class="text-secondary">
  <span>编号:</span>
  <span class="font-medium">DEMO-202</span>
</div>
<div class="text-secondary">
  <span>标题:</span>
  <span class="font-medium">Demo Title Alex Chen</span>
</div>
<div class="text-secondary">
  <span>演员:</span>
  <a href="/cn/people/a">Alex Chen</a>
</div>
<div class="text-secondary">
  <span>类型:</span>
  <a href="/cn/genres/a">Drama</a>,
  <a href="/cn/genres/b">Sci-Fi</a>
</div>
<div class="text-secondary">
  <span>发行商:</span>
  <a href="/cn/studios/acme" class="font-medium">ACME</a>
</div>
<div class="text-secondary">
  <span>标签:</span>
  <a href="/cn/labels/classic">Classic</a>
</div>
<div x-init="$nextTick(() => { let containerWidth = 10 })">trailing</div>`

		got := ParseDetailInfo(page, labels, order)
		if got.ReleaseDate != "2025-02-27" || got.Cast != "Alex Chen" || got.Studio != "ACME" || got.Director != "" {
			t.Fatalf("ParseDetailInfo = %+v", got)
		}
		if wantGenres := []string{"Drama", "Sci-Fi"}; !slices.Equal(SplitList(got.Genres), wantGenres) {
			t.Fatalf("genres = %q, want %q", got.Genres, wantGenres)
		}
	})

	t.Run("empty studio div does not bleed", func(t *testing.T) {
		page := `<div><span>发行日期:</span> 2025-02-27</div><div><span>发行商:</span></div><div>Related</div>`
		got := ParseDetailInfo(page, labels, order)
		if got.Studio != "" {
			t.Fatalf("Studio = %q, want empty", got.Studio)
		}
	})

	t.Run("plain text fallback stops at trailing label markers", func(t *testing.T) {
		if got := ParseDetailInfo("发行商: ACME 标签: Classic", labels, order); got.Studio != "ACME" {
			t.Fatalf("zh Studio = %q, want ACME", got.Studio)
		}
		if got := ParseDetailInfo("Studio: ACME Label: Classic", labels, order); got.Studio != "ACME" {
			t.Fatalf("en Studio = %q, want ACME", got.Studio)
		}
	})

	t.Run("handles long cast list beyond 6KB", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`<div><span>发行日期:</span> 2026-06-06</div><div><span>演员:</span> `)
		for i := 0; i < 60; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(`<a href="https://example.invalid/very/long/person/path/name/index.html" class="font-medium">Actor Example</a>`)
		}
		b.WriteString(`</div><div><span>类型:</span> <a href="/g/1">Drama</a>, <a href="/g/2">Series</a></div><div><span>发行商:</span> <a href="/m/1">DEMO</a></div>`)
		if b.Len() <= 6000 {
			t.Fatalf("fixture length %d must exceed 6000", b.Len())
		}
		got := ParseDetailInfo(b.String(), labels, order)
		if got.Studio != "DEMO" || !slices.Equal(SplitList(got.Genres), []string{"Drama", "Series"}) {
			t.Fatalf("long list ParseDetailInfo = %+v", got)
		}
	})
}
