package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/task"
)

func TestRebuildCompletedTasksAndCover(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "downloads")
	itemDir := filepath.Join(outDir, "demo-101")
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := filepath.Join(itemDir, "demo-101_1080p.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-mp4-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	posterPath := filepath.Join(itemDir, "poster.jpg")
	if err := os.WriteFile(posterPath, []byte("\xff\xd8\xff\xe0poster"), 0o644); err != nil {
		t.Fatal(err)
	}
	metaJSON := `{
  "code": "DEMO-101",
  "title": "Sample Video",
  "slug": "demo-101",
  "source": "demo",
  "site": "demo.example",
  "url": "https://demo.example/v/demo-101",
  "stream_key": "skey-101",
  "quality": "1080p",
  "video": "demo-101_1080p.mp4",
  "cover": "poster.jpg",
  "downloaded_at": "2026-12-25T05:00:00+08:00"
}`
	if err := os.WriteFile(filepath.Join(itemDir, "metadata.json"), []byte(metaJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.OutDir = outDir
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	if err := mgr.StartPersister(filepath.Join(dir, "tasks.json")); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Config: cfg, StateDir: dir, Tasks: mgr})

	resp, err := a.RebuildCompletedTasks()
	if err != nil {
		t.Fatalf("RebuildCompletedTasks() error = %v", err)
	}
	if resp.Scanned != 1 || resp.Added != 1 || resp.Skipped != 0 || resp.Errors != 0 {
		t.Fatalf("unexpected rebuild resp: %+v", resp)
	}
	tasks := mgr.List()
	if len(tasks) != 1 {
		t.Fatalf("tasks len = %d, want 1", len(tasks))
	}
	tk := tasks[0]
	if tk.Status != task.StatusDone || tk.Provider != "demo" || tk.Out != videoPath || tk.Size != int64(len("fake-mp4-content")) || tk.StreamKey != "skey-101" {
		t.Fatalf("rebuilt task mismatch: %+v", tk)
	}
	if gotCover, err := a.TaskCoverPath(tk.ID); err != nil || gotCover != posterPath {
		t.Fatalf("TaskCoverPath() = (%q, %v), want %q", gotCover, err, posterPath)
	}

	// Second scan must skip already known tasks (idempotent).
	resp2, err := a.RebuildCompletedTasks()
	if err != nil {
		t.Fatalf("second RebuildCompletedTasks() error = %v", err)
	}
	if resp2.Scanned != 1 || resp2.Added != 0 || resp2.Skipped != 1 || resp2.Errors != 0 {
		t.Fatalf("second rebuild should skip duplicate: %+v", resp2)
	}
}

func TestRebuildCompletedTasksRejectsSymlinksAndDisallowedExtensions(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "downloads")
	outsideDir := filepath.Join(dir, "outside")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	outsideVideo := filepath.Join(outsideDir, "secret.mp4")
	if err := os.WriteFile(outsideVideo, []byte("secret-video-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideMeta := filepath.Join(outsideDir, "outside_meta.json")
	if err := os.WriteFile(outsideMeta, []byte(`{"title":"Outside","slug":"outside","video":"valid.mp4"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Symlinked video file inside downloads
	symVideoDir := filepath.Join(outDir, "sym-video")
	if err := os.MkdirAll(symVideoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideVideo, filepath.Join(symVideoDir, "linked.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symVideoDir, "metadata.json"), []byte(`{"title":"SymVideo","slug":"sym-video","video":"linked.mp4"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Symlinked metadata.json
	symMetaDir := filepath.Join(outDir, "sym-meta")
	if err := os.MkdirAll(symMetaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symMetaDir, "valid.mp4"), []byte("video-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideMeta, filepath.Join(symMetaDir, "metadata.json")); err != nil {
		t.Fatal(err)
	}

	// 3. Disallowed .html video file
	htmlDir := filepath.Join(outDir, "html-video")
	if err := os.MkdirAll(htmlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(htmlDir, "evil.html"), []byte("<script>alert(1)</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(htmlDir, "metadata.json"), []byte(`{"title":"Evil","slug":"evil","video":"evil.html"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. parts/ directory should be skipped cleanly
	partsDir := filepath.Join(outDir, "parts", "ignored")
	if err := os.MkdirAll(partsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "seg.mp4"), []byte("segment"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partsDir, "metadata.json"), []byte(`{"title":"Part","slug":"part","video":"seg.mp4"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.OutDir = outDir
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	a := New(Options{Config: cfg, StateDir: dir, Tasks: mgr})

	resp, err := a.RebuildCompletedTasks()
	if err != nil {
		t.Fatalf("RebuildCompletedTasks() error = %v", err)
	}
	if resp.Added != 0 {
		t.Fatalf("expected 0 added tasks, got %d (%+v)", resp.Added, resp)
	}
	if resp.Errors < 3 {
		t.Fatalf("expected >= 3 errors (symlinked video, symlinked metadata, .html video), got %+v", resp)
	}
	if resp.Skipped < 2 {
		t.Fatalf("expected >= 2 skipped (symlinked video + .html video), got %+v", resp)
	}
	if got := len(mgr.List()); got != 0 {
		t.Fatalf("tasks len = %d, want 0", got)
	}
}

func TestRebuildCompletedTasksConcurrentDedup(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "downloads")
	const fileCount = 5
	for i := 0; i < fileCount; i++ {
		itemDir := filepath.Join(outDir, fmt.Sprintf("item-%02d", i))
		if err := os.MkdirAll(itemDir, 0o755); err != nil {
			t.Fatal(err)
		}
		videoName := fmt.Sprintf("item-%02d.mp4", i)
		if err := os.WriteFile(filepath.Join(itemDir, videoName), []byte("mp4-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := fmt.Sprintf(`{"title":"Item %02d","slug":"item-%02d","url":"https://demo.example/v/%02d","quality":"1080p","video":%q}`, i, i, i, videoName)
		if err := os.WriteFile(filepath.Join(itemDir, "metadata.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Default()
	cfg.Download.OutDir = outDir
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	if err := mgr.StartPersister(filepath.Join(dir, "tasks.json")); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Config: cfg, StateDir: dir, Tasks: mgr})

	const callers = 6
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	resps := make(chan RebuildTasksResp, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, err := a.RebuildCompletedTasks()
			if err != nil {
				errs <- err
				return
			}
			resps <- r
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	close(resps)

	for err := range errs {
		t.Fatalf("concurrent RebuildCompletedTasks() error = %v", err)
	}
	totalAdded := 0
	for r := range resps {
		totalAdded += r.Added
	}
	if totalAdded != fileCount {
		t.Fatalf("sum(Added) across %d concurrent callers = %d, want %d", callers, totalAdded, fileCount)
	}
	tasks := mgr.List()
	if len(tasks) != fileCount {
		t.Fatalf("tasks len = %d, want %d", len(tasks), fileCount)
	}
	seenOut := make(map[string]struct{}, len(tasks))
	for _, tk := range tasks {
		clean := filepath.Clean(tk.Out)
		if _, dup := seenOut[clean]; dup {
			t.Fatalf("duplicate task output registered: %s", clean)
		}
		seenOut[clean] = struct{}{}
	}
}

func TestRebuildCompletedTasksMultiStreamSameURLAndQuality(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "downloads")
	itemDir := filepath.Join(outDir, "multi-stream")
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}

	v1 := filepath.Join(itemDir, "multi_s1.mp4")
	v2 := filepath.Join(itemDir, "multi_s2.mp4")
	if err := os.WriteFile(v1, []byte("stream-1-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v2, []byte("stream-2-video"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta1 := `{
  "title": "Multi Stream",
  "slug": "multi",
  "url": "https://demo.example/v/multi",
  "quality": "1080p",
  "stream_key": "key-stream-1",
  "video": "multi_s1.mp4"
}`
	meta2 := `{
  "title": "Multi Stream",
  "slug": "multi",
  "url": "https://demo.example/v/multi",
  "quality": "1080p",
  "stream_id": "legacy-stream-2",
  "video": "multi_s2.mp4"
}`
	if err := os.WriteFile(filepath.Join(itemDir, "metadata.json"), []byte(meta1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemDir, "multi_s2.metadata.json"), []byte(meta2), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.OutDir = outDir
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	a := New(Options{Config: cfg, StateDir: dir, Tasks: mgr})

	resp, err := a.RebuildCompletedTasks()
	if err != nil {
		t.Fatalf("RebuildCompletedTasks() error = %v", err)
	}
	if resp.Scanned != 2 || resp.Added != 2 || resp.Skipped != 0 || resp.Errors != 0 {
		t.Fatalf("unexpected resp for multi-stream rebuild: %+v", resp)
	}
	tasks := mgr.List()
	if len(tasks) != 2 {
		t.Fatalf("tasks len = %d, want 2", len(tasks))
	}
	keysByOut := make(map[string]string, 2)
	for _, tk := range tasks {
		keysByOut[filepath.Clean(tk.Out)] = tk.StreamKey
	}
	if keysByOut[filepath.Clean(v1)] != "key-stream-1" {
		t.Fatalf("v1 stream_key = %q, want %q", keysByOut[filepath.Clean(v1)], "key-stream-1")
	}
	if keysByOut[filepath.Clean(v2)] != "legacy-stream-2" {
		t.Fatalf("v2 stream_key = %q, want %q", keysByOut[filepath.Clean(v2)], "legacy-stream-2")
	}
}
