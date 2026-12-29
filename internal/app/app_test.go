package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/platform"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	sites, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{StateDir: dir, ConfigPath: filepath.Join(dir, "config.yaml"), Sites: sites})
}

func testSiteYAML(id string) []byte {
	return fmt.Appendf(nil, "id: %s\nname: Test Site\ngroup: fixtures\nsearch:\n  strategy: none\nresolve:\n  strategy: page\n", id)
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireAppError(t *testing.T, err error, code apperr.Code) {
	t.Helper()
	if err == nil || apperr.CodeOf(err) != code {
		t.Fatalf("error = %v, want code %q", err, code)
	}
}

func requireImportedSite(t *testing.T, view SitesImportView, id string) {
	t.Helper()
	if len(view.Results) != 1 || view.Results[0].ID != id || view.Results[0].Error != "" {
		t.Fatalf("import results = %+v, want successful import of %q", view.Results, id)
	}
	if len(view.Sites) != 1 || view.Sites[0].ID != id || !view.Sites[0].Enabled || len(view.SiteErrors) != 0 {
		t.Fatalf("sites = %+v, site errors = %+v", view.Sites, view.SiteErrors)
	}
}

func TestSearchPagination(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/REAL":
			http.Redirect(w, r, "/en/search/REAL?"+r.URL.RawQuery, http.StatusFound)
		case "/en/search/REAL":
			switch r.URL.Query().Get("page") {
			case "":
				_, _ = io.WriteString(w, `<article><a href="../real-101"><h2>First</h2></a></article><a href="/en/search/REAL?page=2">2</a>`)
			case "2":
				_, _ = io.WriteString(w, `<article><a href="../real-102"><h2>Second</h2></a></article>`)
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t)
	a.opts.Client = client
	pack := fmt.Appendf(nil, `id: fixture
name: Fixture
group: fixtures
search:
  strategy: html
  base: %s
  path: /search/{query}
  card:
    split: '<article>'
    link: 'href="([^"]+)"'
    title: '<h2>(.*?)</h2>'
resolve:
  strategy: page
`, upstream.URL)
	if _, err := a.ImportSiteBytes("fixture.yaml", pack, false); err != nil {
		t.Fatal(err)
	}
	var wantHistory []SearchHistoryItem
	for _, tc := range []struct {
		requested int
		page      int
		more      bool
		slug      string
		provider  string
	}{
		{0, 1, true, "real-101", ""},
		{2, 2, false, "real-102", ""},
		{1, 1, true, "real-101", "fixture"},
		{2, 2, false, "real-102", "fixture"},
	} {
		resp, err := a.Search(context.Background(), SearchReq{Q: "REAL", Group: "fixtures", Provider: tc.provider, Page: tc.requested})
		if err != nil || resp.Page != tc.page || resp.HasMore != tc.more || len(resp.Sections) != 1 {
			t.Fatalf("search response = %+v, error = %v", resp, err)
		}
		section := resp.Sections[0]
		if section.Error != "" || section.HasMore != tc.more || len(section.Results) != 1 ||
			section.Results[0].URL != upstream.URL+"/en/"+tc.slug {
			t.Fatalf("section = %+v", section)
		}
		if tc.requested == 0 {
			history := a.ListSearchHistory()
			if len(history) != 1 || history[0].Query != "REAL" || history[0].Group != "fixtures" {
				t.Fatalf("initial search history = %+v", history)
			}
			wantHistory = a.RecordSearchHistory("Another query", "fixtures", "")
		} else if history := a.ListSearchHistory(); !slices.Equal(history, wantHistory) {
			t.Fatalf("paginated search history = %+v, want %+v", history, wantHistory)
		}
	}
}

func TestImportSiteBytes(t *testing.T) {
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	entry, err := zw.Create("bundled.yml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(testSiteYAML("bundled")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, filename, id string
		data               []byte
		errorText          string
	}{
		{"YAML", "uploaded.yaml", "uploaded", testSiteYAML("uploaded"), ""},
		{"ZIP", "bundle.zip", "bundled", archive.Bytes(), ""},
		{"empty", "uploaded.yaml", "", nil, "上传内容为空"},
		{"unsupported extension", "uploaded.txt", "", testSiteYAML("uploaded"), "不支持的文件类型"},
		{"oversize", "uploaded.yaml", "", make([]byte, 8<<20+1), "文件超过 8 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			view, err := a.ImportSiteBytes(tc.filename, tc.data, false)
			if tc.id == "" {
				requireAppError(t, err, apperr.CodeInvalidInput)
				if !strings.Contains(apperr.MessageOf(err), tc.errorText) {
					t.Fatalf("error = %v, want message containing %q", err, tc.errorText)
				}
				if sites := a.SitesList().Sites; len(sites) != 0 {
					t.Fatalf("rejected upload added sites: %+v", sites)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			requireImportedSite(t, view, tc.id)
		})
	}
}

func TestImportSitePath(t *testing.T) {
	a := newTestApp(t)
	path := filepath.Join(a.StateDir(), "import.yml")
	writeTestFile(t, path, testSiteYAML("local"))
	directory := filepath.Join(a.StateDir(), "directory.yaml")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Chdir(a.StateDir())
	for _, tc := range []struct{ name, path, errorText string }{
		{"relative", filepath.Base(path), "需要绝对路径"},
		{"directory", directory, "这是一个目录"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.ImportSitePath(tc.path, true)
			requireAppError(t, err, apperr.CodeInvalidInput)
			if !strings.Contains(apperr.MessageOf(err), tc.errorText) {
				t.Fatalf("error = %v, want message containing %q", err, tc.errorText)
			}
		})
	}
	view, err := a.ImportSitePath(path, false)
	if err != nil {
		t.Fatal(err)
	}
	requireImportedSite(t, view, "local")
}

func TestSitesLifecycle(t *testing.T) {
	a := newTestApp(t)
	data := testSiteYAML("fixture")
	if _, err := a.ImportSiteBytes("import.yaml", data, false); err != nil {
		t.Fatal(err)
	}
	list := a.SitesList()
	if list.Dir != a.opts.Sites.Dir() || len(list.SiteErrors) != 0 || len(list.Sites) != 1 {
		t.Fatalf("unexpected site listing: %+v", list)
	}
	site := list.Sites[0]
	if site.ID != "fixture" || site.Name != "Test Site" || site.Group != "fixtures" || !site.Enabled || site.Priority != 50 {
		t.Fatalf("unexpected site: %+v", site)
	}
	foundGroup := false
	for _, group := range list.Groups {
		if group.ID == "fixtures" && slices.Equal(group.Sites, []string{"fixture"}) {
			foundGroup = true
		}
	}
	if !foundGroup {
		t.Fatalf("missing fixture group membership: %+v", list.Groups)
	}

	enabled, priority := false, 12
	updated, err := a.UpdateSite("fixture", &enabled, &priority)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Sites) != 1 || updated.Sites[0].ID != "fixture" || updated.Sites[0].Enabled || updated.Sites[0].Priority != priority {
		t.Fatalf("updated sites = %+v", updated.Sites)
	}
	saved, err := config.Load(a.opts.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if on, rank := saved.EffectiveSite("fixture"); on || rank != priority {
		t.Fatalf("persisted site = (%v, %d), want (false, %d)", on, rank, priority)
	}
	_, err = a.UpdateSite("missing", &enabled, &priority)
	requireAppError(t, err, apperr.CodeNotFound)

	blob, err := a.ExportSites()
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.File) != 1 || archive.File[0].Name != "fixture.yaml" {
		t.Fatalf("unexpected exported ZIP entries: %v", archive.File)
	}
	entry, err := archive.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(entry)
	closeErr := entry.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read ZIP entry: %v, close: %v", readErr, closeErr)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("exported YAML = %q, want %q", got, data)
	}

	deleted, err := a.DeleteSite("fixture")
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted.Sites) != 0 || len(a.SitesList().Sites) != 0 {
		t.Fatalf("deleted site still listed: %+v", deleted.Sites)
	}
	if _, err := os.Stat(filepath.Join(list.Dir, "fixture.yaml")); !os.IsNotExist(err) {
		t.Fatalf("stat deleted site: %v, want file not found", err)
	}
	saved, err = config.Load(a.opts.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved.SiteOverride("fixture"); ok {
		t.Fatal("deleted site override remains in config.yaml")
	}
	_, err = a.DeleteSite("fixture")
	requireAppError(t, err, apperr.CodeNotFound)
}

func TestUpdateSettingsPersistsAndClearsPageCache(t *testing.T) {
	a := newTestApp(t)
	a.opts.Config.Server.Token = "test-token"
	a.pages.Set("page", cachedPage{HTML: "cached"}, time.Hour)
	download := a.opts.Config.Download
	download.OutDir = filepath.Join(a.StateDir(), "downloads")
	download.MaxTasks = 3
	cache := config.Cache{PageTTLMinutes: 0, CoverTTLMinutes: 15}
	searchCfg := config.Search{PrefetchPages: 3}
	selftestMinutes, resume := 23, true

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	view, err := a.UpdateSettings(ctx, SettingsPatch{
		Download: &download, Search: &searchCfg, Cache: &cache, SelftestMinutes: &selftestMinutes, ResumeOnStart: &resume,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Settings == nil || view.Settings.Server.Token != "" || a.MaxTasks() != 3 || a.OutDirAbs() != download.OutDir || view.Settings.Search.PrefetchPages != 3 {
		t.Fatalf("unexpected runtime settings: %+v", view.Settings)
	}
	saved, err := config.Load(a.opts.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Download != download || saved.Search != searchCfg || saved.Cache != cache || saved.SelftestMinutes != selftestMinutes ||
		saved.ResumeOnStart != resume || saved.Server.Token != "test-token" {
		t.Fatalf("unexpected persisted settings: %+v", saved)
	}
	// Verify disabling prefetch (0) and clamping (>3) persist cleanly.
	zeroPrefetch := config.Search{PrefetchPages: 0}
	if view, err = a.UpdateSettings(ctx, SettingsPatch{Search: &zeroPrefetch}); err != nil || view.Settings.Search.PrefetchPages != 0 {
		t.Fatalf("UpdateSettings prefetch=0: view=%+v err=%v", view.Settings, err)
	}
	highPrefetch := config.Search{PrefetchPages: 9}
	if view, err = a.UpdateSettings(ctx, SettingsPatch{Search: &highPrefetch}); err != nil || view.Settings.Search.PrefetchPages != config.MaxSearchPrefetchPages {
		t.Fatalf("UpdateSettings prefetch=9: view=%+v err=%v", view.Settings, err)
	}
	if _, ok := a.pages.Get("page"); ok {
		t.Fatal("disabling page caching retained an existing entry")
	}
}

func TestPageCache(t *testing.T) {
	cache := newPageCache(4)
	want := cachedPage{HTML: "cached", FinalURL: "https://example.com/redirected"}
	cache.Set("page", want, time.Hour)
	if got, ok := cache.Get("page"); !ok || got != want {
		t.Fatalf("cache hit = (%v, %v), want %v", got, ok, want)
	}
	cache.items["expired"] = pageCacheEntry{cachedPage: cachedPage{HTML: "stale"}, expires: time.Unix(0, 0)}
	if got, ok := cache.Get("expired"); ok || got != (cachedPage{}) {
		t.Fatalf("expired entry = (%v, %v), want miss", got, ok)
	}
	if _, ok := cache.items["expired"]; ok {
		t.Fatal("expired entry stayed in cache")
	}
	cache.Set("other", cachedPage{HTML: "another page"}, time.Hour)
	cache.Clear()
	for _, key := range []string{"page", "other"} {
		if got, ok := cache.Get(key); ok || got != (cachedPage{}) {
			t.Fatalf("entry %q after clear = (%v, %v), want miss", key, got, ok)
		}
	}
}

func TestSelftestPersistence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	a := New(Options{StateDir: dir})
	want := map[string]any{
		"sites":   map[string]any{},
		"failing": []string{},
		"running": false,
	}
	if got := a.SelftestStatus(); !reflect.DeepEqual(got, want) {
		t.Fatalf("initial selftest status = %#v, want %#v", got, want)
	}

	sites := map[string]any{"fixture": map[string]any{"ok": false}}
	a.saveSelftest(map[string]any{
		"checked_at": "2026-01-02 03:04:05",
		"sites":      sites,
		"failing":    []string{"fixture"},
		"running":    true,
	})
	if _, err := os.Stat(filepath.Join(dir, "selftest.json")); err != nil {
		t.Fatal(err)
	}
	want = map[string]any{
		"checked_at": "2026-01-02 03:04:05",
		"sites":      sites,
		"failing":    []any{"fixture"},
		"running":    false,
	}
	a.loadSelftest()
	if _, ok := a.selfData["running"]; ok {
		t.Fatal("loading selftest.json retained the previous run's running flag")
	}
	reopened := New(Options{StateDir: dir})
	for _, instance := range []*App{a, reopened} {
		got := instance.SelftestStatus()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("loaded selftest status = %#v, want %#v", got, want)
		}
		got["checked_at"] = "changed"
		if !reflect.DeepEqual(instance.SelftestStatus(), want) {
			t.Fatal("changing the returned status changed the stored snapshot")
		}
	}
}

func TestStartResumesLoadedPausedTasks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.json")
	writeTestFile(t, path, []byte(`{"version":1,"tasks":[
		{"id":"resumable","status":"paused","phase":"paused","media":{"kind":"video"}},
		{"id":"no-media","status":"paused","phase":"paused"},
		{"id":"complete","status":"done","phase":"done","media":{"kind":"video"}}
	]}`))

	tasks := task.New(func() int { return 1 })
	if err := tasks.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tasks.Stop)
	if loaded, ok := tasks.Get("resumable"); !ok || loaded.Status != task.StatusPaused {
		t.Fatalf("loaded task = %+v, found = %v, want paused task", loaded, ok)
	}

	cfg := config.Default()
	cfg.ResumeOnStart = true
	cfg.SelftestMinutes = 0
	a := New(Options{Config: cfg, StateDir: dir, Tasks: tasks})
	a.Start(context.Background())
	t.Cleanup(a.Close)

	for _, expected := range []struct {
		id     string
		status task.Status
	}{
		{"resumable", task.StatusQueued},
		{"no-media", task.StatusPaused},
		{"complete", task.StatusDone},
	} {
		got, ok := tasks.Get(expected.id)
		if !ok || got.Status != expected.status {
			t.Errorf("task %q = (%q, found %v), want %q", expected.id, got.Status, ok, expected.status)
		}
	}
}

func TestCheckPath(t *testing.T) {
	a := newTestApp(t)
	dir := t.TempDir()

	t.Run("writable directory", func(t *testing.T) {
		got, err := a.CheckPath(dir)
		if err != nil || !got.OK || got.Path != dir || got.Free < 0 || got.WillCreate || got.Error != "" {
			t.Fatalf("CheckPath(%q) = (%+v, %v), want writable directory with nonnegative free bytes", dir, got, err)
		}
	})
	t.Run("nonexistent child under writable ancestor", func(t *testing.T) {
		child := filepath.Join(dir, "new-a", "new-b")
		got, err := a.CheckPath(child)
		if err != nil || !got.OK || got.Path != child || got.Free < 0 || !got.WillCreate || got.Error != "" {
			t.Fatalf("CheckPath(%q) = (%+v, %v), want will_create=true", child, got, err)
		}
		if _, statErr := os.Stat(child); !os.IsNotExist(statErr) {
			t.Fatalf("CheckPath must not create %q (stat err=%v)", child, statErr)
		}
	})
	t.Run("file path rejected", func(t *testing.T) {
		filePath := filepath.Join(dir, "regular.txt")
		writeTestFile(t, filePath, []byte("x"))
		got, err := a.CheckPath(filePath)
		if err != nil || got.OK || got.Error == "" {
			t.Fatalf("CheckPath(%q) = (%+v, %v), want ok=false", filePath, got, err)
		}
	})
	t.Run("relative path", func(t *testing.T) {
		t.Chdir(dir)
		got, err := a.CheckPath(".")
		if err == nil || apperr.CodeOf(err) != apperr.CodeInvalidInput {
			t.Fatalf("CheckPath(%q) = (%+v, %v), want invalid_input", ".", got, err)
		}
	})
}

func TestCreateDir(t *testing.T) {
	a := newTestApp(t)
	dir := t.TempDir()

	got, err := a.CreateDir(dir, "木瓜下载")
	want := filepath.Join(dir, "木瓜下载")
	if err != nil || got != want {
		t.Fatalf("CreateDir = (%q, %v), want (%q, nil)", got, err, want)
	}
	if st, statErr := os.Stat(want); statErr != nil || !st.IsDir() {
		t.Fatalf("created dir stat failed: (%v, %v)", st, statErr)
	}
	// Duplicate
	_, err = a.CreateDir(dir, "木瓜下载")
	requireAppError(t, err, apperr.CodeInvalidInput)
	// Invalid names
	for _, bad := range []string{"", "  ", ".", "..", "a/b", `a\b`, "a\x00b"} {
		_, err = a.CreateDir(dir, bad)
		requireAppError(t, err, apperr.CodeInvalidInput)
	}
	// Missing parent
	_, err = a.CreateDir(filepath.Join(dir, "missing"), "sub")
	requireAppError(t, err, apperr.CodeNotFound)
}

func TestListDir(t *testing.T) {
	a := newTestApp(t)
	dir := t.TempDir()
	for _, name := range []string{"zeta", ".hidden", "alpha"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(dir, "file.txt"), []byte("file"))
	want := platform.DirListing{
		Path: dir, Parent: filepath.Dir(dir),
		Entries: []platform.DirEntry{
			{Name: "alpha", Path: filepath.Join(dir, "alpha")},
			{Name: "zeta", Path: filepath.Join(dir, "zeta")},
		},
	}
	got, err := a.ListDir(dir)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListDir(%q) = (%+v, %v), want %+v", dir, got, err, want)
	}
	_, err = a.ListDir(filepath.Join(dir, "missing"))
	requireAppError(t, err, apperr.CodeNotFound)
}

func TestMediaRejectsNonPublicTargets(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "true")
	a := newTestApp(t)
	ctx := context.Background()
	for _, host := range []string{
		"localhost", "LOCALHOST.", "127.23.0.1", "10.0.0.1", "172.16.0.1", "192.168.0.1",
		"169.254.0.1", "0.2.3.4", "[::1]", "[fc00::1]", "[fe80::1%25lo0]", "[::ffff:127.0.0.1]",
	} {
		t.Run(host, func(t *testing.T) {
			rawURL := "http://" + host + "/private.m3u8"
			_, _, err := a.FetchCover(ctx, rawURL, "")
			requireAppError(t, err, apperr.CodeInvalidInput)
			_, err = a.OpenPreview(ctx, rawURL, "", "", "", "")
			requireAppError(t, err, apperr.CodeInvalidInput)
			_, err = a.Resolve(ctx, ResolveReq{URL: rawURL})
			requireAppError(t, err, apperr.CodeInvalidInput)
		})
	}
}

func TestFetchCoverRejectsUnsafeLegacyCache(t *testing.T) {
	a := newTestApp(t)
	const rawURL = "https://1.1.1.1/cover"
	cfg := a.configSnapshot()
	dir := filepath.Join(cfg.CacheDir(a.StateDir()), "cover")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, urlCacheKey(rawURL)+".img"), []byte("<script>alert(1)</script>"))
	_, _, err := a.FetchCover(context.Background(), rawURL, "")
	requireAppError(t, err, apperr.CodeInvalidInput)
}

func TestCoverContentTypeAVIF(t *testing.T) {
	body := []byte("\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1avif")
	if got, err := coverContentType(body); err != nil || got != "image/avif" {
		t.Fatalf("cover type = %q, %v", got, err)
	}
}

const videoHeader = "\x00\x00\x00\x18ftypisom\x00\x00\x00\x00isommp42"

func TestPreviewCacheIncludesURLHash(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, videoHeader+r.URL.Path)
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{StateDir: t.TempDir(), Client: client})
	for _, suffix := range []string{"/first", "/second", "/first"} {
		rawURL := upstream.URL + suffix
		ctx := context.Background()
		preview, err := a.OpenPreview(ctx, rawURL, "../same slug", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if preview.File == nil {
			preview.Stream(ctx, io.Discard)
		}
		preview.Close()
		cfg := a.configSnapshot()
		path := filepath.Join(cfg.CacheDir(a.StateDir()), "preview", urlCacheKey(rawURL)+"-same_slug.mp4")
		body, err := os.ReadFile(path)
		if err != nil || string(body) != videoHeader+suffix {
			t.Fatalf("invalid preview for %s: %v", suffix, err)
		}
	}
}

func TestTaskSnapshotsOutputDirectory(t *testing.T) {
	cfg := config.Default()
	cfg.Download.OutDir = filepath.Join(t.TempDir(), "original")
	a := New(Options{Config: cfg, Tasks: task.New(nil)})
	job := a.makeTask(resolve.Media{}, CreateTasksReq{})
	if job.PartsKey == "" || job.PartsKey != job.ID {
		t.Fatalf("task parts key = %q, want ID %q", job.PartsKey, job.ID)
	}
	next := cfg.Download
	next.OutDir = filepath.Join(t.TempDir(), "updated")
	if _, err := a.UpdateSettings(context.Background(), SettingsPatch{Download: &next}); err != nil {
		t.Fatal(err)
	}
	got, _ := a.opts.Tasks.Get(job.ID)
	if got.OutDir != cfg.OutDirAbs() || got.OutDir == a.OutDirAbs() {
		t.Fatalf("task outdir = %q, current outdir = %q", got.OutDir, a.OutDirAbs())
	}
}

func TestCanceledSelftestKeepsPriorResult(t *testing.T) {
	a := newTestApp(t)
	a.selfRunning = true
	a.selfData = map[string]any{"checked_at": "previous"}
	a.saveSelftest(a.selfData)
	before, err := os.ReadFile(a.selfPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.runSelftest(ctx)
	if got := a.SelftestStatus(); got["running"] != false || got["checked_at"] != "previous" {
		t.Fatalf("selftest status = %v", got)
	}
	if after, err := os.ReadFile(a.selfPath); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("persisted result changed: %s, %v", after, err)
	}
}

func TestCreateTasksLimit(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "")
	cfg := config.Default()
	cfg.Download.Limit = 17
	mgr := task.New(nil)
	a := New(Options{Config: cfg, StateDir: t.TempDir(), Tasks: mgr})
	zero, negative := 0, -2
	for i, tc := range []struct {
		name  string
		limit *int
		want  int
	}{
		{"omitted", nil, 17},
		{"explicit zero", &zero, 0},
		{"negative", &negative, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := a.CreateTasks(context.Background(), CreateTasksReq{URL: fmt.Sprintf("https://1.1.1.1/video-%d.m3u8", i), Limit: tc.limit})
			if err != nil || len(res.Created) != 1 {
				t.Fatalf("CreateTasks = %+v, %v", res, err)
			}
			job, ok := mgr.Get(res.Created[0]["id"])
			if !ok || job.Limit != tc.want {
				t.Fatalf("task = %+v, want limit %d", job, tc.want)
			}
		})
	}
}

func TestCreateTasksConcurrentRetry(t *testing.T) {
	mgr := task.New(nil)
	a := New(Options{StateDir: t.TempDir(), Tasks: mgr})
	req := CreateTasksReq{URLs: []string{"https://1.1.1.1/first.m3u8", "https://1.1.1.1/second.m3u8"}, ClientRequestID: "submission"}
	start := make(chan struct{})
	var wg sync.WaitGroup
	responses := make([]CreateTasksResp, 8)
	for i := range responses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := a.CreateTasks(context.Background(), req)
			if err != nil {
				t.Error(err)
			}
			responses[i] = res
		}()
	}
	close(start)
	wg.Wait()
	for _, res := range responses {
		if len(res.Created) != 2 || !reflect.DeepEqual(res, responses[0]) {
			t.Fatalf("retry returned %+v, first response %+v", res, responses[0])
		}
	}
	if got := len(mgr.List()); got != 2 {
		t.Fatalf("queued %d tasks, want 2", got)
	}
}

func TestCreateTasksRetryAfterPartialCancellation(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			cancel()
			return
		}
		_, _ = io.WriteString(w, `<html><title>Second</title><script>source: "https://1.1.1.1/second.m3u8"</script></html>`)
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(nil)
	a := New(Options{StateDir: t.TempDir(), Client: client, Tasks: mgr})
	req := CreateTasksReq{URLs: []string{upstream.URL + "/first.m3u8", upstream.URL + "/page"}, ClientRequestID: "submission"}
	if _, err := a.CreateTasks(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("first attempt error = %v", err)
	}
	jobs := mgr.List()
	if len(jobs) != 1 {
		t.Fatalf("first attempt queued %d tasks, want 1", len(jobs))
	}
	res, err := a.CreateTasks(context.Background(), req)
	if err != nil || len(res.Created) != 2 || res.Created[0]["id"] != jobs[0].ID || len(mgr.List()) != 2 {
		t.Fatalf("retry = %+v, %v, queued %+v", res, err, mgr.List())
	}
}

func TestTaskRunnerPublicTargets(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "")
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	media, err := json.Marshal(resolve.Media{
		Meta: map[string]any{"sources": map[string]string{"master": upstream.URL + "/video.m3u8"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	job := &task.Task{ID: "task", Media: media, OutDir: t.TempDir()}
	run := TaskRunner(client, task.New(nil), nil)
	requireAppError(t, run(context.Background(), job).Err, apperr.CodeInvalidInput)
	if n := hits.Load(); n != 0 {
		t.Fatalf("loopback received %d requests", n)
	}
}

func TestPageFetcherCachesFinalURL(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/initial" {
			http.Redirect(w, r, "/directory/final", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "redirected page")
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{StateDir: t.TempDir(), Client: client})
	fetch := a.pageFetcher(a.catalog(), profile.Site{}, false, false, false)
	for range 2 {
		page, err := fetch(context.Background(), upstream.URL+"/initial")
		if err != nil || page.URL != upstream.URL+"/initial" ||
			page.FinalURL != upstream.URL+"/directory/final" || string(page.Body) != "redirected page" {
			t.Fatalf("page = %+v, %v", page, err)
		}
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("upstream received %d requests, want 2", n)
	}
}

func TestResumePersistedTaskWithLegacyParts(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	mux := http.NewServeMux()
	mux.HandleFunc("/playlist.m3u8", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:1,\nseg.m4s\n#EXT-X-ENDLIST\n")
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	master := upstream.URL + "/playlist.m3u8"
	dir := t.TempDir()
	sum := sha1.Sum([]byte(master))
	parts := filepath.Join(dir, "legacy", "parts", fmt.Sprintf("auto_%x", sum[:4]))
	if err := os.MkdirAll(parts, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(parts, "00000_init.mp4"), []byte("legacy-init|"))
	writeTestFile(t, filepath.Join(parts, urltool.SegName(0, upstream.URL+"/seg.m4s")), []byte("legacy-segment|"))
	path := filepath.Join(dir, "tasks.json")
	writeTestFile(t, path, fmt.Appendf(nil, `{"version":1,"tasks":[{"id":"legacy","status":"paused","outdir":%q,"media":{"slug":"legacy","meta":{"sources":{"master":%q}}}}]}`, dir, master))

	tasks := task.New(nil)
	if err := tasks.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	defer tasks.Stop()
	if loaded, ok := tasks.Get("legacy"); !ok || loaded.Status != task.StatusPaused || loaded.PartsKey != "" {
		t.Fatalf("loaded task = %+v, found = %v", loaded, ok)
	}
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tasks.SetRunner(TaskRunner(client, tasks, nil))
	if n := tasks.ResumePaused(); n != 1 {
		t.Fatalf("ResumePaused() = %d, want 1", n)
	}
	tasks.Pump()

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		job, _ := tasks.Get("legacy")
		switch job.Status {
		case task.StatusDone:
			body, err := os.ReadFile(job.Out)
			if err != nil || string(body) != "legacy-init|legacy-segment|" || job.Cached != 1 {
				t.Fatalf("output = %q, cached = %d, error = %v", body, job.Cached, err)
			}
			return
		case task.StatusError, task.StatusPaused:
			t.Fatalf("resume failed: %+v", job)
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("resume timed out: %+v", job)
		}
	}
}

func TestProxyHLSPlaylistAndSegment(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			if got := r.Header.Get("Referer"); got != "https://media.example/" {
				t.Errorf("master Referer = %q", got)
			}
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,URI=\"audio/en.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n1080p/video.m3u8\n")
		case "/1080p/video.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4,\nvideo0.jpeg\n#EXT-X-ENDLIST\n")
		case "/1080p/video0.jpeg":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0x47, 0x40, 0x11, 0x10, 0x00})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	client, err := transport.New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{StateDir: t.TempDir(), Client: client})

	master, err := a.ProxyHLSPlaylist(t.Context(), upstream.URL+"/master.m3u8", "https://media.example/")
	if err != nil {
		t.Fatalf("ProxyHLSPlaylist master: %v", err)
	}
	ms := string(master)
	if !strings.Contains(ms, "playlist?referer=") || !strings.Contains(ms, url.QueryEscape(upstream.URL+"/1080p/video.m3u8")) ||
		!strings.Contains(ms, url.QueryEscape(upstream.URL+"/audio/en.m3u8")) {
		t.Fatalf("rewritten master = %q", ms)
	}

	media, err := a.ProxyHLSPlaylist(t.Context(), upstream.URL+"/1080p/video.m3u8", "https://media.example/")
	if err != nil {
		t.Fatalf("ProxyHLSPlaylist media: %v", err)
	}
	md := string(media)
	if !strings.Contains(md, `URI="segment?`) || !strings.Contains(md, url.QueryEscape(upstream.URL+"/1080p/key.bin")) ||
		!strings.Contains(md, url.QueryEscape(upstream.URL+"/1080p/init.mp4")) ||
		!strings.Contains(md, url.QueryEscape(upstream.URL+"/1080p/video0.jpeg")) {
		t.Fatalf("rewritten media = %q", md)
	}

	stream, err := a.OpenHLSSegment(t.Context(), upstream.URL+"/1080p/video0.jpeg", "https://media.example/", "")
	if err != nil {
		t.Fatalf("OpenHLSSegment: %v", err)
	}
	defer stream.Close()
	body, _ := io.ReadAll(stream.Reader)
	if stream.ContentType != "video/mp2t" || len(body) != 5 || body[0] != 0x47 {
		t.Fatalf("segment = type:%q body:%x", stream.ContentType, body)
	}

	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "0")
	if _, err := a.ProxyHLSPlaylist(t.Context(), upstream.URL+"/master.m3u8", ""); err == nil {
		t.Fatal("expected SSRF block for private URL")
	}
}

func TestCreateTasksRetryRecreatesDeletedTask(t *testing.T) {
	mgr := task.New(nil)
	a := New(Options{StateDir: t.TempDir(), Tasks: mgr})
	req := CreateTasksReq{
		URLs:            []string{"https://1.1.1.1/first.m3u8", "invalid-url"},
		ClientRequestID: "partial-submission",
	}
	submit := func() string {
		t.Helper()
		res, err := a.CreateTasks(context.Background(), req)
		if err != nil || len(res.Created) != 1 || len(res.Failed) != 1 {
			t.Fatalf("CreateTasks = %+v, %v", res, err)
		}
		return res.Created[0]["id"]
	}
	deleted := submit()
	if err := a.DeleteTask(deleted, false); err != nil {
		t.Fatal(err)
	}
	recreated := submit()
	if _, ok := mgr.Get(recreated); !ok || recreated == deleted {
		t.Fatalf("recreated task = %q, deleted task = %q, exists = %v", recreated, deleted, ok)
	}
	if replay := submit(); replay != recreated || len(mgr.List()) != 1 {
		t.Fatalf("replay = %q, want %q, tasks = %+v", replay, recreated, mgr.List())
	}
}

func TestTaskRunnerRetryDoesNotOverwriteReclaimedOutput(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "playlist.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\npart.ts\n#EXT-X-ENDLIST\n")
		case "part.ts":
			_, _ = io.WriteString(w, r.URL.Path)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(nil)
	defer mgr.Stop()
	mgr.SetRunner(TaskRunner(client, mgr, nil))
	dir := t.TempDir()
	waitDone := func(id string) task.Task {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			job, _ := mgr.Get(id)
			switch job.Status {
			case task.StatusDone:
				return job
			case task.StatusError, task.StatusPaused:
				t.Fatalf("task %s failed: %+v", id, job)
			}
			select {
			case <-ticker.C:
			case <-deadline.C:
				t.Fatalf("task %s did not finish: %+v", id, job)
			}
		}
	}
	start := func(id string) task.Task {
		t.Helper()
		raw, err := json.Marshal(resolve.Media{Slug: "shared", Meta: map[string]any{
			"sources": map[string]string{"master": upstream.URL + "/" + id + "/playlist.m3u8"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		mgr.Add(&task.Task{ID: id, PartsKey: id, OutDir: dir, Jobs: 1, Media: raw})
		mgr.Pump()
		return waitDone(id)
	}
	first := start("first")
	moved := first.Out + ".moved"
	if err := os.Rename(first.Out, moved); err != nil {
		t.Fatal(err)
	}
	second := start("second")
	if second.Out != first.Out || !mgr.HasOtherTaskOutput(first.ID, first.Out) {
		t.Fatalf("second task did not reclaim %s: %+v", first.Out, second)
	}
	if err := mgr.Retry(first.ID); err != nil {
		t.Fatal(err)
	}
	retried := waitDone(first.ID)
	if retried.Out == second.Out || retried.Out == moved {
		t.Fatalf("retried output = %q", retried.Out)
	}
	for path, want := range map[string]string{second.Out: "/second/part.ts", retried.Out: "/first/part.ts", moved: "/first/part.ts"} {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != want {
			t.Fatalf("%s = %q, want %q, error = %v", path, body, want, err)
		}
	}
}

func TestTaskLivePlaylistDoneTSFallback(t *testing.T) {
	mgr := task.New(nil)
	defer mgr.Stop()
	a := New(Options{StateDir: t.TempDir(), Tasks: mgr})
	tsPath := filepath.Join(t.TempDir(), "video.ts")
	if err := os.WriteFile(tsPath, []byte("ts-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr.Add(&task.Task{
		ID:     "ts-done",
		Status: task.StatusDone,
		Out:    tsPath,
		Total:  10,
	})
	body, err := a.TaskLivePlaylist(context.Background(), "ts-done")
	if err != nil {
		t.Fatalf("TaskLivePlaylist(ts-done) = %v", err)
	}
	text := string(body)
	if !strings.Contains(text, "#EXT-X-ENDLIST") || !strings.Contains(text, "\nstream\n") {
		t.Fatalf("unexpected TS VOD playlist:\n%s", text)
	}
}

func TestBookmarks(t *testing.T) {
	a := newTestApp(t)
	if list := a.ListBookmarks(); list == nil || len(list) != 0 {
		t.Fatalf("initial bookmarks = %#v", list)
	}
	for _, query := range []string{"   ", strings.Repeat("猫", 121)} {
		_, _, err := a.AddBookmark(AddBookmarkReq{Query: query})
		requireAppError(t, err, apperr.CodeInvalidInput)
	}

	first, list, err := a.AddBookmark(AddBookmarkReq{Query: "  Example  ", Kind: " CAST ", Group: " Main "})
	if err != nil || first.ID == "" || first.Query != "Example" || first.Label != first.Query ||
		first.Kind != "cast" || first.Group != "Main" || first.CreatedAt <= 0 || !reflect.DeepEqual(list, []Bookmark{first}) {
		t.Fatalf("added bookmark = %+v, list = %+v, err = %v", first, list, err)
	}
	list[0] = Bookmark{}

	other, _, err := a.AddBookmark(AddBookmarkReq{Query: "example", Kind: "unknown", Group: "other"})
	if err != nil || other.ID == first.ID || other.Kind != "keyword" {
		t.Fatalf("second bookmark = %+v, err = %v", other, err)
	}

	updated, list, err := a.AddBookmark(AddBookmarkReq{Query: "EXAMPLE", Label: "  New label  ", Kind: " CAST ", Group: "main"})
	if err != nil || updated.ID != first.ID || updated.Label != "New label" || updated.Kind != "cast" ||
		updated.CreatedAt < first.CreatedAt || !reflect.DeepEqual(list, []Bookmark{updated, other}) {
		t.Fatalf("updated bookmark = %+v, list = %+v, err = %v", updated, list, err)
	}
	a.ListBookmarks()[0] = Bookmark{}

	reopened := New(a.opts)
	if got := reopened.ListBookmarks(); !reflect.DeepEqual(got, list) {
		t.Fatalf("reopened bookmarks = %+v, want %+v", got, list)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := reopened.Bootstrap(ctx).Bookmarks; !reflect.DeepEqual(got, list) {
		t.Fatalf("bootstrap bookmarks = %+v, want %+v", got, list)
	}

	remaining, err := reopened.DeleteBookmark(updated.ID)
	if err != nil || !reflect.DeepEqual(remaining, []Bookmark{other}) {
		t.Fatalf("remaining bookmarks = %+v, err = %v", remaining, err)
	}
	_, err = reopened.DeleteBookmark(updated.ID)
	requireAppError(t, err, apperr.CodeNotFound)
	remaining, err = reopened.DeleteBookmark(other.ID)
	if err != nil || remaining == nil || len(remaining) != 0 {
		t.Fatalf("remaining bookmarks = %#v, err = %v", remaining, err)
	}
	if got := New(a.opts).ListBookmarks(); got == nil || len(got) != 0 {
		t.Fatalf("reopened bookmarks after deletion = %#v", got)
	}
}

func TestBookmarksQuarantineCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bookmarks.json")
	writeTestFile(t, path, []byte(`[{"query":`))
	a := New(Options{StateDir: dir})
	if list := a.ListBookmarks(); list == nil || len(list) != 0 {
		t.Fatalf("bookmarks after quarantine = %#v", list)
	}
	backups, err := filepath.Glob(path + ".corrupt.*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("quarantined files = %v, err = %v", backups, err)
	}
	if _, _, err := a.AddBookmark(AddBookmarkReq{Query: "New bookmark"}); err != nil {
		t.Fatal(err)
	}
}

func TestBookmarksLimit(t *testing.T) {
	a := newTestApp(t)
	var oldest Bookmark
	for i := 0; i <= maxBookmarks; i++ {
		query := fmt.Sprintf("query %d", i)
		bookmark, list, err := a.AddBookmark(AddBookmarkReq{Query: query, Label: strings.Repeat("猫", 121)})
		if err != nil || bookmark.Label != strings.Repeat("猫", 120) || len(list) != min(i+1, maxBookmarks) || !reflect.DeepEqual(list[0], bookmark) {
			t.Fatalf("add %q: bookmark = %+v, count = %d, err = %v", query, bookmark, len(list), err)
		}
		if i == 0 {
			oldest = bookmark
		}
	}
	_, err := a.DeleteBookmark(oldest.ID)
	requireAppError(t, err, apperr.CodeNotFound)
}

func TestBookmarksFrecencyOrdering(t *testing.T) {
	a := newTestApp(t)
	now := time.Now().UnixMilli()
	dayMs := int64(24 * time.Hour / time.Millisecond)

	// Seed 3 bookmarks:
	// - oldFrequent: used heavily 21 days ago (3 half-lives -> decayed to ~1/8)
	// - steady: used moderately yesterday
	// - seriesTag: series kind, touched via keyword search
	a.bookmarks = []Bookmark{
		{ID: "old", Query: "OldFav", Label: "OldFav", Kind: "cast", Group: "jav", CreatedAt: now - 30*dayMs, Score: 4.0, LastUsedAt: now - 21*dayMs},
		{ID: "steady", Query: "Steady", Label: "Steady", Kind: "studio", Group: "jav", CreatedAt: now - 10*dayMs, Score: 2.5, LastUsedAt: now - 1*dayMs},
		{ID: "series", Query: "CAWB", Label: "CAWB", Kind: "series", Group: "jav", CreatedAt: now - 5*dayMs, Score: 1.0, LastUsedAt: now - 5*dayMs},
	}
	if err := a.saveBookmarks(a.bookmarks); err != nil {
		t.Fatal(err)
	}

	got := a.ListBookmarks()
	if got[0].ID != "steady" || got[1].ID != "series" || got[2].ID != "old" {
		t.Fatalf("initial frecency order = [%s %s %s], want [steady series old]", got[0].ID, got[1].ID, got[2].ID)
	}

	// Searching CAWB in keyword mode matches the series bookmark and boosts its score above steady after 3 uses.
	for i := 0; i < 3; i++ {
		if !a.touchBookmarkAt("cawb", "jav", "keyword", now+int64(i)) {
			t.Fatalf("touchBookmarkAt CAWB (%d) returned false", i)
		}
	}
	got = a.ListBookmarks()
	if got[0].ID != "series" || got[1].ID != "steady" || got[2].ID != "old" {
		t.Fatalf("after touching series order = [%s %s %s], want [series steady old]", got[0].ID, got[1].ID, got[2].ID)
	}

	// Unmatched query does not touch anything.
	if a.touchBookmarkAt("unknown", "jav", "keyword", now+10) {
		t.Fatalf("unexpected match for unknown bookmark")
	}

	// Persisted order and score survive reopen.
	reopened := New(a.opts).ListBookmarks()
	if len(reopened) != 3 || reopened[0].ID != "series" || reopened[0].Score < 3.0 {
		t.Fatalf("reopened bookmarks = %+v", reopened)
	}
}

func TestFavorites(t *testing.T) {
	a := newTestApp(t)
	if list := a.ListFavorites(); list == nil || len(list) != 0 {
		t.Fatalf("initial favorites = %#v", list)
	}
	for _, raw := range []string{"", "ftp://example.com/video", "https:///video", "/relative", "http://:80/video"} {
		_, _, err := a.AddFavorite(AddFavoriteReq{URL: raw})
		requireAppError(t, err, apperr.CodeInvalidInput)
	}
	first, _, err := a.AddFavorite(AddFavoriteReq{URL: " https://example.com/video#details ", Code: "ABC-123", Slug: "video"})
	if err != nil || first.ID == "" || first.URL != "https://example.com/video" || first.Title != "ABC-123" || first.CreatedAt <= 0 {
		t.Fatalf("first favorite = %+v, error = %v", first, err)
	}
	other, _, err := a.AddFavorite(AddFavoriteReq{URL: "http://example.com/other", Slug: "other"})
	if err != nil || other.Title != "other" {
		t.Fatalf("other favorite = %+v, error = %v", other, err)
	}
	title := strings.Repeat("猫", 300)
	updated, list, err := a.AddFavorite(AddFavoriteReq{
		URL: "https://example.com/video#watch", Provider: "source", Group: "main", Slug: "new",
		Code: "XYZ-456", Version: "HD", Title: title + "猫", Cover: "https://example.com/image", Site: "Example",
	})
	if err != nil || updated.ID != first.ID || updated.URL != first.URL || updated.CreatedAt < first.CreatedAt ||
		updated.Title != title || updated.Provider != "source" || updated.Group != "main" || updated.Slug != "new" ||
		updated.Code != "XYZ-456" || updated.Version != "HD" || updated.Cover != "https://example.com/image" ||
		updated.Site != "Example" || !slices.Equal(list, []Favorite{updated, other}) {
		t.Fatalf("updated favorite = %+v, list = %+v, error = %v", updated, list, err)
	}
	a.ListFavorites()[0] = Favorite{}
	reopened := New(a.opts)
	if got := reopened.ListFavorites(); !slices.Equal(got, list) {
		t.Fatalf("reopened favorites = %+v, want %+v", got, list)
	}
	remaining, err := reopened.DeleteFavorite(updated.ID)
	if err != nil || !slices.Equal(remaining, []Favorite{other}) {
		t.Fatalf("remaining favorites = %+v, error = %v", remaining, err)
	}
	_, err = reopened.DeleteFavorite(updated.ID)
	requireAppError(t, err, apperr.CodeNotFound)
	if got := New(a.opts).ListFavorites(); !slices.Equal(got, remaining) {
		t.Fatalf("favorites after reopening = %+v, want %+v", got, remaining)
	}
}

func TestBookmarksKeepDistinctKinds(t *testing.T) {
	a := newTestApp(t)
	keyword, _, err := a.AddBookmark(AddBookmarkReq{Query: "Real Works", Group: "Main", Kind: "keyword"})
	if err != nil {
		t.Fatal(err)
	}
	studio, list, err := a.AddBookmark(AddBookmarkReq{Query: " REAL WORKS ", Group: " main ", Kind: " STUDIO "})
	if err != nil || studio.ID == keyword.ID || studio.Kind != "studio" ||
		!reflect.DeepEqual(list, []Bookmark{studio, keyword}) {
		t.Fatalf("studio bookmark = %+v, list = %+v, error = %v", studio, list, err)
	}
	updated, list, err := a.AddBookmark(AddBookmarkReq{Query: "real works", Group: "MAIN", Kind: "unknown"})
	if err != nil || updated.Score <= keyword.Score || updated.LastUsedAt != updated.CreatedAt {
		t.Fatalf("updated keyword frecency = %+v, prev = %+v, error = %v", updated, keyword, err)
	}
	keyword.Label = "real works"
	keyword.CreatedAt = updated.CreatedAt
	keyword.Score = updated.Score
	keyword.LastUsedAt = updated.LastUsedAt
	if !reflect.DeepEqual(updated, keyword) || !reflect.DeepEqual(list, []Bookmark{keyword, studio}) {
		t.Fatalf("keyword bookmark = %+v, list = %+v, error = %v", updated, list, err)
	}
}

func TestBookmarksLoadNormalizesKinds(t *testing.T) {
	stateDir := t.TempDir()
	raw := `[{"id":"1","query":"A","label":"A","kind":" CAST ","created_at":2},{"id":"2","query":"B","label":"B","kind":"unknown","created_at":1}]`
	if err := os.WriteFile(filepath.Join(stateDir, "bookmarks.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Config: config.Default(), StateDir: stateDir})
	got := a.ListBookmarks()
	if len(got) != 2 || got[0].Kind != "cast" || got[1].Kind != "keyword" {
		t.Fatalf("loaded bookmarks = %+v, want kinds cast & keyword", got)
	}
}

func TestSearchHistory(t *testing.T) {
	a := newTestApp(t)
	for _, query := range []string{" ", "http://example.com", " HTTPS://example.com ", strings.Repeat("猫", 121)} {
		if got := a.RecordSearchHistory(query, "main", ""); got == nil || len(got) != 0 {
			t.Fatalf("history for %q = %#v", query, got)
		}
	}
	first := a.RecordSearchHistory(" Example ", " Main ", "")[0]
	other := a.RecordSearchHistory("example", "other", "")[0]
	list := a.RecordSearchHistory("EXAMPLE", "main", " KEYWORD ")
	if len(list) != 2 || list[0].ID != first.ID || list[0].Query != "Example" || list[0].Group != "Main" ||
		list[0].Kind != "" || list[0].SearchedAt < first.SearchedAt || first.SearchedAt <= 0 || first.ID == "" || list[1] != other {
		t.Fatalf("deduplicated history = %+v", list)
	}
	a.ListSearchHistory()[0] = SearchHistoryItem{}
	reopened := New(a.opts)
	if got := reopened.ListSearchHistory(); !slices.Equal(got, list) {
		t.Fatalf("reopened history = %+v, want %+v", got, list)
	}
	remaining, err := reopened.DeleteSearchHistory(first.ID)
	if err != nil || !slices.Equal(remaining, []SearchHistoryItem{other}) {
		t.Fatalf("remaining history = %+v, error = %v", remaining, err)
	}
	_, err = reopened.DeleteSearchHistory(first.ID)
	requireAppError(t, err, apperr.CodeNotFound)
	reopened = New(a.opts)
	if got := reopened.ListSearchHistory(); !slices.Equal(got, remaining) {
		t.Fatalf("history after reopening = %+v, want %+v", got, remaining)
	}
	cleared, err := reopened.ClearSearchHistory()
	if err != nil || cleared == nil || len(cleared) != 0 {
		t.Fatalf("cleared history = %#v, error = %v", cleared, err)
	}
	if got := New(a.opts).ListSearchHistory(); got == nil || len(got) != 0 {
		t.Fatalf("history after reopening = %#v", got)
	}
}

func TestFavoritesAndHistoryQuarantine(t *testing.T) {
	a := newTestApp(t)
	paths := []string{a.favoritesPath(), a.searchHistoryPath()}
	for _, path := range paths {
		writeTestFile(t, path, []byte("invalid JSON"))
	}
	reopened := New(a.opts)
	if len(reopened.ListFavorites()) != 0 || len(reopened.ListSearchHistory()) != 0 {
		t.Fatal("corrupt state produced entries")
	}
	for _, path := range paths {
		matches, err := filepath.Glob(path + ".corrupt.*")
		if err != nil || len(matches) != 1 {
			t.Fatalf("quarantine files for %s = %v, error = %v", path, matches, err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("original state file %s still present, stat error = %v", path, err)
		}
	}
}

func TestFavoritesAndHistoryLimits(t *testing.T) {
	a := newTestApp(t)
	for i := 0; i <= maxFavorites; i++ {
		raw := fmt.Sprintf("https://example.com/video/%d", i)
		favorite, list, err := a.AddFavorite(AddFavoriteReq{URL: raw})
		if err != nil || favorite.Title != raw || len(list) != min(i+1, maxFavorites) || list[0] != favorite {
			t.Fatalf("add favorite %d = %+v, list length = %d, error = %v", i, favorite, len(list), err)
		}
	}
	if last := a.ListFavorites()[maxFavorites-1]; last.URL != "https://example.com/video/1" {
		t.Fatalf("oldest retained favorite = %+v", last)
	}
	for i := 0; i <= maxSearchHistory; i++ {
		query := fmt.Sprintf("query %d", i)
		list := a.RecordSearchHistory(query, "", "")
		if len(list) != min(i+1, maxSearchHistory) || list[0].Query != query {
			t.Fatalf("history after %q = %+v", query, list)
		}
	}
	if last := a.ListSearchHistory()[maxSearchHistory-1]; last.Query != "query 1" {
		t.Fatalf("oldest retained history item = %+v", last)
	}
}

func TestSettingsProxyHotSwap(t *testing.T) {
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(nil)
	path := filepath.Join(t.TempDir(), "config.yaml")
	a := New(Options{ConfigPath: path, Client: client, Tasks: mgr})
	download, media := config.Default().Download, config.Default().Media
	download.Proxy = "  http://localhost:8888  "
	download.SpeedLimitKB = 64
	download.MinFreeGB = 7
	download.AllowDeleteFiles = true
	media.Layout = " EMBY_CODE "
	patch := SettingsPatch{Download: &download, Media: &media}
	if _, err := a.UpdateSettings(t.Context(), patch); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if client.Proxy() != "http://localhost:8888" || saved.Download.Proxy != client.Proxy() ||
		client.Limiter().Rate() != 64*1024 || mgr.MinFreeGB() != 7 ||
		saved.Download.MinFreeGB != 7 || !saved.Download.AllowDeleteFiles || saved.Media.Layout != "emby_code" {
		t.Fatalf("unexpected settings: %+v, %+v, live proxy %q", saved.Download, saved.Media, client.Proxy())
	}
	job := a.makeTask(resolve.Media{}, CreateTasksReq{})
	if job.Layout != "emby_code" {
		t.Fatalf("task layout = %q", job.Layout)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	download.Proxy, download.SpeedLimitKB = "ftp://localhost", 10
	_, err = a.UpdateSettings(t.Context(), patch)
	requireAppError(t, err, apperr.CodeInvalidInput)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || client.Proxy() != saved.Download.Proxy || client.Limiter().Rate() != 64*1024 {
		t.Fatalf("invalid patch changed settings: %v, proxy %q, rate %v", err, client.Proxy(), client.Limiter().Rate())
	}

	a.opts.ConfigPath = filepath.Join(path, "unwritable.yaml")
	download.Proxy = "http://localhost:9999"
	_, err = a.UpdateSettings(t.Context(), patch)
	requireAppError(t, err, apperr.CodeIO)
	if client.Proxy() != saved.Download.Proxy {
		t.Fatalf("failed save left proxy = %q", client.Proxy())
	}
	a.opts.ConfigPath = path
	download.Proxy = ""
	if _, err := a.UpdateSettings(t.Context(), patch); err != nil || client.Proxy() != "" {
		t.Fatalf("clearing proxy: %v, proxy %q", err, client.Proxy())
	}
}

func TestProxyProbe(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	var status atomic.Int32
	status.Store(http.StatusNoContent)
	fakeProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.String() != "http://example.invalid/generate_204" {
			t.Errorf("probe request = %s %s", r.Method, r.URL)
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer fakeProxy.Close()
	original := proxyTestTarget
	proxyTestTarget = "http://example.invalid/generate_204"
	t.Cleanup(func() { proxyTestTarget = original })
	cfg := config.Default()
	cfg.Download.Proxy = fakeProxy.URL
	a := New(Options{Config: cfg, StateDir: t.TempDir()})
	if result := a.TestProxy(t.Context(), ""); !result.OK || result.ElapsedMS == nil || result.Error != "" {
		t.Fatalf("configured proxy result = %+v", result)
	}
	if result := a.TestProxy(t.Context(), "not-a-proxy"); result.OK || result.Error == "" {
		t.Fatalf("invalid proxy result = %+v", result)
	}
	status.Store(http.StatusBadGateway)
	if result := a.TestProxy(t.Context(), fakeProxy.URL); result.OK || !strings.Contains(result.Error, "502") {
		t.Fatalf("failed probe result = %+v", result)
	}
}

func TestTaskRunnerDiskReserve(t *testing.T) {
	original := diskFreeBytes
	t.Cleanup(func() { diskFreeBytes = original })
	cfg := config.Default()
	cfg.Download.MinFreeGB = 2
	mgr := task.New(nil)
	a := New(Options{Config: cfg, Tasks: mgr, StateDir: t.TempDir()})
	run := TaskRunner(nil, mgr, nil)
	outdir := filepath.Join(t.TempDir(), "downloads")
	job := &task.Task{ID: "disk", OutDir: outdir, Media: json.RawMessage(`{}`)}
	for _, tc := range []struct {
		name string
		free int64
		want string
	}{
		{"below reserve", (2 << 30) - 1, "磁盘剩余空间不足"},
		{"exact reserve", 2 << 30, "没有播放地址"},
		{"unknown free space", -1, "没有播放地址"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diskFreeBytes = func(path string) int64 {
				if path != outdir {
					t.Fatalf("disk probe path = %q, want %q", path, outdir)
				}
				return tc.free
			}
			if result := run(t.Context(), job); result.Err == nil || !strings.Contains(result.Err.Error(), tc.want) {
				t.Fatalf("runner result = %+v", result)
			}
		})
	}
	download := cfg.Download
	download.MinFreeGB = 0
	if _, err := a.UpdateSettings(t.Context(), SettingsPatch{Download: &download}); err != nil {
		t.Fatal(err)
	}
	diskFreeBytes = func(string) int64 {
		t.Fatal("disk probe called with reserve disabled")
		return 0
	}
	if result := run(t.Context(), job); result.Err == nil || !strings.Contains(result.Err.Error(), "没有播放地址") {
		t.Fatalf("runner result = %+v", result)
	}
}

func TestDeleteTaskOwnedFiles(t *testing.T) {
	out, outside := t.TempDir(), t.TempDir()
	folder := filepath.Join(out, "video")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	partsHash := sha1.Sum([]byte("job"))
	parts := filepath.Join(folder, "parts", fmt.Sprintf("task_job_%x_auto_0123456789abcdef01234567", partsHash[:12]))
	otherParts := filepath.Join(folder, "parts", "task_other")
	for _, dir := range []string{parts, otherParts} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "part"), []byte("segment"))
	}
	video, cover := filepath.Join(folder, "video.mp4"), filepath.Join(folder, "cover.jpg")
	shared, external := filepath.Join(folder, "shared.nfo"), filepath.Join(outside, "external.nfo")
	for _, path := range []string{video, cover, shared, external} {
		writeTestFile(t, path, []byte("keep or remove"))
	}
	link := filepath.Join(folder, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	mgr := task.New(nil)
	a := New(Options{Config: cfg, Tasks: mgr, StateDir: t.TempDir()})
	mgr.Add(&task.Task{ID: "other", OutDir: out, Out: shared, Folder: folder, Status: task.StatusDone})
	mgr.Add(&task.Task{
		ID: "job", PartsKey: "job", OutDir: out, Out: video, Folder: folder, Status: task.StatusDone,
		MetaFiles: []string{"cover.jpg", "shared.nfo", "missing.png", external, "linked/external.nfo"},
	})
	requireAppError(t, a.DeleteTask("job", true), CodeForbidden)
	if _, ok := mgr.Get("job"); !ok {
		t.Fatal("forbidden delete removed task")
	}
	download := cfg.Download
	download.AllowDeleteFiles = true
	if _, err := a.UpdateSettings(t.Context(), SettingsPatch{Download: &download}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteTask("job", true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{video, cover, parts} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("owned path %q still present: %v", path, err)
		}
	}
	mgr.Add(&task.Task{ID: "unsafe", OutDir: out, Out: external, Folder: outside})
	if err := a.DeleteTask("unsafe", true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{shared, external, filepath.Join(otherParts, "part")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("protected path %q removed: %v", path, err)
		}
	}
}

func TestDeleteTaskPreservesPreexistingAndReferencedPoster(t *testing.T) {
	out := t.TempDir()
	folder := filepath.Join(out, "movie")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	preexisting := filepath.Join(folder, "poster.jpg")
	sharedFanart := filepath.Join(folder, "fanart.jpg")
	v1 := filepath.Join(folder, "v1.mp4")
	v2 := filepath.Join(folder, "v2.mp4")
	nfo1 := filepath.Join(folder, "v1.nfo")
	nfo2 := filepath.Join(folder, "v2.nfo")
	for _, p := range []string{preexisting, sharedFanart, v1, v2, nfo1, nfo2} {
		writeTestFile(t, p, []byte("data"))
	}

	cfg := config.Default()
	cfg.Download.AllowDeleteFiles = true
	mgr := task.New(nil)
	a := New(Options{Config: cfg, Tasks: mgr, StateDir: t.TempDir()})
	// Task 1 reused preexisting poster.jpg and created fanart.jpg + v1.nfo.
	mgr.Add(&task.Task{
		ID: "t1", OutDir: out, Out: v1, Folder: folder, Status: task.StatusDone,
		MetaFiles:    []string{"fanart.jpg", "v1.nfo"},
		RefMetaFiles: []string{"poster.jpg"},
	})
	// Task 2 reused both poster.jpg and fanart.jpg, and created v2.nfo.
	mgr.Add(&task.Task{
		ID: "t2", OutDir: out, Out: v2, Folder: folder, Status: task.StatusDone,
		MetaFiles:    []string{"v2.nfo"},
		RefMetaFiles: []string{"poster.jpg", "fanart.jpg"},
	})

	// Deleting Task 1 must keep preexisting poster.jpg AND keep fanart.jpg (still referenced by Task 2).
	if err := a.DeleteTask("t1", true); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{v1, nfo1} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("t1 owned file %q still present: %v", gone, err)
		}
	}
	for _, kept := range []string{preexisting, sharedFanart, v2, nfo2} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("referenced/preexisting file %q removed: %v", kept, err)
		}
	}

	// Deleting Task 2 must still preserve preexisting poster.jpg (and fanart.jpg, which Task 2 only reused).
	if err := a.DeleteTask("t2", true); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{v2, nfo2} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("t2 owned file %q still present: %v", gone, err)
		}
	}
	if _, err := os.Stat(preexisting); err != nil {
		t.Fatalf("preexisting poster.jpg removed after deleting all tasks: %v", err)
	}
}

func TestTaskRunnerUsesSavedLayout(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\npart.ts\n#EXT-X-ENDLIST\n")
		case "/part.ts":
			_, _ = io.WriteString(w, "segment")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	outdir := t.TempDir()
	cfg := config.Default()
	cfg.Download.OutDir = outdir
	cfg.Media.Layout = "emby_cast"
	cfg.Media.Remux = false
	cfg.Media.Metadata = false
	mgr := task.New(nil)
	a := New(Options{Config: cfg, Tasks: mgr, Client: client, StateDir: t.TempDir()})
	job := a.makeTask(resolve.Media{Slug: "abc-123", Code: "ABC-123", Cast: []string{"Example"},
		Meta: map[string]any{"sources": map[string]string{"master": upstream.URL + "/video.m3u8"}},
	}, CreateTasksReq{})
	encoded, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var restored task.Task
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	result := TaskRunner(client, mgr, nil)(t.Context(), &restored)
	want := filepath.Join(outdir, "Example", "ABC-123")
	if result.Err != nil || result.Folder != want || filepath.Dir(result.File) != want {
		t.Fatalf("layout output = %+v, want folder %q", result, want)
	}
}

func TestDeleteTaskWaitsForRunner(t *testing.T) {
	out := t.TempDir()
	folder := filepath.Join(out, "movie")
	video := filepath.Join(folder, "video.mp4")
	poster := filepath.Join(folder, "poster.jpg")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Download.AllowDeleteFiles = true
	mgr := task.New(nil)
	defer mgr.Stop()
	a := New(Options{Config: cfg, Tasks: mgr, StateDir: t.TempDir()})

	started := make(chan struct{})
	released := make(chan struct{})
	mgr.SetRunner(func(ctx context.Context, _ *task.Task) task.Result {
		close(started)
		<-ctx.Done()
		videoErr := os.WriteFile(video, []byte("runner cleanup output"), 0o600)
		posterErr := os.WriteFile(poster, []byte("runner cleanup poster"), 0o600)
		close(released)
		return task.Result{File: video, Folder: folder, MetaFiles: []string{"poster.jpg"}, Err: errors.Join(ctx.Err(), videoErr, posterErr)}
	})
	mgr.Add(&task.Task{ID: "active", OutDir: out})
	mgr.Pump()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("task did not start")
	}
	if err := a.DeleteTask("active", true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-released:
	default:
		t.Fatal("delete returned before the runner exited")
	}
	for _, path := range []string{video, poster, folder} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still present: %v", path, err)
		}
	}
	if _, ok := mgr.Get("active"); ok {
		t.Fatal("deleted task still exists")
	}
}

func TestResolveMirrorFallback(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	const (
		requested = "mirror-a.test"
		alternate = "mirror-c.test"
		healthy   = "mirror-b.test"
		unrelated = "unrelated.test"
		pagePath  = "/cn/demo-101"
		query     = "?lang=zh&tag=a%2Fb&tag=c"
		master    = "http://cdn.test/master.m3u8"
		referer   = "http://" + healthy + "/"
	)
	var allBlocked atomic.Bool
	var healthyBlocked atomic.Bool
	var alternatePlaylist atomic.Int32
	var mu sync.Mutex
	var requests []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "cdn.test" {
			switch r.URL.Path {
			case "/dead.m3u8":
				http.NotFound(w, r)
				return
			case "/dead-variant-master.m3u8":
				_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000\nforbidden.m3u8\n")
				return
			case "/forbidden.m3u8":
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if got := r.Referer(); got != referer {
				t.Errorf("master referer = %q, want %q", got, referer)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			switch r.URL.Path {
			case "/master.m3u8":
				_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000,RESOLUTION=1280x720\n720.m3u8\n")
			case "/720.m3u8":
				_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5,\nsegment.ts\n#EXT-X-ENDLIST\n")
			default:
				http.NotFound(w, r)
			}
			return
		}
		mu.Lock()
		requests = append(requests, r.URL.Host)
		mu.Unlock()
		if got := r.URL.RequestURI(); got != pagePath+query {
			t.Errorf("request URI = %q, want %q", got, pagePath+query)
		}
		if r.URL.Host == requested || allBlocked.Load() || (r.URL.Host == healthy && healthyBlocked.Load()) {
			w.Header().Set("Server", "cloudflare")
			http.Error(w, "Just a moment...", http.StatusForbidden)
			return
		}
		if r.URL.Host == alternate {
			var playlist string
			switch alternatePlaylist.Load() {
			case 1:
				playlist = "http://cdn.test/dead.m3u8"
			case 2:
				playlist = "http://cdn.test/dead-variant-master.m3u8"
			default:
				_, _ = io.WriteString(w, "<html>No stream</html>")
				return
			}
			_, _ = fmt.Fprintf(w, `<title>Fixture</title><script>eval(function(p,a,c,k,e,d){return p}('0',10,1,'%s'.split('|'),0,{}))</script>`, playlist)
			return
		}
		if r.URL.Host == unrelated {
			http.NotFound(w, r)
			return
		}
		if r.URL.Host != healthy {
			t.Errorf("unexpected mirror %q", r.URL.Host)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `<title>Fixture</title><script>eval(function(p,a,c,k,e,d){return p}('0',10,1,'%s'.split('|'),0,{}))</script>`, master)
	}))
	defer proxy.Close()

	a := newTestApp(t)
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetProxy(proxy.URL); err != nil {
		t.Fatal(err)
	}
	a.opts.Client = client
	a.opts.Config.Cache.PageTTLMinutes = 10
	pack := fmt.Appendf(nil, `id: mirrors
search:
  hosts: [%s, %s]
  base: http://%s
resolve:
  strategy: page
  page_marker: cdn.test
  extract:
    - type: packer
      marker: cdn.test
  assets:
    cover: "http://{host}/{slug}/cover.jpg"
    preview: "http://{host}/{slug}/preview.mp4"
`, requested, alternate, healthy)
	view, err := a.ImportSiteBytes("mirrors.yaml", pack, false)
	if err != nil {
		t.Fatal(err)
	}
	requireImportedSite(t, view, "mirrors")

	checkRequests := func(want ...string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(requests, want) {
			t.Fatalf("mirror requests = %v, want %v", requests, want)
		}
		requests = nil
	}

	workingURL := referer + strings.TrimPrefix(pagePath, "/") + query
	req := ResolveReq{URL: "http://" + requested + pagePath + query}
	checkResolve := func() {
		t.Helper()
		resp, err := a.Resolve(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		m := resp.Media
		s, _ := m.EffectiveStream()
		if m.Provider != "mirrors" || m.URL != workingURL || m.Site != healthy ||
			s.URL != master || m.EffectiveReferer() != referer ||
			m.Cover != referer+"demo-101/cover.jpg" || m.Preview != referer+"demo-101/preview.mp4" ||
			len(resp.Variants) != 1 {
			t.Fatalf("unexpected resolve response: %+v", resp)
		}
	}
	checkResolve()
	checkRequests(requested, alternate, healthy)
	if len(a.pages.items) == 0 {
		t.Fatalf("working page missing from cache for %s", workingURL)
	}

	a.opts.Config.Cache.PageTTLMinutes = 0
	req.Provider = "mirrors"
	checkResolve()
	checkRequests(requested, healthy)

	allBlocked.Store(true)
	_, err = a.Resolve(t.Context(), req)
	requireAppError(t, err, apperr.CodeBlocked)
	const wantMessage = "站点触发校验，所有镜像均暂时不可用，可在设置中配置代理后重试"
	if got := apperr.MessageOf(err); got != wantMessage {
		t.Fatalf("error message = %q, want %q", got, wantMessage)
	}
	checkRequests(requested, healthy, alternate)

	t.Run("unrelated URL with provider hint", func(t *testing.T) {
		allBlocked.Store(false)
		_, err := a.Resolve(t.Context(), ResolveReq{URL: "http://" + unrelated + pagePath + query, Provider: "mirrors"})
		if err == nil {
			t.Fatal("unrelated URL resolved")
		}
		checkRequests(unrelated)
	})

	for i, name := range []string{"missing master playlist", "forbidden variant playlist"} {
		t.Run(name, func(t *testing.T) {
			site, _ := a.catalog().Site("mirrors")
			a.rememberMirror(site, "http://"+alternate)
			alternatePlaylist.Store(int32(i + 1))
			checkResolve()
			checkRequests(requested, alternate, healthy)
			checkResolve()
			checkRequests(requested, healthy)
		})
	}

	t.Run("failed probe remains a fallback", func(t *testing.T) {
		healthyBlocked.Store(true)
		resp, err := a.Resolve(t.Context(), req)
		if err != nil || resp.Media.URL != "http://"+alternate+pagePath+query {
			t.Fatalf("Resolve = %+v, %v", resp, err)
		}
		checkRequests(requested, healthy, alternate)
		healthyBlocked.Store(false)
		checkResolve()
		checkRequests(requested, healthy)
	})
}

func TestResolveSkipsPrivateFallbackMirror(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "0")
	const (
		requested = "http://192.0.2.1/video"
		private   = "http://127.0.0.1/video"
		healthy   = "http://192.0.2.3/video"
		master    = "http://192.0.2.3/master.m3u8"
	)
	a := newTestApp(t)
	client, err := transport.New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a.opts.Client = client
	a.opts.Config.Cache.PageTTLMinutes = 10
	_, err = a.ImportSiteBytes("mirrors.yaml", []byte(`id: mirrors
search:
  hosts: [192.0.2.1, 127.0.0.1, 192.0.2.3]
resolve:
  strategy: page
`), false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.configSnapshot()
	a.pages.Set(pageCacheKey(requested, "https://192.0.2.1/", cfg), cachedPage{HTML: "<html>No stream</html>"}, time.Minute)
	for _, candidate := range []string{private, healthy} {
		ref := "https://" + profile.HostOfURL(candidate) + "/"
		a.pages.Set(pageCacheKey(candidate, ref, cfg), cachedPage{HTML: `<video src="` + master + `"></video>`}, time.Minute)
	}
	media, _, _, _, err := a.resolveURL(t.Context(), requested, "mirrors", false, false)
	s, _ := media.EffectiveStream()
	if err != nil || media.URL != healthy || s.URL != master {
		t.Fatalf("resolveURL = %+v, %v", media, err)
	}
}

func TestTaxonomySearchHistory(t *testing.T) {
	a := newTestApp(t)
	const query, group = "Real Works", "main"
	kinds := []string{"", "genre", "studio", "director"}
	for i, kind := range kinds {
		history := a.RecordSearchHistory(query, group, kind)
		if len(history) != i+1 || history[0].Kind != kind {
			t.Fatalf("history for %q = %+v", kind, history)
		}
	}
	before := a.ListSearchHistory()
	history := a.RecordSearchHistory("REAL WORKS", "MAIN", " STUDIO ")
	if len(history) != len(kinds) || history[0].ID != before[1].ID || history[0].Kind != "studio" {
		t.Fatalf("history after repeated studio search = %+v", history)
	}
	if got := New(a.opts).ListSearchHistory(); !slices.Equal(got, history) {
		t.Fatalf("reopened history = %+v, want %+v", got, history)
	}
}

func TestCachePruneAndClear(t *testing.T) {
	a := newTestApp(t)
	previewDir := a.previewCacheDir()
	coverDir := a.coverCacheDir()
	if err := os.MkdirAll(previewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(coverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(previewDir, "old.mp4")
	midFile := filepath.Join(previewDir, "mid.mp4")
	newFile := filepath.Join(previewDir, "new.mp4")
	base := time.Now().Add(-time.Hour)
	for i, p := range []string{oldFile, midFile, newFile} {
		writeTestFile(t, p, make([]byte, 100))
		mt := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(coverDir, "c.img"), make([]byte, 50))
	pruneCacheDir(previewDir, 200)
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected oldest file pruned, got err=%v", err)
	}
	for _, keep := range []string{midFile, newFile} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("expected %s kept, got err=%v", keep, err)
		}
	}
	stats := a.CacheStats()
	if stats.PreviewBytes != 200 || stats.CoverBytes != 50 || stats.TotalBytes != 250 || stats.Files != 3 {
		t.Fatalf("unexpected CacheStats: %+v", stats)
	}
	after, err := a.ClearCache()
	if err != nil {
		t.Fatalf("ClearCache failed: %v", err)
	}
	if after.TotalBytes != 0 || after.Files != 0 {
		t.Fatalf("expected empty cache after ClearCache, got %+v", after)
	}
}

func TestFindDuplicateTask(t *testing.T) {
	a := newTestApp(t)
	a.opts.Tasks = task.New(nil)
	a.opts.Tasks.Add(&task.Task{
		ID: "done-1", URL: "https://example.com/abc-001", Provider: "demo", Slug: "abc-001", Status: task.StatusDone,
	})
	a.opts.Tasks.Add(&task.Task{
		ID: "run-1", URL: "https://example.com/abc-002", Provider: "demo", Slug: "abc-002", Status: task.StatusRunning,
	})
	a.opts.Tasks.Add(&task.Task{
		ID: "pause-1", URL: "https://example.com/abc-003", Provider: "demo", Slug: "abc-003", Status: task.StatusPaused,
	})

	if dup, reason := a.findDuplicateTask(resolve.Media{URL: "https://example.com/abc-001", Provider: "demo", Slug: "abc-001"}, false); dup.ID != "done-1" || reason != "已下载" {
		t.Fatalf("done non-force = (%q, %q), want (done-1, 已下载)", dup.ID, reason)
	}
	if dup, reason := a.findDuplicateTask(resolve.Media{URL: "https://example.com/abc-001", Provider: "demo", Slug: "abc-001"}, true); reason != "" {
		t.Fatalf("done force should allow re-download, got (%q, %q)", dup.ID, reason)
	}
	if dup, reason := a.findDuplicateTask(resolve.Media{URL: "https://example.com/abc-002", Provider: "demo", Slug: "abc-002"}, true); dup.ID != "run-1" || reason == "" {
		t.Fatalf("running force should still block, got (%q, %q)", dup.ID, reason)
	}
	if dup, reason := a.findDuplicateTask(resolve.Media{URL: "https://example.com/other-url", Provider: "demo", Slug: "ABC-003"}, false); dup.ID != "pause-1" || reason == "" {
		t.Fatalf("paused slug match non-force = (%q, %q), want blocked", dup.ID, reason)
	}
	if dup, reason := a.findDuplicateTask(resolve.Media{URL: "https://example.com/abc-003", Provider: "demo", Slug: "abc-003"}, true); reason != "" {
		t.Fatalf("paused force should allow re-download, got (%q, %q)", dup.ID, reason)
	}
}

func TestSearchBlocksPrivateTargets(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "")
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		_, _ = io.WriteString(w, `<article><a href="/v/1">One</a></article>`)
	}))
	defer srv.Close()

	client, err := transport.New(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sites, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	yamlBody := []byte(fmt.Sprintf(`id: localtest
name: Local Test
group: video
search:
  strategy: html
  hosts: [%q]
  base: %q
  path: /search/{query}
  card:
    split: "<article>"
    link: 'href="([^"]+)"'
    title: '>([^<]+)</a>'
resolve:
  strategy: page
`, u.Host, srv.URL))
	a := New(Options{StateDir: dir, Sites: sites, Client: client})
	if _, err := a.ImportSiteBytes("localtest.yaml", yamlBody, true); err != nil {
		t.Fatal(err)
	}
	resp, err := a.Search(context.Background(), SearchReq{Q: "demo", Group: "video", Page: 1})
	if err != nil {
		t.Fatalf("Search returned top-level error: %v", err)
	}
	if hit {
		t.Fatal("search reached private loopback server when PAPAYA_DOWN_ALLOW_PRIVATE_URLS is unset")
	}
	if len(resp.Sections) != 1 || resp.Sections[0].Error == "" {
		t.Fatalf("expected private target error in section, got %+v", resp.Sections)
	}
}

func TestUpdateSettingsProtectsCacheDirAndClearPreservesDotfiles(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Cache.Dir = filepath.Join(dir, "cache")
	a := New(Options{StateDir: dir, Config: cfg})

	evilDir := t.TempDir()
	patchCache := config.Cache{Dir: evilDir, PageTTLMinutes: 120, CoverTTLMinutes: 30}
	if _, err := a.UpdateSettings(context.Background(), SettingsPatch{Cache: &patchCache}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if got := a.configSnapshot().Cache.Dir; got != filepath.Join(dir, "cache") {
		t.Fatalf("cache.dir was mutated to %q, want %q", got, filepath.Join(dir, "cache"))
	}

	previewDir := a.previewCacheDir()
	if err := os.MkdirAll(previewDir, 0o700); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(previewDir, "a.mp4")
	hidden := filepath.Join(previewDir, ".keep")
	outside := filepath.Join(evilDir, "important.txt")
	link := filepath.Join(previewDir, "link.mp4")
	writeTestFile(t, regular, []byte("data"))
	writeTestFile(t, hidden, []byte("keep"))
	writeTestFile(t, outside, []byte("outside"))
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if _, err := a.ClearCache(); err != nil {
		t.Fatalf("ClearCache: %v", err)
	}
	if _, err := os.Stat(regular); !os.IsNotExist(err) {
		t.Fatalf("expected regular cache file removed, err=%v", err)
	}
	if _, err := os.Stat(hidden); err != nil {
		t.Fatalf("expected dotfile preserved, err=%v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("expected symlink untouched, err=%v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("expected outside target preserved, err=%v", err)
	}
}

func TestUpdateSettingsHotReloadsDownloadSchedulerLimit(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Download.Jobs = 12
	a := New(Options{StateDir: dir, Config: cfg})
	defer a.Close()

	if got := a.dlScheduler.Limit(); got != 12 {
		t.Fatalf("initial scheduler limit = %d, want 12", got)
	}

	dl := cfg.Download
	dl.Jobs = 6
	if _, err := a.UpdateSettings(context.Background(), SettingsPatch{Download: &dl}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if got := a.dlScheduler.Limit(); got != 6 {
		t.Fatalf("updated scheduler limit = %d, want 6", got)
	}
}

func TestRestoreBackupHotReloadsSchedulerLimit(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := config.Default()
	cfg.Download.Jobs = 10
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{StateDir: dir, ConfigPath: cfgPath, Config: cfg, Client: client})
	defer a.Close()

	blob, err := a.ExportBackup()
	if err != nil {
		t.Fatalf("ExportBackup: %v", err)
	}

	dl := cfg.Download
	dl.Jobs = 4
	if _, err := a.UpdateSettings(context.Background(), SettingsPatch{Download: &dl}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if got := a.dlScheduler.Limit(); got != 4 {
		t.Fatalf("scheduler limit before restore = %d, want 4", got)
	}

	if _, err := a.RestoreBackupBytes(context.Background(), blob); err != nil {
		t.Fatalf("RestoreBackupBytes: %v", err)
	}
	if got := a.dlScheduler.Limit(); got != 10 {
		t.Fatalf("scheduler limit after restore = %d, want 10", got)
	}
}
