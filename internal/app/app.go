package app

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/buildinfo"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/diag"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/ffmpeg"
	"github.com/redcontritio/papaya-down/internal/platform"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/storage"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

// Options 是组装应用内核所需的依赖。
type Options struct {
	Config     *config.Config
	ConfigPath string
	StateDir   string
	SitesDir   string
	Sites      *profile.Store
	Client     *transport.Client
	Tasks      *task.Manager
	Sink       storage.Sink
	Diag       *diag.Logger
	TokenSet   bool
	Started    time.Time
}

// App 封装全部核心用例与后台服务（自动续传、定时自检、页面缓存）。
type App struct {
	opts Options

	cfgMu     sync.RWMutex
	restoreMu sync.Mutex
	lanURLs   []string

	bookmarksMu sync.Mutex
	bookmarks   []Bookmark

	favoritesMu sync.Mutex
	favorites   []Favorite

	historyMu sync.Mutex
	history   []SearchHistoryItem

	hwMu   sync.Mutex
	hwAt   time.Time
	hwData map[string]any

	selfMu      sync.Mutex
	selfRunning bool
	selfData    map[string]any
	selfPath    string

	mirrorMu      sync.Mutex
	preferredHost map[string]string

	pages          *pageCache
	snapshots      *resolveSnapshotStore
	probeSem       chan struct{}
	creations      taskCreations
	playback       *playbackGate
	dlScheduler    *download.Scheduler
	previewCacheMu sync.Mutex
	previewCache   *diskCache
	coverCache     *diskCache
	hlsCache       *diskCache

	liveMu        sync.Mutex
	liveSessions  map[string]*liveSession
	liveInflight  map[string]*liveSessionCall
	activeLayouts map[string]*download.PartsLayout

	partsGuardMu sync.Mutex
	partsLocks   map[string]*sync.Mutex
	sealedParts  map[string]int

	bgMu      sync.Mutex
	bgCtx     context.Context
	bgCancel  context.CancelFunc
	bgClosing bool
	bgWG      sync.WaitGroup
}

// New 构造应用内核并加载持久化的自检结果。
func New(opts Options) *App {
	cp := cloneConfig(opts.Config)
	opts.Config = &cp
	if opts.Started.IsZero() {
		opts.Started = time.Now()
	}
	if opts.Sink == nil {
		opts.Sink = storage.LocalSink{}
	}
	a := &App{
		opts:          opts,
		pages:         newPageCache(128),
		snapshots:     newResolveSnapshotStore(),
		probeSem:      make(chan struct{}, maxConcurrentProbes),
		playback:      newPlaybackGate(defaultPlaybackGrace),
		dlScheduler:   download.NewScheduler(cp.Download.Jobs),
		previewCache:  newDiskCache(maxPreviewCacheTotalBytes),
		coverCache:    newDiskCache(maxCoverCacheTotalBytes),
		hlsCache:      newDiskCache(int64(cp.Cache.HLSMaxGB) << 30),
		liveSessions:  make(map[string]*liveSession),
		liveInflight:  make(map[string]*liveSessionCall),
		activeLayouts: make(map[string]*download.PartsLayout),
		partsLocks:    make(map[string]*sync.Mutex),
		sealedParts:   make(map[string]int),
	}
	a.selfPath = filepath.Join(a.StateDir(), "selftest.json")
	if opts.Tasks != nil {
		opts.Tasks.SetMinFreeGB(cp.Download.MinFreeGB)
	}
	a.loadSelftest()
	a.loadBookmarks()
	a.loadFavorites()
	a.loadSearchHistory()
	return a
}

// Start 启动内核后台服务：按配置自动续传中断任务，并启动定时站点自检循环。
func (a *App) Start(ctx context.Context) {
	a.bgMu.Lock()
	if a.bgCancel != nil || a.bgClosing {
		a.bgMu.Unlock()
		return
	}
	bgCtx, cancel := context.WithCancel(ctx)
	a.bgCtx = bgCtx
	a.bgCancel = cancel
	a.bgWG.Add(1)
	a.bgMu.Unlock()

	cfg := a.configSnapshot()
	if cfg.ResumeOnStart && a.opts.Tasks != nil {
		if n := a.opts.Tasks.ResumePaused(); n > 0 {
			log.Printf("启动自动续传：%d 个中断任务已重新排队", n)
		}
	}

	go func() {
		defer a.bgWG.Done()
		a.previewCacheMu.Lock()
		a.previewCache.Prune(a.previewCacheDir(), a.previewCacheTTL())
		a.previewCacheMu.Unlock()
		a.coverCache.Prune(a.coverCacheDir(), a.coverCacheTTL())
		if a.hlsCacheMaxBytes() > 0 {
			a.hlsCache.Prune(a.hlsCacheDir(), a.hlsCacheTTL())
		}
		a.selftestLoop(bgCtx)
	}()
}

// runBackground 在 bgWG 内安全启动后台协程；若正在关闭则跳过。
func (a *App) runBackground(fn func()) {
	a.bgMu.Lock()
	if a.bgClosing {
		a.bgMu.Unlock()
		return
	}
	a.bgWG.Add(1)
	a.bgMu.Unlock()
	go func() {
		defer a.bgWG.Done()
		fn()
	}()
}

// Close 停止内核后台循环并等待全部后台任务退出，随后同步落盘全部磁盘缓存索引。
func (a *App) Close() {
	a.bgMu.Lock()
	if a.bgClosing {
		a.bgMu.Unlock()
		a.bgWG.Wait()
		return
	}
	a.bgClosing = true
	cancel := a.bgCancel
	a.bgCancel = nil
	a.bgMu.Unlock()

	if cancel != nil {
		cancel()
	}
	a.playback.Close()
	a.dlScheduler.Close()
	a.bgWG.Wait()

	a.previewCacheMu.Lock()
	a.previewCache.Flush()
	a.previewCacheMu.Unlock()
	a.coverCache.Flush()
	a.hlsCache.Flush()

	a.bgMu.Lock()
	a.bgCtx = nil
	a.bgClosing = false
	a.bgMu.Unlock()
}

// SetLANURLs 记录服务端实际监听的局域网直连地址（不含访问口令）。
func (a *App) SetLANURLs(urls []string) {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	if len(urls) == 0 {
		a.lanURLs = nil
		return
	}
	a.lanURLs = append([]string(nil), urls...)
}

func (a *App) getLANURLs() []string {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	if len(a.lanURLs) == 0 {
		return nil
	}
	return append([]string(nil), a.lanURLs...)
}

// ConfigSnapshot 返回配置的安全浅拷贝（用于并发只读访问）。
func (a *App) configSnapshot() config.Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return cloneConfig(a.opts.Config)
}

func cloneConfig(src *config.Config) config.Config {
	if src == nil {
		return *config.Default()
	}
	cp := *src
	cp.Resolve.Streams = src.Resolve.Streams.Clone()
	if src.Groups != nil {
		cp.Groups = append([]config.Group(nil), src.Groups...)
	}
	if src.Languages != nil {
		cp.Languages = append([]string(nil), src.Languages...)
	}
	if src.Sites != nil {
		cp.Sites = make(map[string]config.SiteOverride, len(src.Sites))
		for k, v := range src.Sites {
			ov := v
			if v.Enabled != nil {
				b := *v.Enabled
				ov.Enabled = &b
			}
			cp.Sites[k] = ov
		}
	}
	return cp
}

// OutDirAbs 返回当前下载目录绝对路径。
func (a *App) OutDirAbs() string {
	cfg := a.configSnapshot()
	return cfg.OutDirAbs()
}

// IsPlaybackActive 非阻塞返回当前是否处于在线播放高优先级窗口。
func (a *App) IsPlaybackActive() bool {
	if a == nil || a.playback == nil {
		return false
	}
	return a.playback.Active()
}

// WaitPlaybackPriority 在在线播放拉片活跃期间阻塞后台下载，保证播放网络绝对优先。
func (a *App) WaitPlaybackPriority(ctx context.Context) error {
	if a == nil || a.playback == nil {
		return ctx.Err()
	}
	return a.playback.Wait(ctx)
}

// TaskRunner 返回使用当前 App 配置的 Sink、全局分片并发池、播放优先级闸门与 HLS 共享缓存的下载执行器。
func (a *App) TaskRunner() task.Runner {
	return TaskRunnerWithOptions(a.opts.Client, a.opts.Tasks, a.OutDirAbs, TaskRunnerOptions{
		Sink:             a.opts.Sink,
		Scheduler:        a.dlScheduler,
		WaitPriority:     a.WaitPlaybackPriority,
		IsPriorityActive: a.IsPlaybackActive,
		ReadCache:        a.ReadHLSCache,
		OnLayoutReady:    a.SetActivePartsLayout,
		OnLayoutDone:     a.ClearActivePartsLayout,
	})
}

// MaxTasks 返回当前允许的最大同时下载任务数。
func (a *App) MaxTasks() int {
	cfg := a.configSnapshot()
	return cfg.Download.MaxTasks
}

// StateDir 返回运行时状态目录。
func (a *App) StateDir() string {
	if a.opts.StateDir != "" {
		return a.opts.StateDir
	}
	return platform.DefaultStateDir(a.opts.ConfigPath)
}

// SitesDir 返回站点包目录。
func (a *App) SitesDir() string {
	if a.opts.SitesDir != "" {
		return a.opts.SitesDir
	}
	if a.opts.Sites != nil {
		return a.opts.Sites.Dir()
	}
	return ""
}

// DiagPath 返回诊断日志路径。
func (a *App) DiagPath() string {
	if a.opts.Diag != nil {
		return a.opts.Diag.Path()
	}
	return filepath.Join(a.StateDir(), "client-diag.jsonl")
}

// Health 返回服务健康状态。
func (a *App) Health() HealthView {
	return HealthView{
		OK:      true,
		Version: buildinfo.Version,
		Uptime:  int64(time.Since(a.opts.Started).Seconds()),
	}
}

// Bootstrap 返回完整初始化视图。
func (a *App) Bootstrap(ctx context.Context) BootstrapView {
	ffCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cfg := a.publicConfig()
	cat := a.catalog()
	ff := ffmpeg.Describe(ffCtx)
	if ff.InstallDir == "" {
		ff.InstallDir = filepath.Join(a.StateDir(), "bin")
	}
	return BootstrapView{
		Version:    buildinfo.Version,
		Build:      buildinfo.Get(),
		LANURLs:    a.getLANURLs(),
		Settings:   cfg,
		TokenSet:   a.opts.TokenSet,
		System:     config.System(),
		Recommend:  config.Recommend(),
		Groups:     a.groups(),
		Bookmarks:  a.ListBookmarks(),
		Favorites:  a.ListFavorites(),
		History:    a.ListSearchHistory(),
		Sites:      a.siteViews(),
		SiteErrors: siteErrors(cat),
		Builtins: []BuiltinView{
			{ID: "direct", Name: "直链", Kind: "resolver"},
			{ID: "page-sniff", Name: "通用嗅探", Kind: "resolver"},
		},
		Languages: a.languages(),
		FFmpeg:    ff,
		Paths: PathsView{
			Config: a.opts.ConfigPath,
			State:  a.StateDir(),
			OutDir: cfg.OutDirAbs(),
			Sites:  a.SitesDir(),
			Cache:  cfg.CacheDir(a.StateDir()),
			Diag:   a.DiagPath(),
			FFmpeg: ff.Path,
		},
		StartedAt: a.opts.Started,
	}
}

// UpdateSettings 增量更新设置并落盘、热生效限速等运行期参数。
func (a *App) UpdateSettings(ctx context.Context, patch SettingsPatch) (BootstrapView, error) {
	a.cfgMu.Lock()
	next := cloneConfig(a.opts.Config)
	if patch.Download != nil {
		next.Download = *patch.Download
	}
	if patch.Media != nil {
		next.Media = *patch.Media
	}
	if patch.Search != nil {
		next.Search = *patch.Search
	}
	if patch.Groups != nil {
		next.Groups = append([]config.Group(nil), (*patch.Groups)...)
	}
	if patch.Sites != nil {
		next.Sites = make(map[string]config.SiteOverride, len(*patch.Sites))
		for k, v := range *patch.Sites {
			next.Sites[k] = v
		}
	}
	if patch.Languages != nil {
		next.Languages = append([]string(nil), (*patch.Languages)...)
	}
	if patch.SelftestMinutes != nil {
		next.SelftestMinutes = *patch.SelftestMinutes
	}
	if patch.ResumeOnStart != nil {
		next.ResumeOnStart = *patch.ResumeOnStart
	}
	if patch.Diag != nil {
		next.Diag = *patch.Diag
	}
	if patch.Cache != nil {
		keepDir := next.Cache.Dir
		next.Cache = *patch.Cache
		next.Cache.Dir = keepDir
	}
	next.Server = a.opts.Config.Server
	next.Normalize()

	client := a.opts.Client
	if client == nil {
		var err error
		client, err = transport.New(transport.DefaultTimeout)
		if err != nil {
			a.cfgMu.Unlock()
			return BootstrapView{}, apperr.Wrap(apperr.CodeInternal, "初始化传输层失败", err)
		}
	}
	previousProxy := client.Proxy()
	if err := client.SetProxy(next.Download.Proxy); err != nil {
		a.cfgMu.Unlock()
		return BootstrapView{}, err
	}

	if a.opts.ConfigPath != "" {
		if err := next.Save(a.opts.ConfigPath); err != nil {
			_ = client.SetProxy(previousProxy)
			a.cfgMu.Unlock()
			return BootstrapView{}, apperr.Wrap(apperr.CodeIO, "保存配置失败", err)
		}
	}
	*a.opts.Config = next
	if a.opts.Tasks != nil {
		a.opts.Tasks.SetMinFreeGB(next.Download.MinFreeGB)
	}
	if a.opts.Client != nil {
		a.opts.Client.SetRateLimit(next.Download.SpeedLimitBytesPerSec())
	}
	if a.dlScheduler != nil {
		a.dlScheduler.SetLimit(next.Download.Jobs)
	}
	if next.Cache.PageTTLMinutes <= 0 {
		a.pages.Clear()
	}
	hlsMaxBytes := int64(next.Cache.HLSMaxGB) << 30
	hlsDir := filepath.Join(next.CacheDir(a.StateDir()), "hls")
	hlsTTL := time.Duration(next.Cache.HLSTTLDays) * 24 * time.Hour
	if a.hlsCache != nil {
		a.hlsCache.SetMaxBytes(hlsMaxBytes)
	}
	a.cfgMu.Unlock()
	if a.hlsCache != nil {
		if hlsMaxBytes <= 0 {
			_ = a.hlsCache.Clear(hlsDir)
		} else {
			a.runBackground(func() {
				a.hlsCache.Prune(hlsDir, hlsTTL)
			})
		}
	}
	if a.opts.Tasks != nil {
		a.opts.Tasks.Pump()
	}
	return a.Bootstrap(ctx), nil
}

// HwTest 探测 ffmpeg 硬件编码档位（10 分钟结果缓存，force=true 强制重测）。
func (a *App) HwTest(ctx context.Context, force bool) (map[string]any, error) {
	a.hwMu.Lock()
	defer a.hwMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !force && a.hwData != nil && time.Since(a.hwAt) < 10*time.Minute {
		return a.hwData, nil
	}
	pCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	modes := ffmpeg.ProbeAll(pCtx, 2.0)
	data := map[string]any{
		"modes":      modes,
		"info":       ffmpeg.Describe(pCtx),
		"checked_at": time.Now().Format("2006-01-02 15:04:05"),
	}
	if err := pCtx.Err(); err != nil {
		return nil, err
	}
	a.hwData = data
	a.hwAt = time.Now()
	return a.hwData, nil
}

// GetDiag 读取最近 n 条诊断日志。
func (a *App) GetDiag(n int) (DiagView, error) {
	if a.opts.Diag == nil {
		return DiagView{Path: a.DiagPath(), Entries: []map[string]any{}}, nil
	}
	entries, err := a.opts.Diag.Last(n)
	if err != nil {
		return DiagView{}, apperr.Wrap(apperr.CodeIO, "读取诊断日志失败", err)
	}
	return DiagView{Path: a.DiagPath(), Count: len(entries), Entries: entries}, nil
}

// AppendDiag 写入一条客户端诊断记录；若诊断关闭返回 skipped=true。
func (a *App) AppendDiag(rec map[string]any) (bool, error) {
	cfg := a.configSnapshot()
	if a.opts.Diag == nil || !cfg.Diag.Enabled {
		return true, nil
	}
	if err := a.opts.Diag.Append(rec); err != nil {
		return false, apperr.Wrap(apperr.CodeIO, "写入诊断日志失败", err)
	}
	return false, nil
}

// CheckPath 非破坏性地校验目录（或待新建目录的最近已存在祖先目录）是否可写并返回可用磁盘空间。
func (a *App) CheckPath(raw string) (PathCheckView, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return PathCheckView{}, apperr.New(apperr.CodeInvalidInput, "路径为空")
	}
	expanded, err := platform.ExpandPath(raw)
	if err != nil {
		return PathCheckView{}, apperr.Wrap(apperr.CodeInvalidInput, "路径不可用", err)
	}
	if !filepath.IsAbs(expanded) {
		return PathCheckView{}, apperr.New(apperr.CodeInvalidInput, "需要绝对路径")
	}
	target := filepath.Clean(expanded)
	st, err := os.Stat(target)
	if err == nil {
		if !st.IsDir() {
			return PathCheckView{OK: false, Path: target, Error: "路径不是目录"}, nil
		}
		if err := probeDirWritable(target); err != nil {
			return PathCheckView{OK: false, Path: target, Error: "目录不可写: " + err.Error()}, nil
		}
		return PathCheckView{OK: true, Path: target, Free: platform.FreeBytes(target)}, nil
	}
	if !os.IsNotExist(err) {
		return PathCheckView{OK: false, Path: target, Error: "无法访问目录: " + err.Error()}, nil
	}
	ancestor := filepath.Dir(target)
	for {
		ast, aerr := os.Stat(ancestor)
		if aerr == nil {
			if !ast.IsDir() {
				return PathCheckView{OK: false, Path: target, Error: "上级路径不是目录"}, nil
			}
			if perr := probeDirWritable(ancestor); perr != nil {
				return PathCheckView{OK: false, Path: target, Error: "目录不可写: " + perr.Error()}, nil
			}
			return PathCheckView{OK: true, Path: target, Free: platform.FreeBytes(ancestor), WillCreate: true}, nil
		}
		if !os.IsNotExist(aerr) {
			return PathCheckView{OK: false, Path: target, Error: "无法访问目录: " + aerr.Error()}, nil
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return PathCheckView{OK: false, Path: target, Error: "上级目录不存在"}, nil
		}
		ancestor = parent
	}
}

func probeDirWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".papaya-down_probe_*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

// CreateDir 在指定父目录下新建单个子目录。
func (a *App) CreateDir(parent, name string) (string, error) {
	parent = strings.TrimSpace(parent)
	name = strings.TrimSpace(name)
	if parent == "" {
		return "", apperr.New(apperr.CodeInvalidInput, "上级目录为空")
	}
	expanded, err := platform.ExpandPath(parent)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInvalidInput, "上级目录不可用", err)
	}
	if !filepath.IsAbs(expanded) {
		return "", apperr.New(apperr.CodeInvalidInput, "需要绝对路径")
	}
	cleanParent := filepath.Clean(expanded)
	pst, err := os.Stat(cleanParent)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeNotFound, "上级目录不存在", err)
	}
	if !pst.IsDir() {
		return "", apperr.New(apperr.CodeInvalidInput, "上级路径不是目录")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`+"\x00") {
		return "", apperr.New(apperr.CodeInvalidInput, "目录名称无效")
	}
	target := filepath.Join(cleanParent, name)
	if _, err := os.Stat(target); err == nil {
		return "", apperr.New(apperr.CodeInvalidInput, "目录已存在")
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		return "", apperr.Wrap(apperr.CodeIO, "创建目录失败", err)
	}
	return target, nil
}

// ListDir 枚举服务端目录结构，供跨平台 Web 目录选择器使用。
func (a *App) ListDir(raw string) (platform.DirListing, error) {
	listing, err := platform.ListDir(raw)
	if err != nil {
		return platform.DirListing{}, apperr.Wrap(apperr.CodeNotFound, "读取目录失败", err)
	}
	return listing, nil
}

// RevealPath 在宿主系统打开文件管理器定位到目录。
func (a *App) RevealPath(raw string) (string, error) {
	target, err := platform.RevealPath(raw)
	if err != nil {
		return "", apperr.Wrap(apperr.CodeInternal, "打开目录失败", err)
	}
	return target, nil
}

func (a *App) publicConfig() *config.Config {
	cp := a.configSnapshot()
	cp.Server.Token = ""
	return &cp
}

var proxyTestTarget = "https://www.gstatic.com/generate_204"

func (a *App) TestProxy(ctx context.Context, rawProxy string) ProxyTestResult {
	proxy := strings.TrimSpace(rawProxy)
	if proxy == "" {
		proxy = a.configSnapshot().Download.Proxy
	}
	client, err := transport.New(10 * time.Second)
	if err != nil {
		return ProxyTestResult{Error: err.Error()}
	}
	if err := client.SetProxy(proxy); err != nil {
		return ProxyTestResult{Error: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started := time.Now()
	response, err := client.Head(publicCtx(ctx), transport.Request{URL: proxyTestTarget, Tries: 1, Headers: map[string]string{"Connection": "close"}})
	if err != nil {
		return ProxyTestResult{Error: err.Error()}
	}
	_ = response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return ProxyTestResult{Error: fmt.Sprintf("代理测试失败：HTTP %d", response.StatusCode)}
	}
	elapsed := time.Since(started).Milliseconds()
	return ProxyTestResult{OK: true, ElapsedMS: &elapsed}
}
