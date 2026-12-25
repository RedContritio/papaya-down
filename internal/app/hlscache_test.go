package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

func encryptAES128PKCS7(t *testing.T, plain, key, iv []byte) []byte {
	t.Helper()
	pad := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out
}

func TestPlaybackGatePrioritizesPlaybackOverDownloads(t *testing.T) {
	gate := newPlaybackGate(30 * time.Millisecond)
	defer gate.Close()

	// Idle gate lets background download proceed immediately.
	if err := gate.Wait(context.Background()); err != nil {
		t.Fatalf("idle Wait = %v", err)
	}

	release := gate.Enter()
	unblocked := make(chan error, 1)
	go func() {
		unblocked <- gate.Wait(context.Background())
	}()

	select {
	case err := <-unblocked:
		t.Fatalf("Wait unblocked while playback active: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	// Context cancellation unblocks waiting download cleanly without blocking.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := gate.Wait(cancelCtx); err == nil {
		t.Fatalf("expected deadline error while gate active")
	}

	// Releasing playback unblocks background downloads after grace period.
	release()
	select {
	case err := <-unblocked:
		if err != nil {
			t.Fatalf("Wait after release = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("Wait did not unblock after playback release")
	}
}

func TestHLSCacheReusedByDownloadAndSeek(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")

	seg0 := append([]byte{0x47}, bytes.Repeat([]byte("A"), 2048)...)
	seg1 := append([]byte{0x47}, bytes.Repeat([]byte("B"), 2048)...)
	var seg0Hits, seg1Hits atomic.Int32

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/playlist.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\n%s/seg0.ts\n#EXTINF:4.0,\n%s/seg1.ts\n#EXT-X-ENDLIST\n", srv.URL, srv.URL)
		case "/seg0.ts":
			seg0Hits.Add(1)
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write(seg0)
		case "/seg1.ts":
			seg1Hits.Add(1)
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write(seg1)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := transport.New(10 * time.Second)
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}
	cfg := config.Default()
	cfg.Cache.HLSMaxGB = 1
	a := New(Options{
		Config:   cfg,
		StateDir: t.TempDir(),
		Client:   client,
	})
	defer a.Close()

	ctx := context.Background()
	seg0URL := srv.URL + "/seg0.ts"

	// First playback fetch hits upstream and commits to <cache>/hls/.
	st1, err := a.OpenHLSSegment(ctx, seg0URL, "", "")
	if err != nil {
		t.Fatalf("OpenHLSSegment #1: %v", err)
	}
	got1, err := io.ReadAll(st1.Reader)
	_ = st1.Close()
	if err != nil || !bytes.Equal(got1, seg0) {
		t.Fatalf("OpenHLSSegment #1 body mismatch: err=%v len=%d", err, len(got1))
	}
	if seg0Hits.Load() != 1 {
		t.Fatalf("seg0Hits after #1 = %d, want 1", seg0Hits.Load())
	}

	// Second playback fetch (e.g. seek back) hits local cache with zero upstream request.
	st2, err := a.OpenHLSSegment(ctx, seg0URL, "", "")
	if err != nil {
		t.Fatalf("OpenHLSSegment #2: %v", err)
	}
	got2, err := io.ReadAll(st2.Reader)
	_ = st2.Close()
	if err != nil || !bytes.Equal(got2, seg0) || st2.ContentLength != int64(len(seg0)) {
		t.Fatalf("OpenHLSSegment #2 mismatch: err=%v len=%d cl=%d", err, len(got2), st2.ContentLength)
	}
	if seg0Hits.Load() != 1 {
		t.Fatalf("seg0Hits after cache hit = %d, want 1", seg0Hits.Load())
	}

	// CacheStats reflects HLS bytes.
	if stats := a.CacheStats(); stats.HLSBytes != int64(len(seg0)) {
		t.Fatalf("CacheStats().HLSBytes = %d, want %d", stats.HLSBytes, len(seg0))
	}

	// Download reuses seg0 from <cache>/hls/ and only fetches seg1 from upstream.
	outDir := t.TempDir()
	media := resolve.Media{
		Title:   "Cache Reuse Demo",
		Slug:    "cache-reuse",
		URL:     srv.URL + "/watch/1",
		Streams: []resolve.Stream{{ID: "s1", URL: srv.URL + "/playlist.m3u8"}},
	}
	res, err := download.Run(ctx, client, media, download.Request{
		OutDir:       outDir,
		Quality:      "auto",
		Jobs:         2,
		Remux:        false,
		WaitPriority: a.WaitPlaybackPriority,
		ReadCache:    a.ReadHLSCache,
	}, nil)
	if err != nil {
		t.Fatalf("download.Run: %v", err)
	}
	if res.File == "" {
		t.Fatalf("download produced empty output path")
	}
	if seg0Hits.Load() != 1 {
		t.Fatalf("seg0Hits after download = %d, want 1 (should reuse HLS cache)", seg0Hits.Load())
	}
	if seg1Hits.Load() != 1 {
		t.Fatalf("seg1Hits after download = %d, want 1", seg1Hits.Load())
	}
}

func TestTaskLiveSharesPartsDirectlyAndDecryptsAES128(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS", "1")

	key := bytes.Repeat([]byte{0x11}, 16)
	plain0 := append([]byte{0x47}, bytes.Repeat([]byte("0"), 1024)...)
	plain1 := append([]byte{0x47}, bytes.Repeat([]byte("1"), 1024)...)
	enc0 := encryptAES128PKCS7(t, plain0, key, hls.IVFromSeq(0))
	enc1 := encryptAES128PKCS7(t, plain1, key, hls.IVFromSeq(1))

	var seg0Hits, seg1Hits, keyHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:5\n#EXT-X-KEY:METHOD=AES-128,URI=\"%s/key.bin\"\n#EXTINF:4.5,\n%s/seg0.ts\n#EXTINF:5.0,\n%s/seg1.ts\n#EXT-X-ENDLIST\n", srv.URL, srv.URL, srv.URL)
		case "/key.bin":
			keyHits.Add(1)
			_, _ = w.Write(key)
		case "/seg0.ts":
			seg0Hits.Add(1)
			_, _ = w.Write(enc0)
		case "/seg1.ts":
			seg1Hits.Add(1)
			_, _ = w.Write(enc1)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := transport.New(10 * time.Second)
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}
	outDir := t.TempDir()
	mgr := task.New(func() int { return 1 })
	defer mgr.Stop()
	cfg := config.Default()
	cfg.Download.OutDir = outDir
	a := New(Options{
		Config:   cfg,
		StateDir: t.TempDir(),
		Client:   client,
		Tasks:    mgr,
	})
	defer a.Close()

	media := resolve.Media{
		Title:   "Live Parts Sharing",
		Slug:    "live-parts",
		URL:     srv.URL + "/watch/2",
		Streams: []resolve.Stream{{ID: "s1", URL: srv.URL + "/media.m3u8"}},
	}
	mediaRaw, err := json.Marshal(media)
	if err != nil {
		t.Fatal(err)
	}
	tk := &task.Task{
		ID:       "live-aes",
		PartsKey: "live-aes-key",
		Title:    media.Title,
		Slug:     media.Slug,
		URL:      media.URL,
		OutDir:   outDir,
		Quality:  "auto",
		Layout:   "flat",
		Status:   task.StatusPaused,
		Phase:    "paused",
		Media:    mediaRaw,
	}
	mgr.Add(tk)

	// Pre-populate seg0 in parts/ as if downloader already downloaded it before user clicked Play.
	ctx := context.Background()
	layout, err := download.ResolvePartsLayout(ctx, client, media, download.Request{
		PartsKey: tk.PartsKey,
		OutDir:   outDir,
		Layout:   tk.Layout,
		Quality:  tk.Quality,
	})
	if err != nil {
		t.Fatalf("ResolvePartsLayout: %v", err)
	}
	seg0Path := download.SegmentPath(layout.CacheDir, 0, layout.Segments[0].URL)
	if err := download.WritePart(seg0Path, plain0); err != nil {
		t.Fatalf("WritePart seg0: %v", err)
	}

	// TaskLivePlaylist returns decrypted VOD playlist pointing at live-seg/0 and live-seg/1.
	plBody, err := a.TaskLivePlaylist(ctx, tk.ID)
	if err != nil {
		t.Fatalf("TaskLivePlaylist: %v", err)
	}
	plText := string(plBody)
	if strings.Contains(plText, "#EXT-X-KEY") {
		t.Fatalf("live playlist should be decrypted (no EXT-X-KEY):\n%s", plText)
	}
	if !strings.Contains(plText, "live-seg/0") || !strings.Contains(plText, "live-seg/1") || !strings.Contains(plText, "#EXT-X-ENDLIST") {
		t.Fatalf("unexpected live playlist:\n%s", plText)
	}

	// Reading seg0 serves directly from parts/ with ZERO upstream hits.
	s0, err := a.OpenTaskLiveSegment(ctx, tk.ID, 0)
	if err != nil {
		t.Fatalf("OpenTaskLiveSegment(0): %v", err)
	}
	got0, err := io.ReadAll(s0.Reader)
	_ = s0.Close()
	if err != nil || !bytes.Equal(got0, plain0) {
		t.Fatalf("seg0 mismatch: err=%v len=%d", err, len(got0))
	}
	if seg0Hits.Load() != 0 {
		t.Fatalf("seg0Hits = %d, want 0 (must read existing parts/)", seg0Hits.Load())
	}

	// Scrubbing ahead to seg1 fetches upstream, decrypts AES-128, and writes directly to parts/ (zero double-write).
	s1, err := a.OpenTaskLiveSegment(ctx, tk.ID, 1)
	if err != nil {
		t.Fatalf("OpenTaskLiveSegment(1): %v", err)
	}
	got1, err := io.ReadAll(s1.Reader)
	_ = s1.Close()
	if err != nil || !bytes.Equal(got1, plain1) {
		t.Fatalf("seg1 mismatch: err=%v len=%d", err, len(got1))
	}
	if seg1Hits.Load() != 1 || keyHits.Load() != 1 {
		t.Fatalf("hits after seg1 fetch: seg1=%d key=%d, want 1/1", seg1Hits.Load(), keyHits.Load())
	}
	seg1Path := download.SegmentPath(layout.CacheDir, 1, layout.Segments[1].URL)
	diskSeg1, err := os.ReadFile(seg1Path)
	if err != nil || !bytes.Equal(diskSeg1, plain1) {
		t.Fatalf("seg1 not written decrypted to parts/: err=%v len=%d", err, len(diskSeg1))
	}
	// Verify HLS disk cache stays untouched (no duplicate write in <cache>/hls/).
	if stats := a.CacheStats(); stats.HLSBytes != 0 {
		t.Fatalf("CacheStats().HLSBytes = %d, want 0 (zero double-write)", stats.HLSBytes)
	}

	// Now running download.Run reuses BOTH seg0 and seg1 from parts/ with 0 extra segment fetches!
	res, err := download.Run(ctx, client, media, download.Request{
		PartsKey: tk.PartsKey,
		OutDir:   outDir,
		Layout:   tk.Layout,
		Quality:  tk.Quality,
		Jobs:     2,
		Remux:    false,
	}, nil)
	if err != nil {
		t.Fatalf("download.Run: %v", err)
	}
	if seg0Hits.Load() != 0 || seg1Hits.Load() != 1 {
		t.Fatalf("download fetched already-cached parts: seg0Hits=%d seg1Hits=%d", seg0Hits.Load(), seg1Hits.Load())
	}
	outBytes, err := os.ReadFile(filepath.Clean(res.File))
	if err != nil || !bytes.Equal(outBytes, append(append([]byte(nil), plain0...), plain1...)) {
		t.Fatalf("final output mismatch: err=%v len=%d", err, len(outBytes))
	}
}
