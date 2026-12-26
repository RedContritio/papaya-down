package profile

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const demoYAML = `id: demo
name: Demo
group: video
group_name: Videos
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  sort_param: order
  sorts:
    views: popular
  filter_param: flags
  filters:
    hd:
      label: HD
      value: hd-only
    legacy_flag: flag-val
  card:
    split: 'class="card"'
    link: 'href="([^"]+)"'
resolve:
  strategy: page
  referer: "https://{host}/"
`

const cmsYAML = `id: cms
name: CMS
group: shows
search:
  strategy: maccms
  base: https://cms.example
resolve:
  strategy: maccms
`

func TestParseSite(t *testing.T) {
	s, err := ParseSite([]byte(demoYAML))
	if err != nil {
		t.Fatalf("ParseSite: %v", err)
	}
	if s.ID != "demo" || s.Group != "video" || s.GroupName != "Videos" || s.Search.Strategy != SearchHTML {
		t.Fatalf("site = %+v", s)
	}
	if len(s.Search.Hosts) != 1 || s.Search.Hosts[0] != "demo.example" {
		t.Fatalf("hosts = %v", s.Search.Hosts)
	}

	if s.Search.SortParam != "order" || s.Search.Sorts["views"] != "popular" ||
		s.Search.FilterParam != "flags" || s.Search.Filters["hd"].Value != "hd-only" || s.Search.Filters["hd"].Label != "HD" ||
		s.Search.Filters["legacy_flag"].Value != "flag-val" {
		t.Fatalf("search options = %+v", s.Search)
	}
	if strings.Join(s.Search.SortOrder, ",") != "views" {
		t.Fatalf("SortOrder = %v, want [views]", s.Search.SortOrder)
	}
	if strings.Join(s.Search.FilterOrder, ",") != "hd,legacy_flag" {
		t.Fatalf("FilterOrder = %v, want [hd legacy_flag]", s.Search.FilterOrder)
	}

	ordered, err := ParseSite([]byte(`id: ordered
name: Ordered
group: video
search:
  strategy: html
  hosts: [ordered.example]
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
    split: 'class="card"'
    link: 'href="([^"]+)"'
resolve:
  strategy: page
`))
	if err != nil {
		t.Fatalf("ParseSite ordered: %v", err)
	}
	wantSorts := "released_at,published_at,today_views,weekly_views,monthly_views,views,saved"
	if got := strings.Join(ordered.Search.SortOrder, ","); got != wantSorts {
		t.Fatalf("SortOrder = %q, want %q", got, wantSorts)
	}
	if got := strings.Join(ordered.Search.FilterOrder, ","); got != "uncensored,subtitled" {
		t.Fatalf("FilterOrder = %q, want %q", got, "uncensored,subtitled")
	}

	if _, err := ParseSite([]byte("id: Bad ID\nresolve: {strategy: page}\n")); err == nil {
		t.Fatalf("expected invalid id error")
	}
	if _, err := ParseSite([]byte("id: x\nsearch: {strategy: html, hosts: [x.com]}\nresolve: {strategy: page}\n")); err == nil {
		t.Fatalf("expected html missing card error")
	}
	if _, err := ParseSite([]byte("id: x\nresolve: {strategy: direct}\n")); err == nil {
		t.Fatalf("expected direct strategy error")
	}
	if _, err := ParseSite([]byte("id: x\nresolve: {strategy: hls-sniff}\n")); err == nil {
		t.Fatalf("expected legacy hls-sniff strategy rejected")
	}
	if _, err := ParseSite([]byte("id: x\nresolve: {strategy: packer}\n")); err == nil {
		t.Fatalf("expected legacy packer strategy rejected")
	}
	if _, err := ParseSite([]byte("id: x\nresolve: {strategy: nope}\n")); err == nil {
		t.Fatalf("expected unknown strategy error")
	}
}

func TestResolveSchemaStrictAndMerge(t *testing.T) {
	valid := `id: multi
name: Multi
group: video
resolve:
  strategy: page
  page_marker: "player"
  asset_id_patterns:
    - 'cdn\.example/([0-9a-f-]{36})/'
  extract:
    - type: packer
      marker: "cdn.example"
    - type: template
      url: "https://cdn.example/{asset_id}/playlist.m3u8"
      when: empty
    - type: scripts
      limit: 6
      when: empty
  streams:
    exclude: []
    prefer:
      - '(?i)master\.m3u8'
    select: all
    max_candidates: 16
`
	site, err := ParseSite([]byte(valid))
	if err != nil {
		t.Fatalf("valid site failed: %v", err)
	}
	if site.Resolve.Strategy != ResolvePage || len(site.Resolve.EffectiveExtract()) != 3 ||
		len(site.Resolve.EffectiveAssetIDPatterns()) != 1 {
		t.Fatalf("parsed resolve = %+v", site.Resolve)
	}

	// Merge: site explicit exclude: [] MUST clear global exclude; omitted include/ignore_query_params inherit global
	globalExclude := []string{`(?i)ads`}
	globalInclude := []string{`(?i)m3u8`}
	globalIgnore := []string{"token"}
	global := StreamPolicy{
		Exclude:           &globalExclude,
		Include:           &globalInclude,
		IgnoreQueryParams: &globalIgnore,
	}
	eff, err := MergeStreamPolicy(global, site.Resolve.Streams)
	if err != nil {
		t.Fatalf("MergeStreamPolicy: %v", err)
	}
	if len(eff.Exclude) != 0 {
		t.Fatalf("site exclude: [] did not clear global exclude: %v", eff.Exclude)
	}
	if len(eff.Include) != 1 || eff.Include[0] != `(?i)m3u8` {
		t.Fatalf("omitted include did not inherit global: %v", eff.Include)
	}
	if len(eff.IgnoreQueryParams) != 1 || eff.IgnoreQueryParams[0] != "token" {
		t.Fatalf("omitted ignore_query_params did not inherit global: %v", eff.IgnoreQueryParams)
	}
	if eff.Select != SelectAll || eff.MaxCandidates != 16 {
		t.Fatalf("merged select=%q max=%d", eff.Select, eff.MaxCandidates)
	}

	// Round-trip YAML preserves explicit exclude: []
	marshaled, err := yaml.Marshal(site.Resolve.Streams)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded StreamPolicy
	if err := yaml.Unmarshal(marshaled, &reloaded); err != nil {
		t.Fatalf("roundtrip unmarshal: %v", err)
	}
	if reloaded.Exclude == nil || len(*reloaded.Exclude) != 0 {
		t.Fatalf("roundtrip lost explicit empty exclude: %#v", reloaded.Exclude)
	}

	badCases := map[string]string{
		"legacy packer_marker":     "id: x\nresolve:\n  packer_marker: foo\n",
		"legacy master":            "id: x\nresolve:\n  master: https://a/b.m3u8\n",
		"resolve null":             "id: x\nresolve: null\n",
		"exclude null":             "id: x\nresolve:\n  streams:\n    exclude: null\n",
		"exclude element null":     "id: x\nresolve:\n  streams:\n    exclude: [null]\n",
		"max_candidates float":     "id: x\nresolve:\n  streams:\n    max_candidates: 1.9\n",
		"max_candidates out range": "id: x\nresolve:\n  streams:\n    max_candidates: 99\n",
		"empty extract":            "id: x\nresolve:\n  extract: []\n",
		"extract unknown field":    "id: x\nresolve:\n  extract:\n    - { type: html, limit: 2 }\n",
		"template missing url":     "id: x\nresolve:\n  extract:\n    - { type: template }\n",
		"maccms with extract":      "id: x\nsearch: { strategy: maccms, base: https://a.test }\nresolve:\n  strategy: maccms\n  extract:\n    - { type: html }\n",
		"asset_id no capture":      "id: x\nresolve:\n  asset_id_patterns: ['foo']\n",
		"bad regex":                "id: x\nresolve:\n  streams:\n    exclude: ['[unclosed']\n",
		"bad select":               "id: x\nresolve:\n  streams:\n    select: best\n",
	}
	for name, body := range badCases {
		if _, err := ParseSite([]byte(body)); err == nil {
			t.Errorf("case %q: expected error, got nil", name)
		}
	}
}

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "demo.yaml"), demoYAML)
	writeFile(t, filepath.Join(dir, "cms.yml"), cmsYAML)
	writeFile(t, filepath.Join(dir, "bad.yaml"), "id: bad\nresolve: {strategy: nope}\n")

	cat, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cat.Sites) != 2 || len(cat.Errors) != 1 {
		t.Fatalf("sites=%d errors=%d %+v", len(cat.Sites), len(cat.Errors), cat.Errors)
	}
	if s, ok := cat.Site("demo"); !ok || s.Name != "Demo" {
		t.Fatalf("demo lookup failed")
	}
	if s, ok := cat.SiteForHost("www.demo.example"); !ok || s.ID != "demo" {
		t.Fatalf("host match failed: %+v %v", s, ok)
	}
	if _, ok := cat.SiteForHost("unknown.com"); ok {
		t.Fatalf("unexpected host match")
	}
	if cat.DefaultHost(mustSite(t, cat, "demo")) != "demo.example" {
		t.Fatalf("default host wrong")
	}
	if cat.LangPrefix("zh-Hans") != "cn" || cat.LangName("ja") != "日本語" {
		t.Fatalf("languages not loaded")
	}
	if cat.Render("https://{host}/{query}", map[string]string{"host": "x", "query": "y"}) != "https://x/y" {
		t.Fatalf("render failed")
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	res, err := store.ImportYAML([]byte(demoYAML), false)
	if err != nil {
		t.Fatalf("ImportYAML: %v", err)
	}
	if res.ID != "demo" || res.File != "demo.yaml" || res.Replaced {
		t.Fatalf("result = %+v", res)
	}
	if _, err := store.ImportYAML([]byte(demoYAML), false); err == nil {
		t.Fatalf("expected conflict")
	}
	res, err = store.ImportYAML([]byte(demoYAML), true)
	if err != nil || !res.Replaced {
		t.Fatalf("overwrite: %+v %v", res, err)
	}
	if _, ok := store.Catalog().Site("demo"); !ok {
		t.Fatalf("site not loaded")
	}

	blob, err := store.ExportZip()
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	if !zipHas(t, blob, "demo.yaml") {
		t.Fatalf("zip missing demo.yaml")
	}

	if err := store.Delete("demo"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := store.Catalog().Site("demo"); ok {
		t.Fatalf("site still present")
	}
	if err := store.Delete("demo"); err == nil {
		t.Fatalf("expected delete error")
	}
}

func TestImportZip(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("nested/cms.yaml")
	_, _ = w.Write([]byte(cmsYAML))
	_ = zw.Close()

	results := store.ImportZip(buf.Bytes(), false)
	if len(results) != 1 || results[0].ID != "cms" || results[0].Error != "" {
		t.Fatalf("results = %+v", results)
	}
	if _, ok := store.Catalog().Site("cms"); !ok {
		t.Fatalf("cms not loaded")
	}
	if duplicate := store.ImportZip(buf.Bytes(), false); len(duplicate) != 1 || duplicate[0].Error == "" {
		t.Fatalf("duplicate import = %+v", duplicate)
	}
	if replaced := store.ImportZip(buf.Bytes(), true); len(replaced) != 1 || !replaced[0].Replaced || replaced[0].Error != "" {
		t.Fatalf("overwritten import = %+v", replaced)
	}
}

func mustSite(t *testing.T, cat *Catalog, id string) Site {
	t.Helper()
	s, ok := cat.Site(id)
	if !ok {
		t.Fatalf("missing site %s", id)
	}
	return s
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func zipHas(t *testing.T, blob []byte, name string) bool {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name == name {
			return true
		}
	}
	return false
}

func TestImportByParsedID(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(dir, "renamed.yml")
	writeFile(t, alias, demoYAML)
	writeFile(t, filepath.Join(dir, ".site-staged.tmp"), "incomplete")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportYAML([]byte(demoYAML), false); err == nil {
		t.Fatal("import overwrote an existing parsed ID")
	}
	res, err := store.ImportYAML([]byte(demoYAML), true)
	if err != nil || !res.Replaced {
		t.Fatalf("overwrite = %+v, %v", res, err)
	}
	if _, err := os.Stat(alias); !os.IsNotExist(err) {
		t.Fatalf("renamed site still exists: %v", err)
	}
	cat := store.Catalog()
	if len(cat.Sites) != 1 || len(cat.Errors) != 0 {
		t.Fatalf("catalog = %+v", cat)
	}
}

func TestConcurrentImportWithoutOverwrite(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := store.ImportYAML([]byte(demoYAML), false)
			results <- err
		}()
	}
	if first, second := <-results, <-results; (first == nil) == (second == nil) {
		t.Fatalf("expected one successful import, got %v and %v", first, second)
	}
}

func TestImportOverwritesCaseVariantFilename(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "DEMO.YAML"), demoYAML)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.ImportYAML([]byte(demoYAML), true)
	if err != nil || !res.Replaced {
		t.Fatalf("overwrite = %+v, %v", res, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || len(store.Catalog().Sites) != 1 {
		t.Fatalf("directory entries = %v, %v, catalog = %+v", entries, err, store.Catalog())
	}
}

func TestStoreDeleteRemovesAllFilesWithID(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"demo.yaml", "duplicate.YML", "other-name.yml"} {
		writeFile(t, filepath.Join(dir, name), demoYAML)
	}
	writeFile(t, filepath.Join(dir, "keep.yaml"), cmsYAML)
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Catalog().Site("demo"); ok {
		t.Fatal("deleted site is still in the catalog")
	}
	mustSite(t, store.Catalog(), "cms")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep.yaml" {
		t.Fatalf("remaining entries = %v, %v", entries, err)
	}
}

func TestImportZIPRejectsCorruptArchive(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("PK\x03\x04truncated")
	if results, err := store.ImportZIP(corrupt, true); err == nil || len(results) != 0 {
		t.Fatalf("ImportZIP = %+v, %v", results, err)
	}
	if results := store.ImportZip(corrupt, true); len(results) != 1 || results[0].Error == "" {
		t.Fatalf("ImportZip = %+v", results)
	}
}

func TestImportZIPReportsUnreadableEntry(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	entry, err := zw.CreateHeader(&zip.FileHeader{Name: "demo.yaml", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte(demoYAML)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := bytes.Replace(archive.Bytes(), []byte("name: Demo"), []byte("name: Test"), 1)
	results, err := store.ImportZIP(data, true)
	if !errors.Is(err, zip.ErrChecksum) || len(results) != 1 || results[0].Error == "" {
		t.Fatalf("ImportZIP = %+v, %v", results, err)
	}
	if _, ok := store.Catalog().Site("demo"); ok {
		t.Fatal("corrupt entry was imported")
	}
}

func TestExamplePackValidates(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "packs", "example.yaml"))
	if err != nil {
		t.Fatalf("read example.yaml: %v", err)
	}
	s, err := ParseSite(data)
	if err != nil {
		t.Fatalf("example.yaml failed strict ParseSite: %v", err)
	}
	if s.ID != "example" || s.Resolve.Strategy != ResolvePage {
		t.Fatalf("unexpected example site: %+v", s)
	}
}

func TestParseSiteRejectsExtractCodeNullAndInvalidSearchRegexes(t *testing.T) {
	cases := []struct {
		name      string
		yaml      string
		wantField string
	}{
		{
			name:      "extract_code null",
			yaml:      "id: demo\nextract_code: null\nresolve:\n  strategy: page\n",
			wantField: "extract_code",
		},
		{
			name:      "extract_code tilde null",
			yaml:      "id: demo\nextract_code: ~\nresolve:\n  strategy: page\n",
			wantField: "extract_code",
		},
		{
			name: "invalid search.card.link",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  card:
    split: "<article>"
    link: 'href="([unclosed"'
resolve:
  strategy: page
`,
			wantField: "search.card.link",
		},
		{
			name: "invalid search.card.title",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
    title: '(unclosed'
resolve:
  strategy: page
`,
			wantField: "search.card.title",
		},
		{
			name: "invalid search.card.cover",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
    cover: '[bad'
resolve:
  strategy: page
`,
			wantField: "search.card.cover",
		},
		{
			name: "invalid search.card.preview",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
    preview: '[bad'
resolve:
  strategy: page
`,
			wantField: "search.card.preview",
		},
		{
			name: "invalid search.card.duration",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
    duration: '[bad'
resolve:
  strategy: page
`,
			wantField: "search.card.duration",
		},
		{
			name: "invalid search.filters.hd.match",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  filters:
    hd:
      label: HD
      match: '[unclosed'
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
resolve:
  strategy: page
`,
			wantField: "search.filters.hd.match",
		},
		{
			name: "unbalanced parens in search.filters.hd.match",
			yaml: `id: demo
search:
  strategy: html
  hosts: [demo.example]
  path: "/search/{query}"
  filters:
    hd:
      label: HD
      match: 'foo)(bar'
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
resolve:
  strategy: page
`,
			wantField: "search.filters.hd.match",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseSite([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantField)
			}
			if !strings.Contains(err.Error(), tc.wantField) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantField)
			}
		})
	}
}

func TestShouldExtractCodeDefaultsAndExplicit(t *testing.T) {
	pageDefault, err := ParseSite([]byte(demoYAML))
	if err != nil || !pageDefault.ShouldExtractCode() {
		t.Fatalf("page default ShouldExtractCode = %v, err = %v", pageDefault.ShouldExtractCode(), err)
	}
	pageFalse, err := ParseSite([]byte("extract_code: false\n" + demoYAML))
	if err != nil || pageFalse.ShouldExtractCode() {
		t.Fatalf("page explicit false ShouldExtractCode = %v, err = %v", pageFalse.ShouldExtractCode(), err)
	}
	cmsDefault, err := ParseSite([]byte(cmsYAML))
	if err != nil || cmsDefault.ShouldExtractCode() {
		t.Fatalf("maccms default ShouldExtractCode = %v, err = %v", cmsDefault.ShouldExtractCode(), err)
	}
	cmsTrue, err := ParseSite([]byte("extract_code: true\n" + cmsYAML))
	if err != nil || !cmsTrue.ShouldExtractCode() {
		t.Fatalf("maccms explicit true ShouldExtractCode = %v, err = %v", cmsTrue.ShouldExtractCode(), err)
	}
}
