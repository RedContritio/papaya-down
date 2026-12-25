package config

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/redcontritio/papaya-down/internal/profile"
)

func TestDefaults(t *testing.T) {
	c := Default()
	if c.Download.Jobs != 16 || c.Download.MaxTasks != 2 || c.Download.Quality != "1080p" {
		t.Fatalf("download defaults = %+v", c.Download)
	}
	if len(c.Groups) != 0 || len(c.Sites) != 0 {
		t.Fatalf("defaults should contain no sites: groups=%v sites=%v", c.Groups, c.Sites)
	}
	if c.Cache.PageTTLMinutes != 360 || c.Cache.CoverTTLMinutes != 60 || c.Cache.PreviewTTLDays != 30 {
		t.Fatalf("cache defaults = %+v", c.Cache)
	}
	if c.Version != 1 || !c.Media.Remux || c.Media.Transcode != "off" {
		t.Fatalf("config defaults: version=%d, media=%+v", c.Version, c.Media)
	}
}

func TestLoadOverridesAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := []byte(`download:
  quality: nope
  jobs: 999
groups:
  - { id: video, name: Video }
  - { id: video, name: 重复 }
sites:
  example: { enabled: false, priority: 5 }
  another: { priority: 20 }
  defaulted: {}
cache:
  cover_ttl_minutes: 5
`)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Download.Quality != "1080p" || c.Download.Jobs != 64 {
		t.Fatalf("download normalize = %+v", c.Download)
	}
	if len(c.Groups) != 1 || c.Groups[0].Name != "Video" {
		t.Fatalf("groups = %+v", c.Groups)
	}
	if len(c.Sites) != 3 {
		t.Fatalf("sites = %+v", c.Sites)
	}
	if enabled, priority := c.EffectiveSite("example"); enabled || priority != 5 {
		t.Fatalf("example = %v %d", enabled, priority)
	}
	if enabled, priority := c.EffectiveSite("another"); !enabled || priority != 20 {
		t.Fatalf("another = %v %d", enabled, priority)
	}
	if enabled, priority := c.EffectiveSite("defaulted"); !enabled || priority != 50 {
		t.Fatalf("defaulted = %v %d", enabled, priority)
	}
	if enabled, priority := c.EffectiveSite("missing"); !enabled || priority != 50 {
		t.Fatalf("missing = %v %d", enabled, priority)
	}

	if err := c.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(again.Sites) != 3 || again.Cache.CoverTTLMinutes != 5 {
		t.Fatalf("roundtrip mismatch: %+v", again)
	}
	if enabled, _ := again.EffectiveSite("example"); enabled {
		t.Fatalf("enabled flag lost")
	}
}

func TestGroupsAndOverrides(t *testing.T) {
	c := Default()
	c.EnsureGroup("anime")
	c.EnsureGroup("anime")
	if len(c.Groups) != 1 || c.GroupName("anime") != "anime" {
		t.Fatalf("ensure group = %+v", c.Groups)
	}
	c.Groups[0].Name = "动漫"
	if c.GroupName("anime") != "动漫" || c.GroupName("missing") != "missing" {
		t.Fatalf("group name lookup wrong")
	}
	yes := true
	c.SetSiteOverride("x", SiteOverride{Enabled: &yes, Priority: 7})
	if enabled, priority := c.EffectiveSite("x"); !enabled || priority != 7 {
		t.Fatalf("override = %v %d", enabled, priority)
	}
	c.RemoveSiteOverride("x")
	if enabled, priority := c.EffectiveSite("x"); !enabled || priority != 50 {
		t.Fatalf("remove override = %v %d", enabled, priority)
	}
}

func TestCacheAndSitesDir(t *testing.T) {
	c := Default()
	if got, want := c.CacheDir("/state"), filepath.Join("/state", "cache"); got != want {
		t.Fatalf("cache dir = %q, want %q", got, want)
	}
	c.Cache.Dir = "/custom/cache"
	if got := c.CacheDir("/state"); got != "/custom/cache" {
		t.Fatalf("custom cache dir = %q", got)
	}
	t.Setenv("PAPAYA_DOWN_SITES", "/custom/sites")
	if got := SitesDir("/state"); got != "/custom/sites" {
		t.Fatalf("sites dir = %q", got)
	}
	t.Setenv("PAPAYA_DOWN_SITES", "")
	if got := SitesDir("/state"); got != filepath.Join("/state", "sites") {
		t.Fatalf("default sites dir = %q", got)
	}
}

func TestRecommend(t *testing.T) {
	r := Recommend()
	if r.Jobs < 1 || r.Jobs > 64 || r.MaxTasks < 1 || r.MaxTasks > 3 {
		t.Fatalf("recommend out of range: %+v", r)
	}
	if r.CPUCores < 1 || r.Reason == "" {
		t.Fatalf("recommend = %+v", r)
	}
}

func TestDownloadAndLayoutConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, load := range []func() (*Config, error){
		func() (*Config, error) { return Default(), nil },
		func() (*Config, error) { return Load(path) },
	} {
		cfg, err := load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Download.Proxy != "" || cfg.Download.MinFreeGB != 0 || cfg.Download.AllowDeleteFiles || cfg.Media.Layout != "flat" {
			t.Fatalf("defaults: download = %+v, layout = %q", cfg.Download, cfg.Media.Layout)
		}
	}

	body := []byte(`download:
  proxy: "  socks5://localhost:1080  "
  min_free_gb: 10001
  allow_delete_files: true
media:
  layout: " EMBY_CODE "
`)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Download.Proxy != "socks5://localhost:1080" || cfg.Download.MinFreeGB != 10000 || !cfg.Download.AllowDeleteFiles || cfg.Media.Layout != "emby_code" {
		t.Fatalf("loaded: download = %+v, layout = %q", cfg.Download, cfg.Media.Layout)
	}

	cfg.Download.MinFreeGB = -1
	cfg.Media.Layout = " emby_cast "
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	if cfg.Download.MinFreeGB != 0 || cfg.Media.Layout != "emby_cast" {
		t.Fatalf("saved: download = %+v, layout = %q", cfg.Download, cfg.Media.Layout)
	}
	saved, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Download != cfg.Download || saved.Media != cfg.Media {
		t.Fatalf("round trip: download = %+v, media = %+v", saved.Download, saved.Media)
	}

	cfg.Download.Proxy = " "
	cfg.Media.Layout = "unknown"
	cfg.Normalize()
	if cfg.Download.Proxy != "" || cfg.Media.Layout != "flat" {
		t.Fatalf("normalized: proxy = %q, layout = %q", cfg.Download.Proxy, cfg.Media.Layout)
	}
}

func TestKBToBytesPerSecAndFloatSpeedLimit(t *testing.T) {
	cases := []struct {
		kb   float64
		want uint64
	}{
		{0, 0},
		{-1.5, 0},
		{math.NaN(), 0},
		{math.Inf(1), 0},
		{math.Inf(-1), 0},
		{0.0001, 1},
		{0.5, 512},
		{1.5, 1536},
		{64, 65536},
		{1e30, math.MaxUint64},
	}
	for _, tc := range cases {
		if got := KBToBytesPerSec(tc.kb); got != tc.want {
			t.Fatalf("KBToBytesPerSec(%v) = %d, want %d", tc.kb, got, tc.want)
		}
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("download:\n  speed_limit_kb: 1.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Download.SpeedLimitKB != 1.5 || cfg.Download.SpeedLimitBytesPerSec() != 1536 {
		t.Fatalf("loaded speed limit = %v (%d B/s)", cfg.Download.SpeedLimitKB, cfg.Download.SpeedLimitBytesPerSec())
	}
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Download.SpeedLimitKB != 1.5 {
		t.Fatalf("roundtrip speed_limit_kb = %v, want 1.5", again.Download.SpeedLimitKB)
	}

	again.Download.SpeedLimitKB = math.NaN()
	again.Normalize()
	if again.Download.SpeedLimitKB != 0 {
		t.Fatalf("NaN did not normalize to 0: %v", again.Download.SpeedLimitKB)
	}
}

func TestConfigResolveStreamsStrictAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `resolve:
  streams:
    exclude:
      - '(?i)preview'
    prefer: []
    select: all
    max_candidates: 24
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Resolve.Streams.Select == nil || *cfg.Resolve.Streams.Select != profile.SelectAll ||
		cfg.Resolve.Streams.MaxCandidates == nil || *cfg.Resolve.Streams.MaxCandidates != 24 ||
		cfg.Resolve.Streams.Prefer == nil || len(*cfg.Resolve.Streams.Prefer) != 0 ||
		cfg.Resolve.Streams.Exclude == nil || len(*cfg.Resolve.Streams.Exclude) != 1 {
		t.Fatalf("unexpected resolve.streams: %+v", cfg.Resolve.Streams)
	}
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Resolve.Streams.Prefer == nil || len(*again.Resolve.Streams.Prefer) != 0 {
		t.Fatalf("roundtrip lost explicit prefer: []: %+v", again.Resolve.Streams.Prefer)
	}

	for name, bad := range map[string]string{
		"resolve null":       "resolve: null\n",
		"streams null":       "resolve:\n  streams: null\n",
		"float max":          "resolve:\n  streams:\n    max_candidates: 2.5\n",
		"null list element":  "resolve:\n  streams:\n    exclude: [null]\n",
		"invalid regex":      "resolve:\n  streams:\n    exclude: ['[bad']\n",
		"unknown field":      "resolve:\n  unknown: 1\n",
	} {
		p := filepath.Join(t.TempDir(), "bad.yaml")
		if err := os.WriteFile(p, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("case %q: expected Load error, got nil", name)
		}
	}
}

func TestConfigSaveOwnerOnlyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file mode check skipped on Windows")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := Default()
	if err := cfg.Save(path); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.yaml perm = %#o, want 0600", perm)
	}
}

func TestSearchPrefetchPagesConfig(t *testing.T) {
	// Default value is 1 (prefetch 1 page before and after).
	def := Default()
	if def.Search.PrefetchPages != DefaultSearchPrefetchPages {
		t.Fatalf("Default().Search.PrefetchPages = %d, want %d", def.Search.PrefetchPages, DefaultSearchPrefetchPages)
	}

	for _, tc := range []struct {
		name string
		yaml string
		want int
	}{
		{name: "missing section uses default 1", yaml: "version: 1\n", want: 1},
		{name: "explicit zero preserved", yaml: "search:\n  prefetch_pages: 0\n", want: 0},
		{name: "valid max 3 preserved", yaml: "search:\n  prefetch_pages: 3\n", want: 3},
		{name: "negative clamped to 0", yaml: "search:\n  prefetch_pages: -2\n", want: 0},
		{name: "above max clamped to 3", yaml: "search:\n  prefetch_pages: 9\n", want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseBytes([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("ParseBytes: %v", err)
			}
			if cfg.Search.PrefetchPages != tc.want {
				t.Fatalf("Search.PrefetchPages = %d, want %d", cfg.Search.PrefetchPages, tc.want)
			}
		})
	}

	// Round-trip explicit 0 through Save/Load.
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := Default()
	cfg.Search.PrefetchPages = 0
	if err := cfg.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Search.PrefetchPages != 0 {
		t.Fatalf("loaded Search.PrefetchPages = %d, want 0", loaded.Search.PrefetchPages)
	}
}

func TestHLSCacheConfig(t *testing.T) {
	def := Default()
	if def.Cache.HLSMaxGB != DefaultHLSCacheMaxGB || def.Cache.HLSTTLDays != 3 {
		t.Fatalf("Default().Cache = %+v, want HLSMaxGB=%d HLSTTLDays=3", def.Cache, DefaultHLSCacheMaxGB)
	}
	for _, tc := range []struct {
		name string
		yaml string
		want int
	}{
		{name: "missing uses default 10", yaml: "version: 1\n", want: 10},
		{name: "explicit zero disables cache", yaml: "cache:\n  hls_max_gb: 0\n", want: 0},
		{name: "custom value preserved", yaml: "cache:\n  hls_max_gb: 25\n", want: 25},
		{name: "negative clamped to 0", yaml: "cache:\n  hls_max_gb: -5\n", want: 0},
		{name: "above max clamped to 200", yaml: "cache:\n  hls_max_gb: 999\n", want: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseBytes([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("ParseBytes: %v", err)
			}
			if cfg.Cache.HLSMaxGB != tc.want {
				t.Fatalf("Cache.HLSMaxGB = %d, want %d", cfg.Cache.HLSMaxGB, tc.want)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := Default()
	cfg.Cache.HLSMaxGB = 0
	if err := cfg.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Cache.HLSMaxGB != 0 {
		t.Fatalf("loaded Cache.HLSMaxGB = %d, want 0", loaded.Cache.HLSMaxGB)
	}
}
