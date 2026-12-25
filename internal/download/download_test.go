package download

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/ffmpeg"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

const fixtureBase = "https://video.example.invalid/"

type fixtureClient struct {
	bodies map[string]string
	mu     sync.Mutex
	calls  map[string]int
}

func (c *fixtureClient) Get(_ context.Context, url string, _ transport.Request) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	name := strings.TrimPrefix(url, fixtureBase)
	c.calls[name]++
	body, ok := c.bodies[name]
	if !ok || name == url {
		return nil, fmt.Errorf("unexpected request: %s", url)
	}
	return []byte(body), nil
}

func (*fixtureClient) ConsumeCtx(ctx context.Context, _ int) error { return ctx.Err() }

func newDownloadFixture(keyTag string) (*fixtureClient, resolve.Media) {
	const master = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000,RESOLUTION=1280x720\nmedia.m3u8\n"
	const header = "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:42\n#EXT-X-MAP:URI=\"init.mp4\"\n"
	const segments = "#EXTINF:1.0,\nseg0.m4s\n#EXTINF:1.0,\nseg1.m4s\n#EXTINF:1.0,\nseg2.m4s\n#EXT-X-ENDLIST\n"
	return &fixtureClient{calls: make(map[string]int), bodies: map[string]string{
			"master.m3u8": master, "media.m3u8": header + keyTag + segments,
			"init.mp4": "init|", "seg0.m4s": "seg0|", "seg1.m4s": "seg1|", "seg2.m4s": "seg2|",
		}}, resolve.Media{Slug: "sample", Meta: map[string]any{
			"sources": map[string]any{"master": fixtureBase + "master.m3u8"},
		}}
}

func requireDownloadedFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s = %q, want %q", path, got, want)
	}
}

func TestRunProgressiveFMP4(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keep   bool
		cached bool
		limit  int
		want   string
	}{
		{name: "remove parts", want: "init|seg0|seg1|seg2|"},
		{name: "keep parts", keep: true, want: "init|seg0|seg1|seg2|"},
		{name: "resume from cache", keep: true, cached: true, want: "init|seg0|cached1|seg2|"},
		{name: "limit", keep: true, limit: 2, want: "init|seg0|seg1|"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, item := newDownloadFixture("")
			opts := Options{OutDir: t.TempDir(), Jobs: 3, KeepParts: tc.keep, Limit: tc.limit}
			root := filepath.Join(opts.OutDir, "sample")
			parts := fixtureParts(root, item)
			if tc.cached {
				delete(client.bodies, "seg1.m4s")
				if err := os.MkdirAll(parts, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(parts, fixtureSegment(1)), []byte("cached1|"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var final Progress
			res, err := Run(context.Background(), client, item, opts, func(p Progress) {
				if p.Phase == "done" {
					final = p
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(root, "sample_720p.mp4")
			if res.File != out || res.Folder != root || res.Size != int64(len(tc.want)) ||
				res.Quality != "720p" || res.Resolution != "1280x720" || res.Height != 720 || res.Interrupted {
				t.Errorf("result = %+v", res)
			}
			requireDownloadedFile(t, out, tc.want)

			total, cached := 3, 0
			if tc.limit != 0 {
				total = tc.limit
			}
			if tc.cached {
				cached = 1
			}
			if final.Phase != "done" || final.Done != total || final.Total != total || final.Cached != cached ||
				final.Out != out || final.Bytes != int64(len(tc.want)) {
				t.Errorf("final progress = %+v, want total %d and cached %d", final, total, cached)
			}
			for i := 0; i < 3; i++ {
				name := fmt.Sprintf("seg%d.m4s", i)
				wantCalls := 1
				if i >= total || (i == 1 && tc.cached) {
					wantCalls = 0
				}
				if got := client.calls[name]; got != wantCalls {
					t.Errorf("requests for %s = %d, want %d", name, got, wantCalls)
				}
			}
			if !tc.keep {
				if _, err := os.Stat(filepath.Dir(filepath.Dir(parts))); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("parts directory should be removed, stat error = %v", err)
				}
				return
			}
			entries, err := os.ReadDir(parts)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != total+1 {
				t.Errorf("parts directory has %d files, want %d", len(entries), total+1)
			}
			requireDownloadedFile(t, filepath.Join(parts, fixtureInitName()), "init|")
			for i := 0; i < total; i++ {
				want := fmt.Sprintf("seg%d|", i)
				if i == 1 && tc.cached {
					want = "cached1|"
				}
				requireDownloadedFile(t, filepath.Join(parts, fixtureSegment(i)), want)
			}
		})
	}
}

func TestRunAES128(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ivAttribute string
	}{
		{name: "media sequence IV"},
		{name: "explicit IV", ivAttribute: ",IV=0x000000000000000000000000000000ff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, item := newDownloadFixture("#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"" + tc.ivAttribute + "\n")
			const key = "0123456789abcdef"
			client.bodies["key.bin"] = key
			block, err := aes.NewCipher([]byte(key))
			if err != nil {
				t.Fatal(err)
			}
			plaintext := []string{"first plaintext|", "second plaintext spans a block|", "third|"}
			for i, plain := range plaintext {
				iv := make([]byte, aes.BlockSize)
				binary.BigEndian.PutUint64(iv[8:], uint64(42+i))
				if tc.ivAttribute != "" {
					iv[15] = 0xff
				}
				pad := aes.BlockSize - len(plain)%aes.BlockSize
				body := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
				cipher.NewCBCEncrypter(block, iv).CryptBlocks(body, body)
				client.bodies[fmt.Sprintf("seg%d.m4s", i)] = string(body)
			}
			res, err := Run(context.Background(), client, item, Options{OutDir: t.TempDir(), Jobs: 1}, nil)
			if err != nil {
				t.Fatal(err)
			}
			requireDownloadedFile(t, res.File, "init|"+strings.Join(plaintext, ""))
			if got := client.calls["key.bin"]; got != 1 {
				t.Errorf("key requests = %d, want 1", got)
			}
		})
	}
}

func TestRunIncompleteSegment(t *testing.T) {
	client, item := newDownloadFixture("")
	client.bodies["seg1.m4s"] = ""
	outDir := t.TempDir()
	var incomplete Progress
	res, err := Run(context.Background(), client, item, Options{OutDir: outDir, Jobs: 3}, func(p Progress) {
		if p.Phase == "incomplete" {
			incomplete = p
		}
	})
	if !errors.Is(err, ErrIncomplete) || !res.Interrupted {
		t.Fatalf("Run() = %+v, %v; want interrupted with ErrIncomplete", res, err)
	}
	if incomplete.Phase != "incomplete" || incomplete.Done != 2 || incomplete.Total != 3 {
		t.Errorf("incomplete progress = %+v", incomplete)
	}
	parts := fixtureParts(filepath.Join(outDir, "sample"), item)
	requireDownloadedFile(t, filepath.Join(parts, fixtureSegment(0)), "seg0|")
	requireDownloadedFile(t, filepath.Join(parts, fixtureSegment(2)), "seg2|")
}

func fixtureParts(root string, item resolve.Media) string {
	s, _ := item.EffectiveStream()
	sum := sha1.Sum([]byte(s.URL))
	initHash := sha1.Sum([]byte(fixtureBase + "init.mp4"))
	return filepath.Join(root, "parts", fmt.Sprintf("720p_%x", sum[:4]), fmt.Sprintf("map_%x", initHash))
}

func fixtureInitName() string {
	initHash := sha1.Sum([]byte(fixtureBase + "init.mp4"))
	return fmt.Sprintf("init_%x.mp4", initHash[:6])
}

func fixtureSegment(i int) string {
	return urltool.SegName(i, fmt.Sprintf("%sseg%d.m4s", fixtureBase, i))
}

type blockingSegmentClient struct {
	*fixtureClient
	started chan struct{}
}

func (c blockingSegmentClient) Get(ctx context.Context, url string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(url, "seg0.m4s") {
		close(c.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.fixtureClient.Get(ctx, url, req)
}

func TestRunProgressiveCancellation(t *testing.T) {
	fixture, item := newDownloadFixture("")
	client := blockingSegmentClient{fixture, make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outDir := t.TempDir()
	progress := make(chan Progress, 8)
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, client, item, Options{OutDir: outDir, Jobs: 1}, func(p Progress) { progress <- p })
		done <- err
	}()
	select {
	case <-client.started:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("segment download never started")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run hung after cancellation")
	}
	close(progress)
	root := filepath.Join(outDir, item.Slug)
	requireDownloadedFile(t, filepath.Join(fixtureParts(root, item), fixtureInitName()), "init|")
	for p := range progress {
		if p.Phase == "done" || p.Out != "" {
			t.Errorf("canceled download reported output: %+v", p)
		}
	}
	if pending, err := filepath.Glob(filepath.Join(root, ".*.tmp.mp4")); err != nil || len(pending) != 0 {
		t.Fatalf("staging files = %v, %v", pending, err)
	}
}

func TestRunProgressiveFailurePreservesFinal(t *testing.T) {
	client, item := newDownloadFixture(`#EXT-X-KEY:METHOD=AES-128,URI="key.bin"` + "\n")
	const key = "0123456789abcdef"
	client.bodies["key.bin"] = key
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	bad := make([]byte, aes.BlockSize)
	iv := make([]byte, aes.BlockSize)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(bad, bad)
	for i := 0; i < 3; i++ {
		client.bodies[fmt.Sprintf("seg%d.m4s", i)] = string(bad)
	}
	outDir := t.TempDir()
	root := filepath.Join(outDir, item.Slug)
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(root, "sample_720p.mp4")
	if err := os.WriteFile(final, []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), client, item, Options{OutDir: outDir, Jobs: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "PKCS#7") {
		t.Fatalf("Run error = %v, want PKCS#7 error", err)
	}
	requireDownloadedFile(t, final, "existing")
}

func TestRunRejectsUnsupportedPlaylist(t *testing.T) {
	client, item := newDownloadFixture("#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"key.bin\"\n")
	_, err := Run(context.Background(), client, item, Options{OutDir: t.TempDir()}, nil)
	if err == nil || !strings.Contains(err.Error(), "SAMPLE-AES") {
		t.Fatalf("Run error = %v, want unsupported method", err)
	}
	if client.calls["init.mp4"] != 0 || client.calls["seg0.m4s"] != 0 {
		t.Errorf("requested media from unsupported playlist: %v", client.calls)
	}
}

func TestFFmpegOutputStaging(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell executable")
	}
	for _, tc := range []struct {
		name, exit, want string
	}{
		{"failure", "1", "existing"},
		{"success", "0", "converted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ff := filepath.Join(dir, "ffmpeg")
			script := "#!/bin/sh\nfor out; do :; done\ncase \"$out\" in *.tmp.mp4) ;; *) exit 2 ;; esac\nprintf converted > \"$out\"\nexit " + tc.exit + "\n"
			if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "final.mp4")
			if err := os.WriteFile(out, []byte("existing"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := runFFmpeg(context.Background(), ff, "source.ts", out, "off"); (err != nil) != (tc.exit != "0") {
				t.Fatalf("runFFmpeg() = %v", err)
			}
			requireDownloadedFile(t, out, tc.want)
			if pending, err := filepath.Glob(filepath.Join(dir, "*.tmp.mp4")); err != nil || len(pending) != 0 {
				t.Fatalf("staging files = %v, %v", pending, err)
			}
		})
	}
}

func TestRunIsolatesPartsByMaster(t *testing.T) {
	first, item := newDownloadFixture("")
	outDir := t.TempDir()
	opts := Options{OutDir: outDir, KeepParts: true}
	if _, err := Run(context.Background(), first, item, opts, nil); err != nil {
		t.Fatal(err)
	}
	originalParts := fixtureParts(filepath.Join(outDir, item.Slug), item)
	second, item := newDownloadFixture("")
	item.Meta["sources"].(map[string]any)["master"] = fixtureBase + "second.m3u8"
	second.bodies["second.m3u8"] = second.bodies["master.m3u8"]
	second.bodies["init.mp4"] = "another init|"
	second.bodies["seg0.m4s"] = "another seg0|"
	opts.KeepParts = false
	res, err := Run(context.Background(), second, item, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireDownloadedFile(t, res.File, "another init|another seg0|seg1|seg2|")
	requireDownloadedFile(t, filepath.Join(originalParts, fixtureInitName()), "init|")
	requireDownloadedFile(t, filepath.Join(originalParts, fixtureSegment(0)), "seg0|")
}

func TestRunProgressiveCanceledBeforeWorkers(t *testing.T) {
	client, item := newDownloadFixture("")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := Options{OutDir: t.TempDir(), Jobs: 1}
	finished := make(chan error, 1)
	go func() {
		_, err := Run(ctx, client, item, opts, func(p Progress) {
			if p.Phase == "download" && p.Message == "开始下载 720p" {
				cancel()
			}
		})
		finished <- err
	}()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("progressive writer waited for a segment after cancellation")
	}
	for i := 0; i < 3; i++ {
		if client.calls[fmt.Sprintf("seg%d.m4s", i)] != 0 {
			t.Fatalf("segment requested after cancellation: %v", client.calls)
		}
	}
}

func TestRunPartsKeyIsolation(t *testing.T) {
	first, item := newDownloadFixture("")
	req := Request{OutDir: t.TempDir(), PartsKey: "task/1", KeepParts: true, Limit: 1}
	firstResult, err := Run(context.Background(), first, item, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := newDownloadFixture("")
	second.bodies["init.mp4"], second.bodies["seg0.m4s"] = "second init|", "second frag|"
	secondReq := req
	secondReq.PartsKey, secondReq.KeepParts = "task:1", false
	res, err := Run(context.Background(), second, item, secondReq, nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(firstResult.File) != "sample_720p.mp4" || res.File == firstResult.File {
		t.Fatalf("output paths = %q and %q", firstResult.File, res.File)
	}
	requireDownloadedFile(t, res.File, "second init|second frag|")
	requireDownloadedFile(t, firstResult.File, "init|seg0|")
	req.TargetOut = firstResult.File
	if err := os.Rename(firstResult.File, firstResult.File+".moved"); err != nil {
		t.Fatal(err)
	}
	delete(first.bodies, "init.mp4")
	delete(first.bodies, "seg0.m4s")
	res, err = Run(context.Background(), first, item, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.File != req.TargetOut {
		t.Fatalf("retry output = %q, want %q", res.File, req.TargetOut)
	}
	requireDownloadedFile(t, res.File, "init|seg0|")
}

func TestRunChangedInitMapInvalidatesFragments(t *testing.T) {
	client, item := newDownloadFixture("")
	req := Request{OutDir: t.TempDir(), KeepParts: true, Limit: 1}
	if _, err := Run(context.Background(), client, item, req, nil); err != nil {
		t.Fatal(err)
	}
	client.bodies["media.m3u8"] = strings.ReplaceAll(client.bodies["media.m3u8"], "init.mp4", "new-init.mp4")
	client.bodies["new-init.mp4"], client.bodies["seg0.m4s"] = "new init|", "new frag|"
	res, err := Run(context.Background(), client, item, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireDownloadedFile(t, res.File, "new init|new frag|")
	if client.calls["seg0.m4s"] != 2 || client.calls["new-init.mp4"] != 1 {
		t.Fatalf("unexpected calls: %v", client.calls)
	}
}

type gatedFirstFragment struct {
	*fixtureClient
	started, release chan struct{}
}

func (c gatedFirstFragment) Get(ctx context.Context, url string, req transport.Request) ([]byte, error) {
	if url == fixtureBase+"seg0.m4s" {
		close(c.started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.release:
		}
	}
	return c.fixtureClient.Get(ctx, url, req)
}

func TestRunStageReadyAfterFirstFragment(t *testing.T) {
	fixture, item := newDownloadFixture("")
	client := gatedFirstFragment{fixture, make(chan struct{}), make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stages := make(chan string, 2)
	req := Request{OutDir: t.TempDir(), Limit: 1, OnStageReady: func(path string) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
		}
		stages <- string(body)
	}}
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, client, item, req, nil)
		done <- err
	}()
	select {
	case <-client.started:
	case <-ctx.Done():
		t.Fatal("first fragment request did not start")
	}
	select {
	case stage := <-stages:
		t.Errorf("staging announced before fragment write: %q", stage)
	default:
	}
	close(client.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("download did not finish")
	}
	if len(stages) != 1 {
		t.Fatalf("got %d staging callbacks, want 1", len(stages))
	}
	if got := <-stages; got != "init|seg0|" {
		t.Fatalf("staging contained %q", got)
	}
}

func TestPickVariantAutoPrefersVideo(t *testing.T) {
	variants := []hls.Variant{
		{Label: "auto", Bandwidth: 9_000_000, Segments: 1},
		{Label: "720p", Height: 720, Segments: 1},
		{Label: "1080p", Height: 1080, Segments: 1},
		{Label: "2160p", Height: 2160, Segments: 1, Error: "unavailable"},
	}
	for _, quality := range []string{"", "auto", "AuTo"} {
		if got, ok := pickVariant(variants, quality); !ok || got.Height != 1080 {
			t.Errorf("pickVariant(%q) = %+v, %v", quality, got, ok)
		}
	}
	if got, ok := pickVariant(variants[:1], "auto"); !ok || got.Label != "auto" {
		t.Errorf("unknown-resolution fallback = %+v, %v", got, ok)
	}
}

func TestRunLimiterCancellation(t *testing.T) {
	for _, part := range []string{"init", "fragment"} {
		t.Run(part, func(t *testing.T) {
			client, item := newDownloadFixture("")
			if part == "fragment" {
				client.bodies["media.m3u8"] = strings.ReplaceAll(client.bodies["media.m3u8"], "#EXT-X-MAP:URI=\"init.mp4\"\n", "")
			}
			limiter := transport.NewRateLimiter()
			limiter.SetBytesPerSec(1)
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			started := time.Now()
			_, err := Run(ctx, client, item, Request{OutDir: t.TempDir(), Limit: 1, Limiter: limiter}, nil)
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 2*time.Second {
				t.Fatalf("Run returned %v after %v", err, time.Since(started))
			}
			target := "init.mp4"
			if part == "fragment" {
				target = "seg0.m4s"
			}
			if client.calls[target] != 1 {
				t.Fatalf("requests for %s = %d", target, client.calls[target])
			}
		})
	}
}

func TestRunSkipsConfirmedUpstreamEmptySegmentWithinOnePercent(t *testing.T) {
	t.Run("skips 1 of 100 confirmed empty segments", func(t *testing.T) {
		fixture, item, _ := tsDownloadFixture(100)
		fixture.bodies["seg42.ts"] = ""
		var lastMsg string
		res, err := Run(context.Background(), fixture, item, Request{OutDir: t.TempDir(), Jobs: 8}, func(p Progress) {
			if p.Phase == "done" {
				lastMsg = p.Message
			}
		})
		if err != nil {
			t.Fatalf("Run() error = %v, want nil (1%% empty skip)", err)
		}
		if res.SkippedEmpty != 1 || !strings.Contains(lastMsg, "跳过 1 个源站空分片") {
			t.Fatalf("result=%+v, doneMsg=%q", res, lastMsg)
		}
		if fixture.calls["seg42.ts"] < 2 {
			t.Fatalf("empty segment calls = %d, want >= 2 confirmations", fixture.calls["seg42.ts"])
		}
	})

	t.Run("fails when empty segments exceed 1 percent", func(t *testing.T) {
		fixture, item, _ := tsDownloadFixture(100)
		fixture.bodies["seg10.ts"] = ""
		fixture.bodies["seg20.ts"] = ""
		res, err := Run(context.Background(), fixture, item, Request{OutDir: t.TempDir(), Jobs: 8}, nil)
		if !errors.Is(err, ErrIncomplete) || !res.Interrupted {
			t.Fatalf("Run() = %+v, %v; want ErrIncomplete (>1%%)", res, err)
		}
	})
}

func TestRunKeepsCollidingMetadataSeparate(t *testing.T) {
	client, item := newDownloadFixture("")
	req := Request{OutDir: t.TempDir(), PartsKey: "first", Metadata: true, NFO: true}
	first, err := Run(context.Background(), client, item, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.PartsKey = "second"
	second, err := Run(context.Background(), client, item, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.File == second.File {
		t.Fatalf("both tasks claim %s", first.File)
	}
	metaPaths := make(map[string]bool)
	nfoPaths := make(map[string]bool)
	for _, res := range []Result{first, second} {
		wantStem := strings.TrimSuffix(filepath.Base(res.File), filepath.Ext(res.File))
		var metaPath, nfoPath string
		for _, file := range res.MetaFiles {
			base := filepath.Base(file)
			switch {
			case base == "metadata.json" || strings.HasSuffix(base, ".metadata.json"):
				metaPath = filepath.Join(res.Folder, file)
			case strings.HasSuffix(base, ".nfo"):
				nfoPath = filepath.Join(res.Folder, file)
			}
		}
		if metaPath == "" || nfoPath == "" || filepath.Dir(metaPath) != filepath.Dir(res.File) || filepath.Dir(nfoPath) != filepath.Dir(res.File) {
			t.Fatalf("metadata paths for %s: %v", res.File, res.MetaFiles)
		}
		if filepath.Base(nfoPath) != wantStem+".nfo" {
			t.Fatalf("nfo path = %s, want %s.nfo", nfoPath, wantStem)
		}
		if metaPaths[metaPath] || nfoPaths[nfoPath] {
			t.Fatalf("colliding metadata path reused: %s / %s", metaPath, nfoPath)
		}
		metaPaths[metaPath] = true
		nfoPaths[nfoPath] = true
		if _, err := os.Stat(nfoPath); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatal(err)
		}
		var meta struct {
			Video string `json:"video"`
		}
		if err := json.Unmarshal(body, &meta); err != nil || meta.Video != filepath.Base(res.File) {
			t.Fatalf("metadata = %s, want video %s, error = %v", body, res.File, err)
		}
	}
}

func TestRunRejectsOccupiedTargetOut(t *testing.T) {
	client, item := newDownloadFixture("")
	dir := t.TempDir()
	target := filepath.Join(dir, "previous.mp4")
	if err := os.WriteFile(target, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), client, item, Request{OutDir: dir, PartsKey: "task", TargetOut: target}, nil)
	if err != nil || res.File == target {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	requireDownloadedFile(t, target, "replacement")
	requireDownloadedFile(t, res.File, "init|seg0|seg1|seg2|")
}

func TestRunSkipsGapSegments(t *testing.T) {
	for _, name := range []string{"TS", "fMP4"} {
		t.Run(name, func(t *testing.T) {
			client, item := newDownloadFixture("")
			playlist := strings.ReplaceAll(client.bodies["media.m3u8"], "seg1.m4s", "#EXT-X-GAP\nmissing-404.m4s")
			want := "init|seg0|seg2|"
			if name == "TS" {
				playlist = strings.ReplaceAll(playlist, "#EXT-X-MAP:URI=\"init.mp4\"\n", "")
				want = "seg0|seg2|"
			}
			client.bodies["media.m3u8"] = playlist
			var final Progress
			res, err := Run(context.Background(), client, item, Request{
				OutDir: t.TempDir(), Jobs: 3,
			}, func(p Progress) {
				if p.Phase == "done" {
					final = p
				}
			})
			if err != nil {
				t.Fatalf("Run = %+v, %v", res, err)
			}
			requireDownloadedFile(t, res.File, want)
			if client.calls["missing-404.m4s"] != 0 || final.Done != 3 || final.Total != 3 || final.Cached != 0 {
				t.Fatalf("requests = %v, final progress = %+v", client.calls, final)
			}
		})
	}
}

func TestRunLayouts(t *testing.T) {
	for _, tc := range []struct {
		name, layout, code, slug, cast, folder, stem, nfo string
	}{
		{"flat", "flat", "", "demo-101", "Actor", "demo-101", "demo-101_720p", "demo-101_720p.nfo"},
		{"unknown", "unknown", "", "demo-101", "Actor", "demo-101", "demo-101_720p", "demo-101_720p.nfo"},
		{"code", " EMBY_CODE ", "DEMO-101", "demo_101", "Actor", "DEMO-101", "DEMO-101", "DEMO-101.nfo"},
		{"cast", "emby_cast", "DEMO-101", "demo101", "Actor", "Actor/DEMO-101", "DEMO-101", "DEMO-101.nfo"},
		{"no code keeps slug", "emby_code", "", "vod-123-ep1", "Actor", "vod-123-ep1", "vod-123-ep1", "vod-123-ep1.nfo"},
		{"unsafe segments", "emby_cast", "", `../clip\name..more`, `../演员\A..B`, "_演员_A_B/_clip_name_more", "_clip_name_more", "_clip_name_more.nfo"},
		{"empty segments", "emby_cast", "", "..", "..", "未分类/video", "video", "video.nfo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, item := newDownloadFixture("")
			item.Code = tc.code
			item.Slug = tc.slug
			item.Cast = []string{tc.cast, "Second"}
			req := Request{OutDir: t.TempDir(), Layout: tc.layout, Metadata: true, NFO: true}
			res, err := Run(context.Background(), client, item, req, nil)
			folder := filepath.Join(req.OutDir, filepath.FromSlash(tc.folder))
			if err != nil || res.Folder != folder || res.File != filepath.Join(folder, tc.stem+".mp4") {
				t.Fatalf("Run = %+v, %v, want folder %q and stem %q", res, err, folder, tc.stem)
			}
			if _, err := os.Stat(filepath.Join(folder, tc.nfo)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRunEmbyCollisionIsolatesMetadata(t *testing.T) {
	for _, layout := range []string{"emby_code", "emby_cast"} {
		t.Run(layout, func(t *testing.T) {
			req := Request{OutDir: t.TempDir(), Layout: layout, Metadata: true, NFO: true}
			download := func(slug, key, video, poster string) Result {
				t.Helper()
				client, item := newDownloadFixture("")
				item.Slug, item.Title, item.Code = slug, slug, "DEMO-101"
				item.Cast = []string{"Actor"}
				item.Cover = fixtureBase + "poster.jpg"
				client.bodies["poster.jpg"] = poster
				client.bodies["seg0.m4s"] = video
				req.OutputKey = key
				res, err := Run(t.Context(), client, item, req, nil)
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			firstPoster, secondPoster := "\xff\xd8\xfffirst", "\xff\xd8\xffsecond"
			first := download("DEMO-101", "first", "first|", firstPoster)
			second := download("DEMO-101-hd", "second", "second|", secondPoster)
			hash := sha1.Sum([]byte("second"))
			if got, want := second.Folder, fmt.Sprintf("%s_%x", first.Folder, hash[:6]); got != want {
				t.Fatalf("collision folder = %q, want %q", got, want)
			}
			for _, tc := range []struct {
				res                 Result
				slug, video, poster string
			}{
				{first, "DEMO-101", "init|first|seg1|seg2|", firstPoster},
				{second, "DEMO-101-hd", "init|second|seg1|seg2|", secondPoster},
			} {
				if tc.res.File != filepath.Join(tc.res.Folder, "DEMO-101.mp4") {
					t.Fatalf("unexpected video path: %+v", tc.res)
				}
				requireDownloadedFile(t, tc.res.File, tc.video)
				requireDownloadedFile(t, filepath.Join(tc.res.Folder, "poster.jpg"), tc.poster)
				body, err := os.ReadFile(filepath.Join(tc.res.Folder, "metadata.json"))
				if err != nil {
					t.Fatal(err)
				}
				var metadata map[string]any
				if err := json.Unmarshal(body, &metadata); err != nil || metadata["slug"] != tc.slug || metadata["video"] != "DEMO-101.mp4" {
					t.Fatalf("metadata = %s, %v", body, err)
				}
				nfo, err := os.ReadFile(filepath.Join(tc.res.Folder, "DEMO-101.nfo"))
				if err != nil || !bytes.Contains(nfo, []byte("<title>"+tc.slug+"</title>")) {
					t.Fatalf("NFO = %s, %v", nfo, err)
				}
			}
		})
	}
}

type failingSegmentClient struct {
	*fixtureClient
	failures map[string]int
	err      error
}

func (c failingSegmentClient) Get(ctx context.Context, url string, req transport.Request) ([]byte, error) {
	name := strings.TrimPrefix(url, fixtureBase)
	if limit := c.failures[name]; limit > 0 {
		c.mu.Lock()
		if c.calls[name] < limit {
			c.calls[name]++
			c.mu.Unlock()
			return nil, c.err
		}
		c.mu.Unlock()
	}
	return c.fixtureClient.Get(ctx, url, req)
}

func tsDownloadFixture(count int) (*fixtureClient, resolve.Media, string) {
	client, item := newDownloadFixture("")
	var playlist, output strings.Builder
	playlist.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:1\n")
	for i := range count {
		name := fmt.Sprintf("seg%d.ts", i)
		body := fmt.Sprintf("seg%d|", i)
		fmt.Fprintf(&playlist, "#EXTINF:1.0,\n%s\n", name)
		client.bodies[name] = body
		output.WriteString(body)
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")
	client.bodies["media.m3u8"] = playlist.String()
	return client, item, output.String()
}

func TestRunRetriesFailedSegmentsInTailPasses(t *testing.T) {
	fixture, item, want := tsDownloadFixture(30)
	client := failingSegmentClient{
		fixtureClient: fixture,
		failures:      map[string]int{"seg2.ts": 1, "seg23.ts": 2},
		err:           errors.New("CDN unavailable"),
	}
	t.Parallel()
	var rounds []string
	res, err := Run(context.Background(), client, item, Options{OutDir: t.TempDir(), Jobs: 8}, func(p Progress) {
		if strings.HasPrefix(p.Message, "补下重试") {
			rounds = append(rounds, p.Message)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	requireDownloadedFile(t, res.File, want)
	if len(rounds) != 2 || fixture.calls["seg2.ts"] != 2 || fixture.calls["seg23.ts"] != 3 || fixture.calls["seg29.ts"] != 1 {
		t.Fatalf("retry rounds = %v, requests = %v", rounds, fixture.calls)
	}
}

func TestRunStopsAfterConsecutiveSegmentFailures(t *testing.T) {
	fixture, item, _ := tsDownloadFixture(100)
	client := failingSegmentClient{fixtureClient: fixture, failures: make(map[string]int), err: errors.New("CDN unavailable")}
	for i := range 100 {
		client.failures[fmt.Sprintf("seg%d.ts", i)] = 1
	}
	const jobs = 4
	var retried bool
	_, err := Run(context.Background(), client, item, Options{OutDir: t.TempDir(), Jobs: jobs}, func(p Progress) {
		if strings.HasPrefix(p.Message, "补下重试") {
			retried = true
		}
	})
	if !errors.Is(err, client.err) {
		t.Fatalf("Run error = %v; want %v", err, client.err)
	}
	calls := 0
	for i := range 100 {
		calls += fixture.calls[fmt.Sprintf("seg%d.ts", i)]
	}
	if retried || calls < 16 || calls > 16+jobs-1 {
		t.Fatalf("segment calls = %d, tail retry = %v", calls, retried)
	}
}

func TestRunPreservesPartsAfterTailRetryExhaustion(t *testing.T) {
	t.Parallel()
	fixture, item, want := tsDownloadFixture(3)
	client := failingSegmentClient{
		fixtureClient: fixture,
		failures:      map[string]int{"seg1.ts": 3},
		err:           errors.New("CDN unavailable"),
	}
	options := Options{OutDir: t.TempDir(), Jobs: 3}
	_, err := Run(context.Background(), client, item, options, nil)
	if !errors.Is(err, client.err) || fixture.calls["seg1.ts"] != 3 {
		t.Fatalf("Run error = %v, segment requests = %v", err, fixture.calls)
	}

	res, err := Run(context.Background(), client, item, options, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireDownloadedFile(t, res.File, want)
	if fixture.calls["seg0.ts"] != 1 || fixture.calls["seg2.ts"] != 1 {
		t.Fatalf("resume fetched previously completed segments: %v", fixture.calls)
	}
}

type segmentGateClient struct {
	*fixtureClient
	url     string
	started chan struct{}
	release chan struct{}
}

func (c segmentGateClient) Get(ctx context.Context, url string, req transport.Request) ([]byte, error) {
	if url == c.url {
		close(c.started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.release:
		}
	}
	return c.fixtureClient.Get(ctx, url, req)
}

func cacheFixturePart(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunPrescansCachedPartsImmediately(t *testing.T) {
	fixture, item, want := tsDownloadFixture(10)
	opts := Options{OutDir: t.TempDir(), Jobs: 1}
	dir := filepath.Dir(fixtureParts(filepath.Join(opts.OutDir, item.Slug), item))
	cached := map[int]bool{0: true, 1: true, 5: true, 7: true, 9: true}
	var cachedBytes int64
	for i := range cached {
		name := fmt.Sprintf("seg%d.ts", i)
		cachedBytes += int64(len(fixture.bodies[name]))
		cacheFixturePart(t, dir, urltool.SegName(i, fixtureBase+name), fixture.bodies[name])
	}
	client := segmentGateClient{fixture, fixtureBase + "seg2.ts", make(chan struct{}), make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var initial Progress
	var result Result
	done := make(chan error, 1)
	go func() {
		var err error
		result, err = Run(ctx, client, item, opts, func(p Progress) {
			if p.Phase == "download" && initial.Phase == "" {
				initial = p
			}
		})
		done <- err
	}()
	select {
	case <-client.started:
		if initial.Done != 5 || initial.Cached != 5 || initial.Total != 10 || initial.Bytes != cachedBytes || initial.ETA != 0 ||
			initial.Message != "继续下载 720p（已复用 5 片）" {
			t.Errorf("initial progress = %+v", initial)
		}
	case err := <-done:
		t.Fatalf("Run returned before fetching a segment: %v", err)
	case <-ctx.Done():
		t.Fatal("segment download never started")
	}
	close(client.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Run did not complete")
	}
	for i := range 10 {
		name := fmt.Sprintf("seg%d.ts", i)
		wantCalls := 1
		if cached[i] {
			wantCalls = 0
		}
		if got := fixture.calls[name]; got != wantCalls {
			t.Errorf("requests for %s = %d, want %d", name, got, wantCalls)
		}
	}
	requireDownloadedFile(t, result.File, want)
}

func TestRunAllPartsCachedSkipsWorkers(t *testing.T) {
	client, item, want := tsDownloadFixture(3)
	opts := Options{OutDir: t.TempDir(), Jobs: 3}
	dir := filepath.Dir(fixtureParts(filepath.Join(opts.OutDir, item.Slug), item))
	for i := range 3 {
		name := fmt.Sprintf("seg%d.ts", i)
		cacheFixturePart(t, dir, urltool.SegName(i, fixtureBase+name), client.bodies[name])
		delete(client.bodies, name)
	}
	res, err := Run(context.Background(), client, item, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		name := fmt.Sprintf("seg%d.ts", i)
		if got := client.calls[name]; got != 0 {
			t.Errorf("requests for %s = %d, want 0", name, got)
		}
	}
	requireDownloadedFile(t, res.File, want)
}

func TestRunProgressiveFMP4ResumeWithCachedLeadingParts(t *testing.T) {
	fixture, item := newDownloadFixture("")
	opts := Options{OutDir: t.TempDir(), Jobs: 3}
	dir := fixtureParts(filepath.Join(opts.OutDir, item.Slug), item)
	cacheFixturePart(t, dir, fixtureInitName(), "cached init|")
	cacheFixturePart(t, dir, fixtureSegment(0), "cached0|")
	cacheFixturePart(t, dir, fixtureSegment(1), "cached1|")

	client := segmentGateClient{fixture, fixtureBase + "seg2.m4s", make(chan struct{}), make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var result Result
	done := make(chan error, 1)
	go func() {
		var err error
		result, err = Run(ctx, client, item, opts, nil)
		done <- err
	}()
	select {
	case <-client.started:
	case err := <-done:
		t.Fatalf("Run returned before fetching the missing segment: %v", err)
	case <-ctx.Done():
		t.Fatal("segment download never started")
	}
	close(client.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("progressive Run did not complete")
	}
	for _, name := range []string{"init.mp4", "seg0.m4s", "seg1.m4s"} {
		if got := fixture.calls[name]; got != 0 {
			t.Errorf("requests for %s = %d, want 0", name, got)
		}
	}
	requireDownloadedFile(t, result.File, "cached init|cached0|cached1|seg2|")
}

func TestRunReportsStreamingProgressBeforeSegmentCompletes(t *testing.T) {
	const chunk = "segment bytes"
	const chunks = 9
	liveProgress := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media.m3u8":
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1.0,\nseg.ts\n#EXT-X-ENDLIST\n")
		case "/seg.ts":
			ticker := time.NewTicker(150 * time.Millisecond)
			defer ticker.Stop()
			for range chunks {
				_, _ = io.WriteString(w, chunk)
				w.(http.Flusher).Flush()
				select {
				case <-ticker.C:
				case <-r.Context().Done():
					return
				}
			}
			select {
			case <-liveProgress:
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := transport.New(0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	item := resolve.Media{Slug: "sample", Meta: map[string]any{
		"sources": map[string]any{"master": srv.URL + "/media.m3u8"},
	}}
	var observed, completed Progress
	result, err := Run(ctx, client, item, Options{OutDir: t.TempDir(), Jobs: 1}, func(p Progress) {
		if p.Phase != "download" {
			return
		}
		if p.Done == 0 && p.Bytes > 0 && p.Speed > 0 && observed.Phase == "" {
			observed = p
			close(liveProgress)
		}
		if p.Done == 1 {
			completed = p
		}
	})
	if err != nil {
		t.Fatalf("Run: %v; live progress = %+v", err, observed)
	}
	if observed.Phase == "" || completed.Bytes != int64(len(chunk)*chunks) {
		t.Fatalf("live progress = %+v, completed progress = %+v", observed, completed)
	}
	requireDownloadedFile(t, result.File, strings.Repeat(chunk, chunks))
}

func TestRunFMP4UsesBufferedFinalizeWithoutOnStageReady(t *testing.T) {
	client, item := newDownloadFixture("")
	var sawFinalize bool
	var sawStageOut bool
	res, err := Run(context.Background(), client, item, Request{OutDir: t.TempDir(), Jobs: 3}, func(p Progress) {
		if p.Phase == "finalize" {
			sawFinalize = true
		}
		if p.Phase == "download" && p.Out != "" {
			sawStageOut = true
		}
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !sawFinalize {
		t.Fatal("expected fMP4 download without OnStageReady to use finalize concatFiles path")
	}
	if sawStageOut {
		t.Fatal("unexpected progressive staging Out reported when OnStageReady is nil")
	}
	requireDownloadedFile(t, res.File, "init|seg0|seg1|seg2|")
}

func TestPartsDirSealPreventsResurrection(t *testing.T) {
	// 1. Direct SealPartsDir + WritePartIfActive coordination.
	partsDir := filepath.Join(t.TempDir(), "parts", "task_a")
	seg0 := filepath.Join(partsDir, "00000_seg0.ts")
	seg1 := filepath.Join(partsDir, "00001_seg1.ts")
	wrote, err := WritePartIfActive(partsDir, seg0, []byte("hello"))
	if err != nil || !wrote {
		t.Fatalf("WritePartIfActive before seal = (%v, %v), want (true, nil)", wrote, err)
	}
	requireDownloadedFile(t, seg0, "hello")

	SealPartsDir(partsDir)
	if err := os.RemoveAll(partsDir); err != nil {
		t.Fatal(err)
	}
	wrote, err = WritePartIfActive(partsDir, seg1, []byte("late"))
	if err != nil || wrote {
		t.Fatalf("WritePartIfActive after seal = (%v, %v), want (false, nil)", wrote, err)
	}
	if _, err := os.Stat(partsDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sealed partsDir was resurrected: stat err = %v", err)
	}

	// 2. download.Run emits OnLayoutReady and seals partsDir on cleanupParts(true).
	client, item := newDownloadFixture("")
	outDir := t.TempDir()
	var gotLayout *PartsLayout
	_, err = Run(context.Background(), client, item, Request{
		OutDir:    outDir,
		Jobs:      2,
		KeepParts: false,
		OnLayoutReady: func(layout *PartsLayout) {
			gotLayout = layout
		},
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if gotLayout == nil || gotLayout.PartsDir == "" || len(gotLayout.Segments) != 3 {
		t.Fatalf("OnLayoutReady layout = %+v", gotLayout)
	}
	lateSeg := SegmentPath(gotLayout.CacheDir, 0, gotLayout.Segments[0].URL)
	wrote, err = WritePartIfActive(gotLayout.PartsDir, lateSeg, []byte("resurrect"))
	if err != nil || wrote {
		t.Fatalf("WritePartIfActive after Run cleanup = (%v, %v), want (false, nil)", wrote, err)
	}
	if _, err := os.Stat(gotLayout.PartsDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Run partsDir resurrected after cleanup: stat err = %v", err)
	}

	// 3. Re-running download.Run on the same partsDir unseals it and succeeds.
	client2, item2 := newDownloadFixture("")
	if _, err := Run(context.Background(), client2, item2, Request{OutDir: outDir, Jobs: 2}, nil); err != nil {
		t.Fatalf("second Run after seal failed: %v", err)
	}
}

func TestNeedFFmpegConcatInsideSemaphore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell executable")
	}
	binDir := t.TempDir()
	ff := filepath.Join(binDir, "ffmpeg")
	script := "#!/bin/sh\nfor out; do :; done\nprintf transcoded > \"$out\"\nexit 0\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ffmpeg.SetOverridePath(ff)
	t.Cleanup(func() { ffmpeg.SetOverridePath("") })

	// Hold transcodeSem so the fMP4 transcode task must block before concatenating.
	transcodeSem <- struct{}{}
	semHeld := true
	defer func() {
		if semHeld {
			<-transcodeSem
		}
	}()

	client, item := newDownloadFixture("")
	outDir := t.TempDir()
	waitingTranscode := make(chan struct{})
	var waitingOnce sync.Once
	var sawConcatEarly sync.Mutex
	concatBeforeRelease := false
	semReleased := false

	done := make(chan error, 1)
	var res Result
	go func() {
		var err error
		res, err = Run(context.Background(), client, item, Request{
			OutDir:    outDir,
			Jobs:      2,
			Transcode: ffmpeg.ModeH264SW,
		}, func(p Progress) {
			if p.Phase == "transcode" {
				waitingOnce.Do(func() { close(waitingTranscode) })
			}
			if p.Message == "拼接分片" {
				sawConcatEarly.Lock()
				if !semReleased {
					concatBeforeRelease = true
				}
				sawConcatEarly.Unlock()
			}
		})
		done <- err
	}()

	select {
	case <-waitingTranscode:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for task to reach transcode phase")
	}
	time.Sleep(50 * time.Millisecond)

	root := filepath.Join(outDir, "sample")
	if temps, err := filepath.Glob(filepath.Join(root, ".*.fmp4")); err != nil || len(temps) != 0 {
		t.Fatalf("fMP4 temp concat created before transcodeSem acquired: %v, %v", temps, err)
	}
	sawConcatEarly.Lock()
	if concatBeforeRelease {
		sawConcatEarly.Unlock()
		t.Fatal("concatToTemp ran before acquiring transcodeSem")
	}
	semReleased = true
	sawConcatEarly.Unlock()

	<-transcodeSem
	semHeld = false

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not finish after releasing transcodeSem")
	}
	requireDownloadedFile(t, res.File, "transcoded")
	if temps, err := filepath.Glob(filepath.Join(root, ".*.fmp4")); err != nil || len(temps) != 0 {
		t.Fatalf("leftover fMP4 temp files: %v, %v", temps, err)
	}
}

func TestRunFFmpegCanceledReturnsContextErr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell executable")
	}
	dir := t.TempDir()
	ff := filepath.Join(dir, "ffmpeg")
	startedFile := filepath.Join(dir, "started")
	script := "#!/bin/sh\necho ok > \"" + startedFile + "\"\nexec sleep 10\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "part.ts")
	if err := os.WriteFile(src, []byte("tsdata"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		call func(ctx context.Context, out string) error
	}{
		{"runFFmpeg", func(ctx context.Context, out string) error {
			return runFFmpeg(ctx, ff, src, out, ffmpeg.ModeOff)
		}},
		{"runFFmpegParts", func(ctx context.Context, out string) error {
			return runFFmpegParts(ctx, ff, []string{src}, out, ffmpeg.ModeOff)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(startedFile)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := filepath.Join(dir, tc.name+".mp4")
			errCh := make(chan error, 1)
			go func() {
				errCh <- tc.call(ctx, out)
			}()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(startedFile); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			select {
			case err := <-errCh:
				if !errors.Is(err, context.Canceled) || err != context.Canceled {
					t.Fatalf("%s returned %v, want exact context.Canceled", tc.name, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s hung after cancel", tc.name)
			}
			if pending, err := filepath.Glob(filepath.Join(dir, ".*.tmp.mp4")); err != nil || len(pending) != 0 {
				t.Fatalf("staging files left behind: %v, %v", pending, err)
			}
		})
	}
}

func TestResolveVariantPlaylistAvoidsRedundantFetches(t *testing.T) {
	const master = "#EXTM3U\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080\n1080p.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\n720p.m3u8\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=1000000,RESOLUTION=854x480\n480p.m3u8\n"
	const plBody = "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1.0,\nseg0.ts\n#EXT-X-ENDLIST\n"

	newClient := func() (*fixtureClient, resolve.Media) {
		return &fixtureClient{
				calls: make(map[string]int),
				bodies: map[string]string{
					"master.m3u8": master,
					"1080p.m3u8":  plBody,
					"720p.m3u8":   plBody,
					"480p.m3u8":   plBody,
					"seg0.ts":     "data",
				},
			}, resolve.Media{Slug: "multi", Meta: map[string]any{
				"sources": map[string]any{"master": fixtureBase + "master.m3u8"},
			}}
	}

	t.Run("picks requested quality without probing other variants", func(t *testing.T) {
		client, item := newClient()
		layout, err := ResolvePartsLayout(context.Background(), client, item, Request{OutDir: t.TempDir(), Quality: "720p"})
		if err != nil {
			t.Fatalf("ResolvePartsLayout: %v", err)
		}
		if layout.Label != "720p" {
			t.Fatalf("label = %q, want 720p", layout.Label)
		}
		if client.calls["master.m3u8"] != 1 || client.calls["720p.m3u8"] != 1 ||
			client.calls["1080p.m3u8"] != 0 || client.calls["480p.m3u8"] != 0 {
			t.Fatalf("unexpected playlist calls: %v", client.calls)
		}
	})

	t.Run("Run fetches master and variant once each", func(t *testing.T) {
		client, item := newClient()
		res, err := Run(context.Background(), client, item, Request{OutDir: t.TempDir(), Quality: "720p"}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Quality != "720p" {
			t.Fatalf("quality = %q, want 720p", res.Quality)
		}
		if client.calls["master.m3u8"] != 1 || client.calls["720p.m3u8"] != 1 ||
			client.calls["1080p.m3u8"] != 0 || client.calls["480p.m3u8"] != 0 {
			t.Fatalf("unexpected playlist calls: %v", client.calls)
		}
	})

	t.Run("falls back to next variant when top fails", func(t *testing.T) {
		client, item := newClient()
		delete(client.bodies, "1080p.m3u8")
		layout, err := ResolvePartsLayout(context.Background(), client, item, Request{OutDir: t.TempDir(), Quality: "auto"})
		if err != nil {
			t.Fatalf("ResolvePartsLayout fallback: %v", err)
		}
		if layout.Label != "720p" || client.calls["1080p.m3u8"] != 1 || client.calls["720p.m3u8"] != 1 || client.calls["480p.m3u8"] != 0 {
			t.Fatalf("layout=%+v calls=%v", layout, client.calls)
		}
	})

	t.Run("strict quality fails without fetching fallback variants", func(t *testing.T) {
		client, item := newClient()
		delete(client.bodies, "1080p.m3u8")
		_, err := ResolvePartsLayout(context.Background(), client, item, Request{OutDir: t.TempDir(), Quality: "1080p", StrictQuality: true})
		if err == nil {
			t.Fatal("expected strict quality error")
		}
		if client.calls["720p.m3u8"] != 0 || client.calls["480p.m3u8"] != 0 {
			t.Fatalf("strict mode probed fallback variants: %v", client.calls)
		}
	})

	t.Run("single media playlist fetched once", func(t *testing.T) {
		client := &fixtureClient{
			calls:  make(map[string]int),
			bodies: map[string]string{"single.m3u8": plBody, "seg0.ts": "data"},
		}
		item := resolve.Media{Slug: "single", Meta: map[string]any{
			"sources": map[string]any{"master": fixtureBase + "single.m3u8"},
		}}
		if _, err := Run(context.Background(), client, item, Request{OutDir: t.TempDir()}, nil); err != nil {
			t.Fatalf("Run single: %v", err)
		}
		if client.calls["single.m3u8"] != 1 {
			t.Fatalf("single.m3u8 calls = %d, want 1", client.calls["single.m3u8"])
		}
	})
}

type slowKeyClient struct {
	*fixtureClient
	keyDelay time.Duration
}

func (c slowKeyClient) Get(ctx context.Context, url string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(url, "key.bin") {
		time.Sleep(c.keyDelay)
	}
	return c.fixtureClient.Get(ctx, url, req)
}

func TestRunAES128KeySingleflightAndLengthValidation(t *testing.T) {
	t.Run("deduplicates concurrent key fetches", func(t *testing.T) {
		fixture, item, _ := tsDownloadFixture(8)
		const key = "0123456789abcdef"
		fixture.bodies["key.bin"] = key
		var pl strings.Builder
		pl.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n")
		block, err := aes.NewCipher([]byte(key))
		if err != nil {
			t.Fatal(err)
		}
		var want strings.Builder
		for i := range 8 {
			plain := fmt.Sprintf("segment-%d-body|", i)
			want.WriteString(plain)
			iv := hls.IVFromSeq(uint64(i))
			pad := aes.BlockSize - len(plain)%aes.BlockSize
			enc := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
			cipher.NewCBCEncrypter(block, iv).CryptBlocks(enc, enc)
			name := fmt.Sprintf("seg%d.ts", i)
			fixture.bodies[name] = string(enc)
			fmt.Fprintf(&pl, "#EXTINF:1.0,\n%s\n", name)
		}
		pl.WriteString("#EXT-X-ENDLIST\n")
		fixture.bodies["media.m3u8"] = pl.String()

		client := slowKeyClient{fixtureClient: fixture, keyDelay: 40 * time.Millisecond}
		res, err := Run(context.Background(), client, item, Request{OutDir: t.TempDir(), Jobs: 8}, nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		requireDownloadedFile(t, res.File, want.String())
		if got := fixture.calls["key.bin"]; got != 1 {
			t.Fatalf("concurrent key.bin fetches = %d, want 1", got)
		}
	})

	t.Run("rejects invalid key length without caching", func(t *testing.T) {
		client, item := newDownloadFixture("#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n")
		client.bodies["key.bin"] = "<html>error</html>"
		_, err := Run(context.Background(), client, item, Request{OutDir: t.TempDir(), Jobs: 1, Limit: 1}, nil)
		if err == nil || !strings.Contains(err.Error(), "AES key 长度异常") {
			t.Fatalf("Run error = %v, want key length error", err)
		}
		if client.calls["key.bin"] < 2 {
			t.Fatalf("invalid key appears to have been cached: calls = %d", client.calls["key.bin"])
		}
	})
}

func TestTailBufferBoundsStderr(t *testing.T) {
	tb := newTailBuffer(8 << 10)
	chunk := strings.Repeat("A", 4096)
	for range 8 {
		_, _ = tb.Write([]byte(chunk))
	}
	suffix := "FINAL_ERROR_TAIL"
	_, _ = tb.Write([]byte(suffix))
	got := tb.String()
	if len(got) != 8<<10 {
		t.Fatalf("tailBuffer len = %d, want %d", len(got), 8<<10)
	}
	if !strings.HasSuffix(got, suffix) {
		t.Fatalf("tailBuffer missing suffix %q", suffix)
	}
}

func TestLivePartStaysUnderOutputRoot(t *testing.T) {
	out, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(out, "parts")
	if err := os.Symlink(outside, dir); err != nil {
		t.Skip(err)
	}
	if wrote, err := WritePartInRoot(out, dir, filepath.Join(dir, "seg.ts"), []byte("seg")); wrote || err == nil {
		t.Fatalf("escaped root: %v %v", wrote, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "seg.ts")); !os.IsNotExist(err) {
		t.Fatal("unexpected outside write")
	}
}
