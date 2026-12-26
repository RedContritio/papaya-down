package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

func TestExportAndRestoreBackupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	sitesDir := filepath.Join(dir, "sites")
	tasksPath := filepath.Join(dir, "tasks.json")

	cfg := config.Default()
	cfg.Server.Host = "0.0.0.0"
	cfg.Server.Port = 7272
	cfg.Server.Socket = "/tmp/original.sock"
	cfg.Server.Token = "super-secret-token"
	cfg.Download.Quality = "720p"
	cfg.Download.SpeedLimitKB = 128.5
	cfg.Download.OutDir = filepath.Join(dir, "downloads")
	cfg.Media.Layout = "emby_code"
	cfg.ResumeOnStart = false
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}

	store, err := profile.NewStore(sitesDir)
	if err != nil {
		t.Fatal(err)
	}
	siteYAML := `
id: demo
name: Demo Site
group: test
search:
  strategy: html
  hosts: [demo.example]
  base: https://demo.example
  path: /search/{query}
  card:
    split: '<article>'
    link: 'href="([^"]+)"'
    title: '<h2>(.*?)</h2>'
resolve:
  strategy: page
  extract:
    - type: html
`
	if _, err := store.ImportYAML([]byte(siteYAML), true); err != nil {
		t.Fatal(err)
	}

	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	if err := mgr.StartPersister(tasksPath); err != nil {
		t.Fatal(err)
	}
	mgr.Add(&task.Task{
		ID:     "t-done",
		URL:    "https://demo.example/v/1",
		Title:  "Done Video",
		Status: task.StatusDone,
		Phase:  "done",
	})
	mgr.Add(&task.Task{
		ID:     "t-queued",
		URL:    "https://demo.example/v/2",
		Title:  "Queued Video",
		Status: task.StatusQueued,
		Phase:  "queued",
	})
	if err := mgr.SaveNow(); err != nil {
		t.Fatal(err)
	}

	client, err := transport.New(transport.DefaultTimeout)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{
		Config:     cfg,
		ConfigPath: cfgPath,
		StateDir:   dir,
		Sites:      store,
		Tasks:      mgr,
		Client:     client,
	})
	if _, _, err := a.AddFavorite(AddFavoriteReq{URL: "https://demo.example/v/1", Title: "Fav 1", Code: "DM-001"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.AddBookmark(AddBookmarkReq{Query: "Alice", Kind: "cast", Group: "test"}); err != nil {
		t.Fatal(err)
	}
	a.RecordSearchHistory("DM-001", "test", "keyword")

	blob, err := a.ExportBackup()
	if err != nil {
		t.Fatalf("ExportBackup() error = %v", err)
	}

	// Verify server.token is NOT written into backup config.yaml.
	zr, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		t.Fatalf("zip.NewReader error = %v", err)
	}
	foundConfig := false
	for _, f := range zr.File {
		if f.Name == "config.yaml" {
			foundConfig = true
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			var backedCfg config.Config
			decErr := yaml.NewDecoder(rc).Decode(&backedCfg)
			_ = rc.Close()
			if decErr != nil {
				t.Fatalf("decode backup config.yaml: %v", decErr)
			}
			if backedCfg.Server.Token != "" {
				t.Fatalf("backup leaked server.token = %q", backedCfg.Server.Token)
			}
		}
	}
	if !foundConfig {
		t.Fatal("backup missing config.yaml")
	}

	// Restore into a fresh App instance with different Server settings.
	dir2 := t.TempDir()
	cfgPath2 := filepath.Join(dir2, "config.yaml")
	sitesDir2 := filepath.Join(dir2, "sites")
	tasksPath2 := filepath.Join(dir2, "tasks.json")
	cfg2 := config.Default()
	cfg2.Server.Port = 9001
	cfg2.Server.Socket = "/tmp/new-host.sock"
	cfg2.Server.Token = "new-host-token"
	if err := cfg2.Save(cfgPath2); err != nil {
		t.Fatal(err)
	}
	store2, err := profile.NewStore(sitesDir2)
	if err != nil {
		t.Fatal(err)
	}
	mgr2 := task.New(func() int { return 2 })
	defer mgr2.Stop()
	if err := mgr2.StartPersister(tasksPath2); err != nil {
		t.Fatal(err)
	}
	client2, err := transport.New(transport.DefaultTimeout)
	if err != nil {
		t.Fatal(err)
	}
	a2 := New(Options{
		Config:     cfg2,
		ConfigPath: cfgPath2,
		StateDir:   dir2,
		Sites:      store2,
		Tasks:      mgr2,
		Client:     client2,
	})

	resp, err := a2.RestoreBackupBytes(context.Background(), blob)
	if err != nil {
		t.Fatalf("RestoreBackupBytes() error = %v", err)
	}
	if !resp.OK || !resp.Config || resp.Sites != 1 || resp.Tasks != 2 || resp.Favorites != 1 || resp.Bookmarks != 1 || resp.History != 1 {
		t.Fatalf("unexpected restore counts: %+v", resp)
	}
	gotCfg := a2.configSnapshot()
	if gotCfg.Download.Quality != "720p" || gotCfg.Download.SpeedLimitKB != 128.5 || gotCfg.Media.Layout != "emby_code" {
		t.Fatalf("restored config mismatch: %+v", gotCfg)
	}
	// Host server binding & token must be preserved.
	if gotCfg.Server.Port != 9001 || gotCfg.Server.Socket != "/tmp/new-host.sock" || gotCfg.Server.Token != "new-host-token" {
		t.Fatalf("host server settings overwritten: %+v", gotCfg.Server)
	}
	if _, ok := store2.Catalog().Site("demo"); !ok {
		t.Fatal("restored site 'demo' missing")
	}
	if got := a2.ListFavorites(); len(got) != 1 || got[0].Code != "DM-001" {
		t.Fatalf("restored favorites = %+v", got)
	}
	if got := a2.ListBookmarks(); len(got) != 1 || got[0].Query != "Alice" {
		t.Fatalf("restored bookmarks = %+v", got)
	}
	if got := a2.ListSearchHistory(); len(got) != 1 || got[0].Query != "DM-001" {
		t.Fatalf("restored history = %+v", got)
	}
	saved, err := a2.SaveBackupToDir(dir2)
	if err != nil {
		t.Fatalf("SaveBackupToDir() error = %v", err)
	}
	if !saved.OK || saved.Size == 0 || !strings.HasSuffix(saved.Name, ".zip") {
		t.Fatalf("unexpected SaveBackupToDir resp: %+v", saved)
	}
	if _, err := os.Stat(saved.Path); err != nil {
		t.Fatalf("saved backup file missing at %s: %v", saved.Path, err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(saved.Path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("saved backup ZIP perm = %#o, want 0600", st.Mode().Perm())
		}
	}
	gotTasks := mgr2.List()
	if len(gotTasks) != 2 {
		t.Fatalf("restored tasks len = %d, want 2", len(gotTasks))
	}
	for _, tk := range gotTasks {
		if tk.ID == "t-queued" && (tk.Status != task.StatusPaused || !tk.AutoResume) {
			t.Fatalf("queued task on ResumeOnStart=false should be paused+AutoResume=true, got %+v", tk)
		}
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{cfgPath2, tasksPath2} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != 0o600 {
				t.Fatalf("%s perm = %#o, want 0600", p, st.Mode().Perm())
			}
		}
	}
}

func TestRestoreBackupRejectsInvalidAndRunning(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	store, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	a := New(Options{Config: cfg, StateDir: dir, Sites: store, Tasks: mgr})

	makeZip := func(files map[string]string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, body := range files {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(body))
		}
		_ = zw.Close()
		return buf.Bytes()
	}

	const validManifest = `{"version":1,"created_at":"2026-01-01T00:00:00Z"}`
	cases := map[string][]byte{
		"traversal":    makeZip(map[string]string{"backup.json": validManifest, "../evil.yaml": "x: 1"}),
		"unknown file": makeZip(map[string]string{"backup.json": validManifest, "evil.txt": "nope"}),
		"empty zip":    makeZip(map[string]string{}),
		"bad config":   makeZip(map[string]string{"backup.json": validManifest, "config.yaml": "resolve: null\n"}),
		"bad site":     makeZip(map[string]string{"backup.json": validManifest, "sites/bad.yaml": "id: bad\nresolve:\n  strategy: unknown\n"}),
	}
	for name, blob := range cases {
		if _, err := a.RestoreBackupBytes(context.Background(), blob); err == nil {
			t.Errorf("case %q: expected error, got nil", name)
		}
	}

	// Reject when a task is running.
	validBlob, err := a.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	mgr.Add(&task.Task{ID: "run-1", Status: task.StatusRunning, Phase: "download"})
	_, err = a.RestoreBackupBytes(context.Background(), validBlob)
	if err == nil || !strings.Contains(err.Error(), "正在下载") {
		t.Fatalf("expected conflict error while task running, got %v", err)
	}
	if code := apperr.CodeOf(err); code != apperr.CodeConflict {
		t.Fatalf("error code = %q, want %q", code, apperr.CodeConflict)
	}
}

func TestBackupExportAndRestoreManySites(t *testing.T) {
	srcDir := t.TempDir()
	srcSitesDir := filepath.Join(srcDir, "sites")
	if err := os.MkdirAll(srcSitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const siteCount = 150
	for i := 0; i < siteCount; i++ {
		id := fmt.Sprintf("site_%03d", i)
		body := fmt.Sprintf("id: %s\nname: Site %d\ngroup: video\nresolve:\n  strategy: page\n  extract:\n    - type: html\n", id, i)
		if err := os.WriteFile(filepath.Join(srcSitesDir, id+".yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srcStore, err := profile.NewStore(srcSitesDir)
	if err != nil {
		t.Fatal(err)
	}
	srcApp := New(Options{Config: config.Default(), StateDir: srcDir, Sites: srcStore})
	blob, err := srcApp.ExportBackup()
	if err != nil {
		t.Fatalf("ExportBackup with %d sites failed: %v", siteCount, err)
	}

	dstDir := t.TempDir()
	dstStore, err := profile.NewStore(filepath.Join(dstDir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	dstApp := New(Options{Config: config.Default(), StateDir: dstDir, Sites: dstStore})
	resp, err := dstApp.RestoreBackupBytes(context.Background(), blob)
	if err != nil {
		t.Fatalf("RestoreBackupBytes with %d sites failed: %v", siteCount, err)
	}
	if resp.Sites != siteCount {
		t.Fatalf("restored sites = %d, want %d", resp.Sites, siteCount)
	}

	// Custom positive backup.max_entries is enforced on both restore and export.
	tightCfg := config.Default()
	tightCfg.Backup.MaxEntries = 10
	tightApp := New(Options{Config: tightCfg, StateDir: t.TempDir(), Sites: srcStore})
	if _, err := tightApp.ExportBackup(); err == nil {
		t.Fatal("expected ExportBackup to reject when entries exceed backup.max_entries")
	}
	if _, err := tightApp.RestoreBackupBytes(context.Background(), blob); err == nil {
		t.Fatal("expected RestoreBackupBytes to reject when entries exceed backup.max_entries")
	}
}

func makeBackupZipForTest(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRestoreBackupStrictValidationLeavesStateIntact(t *testing.T) {
	dir := t.TempDir()
	tasksPath := filepath.Join(dir, "tasks.json")
	cfg := config.Default()
	store, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	if err := mgr.StartPersister(tasksPath); err != nil {
		t.Fatal(err)
	}
	mgr.Add(&task.Task{
		ID:     "keep-me",
		URL:    "https://demo.example/v/keep",
		Title:  "Existing Task",
		Status: task.StatusDone,
		Phase:  "done",
	})
	if err := mgr.SaveNow(); err != nil {
		t.Fatal(err)
	}

	a := New(Options{Config: cfg, StateDir: dir, Sites: store, Tasks: mgr})
	const validManifest = `{"version":1}`
	const validTasks = `{"version":1,"tasks":[{"id":"new-1","url":"https://demo.example/v/1","status":"done"}]}`

	cases := map[string]map[string]string{
		"missing manifest": {
			"tasks.json": validTasks,
		},
		"unsupported manifest version 2": {
			"backup.json": `{"version":2}`,
			"tasks.json":  validTasks,
		},
		"invalid manifest json": {
			"backup.json": `not-json`,
			"tasks.json":  validTasks,
		},
		"manifest null": {
			"backup.json": `null`,
			"tasks.json":  validTasks,
		},
		"tasks missing id": {
			"backup.json": validManifest,
			"tasks.json":  `{"version":1,"tasks":[{"url":"https://demo.example/v/1","status":"done"}]}`,
		},
		"tasks duplicate id": {
			"backup.json": validManifest,
			"tasks.json":  `{"version":1,"tasks":[{"id":"dup","status":"done"},{"id":"dup","status":"paused"}]}`,
		},
		"tasks version 2": {
			"backup.json": validManifest,
			"tasks.json":  `{"version":2,"tasks":[{"id":"t1","status":"done"}]}`,
		},
		"tasks null array": {
			"backup.json": validManifest,
			"tasks.json":  `{"version":1,"tasks":null}`,
		},
		"tasks omitted array": {
			"backup.json": validManifest,
			"tasks.json":  `{"version":1}`,
		},
		"favorites null": {
			"backup.json":    validManifest,
			"favorites.json": `null`,
		},
		"bookmarks object": {
			"backup.json":    validManifest,
			"bookmarks.json": `{}`,
		},
		"history null": {
			"backup.json":         validManifest,
			"search_history.json": `null`,
		},
	}

	for name, files := range cases {
		blob := makeBackupZipForTest(t, files)
		if _, err := a.RestoreBackupBytes(context.Background(), blob); err == nil {
			t.Errorf("case %q: expected error, got nil", name)
		}
		got := mgr.List()
		if len(got) != 1 || got[0].ID != "keep-me" {
			t.Fatalf("case %q: existing tasks mutated after rejected restore: %+v", name, got)
		}
	}
}

func TestRestoreBackupSanitizesUntrustedPathsAndPolicyAndSnapshots(t *testing.T) {
	dir := t.TempDir()
	hostOutDir := filepath.Join(dir, "host-downloads")
	if err := os.MkdirAll(filepath.Join(hostOutDir, "safe-folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(dir, "outside.mp4")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	safeFile := filepath.Join(hostOutDir, "safe-folder", "video.mp4")
	if err := os.WriteFile(safeFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkOut := filepath.Join(hostOutDir, "safe-folder", "link.mp4")
	if err := os.Symlink(outsideFile, symlinkOut); err != nil {
		t.Fatal(err)
	}
	symlinkMeta := filepath.Join(hostOutDir, "safe-folder", "link.nfo")
	if err := os.Symlink(outsideFile, symlinkMeta); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(dir, "config.yaml")
	tasksPath := filepath.Join(dir, "tasks.json")
	hostCfg := config.Default()
	hostCfg.Download.OutDir = hostOutDir
	hostCfg.Download.AllowDeleteFiles = false
	hostCfg.ResumeOnStart = true
	if err := hostCfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}

	store, err := profile.NewStore(filepath.Join(dir, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	if err := mgr.StartPersister(tasksPath); err != nil {
		t.Fatal(err)
	}
	client, err := transport.New(transport.DefaultTimeout)
	if err != nil {
		t.Fatal(err)
	}

	a := New(Options{
		Config:     hostCfg,
		ConfigPath: cfgPath,
		StateDir:   dir,
		Sites:      store,
		Tasks:      mgr,
		Client:     client,
	})

	// Seed a resolve snapshot before restore; restore must invalidate it.
	snapID := a.snapshots.Put(resolve.Media{URL: "https://demo.example/v/1", Title: "Snap"}, nil, nil)
	if _, _, _, err := a.snapshots.Get(snapID); err != nil {
		t.Fatalf("expected seeded snapshot to exist before restore: %v", err)
	}

	// Backup tries to flip allow_delete_files to true and injects untrusted task paths + invalid parts_key.
	backupCfg := config.Default()
	backupCfg.Download.OutDir = hostOutDir
	backupCfg.Download.AllowDeleteFiles = true
	backupCfg.ResumeOnStart = true
	backupCfgBytes, err := yaml.Marshal(backupCfg)
	if err != nil {
		t.Fatal(err)
	}

	tasksPayload, err := json.Marshal(map[string]any{
		"version": 1,
		"tasks": []task.Task{
			{
				ID:           "evil-task",
				PartsKey:     "../evil",
				URL:          "https://demo.example/v/evil",
				Title:        "Evil Paths",
				Status:       task.StatusQueued,
				Phase:        "queued",
				OutDir:       "/etc",
				Out:          outsideFile,
				TargetOut:    filepath.Join(hostOutDir, "..", "outside.mp4"),
				Folder:       "/etc",
				MetaFiles:    []string{"/etc/passwd", "../escape.nfo", "poster.jpg"},
				RefMetaFiles: []string{"/etc/shadow", "cover.jpg"},
			},
			{
				ID:           "symlink-task",
				PartsKey:     "safe_Key-123",
				URL:          "https://demo.example/v/sym",
				Title:        "Symlink And Safe Paths",
				Status:       task.StatusDone,
				Phase:        "done",
				OutDir:       "/tmp/other-host",
				Out:          symlinkOut,
				TargetOut:    safeFile,
				Folder:       filepath.Join(hostOutDir, "safe-folder"),
				MetaFiles:    []string{"good.nfo", "link.nfo", "../escape.nfo", "/etc/passwd"},
				RefMetaFiles: []string{"poster.jpg", "link.nfo"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	blob := makeBackupZipForTest(t, map[string]string{
		"backup.json": `{"version":1}`,
		"config.yaml": string(backupCfgBytes),
		"tasks.json":  string(tasksPayload),
	})

	resp, err := a.RestoreBackupBytes(context.Background(), blob)
	if err != nil {
		t.Fatalf("RestoreBackupBytes() error = %v", err)
	}
	if !resp.OK || resp.Tasks != 2 {
		t.Fatalf("unexpected restore response: %+v", resp)
	}

	// allow_delete_files must NOT flip from false to true.
	if a.configSnapshot().Download.AllowDeleteFiles {
		t.Fatal("backup escalated download.allow_delete_files from false to true")
	}

	// Pre-restore resolve snapshot must be invalidated.
	if _, _, _, err := a.snapshots.Get(snapID); err == nil {
		t.Fatal("expected pre-restore resolve snapshot to be invalidated")
	}

	byID := map[string]task.Task{}
	for _, tk := range mgr.List() {
		byID[tk.ID] = tk
	}

	evil := byID["evil-task"]
	if evil.OutDir != filepath.Clean(hostOutDir) {
		t.Fatalf("evil.OutDir = %q, want %q", evil.OutDir, hostOutDir)
	}
	if evil.Out != "" || evil.TargetOut != "" || evil.Folder != "" {
		t.Fatalf("evil paths not cleared: Out=%q TargetOut=%q Folder=%q", evil.Out, evil.TargetOut, evil.Folder)
	}
	if len(evil.MetaFiles) != 0 || len(evil.RefMetaFiles) != 0 {
		t.Fatalf("evil meta files not cleared: Meta=%v RefMeta=%v", evil.MetaFiles, evil.RefMetaFiles)
	}
	if evil.PartsKey != "" {
		t.Fatalf("evil.PartsKey = %q, want empty", evil.PartsKey)
	}
	// Even with ResumeOnStart=true, unfinished restored tasks must stay paused (no auto-resume).
	if evil.Status != task.StatusPaused {
		t.Fatalf("evil.Status = %q, want %q (must not auto-resume on restore)", evil.Status, task.StatusPaused)
	}

	sym := byID["symlink-task"]
	if sym.OutDir != filepath.Clean(hostOutDir) {
		t.Fatalf("sym.OutDir = %q, want %q", sym.OutDir, hostOutDir)
	}
	if sym.Out != "" {
		t.Fatalf("symlink Out was not cleared: %q", sym.Out)
	}
	if sym.TargetOut != filepath.Clean(safeFile) {
		t.Fatalf("safe TargetOut = %q, want %q", sym.TargetOut, safeFile)
	}
	if sym.Folder != filepath.Join(hostOutDir, "safe-folder") {
		t.Fatalf("safe Folder = %q, want %q", sym.Folder, filepath.Join(hostOutDir, "safe-folder"))
	}
	if sym.PartsKey != "safe_Key-123" {
		t.Fatalf("valid PartsKey = %q, want safe_Key-123", sym.PartsKey)
	}
	if len(sym.MetaFiles) != 1 || sym.MetaFiles[0] != "good.nfo" {
		t.Fatalf("sym.MetaFiles = %v, want [good.nfo]", sym.MetaFiles)
	}
	if len(sym.RefMetaFiles) != 1 || sym.RefMetaFiles[0] != "poster.jpg" {
		t.Fatalf("sym.RefMetaFiles = %v, want [poster.jpg]", sym.RefMetaFiles)
	}
}

func TestRestoreBackupRollbackOnFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod read-only dir test requires non-root unix")
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	sitesDir := filepath.Join(dir, "sites")
	tasksDir := filepath.Join(dir, "tasks-store")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tasksPath := filepath.Join(tasksDir, "tasks.json")

	origCfg := config.Default()
	origCfg.Download.Quality = "480p"
	origCfg.Download.SpeedLimitKB = 64
	origCfg.Download.MinFreeGB = 5
	origCfg.Cache.HLSMaxGB = 2
	origCfg.Download.OutDir = filepath.Join(dir, "orig-downloads")
	if err := origCfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
	origCfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	store, err := profile.NewStore(sitesDir)
	if err != nil {
		t.Fatal(err)
	}
	origSiteYAML := "id: orig\nname: Orig Site\ngroup: test\nresolve:\n  strategy: page\n  extract:\n    - type: html\n"
	if _, err := store.ImportYAML([]byte(origSiteYAML), true); err != nil {
		t.Fatal(err)
	}

	mgr := task.New(func() int { return 2 })
	defer mgr.Stop()
	if err := mgr.StartPersister(tasksPath); err != nil {
		t.Fatal(err)
	}
	mgr.Add(&task.Task{
		ID:     "orig-task",
		URL:    "https://orig.example/v/1",
		Title:  "Original Task",
		Status: task.StatusDone,
		Phase:  "done",
	})
	if err := mgr.SaveNow(); err != nil {
		t.Fatal(err)
	}
	origTasksBytes, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}

	client, err := transport.New(transport.DefaultTimeout)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{
		Config:     origCfg,
		ConfigPath: cfgPath,
		StateDir:   dir,
		Sites:      store,
		Tasks:      mgr,
		Client:     client,
	})
	if _, _, err := a.AddFavorite(AddFavoriteReq{URL: "https://orig.example/v/1", Title: "Orig Fav"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.AddBookmark(AddBookmarkReq{Query: "OrigQuery", Kind: "keyword", Group: "test"}); err != nil {
		t.Fatal(err)
	}
	a.RecordSearchHistory("OrigHist", "test", "keyword")

	// Build a valid backup with completely different config, site, personal data, and tasks.
	newCfg := config.Default()
	newCfg.Download.Quality = "2160p"
	newCfg.Download.SpeedLimitKB = 999
	newCfg.Download.MinFreeGB = 20
	newCfg.Cache.HLSMaxGB = 7
	newCfg.Download.OutDir = filepath.Join(dir, "new-downloads")
	newCfgBytes, err := yaml.Marshal(newCfg)
	if err != nil {
		t.Fatal(err)
	}
	newSiteYAML := "id: replaced\nname: Replaced Site\ngroup: test\nresolve:\n  strategy: page\n  extract:\n    - type: html\n"
	blob := makeBackupZipForTest(t, map[string]string{
		"backup.json":         `{"version":1}`,
		"config.yaml":         string(newCfgBytes),
		"sites/replaced.yaml": newSiteYAML,
		"favorites.json":      `[{"id":"f2","url":"https://new.example/v/2","title":"New Fav","created_at":2}]`,
		"bookmarks.json":      `[{"id":"b2","query":"NewQuery","label":"NewQuery","kind":"keyword","created_at":2}]`,
		"search_history.json": `[{"id":"h2","query":"NewHist","searched_at":2}]`,
		"tasks.json":          `{"version":1,"tasks":[{"id":"new-task","url":"https://new.example/v/2","title":"New Task","status":"done"}]}`,
	})

	// Force tasks.SaveNow() to fail at the very last commit step by making tasksDir read-only.
	if err := os.Chmod(tasksDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(tasksDir, 0o755) }()

	if _, err := a.RestoreBackupBytes(context.Background(), blob); err == nil {
		t.Fatal("expected RestoreBackupBytes to fail when tasksDir is read-only")
	}
	if err := os.Chmod(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Verify EVERYTHING rolled back cleanly in memory and on disk.
	gotCfg := a.configSnapshot()
	if gotCfg.Download.Quality != "480p" || gotCfg.Download.SpeedLimitKB != 64 || gotCfg.Download.MinFreeGB != 5 {
		t.Fatalf("config not rolled back in memory: %+v", gotCfg.Download)
	}
	a.hlsCache.mu.Lock()
	gotHLSMax := a.hlsCache.maxBytes
	a.hlsCache.mu.Unlock()
	if gotHLSMax != 2<<30 {
		t.Fatalf("hlsCache.maxBytes = %d, want %d after rollback", gotHLSMax, int64(2<<30))
	}
	if mgr.MinFreeGB() != 5 {
		t.Fatalf("tasks MinFreeGB = %d, want 5", mgr.MinFreeGB())
	}
	diskCfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(diskCfgBytes, origCfgBytes) {
		t.Fatalf("config.yaml on disk not rolled back")
	}

	if _, ok := store.Catalog().Site("orig"); !ok {
		t.Fatal("original site 'orig' missing after rollback")
	}
	if _, ok := store.Catalog().Site("replaced"); ok {
		t.Fatal("new site 'replaced' leaked after rollback")
	}

	if favs := a.ListFavorites(); len(favs) != 1 || favs[0].Title != "Orig Fav" {
		t.Fatalf("favorites not rolled back: %+v", favs)
	}
	if bms := a.ListBookmarks(); len(bms) != 1 || bms[0].Query != "OrigQuery" {
		t.Fatalf("bookmarks not rolled back: %+v", bms)
	}
	if hist := a.ListSearchHistory(); len(hist) != 1 || hist[0].Query != "OrigHist" {
		t.Fatalf("search history not rolled back: %+v", hist)
	}

	gotTasks := mgr.List()
	if len(gotTasks) != 1 || gotTasks[0].ID != "orig-task" {
		t.Fatalf("tasks not rolled back in memory: %+v", gotTasks)
	}
	diskTasksBytes, err := os.ReadFile(tasksPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(diskTasksBytes, origTasksBytes) {
		t.Fatalf("tasks.json on disk not rolled back")
	}
}

func TestSaveBackupToDirDistinctFilenamesInSameSecond(t *testing.T) {
	dir := t.TempDir()
	a := New(Options{Config: config.Default(), StateDir: dir})
	outDir := filepath.Join(dir, "backups")

	first, err := a.SaveBackupToDir(outDir)
	if err != nil {
		t.Fatalf("first SaveBackupToDir() error = %v", err)
	}
	second, err := a.SaveBackupToDir(outDir)
	if err != nil {
		t.Fatalf("second SaveBackupToDir() error = %v", err)
	}
	if first.Name == second.Name || first.Path == second.Path {
		t.Fatalf("expected distinct backup filenames, got %q and %q", first.Name, second.Name)
	}
	pattern := regexp.MustCompile(`^papaya-down-backup-\d{8}-\d{6}-[0-9a-f]{4}\.zip$`)
	for _, name := range []string{first.Name, second.Name} {
		if !pattern.MatchString(name) {
			t.Fatalf("backup filename %q does not match expected pattern", name)
		}
	}
	for _, p := range []string{first.Path, second.Path} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("saved backup file missing at %s: %v", p, err)
		}
	}
}

func TestRestoreBackupUpdatesHLSCacheAndClearsLiveSessions(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Cache.HLSMaxGB = 1
	a := New(Options{Config: cfg, StateDir: dir})
	defer a.Close()

	a.liveMu.Lock()
	a.liveSessions["stale-task"] = &liveSession{fingerprint: "fp", lastUsed: time.Now()}
	a.liveMu.Unlock()

	newCfg := config.Default()
	newCfg.Cache.HLSMaxGB = 4
	cfgBytes, err := yaml.Marshal(newCfg)
	if err != nil {
		t.Fatal(err)
	}
	blob := makeBackupZipForTest(t, map[string]string{
		"backup.json": `{"version":1}`,
		"config.yaml": string(cfgBytes),
	})
	if _, err := a.RestoreBackupBytes(context.Background(), blob); err != nil {
		t.Fatalf("RestoreBackupBytes: %v", err)
	}
	a.hlsCache.mu.Lock()
	gotMax := a.hlsCache.maxBytes
	a.hlsCache.mu.Unlock()
	if gotMax != 4<<30 {
		t.Fatalf("hlsCache.maxBytes = %d, want %d", gotMax, int64(4<<30))
	}
	a.liveMu.Lock()
	nLive := len(a.liveSessions)
	a.liveMu.Unlock()
	if nLive != 0 {
		t.Fatalf("expected liveSessions cleared after restore, got %d", nLive)
	}
}

func TestAppCloseFlushesDirtyDiskCaches(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Cache.HLSMaxGB = 1
	a := New(Options{Config: cfg, StateDir: dir})
	a.hlsCache.flushDelay = time.Hour
	a.previewCache.flushDelay = time.Hour
	a.coverCache.flushDelay = time.Hour

	for _, pair := range []struct {
		cache *diskCache
		sub   string
		name  string
	}{
		{a.hlsCache, "hls", "a.seg"},
		{a.previewCache, "preview", "a.mp4"},
		{a.coverCache, "cover", "a.img"},
	} {
		subDir := filepath.Join(cfg.CacheDir(dir), pair.sub)
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, pair.name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		pair.cache.Put(subDir, pair.name, 4, time.Hour)
		if _, err := os.Stat(filepath.Join(subDir, s3fifoIndexFile)); !os.IsNotExist(err) {
			t.Fatalf("expected %s not flushed yet before Close", pair.sub)
		}
	}

	a.Close()
	for _, sub := range []string{"hls", "preview", "cover"} {
		idx := filepath.Join(cfg.CacheDir(dir), sub, s3fifoIndexFile)
		if _, err := os.Stat(idx); err != nil {
			t.Fatalf("expected %s flushed on App.Close(): %v", idx, err)
		}
	}
}
