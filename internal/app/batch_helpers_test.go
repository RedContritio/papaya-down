package app

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/strategy"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

func TestCanonicalBatchURL(t *testing.T) {
	a := canonicalBatchURL("HTTPS://Example.COM/watch/abc-123?utm_source=x&id=1&fbclid=2#top")
	b := canonicalBatchURL("https://example.com/watch/abc-123?id=1")
	if a != b {
		t.Fatalf("canonical mismatch: %q != %q", a, b)
	}
}

func TestApplyDirectBatchDefaults(t *testing.T) {
	m := resolve.Media{
		Provider: "direct",
		Slug:     "index.m3u8-12345678",
		Title:    "index.m3u8",
		Streams:  []resolve.Stream{{ID: "s1", URL: "https://cdn.example/clip-42/index.m3u8"}},
	}
	applyDirectBatchDefaults(&m, "https://cdn.example/clip-42/index.m3u8", "https://ref.example/page")
	if m.Streams[0].Referer != "https://ref.example/page" {
		t.Fatalf("referer = %q, want https://ref.example/page", m.Streams[0].Referer)
	}
	if m.Title != "clip-42" {
		t.Fatalf("title = %q, want clip-42", m.Title)
	}
}

func TestBatchHostLimiterCircuitBreaker(t *testing.T) {
	oldGap := batchHostMinGap
	batchHostMinGap = 0
	t.Cleanup(func() { batchHostMinGap = oldGap })

	l := newBatchHostLimiter(true)
	u := "https://site.example/v/1"
	l.recordErr(u, apperr.New(apperr.CodeBlocked, "HTTP 429"))
	if msg := l.checkTripped(u); msg != "" {
		t.Fatalf("should not trip after 1 error, got %q", msg)
	}
	l.recordErr(u, apperr.New(apperr.CodeBlocked, "HTTP 429"))
	if msg := l.checkTripped(u); msg == "" {
		t.Fatal("expected circuit breaker tripped after 2 consecutive blocks")
	}
	if msg := l.checkTripped("https://other.example/v/1"); msg != "" {
		t.Fatalf("other host should not be tripped, got %q", msg)
	}
}

func TestCreateTasksBatchPausedRefererAndDiskSkip(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:1,\nseg.ts\n"))
	}))
	defer ts.Close()

	dir := t.TempDir()
	outDir := filepath.Join(dir, "downloads")
	cfg := config.Default()
	cfg.Download.OutDir = outDir
	cfg.Media.Layout = "flat"

	mgr := task.New(func() int { return 2 })
	var ran atomic.Int32
	mgr.SetRunner(func(ctx context.Context, tk *task.Task) task.Result {
		ran.Add(1)
		return task.Result{File: filepath.Join(outDir, tk.Slug+".mp4")}
	})
	defer mgr.Stop()

	a := New(Options{
		Config:   cfg,
		Tasks:    mgr,
		StateDir: dir,
	})

	// 1. Paused=true + Referer on direct link + batch dedup (tracking params/fragment)
	u1 := ts.URL + "/alpha/index.m3u8"
	u1Dup := ts.URL + "/alpha/index.m3u8?utm_source=share#part1"
	resp, err := a.CreateTasks(context.Background(), CreateTasksReq{
		URLs:    []string{u1, u1Dup},
		Paused:  true,
		Referer: "https://origin.example/watch/1",
	})
	if err != nil {
		t.Fatalf("CreateTasks error: %v", err)
	}
	if len(resp.Created) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if ran.Load() != 0 {
		t.Fatalf("paused task should not have started running")
	}
	gotTask, ok := mgr.Get(resp.Created[0]["id"])
	if !ok || gotTask.Status != task.StatusPaused || gotTask.AutoResume {
		t.Fatalf("gotTask = %+v, want paused + AutoResume=false", gotTask)
	}

	// 2. Existing on-disk video skips re-enqueue when Force=false
	u2 := ts.URL + "/beta/video.m3u8"
	m2, err := strategy.NewDirect().Resolve(context.Background(), resolve.Input{URL: u2})
	if err != nil {
		t.Fatal(err)
	}
	folder, stem := download.OutputLocation(outDir, "flat", cfg.Download.Quality, m2)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, stem+".mp4"), []byte("mp4data"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp2, err := a.CreateTasks(context.Background(), CreateTasksReq{
		URLs:   []string{u2},
		Paused: true,
	})
	if err != nil {
		t.Fatalf("CreateTasks(disk skip) error: %v", err)
	}
	if len(resp2.Created) != 0 || len(resp2.Skipped) != 1 || !strings.Contains(resp2.Skipped[0]["message"], "磁盘") {
		t.Fatalf("expected disk skip, got %+v", resp2)
	}

	// 3. Invalid MultiStream / Referer rejected
	if _, err := a.CreateTasks(context.Background(), CreateTasksReq{URL: u1, MultiStream: "bogus"}); err == nil {
		t.Fatal("expected invalid multi_stream error")
	}
	if _, err := a.CreateTasks(context.Background(), CreateTasksReq{URL: u1, Referer: "javascript:alert(1)"}); err == nil {
		t.Fatal("expected invalid referer error")
	}
}

func TestCreateTasksBatchMultiStreamPolicies(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><title>Multi</title></head><body>
			<script>
				var a = "https://cdn.example/one/master.m3u8";
				var b = "https://cdn.example/two/master.m3u8";
			</script>
		</body></html>`))
	}))
	defer ts.Close()

	dir := t.TempDir()
	sitesDir := filepath.Join(dir, "sites")
	if err := os.MkdirAll(sitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	siteYAML := "id: multi\nname: Multi\ngroup: video\nsearch:\n  strategy: none\n  hosts: [127.0.0.1]\nresolve:\n  strategy: page\n  extract:\n    - type: html\n  streams:\n    select: all\n"
	if err := os.WriteFile(filepath.Join(sitesDir, "multi.yaml"), []byte(siteYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.OutDir = filepath.Join(dir, "out")
	sites, err := profile.NewStore(sitesDir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(0)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()

	a := New(Options{Config: cfg, Client: client, Sites: sites, Tasks: mgr, StateDir: dir})

	pageURL := ts.URL + "/watch/demo-1"
	// ask (default) -> need_streams
	rAsk, err := a.CreateTasks(context.Background(), CreateTasksReq{URLs: []string{pageURL}, Paused: true})
	if err != nil {
		t.Fatalf("ask error: %v", err)
	}
	if len(rAsk.NeedStreams) != 1 || len(rAsk.Created) != 0 {
		t.Fatalf("ask resp = %+v, want 1 need_streams", rAsk)
	}

	// first -> 1 created
	rFirst, err := a.CreateTasks(context.Background(), CreateTasksReq{URLs: []string{pageURL}, MultiStream: "first", Paused: true})
	if err != nil {
		t.Fatalf("first error: %v", err)
	}
	if len(rFirst.Created) != 1 {
		t.Fatalf("first resp = %+v, want 1 created", rFirst)
	}

	// all -> 1 skipped (already queued first) + 1 created (second stream)
	rAll, err := a.CreateTasks(context.Background(), CreateTasksReq{URLs: []string{pageURL}, MultiStream: "all", Paused: true})
	if err != nil {
		t.Fatalf("all error: %v", err)
	}
	if len(rAll.Created) != 1 || len(rAll.Skipped) != 1 {
		t.Fatalf("all resp = %+v, want 1 created + 1 skipped", rAll)
	}
}

func TestCreateTasksBatchAllEpisodes(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	oldGap := batchHostMinGap
	batchHostMinGap = 0
	t.Cleanup(func() { batchHostMinGap = oldGap })

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vod/100.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>Demo Drama</title></head><body>
				<a href="/vod-play/100/ep1.html">第1集</a>
				<a href="/vod-play/100/ep2.html">第2集</a>
			</body></html>`))
		case "/_get_plays/100/ep1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"video_plays":[{"play_data":"/hls/ep1.m3u8"}]}`))
		case "/_get_plays/100/ep2":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"video_plays":[{"play_data":"/hls/ep2.m3u8"}]}`))
		case "/hls/ep1.m3u8", "/hls/ep2.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:4,\nseg0.ts\n#EXT-X-ENDLIST\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	dir := t.TempDir()
	sitesDir := filepath.Join(dir, "sites")
	if err := os.MkdirAll(sitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	siteYAML := "id: drama\nname: Drama\ngroup: video\nsearch:\n  strategy: none\n  hosts: [127.0.0.1]\nresolve:\n  strategy: maccms\n"
	if err := os.WriteFile(filepath.Join(sitesDir, "drama.yaml"), []byte(siteYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.OutDir = filepath.Join(dir, "out")
	sites, err := profile.NewStore(sitesDir)
	if err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(0)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	var ran atomic.Int32
	mgr.SetRunner(func(ctx context.Context, tk *task.Task) task.Result {
		ran.Add(1)
		return task.Result{File: filepath.Join(cfg.Download.OutDir, tk.Slug+".mp4")}
	})
	defer mgr.Stop()

	a := New(Options{Config: cfg, Client: client, Sites: sites, Tasks: mgr, StateDir: dir})
	seriesURL := ts.URL + "/vod/100.html"

	// a) AllEpisodes=false -> need_episodes in Failed and 0 Created
	respNoEp, err := a.CreateTasks(context.Background(), CreateTasksReq{
		URLs:        []string{seriesURL},
		AllEpisodes: false,
		Paused:      true,
	})
	if err != nil {
		t.Fatalf("CreateTasks(AllEpisodes=false) error: %v", err)
	}
	if len(respNoEp.Created) != 0 || len(respNoEp.Failed) != 1 || respNoEp.Failed[0]["code"] != "need_episodes" {
		t.Fatalf("AllEpisodes=false resp = %+v, want 0 created + 1 need_episodes", respNoEp)
	}

	// b) AllEpisodes=true + Paused=true -> expands both episodes into 2 paused tasks with proper episode titles
	respAll, err := a.CreateTasks(context.Background(), CreateTasksReq{
		URLs:        []string{seriesURL},
		AllEpisodes: true,
		Paused:      true,
	})
	if err != nil {
		t.Fatalf("CreateTasks(AllEpisodes=true) error: %v", err)
	}
	if len(respAll.Created) != 2 || len(respAll.Failed) != 0 {
		t.Fatalf("AllEpisodes=true resp = %+v, want 2 created + 0 failed", respAll)
	}
	if ran.Load() != 0 {
		t.Fatalf("paused episode tasks should not have started running, ran=%d", ran.Load())
	}
	wantTitles := []string{"Demo Drama 第1集", "Demo Drama 第2集"}
	wantURLs := []string{ts.URL + "/vod-play/100/ep1.html", ts.URL + "/vod-play/100/ep2.html"}
	for i, item := range respAll.Created {
		tk, ok := mgr.Get(item["id"])
		if !ok {
			t.Fatalf("created task %d (%q) not found in manager", i, item["id"])
		}
		if tk.Status != task.StatusPaused || tk.AutoResume {
			t.Fatalf("task %d = %+v, want StatusPaused + AutoResume=false", i, tk)
		}
		if tk.Title != wantTitles[i] {
			t.Fatalf("task %d title = %q, want %q", i, tk.Title, wantTitles[i])
		}
		if tk.URL != wantURLs[i] {
			t.Fatalf("task %d url = %q, want %q", i, tk.URL, wantURLs[i])
		}
	}
}

func TestCreateTasksBatchRateLimitCircuitBreaker(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	oldGap := batchHostMinGap
	batchHostMinGap = 0
	t.Cleanup(func() { batchHostMinGap = oldGap })

	var mu sync.Mutex
	hitsByPath := make(map[string]int)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hitsByPath[r.URL.Path]++
		mu.Unlock()
		http.Error(w, "too many requests", http.StatusTooManyRequests)
	}))
	defer ts.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Download.OutDir = filepath.Join(dir, "out")
	sites, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(0)
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()

	a := New(Options{Config: cfg, Client: client, Sites: sites, Tasks: mgr, StateDir: dir})

	urls := []string{
		ts.URL + "/p/1",
		ts.URL + "/p/2",
		ts.URL + "/p/3",
		ts.URL + "/p/4",
	}
	resp, err := a.CreateTasks(context.Background(), CreateTasksReq{
		URLs:   urls,
		Paused: true,
	})
	if err != nil {
		t.Fatalf("CreateTasks error: %v", err)
	}
	if len(resp.Created) != 0 || len(resp.Failed) != 4 {
		t.Fatalf("resp = %+v, want 0 created + 4 failed", resp)
	}
	for _, idx := range []int{2, 3} {
		if resp.Failed[idx]["url"] != urls[idx] || resp.Failed[idx]["code"] != "rate_limited" {
			t.Fatalf("failed[%d] = %+v, want url=%q code=rate_limited", idx, resp.Failed[idx], urls[idx])
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(hitsByPath) != 2 || hitsByPath["/p/1"] == 0 || hitsByPath["/p/2"] == 0 || hitsByPath["/p/3"] != 0 || hitsByPath["/p/4"] != 0 {
		t.Fatalf("server hitsByPath = %v, want only /p/1 and /p/2 hit (0 hits for /p/3 and /p/4)", hitsByPath)
	}
}

func TestCreateTasksBatchSkipsExistingWithoutResolve(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	oldGap := batchHostMinGap
	batchHostMinGap = 0
	t.Cleanup(func() { batchHostMinGap = oldGap })

	var existingHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/existing/index.m3u8" {
			existingHits.Add(1)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:1,\nseg.ts\n"))
	}))
	defer ts.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Download.OutDir = filepath.Join(dir, "out")
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()

	existingURL := ts.URL + "/existing/index.m3u8"
	mgr.Add(&task.Task{
		ID:     "t-existing",
		URL:    existingURL,
		Title:  "Existing",
		Status: task.StatusQueued,
	})

	a := New(Options{Config: cfg, Tasks: mgr, StateDir: dir})
	newURL := ts.URL + "/fresh/index.m3u8"
	resp, err := a.CreateTasks(context.Background(), CreateTasksReq{
		URLs:   []string{existingURL, newURL},
		Paused: true,
	})
	if err != nil {
		t.Fatalf("CreateTasks error: %v", err)
	}
	if len(resp.Created) != 1 || len(resp.Skipped) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if existingHits.Load() != 0 {
		t.Fatalf("existing URL should be skipped before resolve, got %d upstream hits", existingHits.Load())
	}
}

func TestFindExistingDiskVideoMultiStreamSelectAll(t *testing.T) {
	outDir := t.TempDir()
	baseMedia := resolve.Media{
		Title:      "Multi Page",
		Slug:       "multi-page",
		URL:        "https://site.example/watch/multi-page",
		Provider:   "demo",
		StreamMode: profile.SelectAll,
	}
	s1 := resolve.Stream{ID: "s1", Key: "key-stream-1", URL: "https://cdn.example/s1.m3u8"}
	s2 := resolve.Stream{ID: "s2", Key: "key-stream-2", URL: "https://cdn.example/s2.m3u8"}

	m1 := baseMedia
	m1.Selected = &s1
	m1.Streams = []resolve.Stream{s1}

	m2 := baseMedia
	m2.Selected = &s2
	m2.Streams = []resolve.Stream{s2}

	folder, stem := download.OutputLocation(outDir, "dir", "auto", m1)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	vidPath := filepath.Join(folder, stem+".mp4")
	if err := os.WriteFile(vidPath, []byte("stream1-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	metaRaw, err := json.Marshal(sidecarMetaFile{
		URL:       baseMedia.URL,
		Slug:      baseMedia.Slug,
		StreamKey: s1.Key,
		Video:     filepath.Base(vidPath),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "metadata.json"), metaRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Stream 1 matches its own metadata.json -> skipped.
	if got := findExistingDiskVideo(outDir, "dir", "auto", m1); got != vidPath {
		t.Fatalf("findExistingDiskVideo(stream1) = %q, want %q", got, vidPath)
	}
	// Stream 2 must NOT be falsely skipped via bare folder/stem.* or Stream 1's metadata.json!
	if got := findExistingDiskVideo(outDir, "dir", "auto", m2); got != "" {
		t.Fatalf("findExistingDiskVideo(stream2) = %q, want empty", got)
	}
}

func TestFindExistingTaskForBatchURLGlobalSelectAllWithoutSite(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	selectAll := profile.SelectAll
	cfg.Resolve.Streams.Select = &selectAll

	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	pageURL := "https://unknown-site.example/watch/abc"
	mgr.Add(&task.Task{ID: "t1", URL: pageURL, Status: task.StatusDone})

	a := New(Options{Config: cfg, Tasks: mgr, StateDir: dir})
	if _, _, found := a.findExistingTaskForBatchURL(pageURL, ""); found {
		t.Fatal("expected findExistingTaskForBatchURL=false when global Resolve.Streams.Select=all even without site profile")
	}
}

func TestDeleteTaskLegacyEmptyOutDirAndPrunesEmptyUnfinalizedParent(t *testing.T) {
	outDir := t.TempDir()
	cfg := config.Default()
	cfg.Download.OutDir = outDir
	cfg.Download.AllowDeleteFiles = true

	mgr := task.New(func() int { return 1 })
	defer mgr.Stop()
	a := New(Options{Config: cfg, Tasks: mgr, StateDir: t.TempDir()})
	defer a.Close()

	partsKey := "legacy-unfinalized"
	hash := sha1.Sum([]byte(partsKey))
	partsSub := fmt.Sprintf("task_%s_%x_auto", partsKey, hash[:12])
	videoDir := filepath.Join(outDir, "MY-CODE-001")
	partsDir := filepath.Join(videoDir, "parts", partsSub)
	if err := os.MkdirAll(partsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "00000.ts"), []byte("ts"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Legacy task with empty OutDir and empty Folder (unfinalized).
	mgr.Add(&task.Task{
		ID:       "legacy-1",
		PartsKey: partsKey,
		OutDir:   "",
		Folder:   "",
		Status:   task.StatusPaused,
	})
	if err := a.DeleteTask("legacy-1", true); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if _, err := os.Stat(videoDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty parent video directory %s pruned, err=%v", videoDir, err)
	}
	if _, err := os.Stat(outDir); err != nil {
		t.Fatalf("outDir itself must remain intact: %v", err)
	}
}
