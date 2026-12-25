package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/storage"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

func TestResolveSnapshotMultiStreamProbeAndIdempotency(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	var pageHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/watch/demo":
			n := pageHits.Add(1)
			_, _ = fmt.Fprintf(w, `<html><title>Multi Demo #%d</title><body>
				<script>
					const ad = "http://%s/ads/pre.m3u8";
					const line1 = "http://%s/s1/master.m3u8";
					const line2 = "http://%s/s2/master.m3u8";
				</script>
			</body></html>`, n, r.Host, r.Host, r.Host)
		case "/s1/master.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000,RESOLUTION=1280x720\n720p.m3u8\n")
		case "/s1/720p.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\nseg.ts\n#EXT-X-ENDLIST\n")
		case "/s2/master.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2000,RESOLUTION=1920x1080\n1080p.m3u8\n")
		case "/s2/1080p.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\nseg.ts\n#EXT-X-ENDLIST\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := transport.New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Cache.PageTTLMinutes = 60
	mgr := task.New(nil)
	sitesDir := t.TempDir()
	store, err := profile.NewStore(sitesDir)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{Config: cfg, Client: client, Tasks: mgr, StateDir: t.TempDir(), SitesDir: sitesDir, Sites: store})

	pack := fmt.Appendf(nil, `id: multisite
name: MultiSite
group: video
search:
  strategy: none
  base: %s
resolve:
  strategy: page
  streams:
    exclude: ['(?i)/ads/']
    select: all
`, srv.URL)
	if _, err := a.ImportSiteBytes("multisite.yaml", pack, false); err != nil {
		t.Fatal(err)
	}

	// 1. Resolve signs snapshot with 2 streams (ads excluded) and probes s1
	res, err := a.Resolve(t.Context(), ResolveReq{URL: srv.URL + "/watch/demo"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.ResolveID == "" || len(res.Media.Streams) != 2 || res.Media.StreamMode != "all" {
		t.Fatalf("resolve = %+v", res)
	}
	if len(res.Variants) != 1 || res.Variants[0].Label != "720p" {
		t.Fatalf("s1 variants = %+v", res.Variants)
	}

	// 2. ProbeStream on s2 returns 1080p
	probe, err := a.ProbeStream(t.Context(), ProbeStreamReq{ResolveID: res.ResolveID, StreamID: "s2"})
	if err != nil || !probe.OK || len(probe.Variants) != 1 || probe.Variants[0].Label != "1080p" {
		t.Fatalf("ProbeStream s2 = %+v, err=%v", probe, err)
	}

	// 3. Explicit unavailable quality rejected with 400
	_, err = a.CreateTasks(t.Context(), CreateTasksReq{
		ResolveID: res.ResolveID,
		Streams:   []StreamSelection{{ID: "s2", Quality: "2160p"}},
	})
	requireAppError(t, err, apperr.CodeInvalidInput)

	// 4. Snapshot mode creates BOTH s1 and s2 on same page without false duplicate collision
	req := CreateTasksReq{
		ResolveID:       res.ResolveID,
		ClientRequestID: "req-multi-1",
		Streams: []StreamSelection{
			{ID: "s1"}, // omitted quality -> explicit "auto"
			{ID: "s2", Quality: "1080p"},
		},
	}
	created, err := a.CreateTasks(t.Context(), req)
	if err != nil {
		t.Fatalf("CreateTasks snapshot: %v", err)
	}
	if len(created.Created) != 2 || len(created.Skipped) != 0 {
		t.Fatalf("created = %+v", created)
	}
	t1, _ := mgr.Get(created.Created[0]["id"])
	t2, _ := mgr.Get(created.Created[1]["id"])
	if t1.Quality != "auto" || t1.StrictQuality || t2.Quality != "1080p" || !t2.StrictQuality {
		t.Fatalf("task qualities = (%q strict=%v) (%q strict=%v)", t1.Quality, t1.StrictQuality, t2.Quality, t2.StrictQuality)
	}
	if t1.StreamKey == "" || t2.StreamKey == "" || t1.StreamKey == t2.StreamKey {
		t.Fatalf("distinct streams must have distinct StreamKeys: %q vs %q", t1.StreamKey, t2.StreamKey)
	}

	// 5. Expire snapshot: idempotent replay MUST still succeed (NOT 409)
	a.snapshots.now = func() time.Time { return time.Now().Add(20 * time.Minute) }
	replayed, err := a.CreateTasks(t.Context(), req)
	if err != nil || len(replayed.Created) != 2 {
		t.Fatalf("idempotent replay after snapshot expiry failed: %+v, err=%v", replayed, err)
	}

	// 6. Fresh request on expired snapshot MUST return 409 Conflict
	_, err = a.CreateTasks(t.Context(), CreateTasksReq{
		ResolveID: res.ResolveID,
		Streams:   []StreamSelection{{ID: "s1"}},
	})
	requireAppError(t, err, apperr.CodeConflict)

	// 7. Resolve with bypass_cache=true bypasses 60min pageCache
	a.snapshots.now = time.Now
	beforeHits := pageHits.Load()
	if _, err := a.Resolve(t.Context(), ResolveReq{URL: srv.URL + "/watch/demo"}); err != nil {
		t.Fatal(err)
	}
	if pageHits.Load() != beforeHits {
		t.Fatalf("expected cached resolve hit")
	}
	if _, err := a.Resolve(t.Context(), ResolveReq{URL: srv.URL + "/watch/demo", BypassCache: true}); err != nil {
		t.Fatal(err)
	}
	if pageHits.Load() != beforeHits+1 {
		t.Fatalf("bypass_cache did not fetch fresh page")
	}
}

type stubSink struct {
	got storage.Bundle
}

func (s *stubSink) Name() string { return "stub-remote" }

func (s *stubSink) Deliver(_ context.Context, b storage.Bundle, onProgress storage.ProgressFunc) (storage.DeliverResult, error) {
	s.got = b
	if onProgress != nil {
		onProgress(b.Size, b.Size, 1024)
	}
	return storage.DeliverResult{
		Location: "remote://bucket/" + b.File,
		Folder:   b.Folder,
		File:     b.File,
		Size:     b.Size,
		Local:    false,
	}, nil
}

func TestAppTaskRunnerUsesInjectedSink(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\nseg.ts\n#EXT-X-ENDLIST\n")
		case "/seg.ts":
			_, _ = io.WriteString(w, "segment-bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := transport.New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Download.OutDir = t.TempDir()
	cfg.Media.Remux = false
	cfg.Media.Metadata = false
	cfg.Media.NFO = false
	mgr := task.New(nil)
	sink := &stubSink{}
	a := New(Options{Config: cfg, Client: client, Tasks: mgr, Sink: sink, StateDir: t.TempDir()})
	job := a.makeTask(resolve.Media{
		Provider: "direct",
		Kind:     "single",
		URL:      srv.URL + "/v.m3u8",
		Slug:     "sink-demo",
		Title:    "Sink Demo",
		Streams:  []resolve.Stream{{ID: "s1", Key: "k1", URL: srv.URL + "/v.m3u8"}},
	}, CreateTasksReq{})
	res := a.TaskRunner()(t.Context(), job)
	if res.Err != nil {
		t.Fatalf("TaskRunner with custom sink failed: %v", res.Err)
	}
	if sink.got.File == "" || sink.got.Size != int64(len("segment-bytes")) {
		t.Fatalf("custom sink did not receive bundle: %+v", sink.got)
	}
}
