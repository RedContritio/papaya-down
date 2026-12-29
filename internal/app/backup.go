package app

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

const (
	backupFormatVersion = 1
	maxBackupEntryBytes = 8 << 20  // 8 MiB per entry
	maxBackupTotalBytes = 32 << 20 // 32 MiB uncompressed budget
)

func (a *App) backupMaxEntries() int {
	if n := a.configSnapshot().Backup.MaxEntries; n > 0 {
		return n
	}
	return config.DefaultBackupMaxEntries
}

// RestoreBackupResp 描述一次备份恢复的结果统计与最新初始化视图。
type RestoreBackupResp struct {
	OK        bool          `json:"ok"`
	Config    bool          `json:"config"`
	Sites     int           `json:"sites"`
	Tasks     int           `json:"tasks"`
	Favorites int           `json:"favorites"`
	Bookmarks int           `json:"bookmarks"`
	History   int           `json:"history"`
	Bootstrap BootstrapView `json:"bootstrap"`
}

// SaveBackupResp 描述将配置备份直接保存到服务端目录的结果。
type SaveBackupResp struct {
	OK   bool   `json:"ok"`
	Path string `json:"path"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

// SaveBackupToDir 将配置备份直接保存到服务端指定目录（空则默认当前下载目录），用于 NAS 等服务端宿主。
func (a *App) SaveBackupToDir(rawDir string) (SaveBackupResp, error) {
	dir := strings.TrimSpace(rawDir)
	if dir == "" {
		cfg := a.configSnapshot()
		dir = cfg.OutDirAbs()
	} else {
		dir = config.ExpandPath(dir)
	}
	if dir == "" {
		return SaveBackupResp{}, apperr.New(apperr.CodeInvalidInput, "缺少目标目录")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeIO, "无法创建备份目录", err)
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return SaveBackupResp{}, apperr.New(apperr.CodeInvalidInput, "目标路径不是有效目录")
	}
	blob, err := a.ExportBackup()
	if err != nil {
		return SaveBackupResp{}, err
	}
	name, target, err := nextBackupFilename(dir, time.Now())
	if err != nil {
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeInternal, "生成备份文件名失败", err)
	}
	tmp, err := os.CreateTemp(dir, ".backup-*.tmp")
	if err != nil {
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeIO, "无法写入目标目录", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(blob); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeIO, "写入备份文件失败", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeIO, "设置备份文件权限失败", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeIO, "关闭备份文件失败", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return SaveBackupResp{}, apperr.Wrap(apperr.CodeIO, "保存备份文件失败", err)
	}
	return SaveBackupResp{OK: true, Path: target, Name: name, Size: len(blob)}, nil
}

// ExportBackup 将用户配置、站点包、任务列表、收藏、快捷收藏与搜索历史打包为 ZIP（不含缓存、日志与服务口令）。
func (a *App) ExportBackup() ([]byte, error) {
	maxEntries := a.backupMaxEntries()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entryCount := 0
	var totalBytes int64

	writeEntry := func(name string, body []byte) error {
		entryCount++
		if entryCount > maxEntries {
			return apperr.New(apperr.CodeInvalidInput, "备份条目数量超过上限")
		}
		if len(body) > maxBackupEntryBytes {
			return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("条目 %s 过大", name))
		}
		totalBytes += int64(len(body))
		if totalBytes > maxBackupTotalBytes {
			return apperr.New(apperr.CodeInvalidInput, "备份内容体积超过上限")
		}
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(body)
		return err
	}

	manifest, err := json.MarshalIndent(map[string]any{
		"version":    backupFormatVersion,
		"created_at": time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "生成备份清单失败", err)
	}
	if err := writeEntry("backup.json", append(manifest, '\n')); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入备份清单失败", err)
	}

	cfg := a.configSnapshot()
	cfg.Server.Token = ""
	cfgBytes, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "序列化配置失败", err)
	}
	if err := writeEntry("config.yaml", cfgBytes); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入配置备份失败", err)
	}

	entryCount++
	if _, err := zw.Create("sites/"); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入站点目录失败", err)
	}
	if a.opts.Sites != nil {
		entries, err := os.ReadDir(a.opts.Sites.Dir())
		if err != nil && !os.IsNotExist(err) {
			return nil, apperr.Wrap(apperr.CodeIO, "读取站点目录失败", err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(a.opts.Sites.Dir(), e.Name()))
			if err != nil {
				return nil, apperr.Wrap(apperr.CodeIO, "读取站点文件失败", err)
			}
			if err := writeEntry("sites/"+e.Name(), raw); err != nil {
				return nil, apperr.Wrap(apperr.CodeIO, "写入站点备份失败", err)
			}
		}
	}

	var tasks []task.Task
	if a.opts.Tasks != nil {
		tasks = a.opts.Tasks.List()
	}
	if tasks == nil {
		tasks = []task.Task{}
	}
	tasksBytes, err := json.MarshalIndent(map[string]any{"version": 1, "tasks": tasks}, "", "  ")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "序列化任务失败", err)
	}
	if err := writeEntry("tasks.json", append(tasksBytes, '\n')); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入任务备份失败", err)
	}

	favs := a.ListFavorites()
	if favs == nil {
		favs = []Favorite{}
	}
	if b, err := json.MarshalIndent(favs, "", "  "); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "序列化收藏失败", err)
	} else if err := writeEntry("favorites.json", append(b, '\n')); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入收藏备份失败", err)
	}

	bms := a.ListBookmarks()
	if bms == nil {
		bms = []Bookmark{}
	}
	if b, err := json.MarshalIndent(bms, "", "  "); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "序列化快捷收藏失败", err)
	} else if err := writeEntry("bookmarks.json", append(b, '\n')); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入快捷收藏备份失败", err)
	}

	hist := a.ListSearchHistory()
	if hist == nil {
		hist = []SearchHistoryItem{}
	}
	if b, err := json.MarshalIndent(hist, "", "  "); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "序列化搜索历史失败", err)
	} else if err := writeEntry("search_history.json", append(b, '\n')); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "写入搜索历史备份失败", err)
	}

	if err := zw.Close(); err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "封装备份文件失败", err)
	}
	return buf.Bytes(), nil
}

// RestoreBackupPath 从本机文件路径读取 ZIP 备份并恢复。
func (a *App) RestoreBackupPath(ctx context.Context, rawPath string) (RestoreBackupResp, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "缺少备份文件路径")
	}
	p = config.ExpandPath(p)
	st, err := os.Stat(p)
	if err != nil {
		return RestoreBackupResp{}, apperr.Wrap(apperr.CodeNotFound, "备份文件不存在", err)
	}
	if st.IsDir() {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "路径是目录，需要 .zip 备份文件")
	}
	if st.Size() > maxBackupTotalBytes {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份文件过大")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取备份文件失败", err)
	}
	return a.RestoreBackupBytes(ctx, data)
}

// RestoreBackupBytes 严格校验 ZIP 备份并原子恢复配置、站点、任务与收藏。
func (a *App) RestoreBackupBytes(ctx context.Context, data []byte) (RestoreBackupResp, error) {
	if len(data) == 0 {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份文件为空")
	}
	if a.opts.Tasks != nil && a.opts.Tasks.HasRunning() {
		return RestoreBackupResp{}, apperr.New(apperr.CodeConflict, "有任务正在下载，请先暂停后再恢复备份")
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return RestoreBackupResp{}, apperr.Wrap(apperr.CodeInvalidInput, "备份 ZIP 解析失败", err)
	}
	if len(zr.File) > a.backupMaxEntries() {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份文件条目过多")
	}

	var (
		totalRead    int64
		hasManifest  bool
		hasData      bool
		hasSites     bool
		parsedCfg    *config.Config
		parsedSites  = map[string][]byte{}
		seenSiteIDs  = map[string]struct{}{}
		parsedTasks  []task.Task
		origTaskSize map[string][2]int64
		hasTasks     bool
		parsedFavs   []Favorite
		hasFavs      bool
		parsedBms    []Bookmark
		hasBms       bool
		parsedHist   []SearchHistoryItem
		hasHist      bool
	)

	readZipEntry := func(f *zip.File) ([]byte, error) {
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, apperr.New(apperr.CodeInvalidInput, "备份包含不支持的符号链接")
		}
		if f.UncompressedSize64 > maxBackupEntryBytes {
			return nil, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("条目 %s 过大", f.Name))
		}
		rc, err := f.Open()
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeInvalidInput, "读取备份条目失败", err)
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxBackupEntryBytes+1))
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeInvalidInput, "读取备份条目失败", err)
		}
		if len(b) > maxBackupEntryBytes {
			return nil, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("条目 %s 过大", f.Name))
		}
		totalRead += int64(len(b))
		if totalRead > maxBackupTotalBytes {
			return nil, apperr.New(apperr.CodeInvalidInput, "备份解压体积超限")
		}
		return b, nil
	}

	for _, f := range zr.File {
		rawName := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasPrefix(rawName, "/") || strings.Contains(rawName, "..") {
			return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含非法路径: "+f.Name)
		}
		clean := path.Clean(rawName)
		if clean == "." || strings.HasPrefix(clean, "__MACOSX/") || path.Base(clean) == ".DS_Store" {
			continue
		}
		if f.FileInfo().IsDir() {
			if clean == "sites" {
				hasSites = true
			}
			continue
		}
		switch {
		case clean == "backup.json":
			if hasManifest {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复的 backup.json")
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			if err := parseBackupManifest(b); err != nil {
				return RestoreBackupResp{}, err
			}
			hasManifest = true
		case clean == "config.yaml":
			if parsedCfg != nil {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复的 config.yaml")
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			cfg, err := config.ParseBytes(b)
			if err != nil {
				return RestoreBackupResp{}, apperr.Wrap(apperr.CodeInvalidInput, "备份中的 config.yaml 无效", err)
			}
			parsedCfg = cfg
			hasData = true
		case strings.HasPrefix(clean, "sites/"):
			rest := strings.TrimPrefix(clean, "sites/")
			if rest == "" || strings.Contains(rest, "/") {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含非法站点路径: "+f.Name)
			}
			if _, dupFile := parsedSites[rest]; dupFile {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复站点文件: "+rest)
			}
			ext := strings.ToLower(path.Ext(rest))
			if ext != ".yaml" && ext != ".yml" {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份站点目录包含不支持的文件: "+rest)
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			site, err := profile.ParseSite(b)
			if err != nil {
				return RestoreBackupResp{}, apperr.Wrap(apperr.CodeInvalidInput, "备份中的站点无效: "+rest, err)
			}
			if _, dup := seenSiteIDs[site.ID]; dup {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复站点 ID: "+site.ID)
			}
			seenSiteIDs[site.ID] = struct{}{}
			parsedSites[rest] = b
			hasSites = true
			hasData = true
		case clean == "tasks.json":
			if hasTasks {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复的 tasks.json")
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			tasks, sizes, err := parseStrictBackupTasksJSON(b)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			parsedTasks = tasks
			origTaskSize = sizes
			hasTasks = true
			hasData = true
		case clean == "favorites.json":
			if hasFavs {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复的 favorites.json")
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			list, err := parseStrictJSONArray[Favorite](b, "favorites.json")
			if err != nil {
				return RestoreBackupResp{}, err
			}
			slices.SortStableFunc(list, func(l, r Favorite) int { return cmp.Compare(r.CreatedAt, l.CreatedAt) })
			if len(list) > maxFavorites {
				list = list[:maxFavorites]
			}
			parsedFavs = list
			hasFavs = true
			hasData = true
		case clean == "bookmarks.json":
			if hasBms {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复的 bookmarks.json")
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			list, err := parseStrictJSONArray[Bookmark](b, "bookmarks.json")
			if err != nil {
				return RestoreBackupResp{}, err
			}
			for i := range list {
				list[i].Kind = normalizeBookmarkKind(list[i].Kind)
			}
			if len(list) > maxBookmarks {
				list = list[:maxBookmarks]
			}
			parsedBms = list
			hasBms = true
			hasData = true
		case clean == "search_history.json":
			if hasHist {
				return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含重复的 search_history.json")
			}
			b, err := readZipEntry(f)
			if err != nil {
				return RestoreBackupResp{}, err
			}
			list, err := parseStrictJSONArray[SearchHistoryItem](b, "search_history.json")
			if err != nil {
				return RestoreBackupResp{}, err
			}
			slices.SortStableFunc(list, func(l, r SearchHistoryItem) int { return cmp.Compare(r.SearchedAt, l.SearchedAt) })
			if len(list) > maxSearchHistory {
				list = list[:maxSearchHistory]
			}
			parsedHist = list
			hasHist = true
			hasData = true
		default:
			return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包含未识别的文件: "+clean)
		}
	}

	if !hasManifest {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份缺少清单文件 backup.json")
	}
	if !hasData {
		return RestoreBackupResp{}, apperr.New(apperr.CodeInvalidInput, "备份包中不包含有效数据")
	}

	// 串行化恢复，避免并发恢复交错破坏状态，并在锁内二次校验是否存在运行中任务。
	a.restoreMu.Lock()
	defer a.restoreMu.Unlock()

	if a.opts.Tasks != nil && a.opts.Tasks.HasRunning() {
		return RestoreBackupResp{}, apperr.New(apperr.CodeConflict, "有任务正在下载，请先暂停后再恢复备份")
	}

	// 变更前完整快照现有内存与磁盘状态，任何一步失败时整体回滚。
	prevCfg := a.configSnapshot()
	var (
		prevCfgBytes  []byte
		prevCfgExists bool
		nextCfg       config.Config
	)
	if parsedCfg != nil {
		var err error
		prevCfgBytes, prevCfgExists, err = readOptionalFile(a.opts.ConfigPath)
		if err != nil {
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取现有配置快照失败", err)
		}
		nextCfg = cloneConfig(parsedCfg)
		nextCfg.Server = prevCfg.Server
		nextCfg.Cache.Dir = prevCfg.Cache.Dir
		// 禁止备份静默提权开启删除本地文件策略。
		nextCfg.Download.AllowDeleteFiles = prevCfg.Download.AllowDeleteFiles && parsedCfg.Download.AllowDeleteFiles
		nextCfg.Normalize()
	}

	effectiveOutDir := prevCfg.OutDirAbs()
	if parsedCfg != nil {
		effectiveOutDir = nextCfg.OutDirAbs()
	}

	if hasTasks {
		for i := range parsedTasks {
			origOut := parsedTasks[i].Out
			sanitizeImportedTask(&parsedTasks[i], effectiveOutDir)
			if origOut != "" && parsedTasks[i].Out == "" {
				if sz, ok := origTaskSize[parsedTasks[i].ID]; ok {
					parsedTasks[i].Size = sz[0]
					parsedTasks[i].Bytes = sz[1]
				}
			}
		}
	}

	var (
		prevSitesFiles      map[string][]byte
		prevSitesDirExisted bool
	)
	if hasSites && a.opts.Sites != nil {
		var err error
		prevSitesFiles, prevSitesDirExisted, err = snapshotSitesDir(a.opts.Sites.Dir())
		if err != nil {
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取现有站点快照失败", err)
		}
	}

	var (
		prevFavs      []Favorite
		prevFavBytes  []byte
		prevFavExists bool
	)
	if hasFavs {
		a.favoritesMu.Lock()
		prevFavs = slices.Clone(a.favorites)
		var err error
		prevFavBytes, prevFavExists, err = readOptionalFile(a.favoritesPath())
		a.favoritesMu.Unlock()
		if err != nil {
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取现有收藏快照失败", err)
		}
	}

	var (
		prevBms      []Bookmark
		prevBmBytes  []byte
		prevBmExists bool
	)
	if hasBms {
		a.bookmarksMu.Lock()
		prevBms = slices.Clone(a.bookmarks)
		var err error
		prevBmBytes, prevBmExists, err = readOptionalFile(a.bookmarksPath())
		a.bookmarksMu.Unlock()
		if err != nil {
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取现有快捷收藏快照失败", err)
		}
	}

	var (
		prevHist       []SearchHistoryItem
		prevHistBytes  []byte
		prevHistExists bool
	)
	if hasHist {
		a.historyMu.Lock()
		prevHist = slices.Clone(a.history)
		var err error
		prevHistBytes, prevHistExists, err = readOptionalFile(a.searchHistoryPath())
		a.historyMu.Unlock()
		if err != nil {
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取现有搜索历史快照失败", err)
		}
	}

	var (
		prevTasks       []task.Task
		tasksPath       string
		prevTasksBytes  []byte
		prevTasksExists bool
	)
	if hasTasks && a.opts.Tasks != nil {
		prevTasks = a.opts.Tasks.List()
		tasksPath = filepath.Join(a.StateDir(), "tasks.json")
		var err error
		prevTasksBytes, prevTasksExists, err = readOptionalFile(tasksPath)
		if err != nil {
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "读取现有任务快照失败", err)
		}
	}

	var rollbacks []func()
	rollbackAll := func() {
		for i := len(rollbacks) - 1; i >= 0; i-- {
			rollbacks[i]()
		}
	}

	resp := RestoreBackupResp{OK: true}

	// 1. 恢复配置（保留当前宿主进程的 Server、Cache.Dir 与删除权限策略，校验代理并热生效）。
	if parsedCfg != nil {
		a.cfgMu.Lock()
		client := a.opts.Client
		if client == nil {
			var err error
			client, err = transport.New(transport.DefaultTimeout)
			if err != nil {
				a.cfgMu.Unlock()
				return RestoreBackupResp{}, apperr.Wrap(apperr.CodeInternal, "初始化传输层失败", err)
			}
		}
		prevProxy := client.Proxy()
		if err := client.SetProxy(nextCfg.Download.Proxy); err != nil {
			a.cfgMu.Unlock()
			return RestoreBackupResp{}, err
		}
		if a.opts.ConfigPath != "" {
			if err := nextCfg.Save(a.opts.ConfigPath); err != nil {
				_ = client.SetProxy(prevProxy)
				a.cfgMu.Unlock()
				return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "保存配置失败", err)
			}
		}
		*a.opts.Config = nextCfg
		if a.opts.Tasks != nil {
			a.opts.Tasks.SetMinFreeGB(nextCfg.Download.MinFreeGB)
		}
		if a.opts.Client != nil {
			a.opts.Client.SetRateLimit(nextCfg.Download.SpeedLimitBytesPerSec())
		}
		if a.dlScheduler != nil {
			a.dlScheduler.SetLimit(nextCfg.Download.Jobs)
		}
		if a.hlsCache != nil {
			a.hlsCache.SetMaxBytes(int64(nextCfg.Cache.HLSMaxGB) << 30)
		}
		a.cfgMu.Unlock()

		rollbacks = append(rollbacks, func() {
			a.cfgMu.Lock()
			defer a.cfgMu.Unlock()
			*a.opts.Config = prevCfg
			if a.opts.Client != nil {
				_ = a.opts.Client.SetProxy(prevProxy)
				a.opts.Client.SetRateLimit(prevCfg.Download.SpeedLimitBytesPerSec())
			}
			if a.dlScheduler != nil {
				a.dlScheduler.SetLimit(prevCfg.Download.Jobs)
			}
			if a.opts.Tasks != nil {
				a.opts.Tasks.SetMinFreeGB(prevCfg.Download.MinFreeGB)
			}
			if a.hlsCache != nil {
				a.hlsCache.SetMaxBytes(int64(prevCfg.Cache.HLSMaxGB) << 30)
			}
			restoreOptionalFile(a.opts.ConfigPath, prevCfgBytes, prevCfgExists, 0o600)
		})
		resp.Config = true
	}

	// 2. 恢复站点包。
	if hasSites && a.opts.Sites != nil {
		rollbacks = append(rollbacks, func() {
			rollbackSitesDir(a.opts.Sites, prevSitesFiles, prevSitesDirExisted)
		})
		if err := a.opts.Sites.ReplaceAll(parsedSites); err != nil {
			rollbackAll()
			return RestoreBackupResp{}, apperr.Wrap(apperr.CodeIO, "恢复站点包失败", err)
		}
		resp.Sites = len(parsedSites)
	}

	// 3. 恢复收藏、快捷收藏、搜索历史。
	if hasFavs {
		a.favoritesMu.Lock()
		err := a.saveFavorites(parsedFavs)
		a.favoritesMu.Unlock()
		if err != nil {
			rollbackAll()
			return RestoreBackupResp{}, err
		}
		rollbacks = append(rollbacks, func() {
			a.favoritesMu.Lock()
			defer a.favoritesMu.Unlock()
			a.favorites = prevFavs
			restoreOptionalFile(a.favoritesPath(), prevFavBytes, prevFavExists, 0o600)
		})
		resp.Favorites = len(parsedFavs)
	}
	if hasBms {
		a.bookmarksMu.Lock()
		err := a.saveBookmarks(parsedBms)
		a.bookmarksMu.Unlock()
		if err != nil {
			rollbackAll()
			return RestoreBackupResp{}, err
		}
		rollbacks = append(rollbacks, func() {
			a.bookmarksMu.Lock()
			defer a.bookmarksMu.Unlock()
			a.bookmarks = prevBms
			restoreOptionalFile(a.bookmarksPath(), prevBmBytes, prevBmExists, 0o600)
		})
		resp.Bookmarks = len(parsedBms)
	}
	if hasHist {
		a.historyMu.Lock()
		err := a.saveSearchHistory(parsedHist)
		a.historyMu.Unlock()
		if err != nil {
			rollbackAll()
			return RestoreBackupResp{}, err
		}
		rollbacks = append(rollbacks, func() {
			a.historyMu.Lock()
			defer a.historyMu.Unlock()
			a.history = prevHist
			restoreOptionalFile(a.searchHistoryPath(), prevHistBytes, prevHistExists, 0o600)
		})
		resp.History = len(parsedHist)
	}

	// 4. 恢复任务列表（不自动恢复暂停任务，等待用户手动启动）。
	if hasTasks && a.opts.Tasks != nil {
		if err := a.opts.Tasks.ReplaceAll(parsedTasks); err != nil {
			code := apperr.CodeIO
			if a.opts.Tasks.HasRunning() || strings.Contains(err.Error(), "运行") || strings.Contains(err.Error(), "停止") {
				code = apperr.CodeConflict
			}
			if !a.opts.Tasks.HasRunning() {
				_ = a.opts.Tasks.ReplaceAll(prevTasks)
				restoreOptionalFile(tasksPath, prevTasksBytes, prevTasksExists, 0o600)
			}
			rollbackAll()
			return RestoreBackupResp{}, apperr.Wrap(code, "恢复任务失败", err)
		}
		resp.Tasks = len(parsedTasks)
	}

	a.pages.Clear()
	a.clearAllLiveSessions()
	if parsedCfg != nil && a.hlsCache != nil {
		hlsMaxBytes := int64(nextCfg.Cache.HLSMaxGB) << 30
		hlsDir := filepath.Join(nextCfg.CacheDir(a.StateDir()), "hls")
		hlsTTL := time.Duration(nextCfg.Cache.HLSTTLDays) * 24 * time.Hour
		if hlsMaxBytes <= 0 {
			_ = a.hlsCache.Clear(hlsDir)
		} else {
			a.runBackground(func() {
				a.hlsCache.Prune(hlsDir, hlsTTL)
			})
		}
	}
	if a.snapshots != nil {
		a.snapshots.mu.Lock()
		a.snapshots.items = make(map[string]*resolveSnapshot, 32)
		a.snapshots.mu.Unlock()
	}
	resp.Bootstrap = a.Bootstrap(ctx)
	return resp, nil
}

var validBackupPartsKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func nextBackupFilename(dir string, now time.Time) (string, string, error) {
	stamp := now.Format("20060102-150405")
	for range 16 {
		var suffix [2]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", "", err
		}
		name := fmt.Sprintf("papaya-down-backup-%s-%s.zip", stamp, hex.EncodeToString(suffix[:]))
		target := filepath.Join(dir, name)
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			return name, target, nil
		}
	}
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", "", err
	}
	name := fmt.Sprintf("papaya-down-backup-%s-%s.zip", stamp, hex.EncodeToString(suffix[:]))
	return name, filepath.Join(dir, name), nil
}

func parseBackupManifest(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil || raw == nil {
		return apperr.New(apperr.CodeInvalidInput, "备份清单 backup.json 无效")
	}
	verRaw, ok := raw["version"]
	if !ok {
		return apperr.New(apperr.CodeInvalidInput, "备份清单 backup.json 缺少 version 字段")
	}
	var ver *int
	if err := json.Unmarshal(verRaw, &ver); err != nil || ver == nil {
		return apperr.New(apperr.CodeInvalidInput, "备份清单 backup.json version 无效")
	}
	if *ver != backupFormatVersion {
		return apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("不支持的备份版本: %d", *ver))
	}
	return nil
}

func parseStrictJSONArray[T any](b []byte, name string) ([]T, error) {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("备份中的 %s 必须是有效 JSON 数组", name))
	}
	var list []T
	if err := json.Unmarshal(trimmed, &list); err != nil || list == nil {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, fmt.Sprintf("备份中的 %s 无效", name), err)
	}
	return list, nil
}

func parseStrictBackupTasksJSON(b []byte) ([]task.Task, map[string][2]int64, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil || top == nil {
		return nil, nil, apperr.New(apperr.CodeInvalidInput, "备份中的 tasks.json 无效")
	}
	if verRaw, ok := top["version"]; ok {
		var ver *int
		if err := json.Unmarshal(verRaw, &ver); err != nil || ver == nil || *ver != 1 {
			return nil, nil, apperr.New(apperr.CodeInvalidInput, "备份中的 tasks.json version 不支持")
		}
	}
	rawTasks, ok := top["tasks"]
	if !ok {
		return nil, nil, apperr.New(apperr.CodeInvalidInput, "备份中的 tasks.json 缺少 tasks 字段")
	}
	trimmedTasks := bytes.TrimSpace(rawTasks)
	if len(trimmedTasks) == 0 || trimmedTasks[0] != '[' {
		return nil, nil, apperr.New(apperr.CodeInvalidInput, "备份中的 tasks.json tasks 必须是非空数组")
	}
	var rawList []json.RawMessage
	if err := json.Unmarshal(trimmedTasks, &rawList); err != nil || rawList == nil {
		return nil, nil, apperr.Wrap(apperr.CodeInvalidInput, "备份中的 tasks.json tasks 数组无效", err)
	}
	seen := make(map[string]struct{}, len(rawList))
	origSizes := make(map[string][2]int64, len(rawList))
	for i, item := range rawList {
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, nil, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("备份中的 tasks.json 第 %d 项必须是对象", i+1))
		}
		var tk task.Task
		if err := json.Unmarshal(trimmed, &tk); err != nil {
			return nil, nil, apperr.Wrap(apperr.CodeInvalidInput, fmt.Sprintf("备份中的 tasks.json 第 %d 项无效", i+1), err)
		}
		id := strings.TrimSpace(tk.ID)
		if id == "" {
			return nil, nil, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("备份中的 tasks.json 第 %d 项缺少任务 ID", i+1))
		}
		if _, dup := seen[id]; dup {
			return nil, nil, apperr.New(apperr.CodeInvalidInput, "备份中的 tasks.json 包含重复任务 ID: "+id)
		}
		seen[id] = struct{}{}
		origSizes[tk.ID] = [2]int64{tk.Size, tk.Bytes}
	}
	tasks, _, err := task.ParseTasksJSON(b)
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.CodeInvalidInput, "备份中的 tasks.json 无效", err)
	}
	if len(tasks) != len(rawList) {
		return nil, nil, apperr.New(apperr.CodeInvalidInput, "备份中的 tasks.json 包含无效或重复任务项")
	}
	return tasks, origSizes, nil
}

func sanitizeImportedTask(tk *task.Task, effectiveOutDir string) {
	cleanOutDir := filepath.Clean(effectiveOutDir)
	tk.OutDir = cleanOutDir
	tk.Out = sanitizePathInside(cleanOutDir, tk.Out, false)
	tk.TargetOut = sanitizePathInside(cleanOutDir, tk.TargetOut, false)
	tk.Folder = sanitizePathInside(cleanOutDir, tk.Folder, true)
	tk.MetaFiles = sanitizeTaskMetaFiles(cleanOutDir, tk.Folder, tk.MetaFiles)
	tk.RefMetaFiles = sanitizeTaskMetaFiles(cleanOutDir, tk.Folder, tk.RefMetaFiles)
	if tk.PartsKey != "" && !validBackupPartsKey.MatchString(tk.PartsKey) {
		tk.PartsKey = ""
	}
}

func sanitizePathInside(baseDir, raw string, allowEqual bool) string {
	raw = strings.TrimSpace(raw)
	baseDir = strings.TrimSpace(baseDir)
	if raw == "" || baseDir == "" {
		return ""
	}
	cleanBase := filepath.Clean(baseDir)
	cleanTarget := filepath.Clean(raw)
	if !filepath.IsAbs(cleanBase) || !filepath.IsAbs(cleanTarget) {
		return ""
	}
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil {
		return ""
	}
	if rel == "." {
		if !allowEqual {
			return ""
		}
		if info, err := os.Lstat(cleanTarget); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return ""
		}
		return cleanTarget
	}
	if strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		return ""
	}
	cur := cleanBase
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return ""
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ""
		}
	}
	return cleanTarget
}

func sanitizeTaskMetaFiles(effectiveOutDir, sanitizedFolder string, files []string) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for _, raw := range files {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if filepath.IsAbs(entry) {
			if safe := sanitizePathInside(effectiveOutDir, entry, false); safe != "" {
				out = append(out, safe)
			}
			continue
		}
		if sanitizedFolder == "" {
			continue
		}
		cleanRel := filepath.Clean(entry)
		if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || !filepath.IsLocal(cleanRel) {
			continue
		}
		joined := filepath.Join(sanitizedFolder, cleanRel)
		if sanitizePathInside(effectiveOutDir, joined, false) == "" {
			continue
		}
		if sanitizePathInside(sanitizedFolder, joined, false) == "" {
			continue
		}
		out = append(out, cleanRel)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func readOptionalFile(p string) ([]byte, bool, error) {
	if p == "" {
		return nil, false, nil
	}
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

func writeFileAtomic(p string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".restore-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func restoreOptionalFile(p string, data []byte, existed bool, perm os.FileMode) {
	if p == "" {
		return
	}
	if !existed {
		_ = os.Remove(p)
		return
	}
	_ = writeFileAtomic(p, data, perm)
}

func snapshotSitesDir(dir string) (map[string][]byte, bool, error) {
	files := map[string][]byte{}
	if dir == "" {
		return files, false, nil
	}
	st, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return files, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !st.IsDir() {
		return files, true, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, false, err
		}
		files[e.Name()] = b
	}
	return files, true, nil
}

func rollbackSitesDir(store *profile.Store, prevFiles map[string][]byte, prevDirExisted bool) {
	if store == nil {
		return
	}
	dir := store.Dir()
	if !prevDirExisted {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if ext == ".yaml" || ext == ".yml" {
					_ = os.Remove(filepath.Join(dir, e.Name()))
				}
			}
		}
		_ = os.Remove(dir)
		_ = store.Reload()
		return
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			if _, keep := prevFiles[e.Name()]; !keep {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	for name, body := range prevFiles {
		_ = writeFileAtomic(filepath.Join(dir, name), body, 0o644)
	}
	_ = store.Reload()
}
