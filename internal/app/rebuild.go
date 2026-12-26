package app

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

const (
	maxRebuildEntries   = 10000
	maxRebuildMetaBytes = 2 << 20
)

var allowedRebuildVideoExts = []string{".mp4", ".ts", ".mkv", ".webm", ".mov", ".m4v"}

// RebuildTasksResp 是扫描下载目录重建已完成任务的统计结果。
type RebuildTasksResp struct {
	Scanned int `json:"scanned"`
	Added   int `json:"added"`
	Skipped int `json:"skipped"`
	Errors  int `json:"errors,omitempty"`
}

type sidecarMetaFile struct {
	Code         string   `json:"code"`
	Title        string   `json:"title"`
	Cast         []string `json:"cast"`
	Genres       []string `json:"genres"`
	ReleaseDate  string   `json:"release_date"`
	Studio       string   `json:"studio"`
	Director     string   `json:"director"`
	URL          string   `json:"url"`
	Slug         string   `json:"slug"`
	StreamID     string   `json:"stream_id"`
	StreamKey    string   `json:"stream_key"`
	Video        string   `json:"video"`
	Quality      string   `json:"quality"`
	SizeBytes    int64    `json:"size_bytes"`
	DownloadedAt string   `json:"downloaded_at"`
	Provider     string   `json:"provider"`
	Source       string   `json:"source"`
	Site         string   `json:"site"`
	Cover        string   `json:"cover"`
	Poster       string   `json:"poster"`
	Fanart       string   `json:"fanart"`
	Thumb        string   `json:"thumb"`
}

// RebuildCompletedTasks 扫描当前下载目录中的 metadata.json 与成品视频，重建缺失的已完成任务记录。
func (a *App) RebuildCompletedTasks() (RebuildTasksResp, error) {
	if a.opts.Tasks == nil {
		return RebuildTasksResp{}, apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	cfg := a.configSnapshot()
	root := cfg.OutDirAbs()
	if root == "" {
		return RebuildTasksResp{}, apperr.New(apperr.CodeInvalidInput, "未配置下载目录")
	}
	rootClean := filepath.Clean(root)
	st, err := os.Stat(rootClean)
	if err != nil {
		return RebuildTasksResp{}, apperr.Wrap(apperr.CodeNotFound, "下载目录不存在", err)
	}
	if !st.IsDir() {
		return RebuildTasksResp{}, apperr.New(apperr.CodeInvalidInput, "下载路径不是目录")
	}

	rootFS, err := os.OpenRoot(rootClean)
	if err != nil {
		return RebuildTasksResp{}, apperr.Wrap(apperr.CodeIO, "打开下载目录失败", err)
	}
	defer rootFS.Close()

	var (
		resp         RebuildTasksResp
		metaFiles    []string
		seenSymlinks = make(map[string]struct{})
		entries      int
	)
	_ = fs.WalkDir(rootFS.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			resp.Errors++
			return nil
		}
		if rel != "." {
			entries++
			if entries > maxRebuildEntries {
				resp.Errors++
				return fs.SkipAll
			}
		}
		if d.Type()&os.ModeSymlink != 0 {
			seenSymlinks[rel] = struct{}{}
			resp.Errors++
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if rel != "." {
				name := d.Name()
				if strings.HasPrefix(name, ".") || strings.EqualFold(name, "parts") {
					return fs.SkipDir
				}
				if strings.Count(rel, "/") >= 4 {
					return fs.SkipDir
				}
			}
			return nil
		}
		lower := strings.ToLower(d.Name())
		if lower == "metadata.json" || (strings.HasSuffix(lower, ".metadata.json") && !strings.HasPrefix(lower, ".")) {
			metaFiles = append(metaFiles, rel)
		}
		return nil
	})
	sort.Strings(metaFiles)

	for _, metaRel := range metaFiles {
		resp.Scanned++
		raw, err := readBoundedRegularFile(rootFS, metaRel, maxRebuildMetaBytes)
		if err != nil {
			resp.Errors++
			resp.Skipped++
			continue
		}
		var meta sidecarMetaFile
		if err := json.Unmarshal(raw, &meta); err != nil {
			resp.Errors++
			resp.Skipped++
			continue
		}
		folderRel := path.Dir(metaRel)
		metaBase := path.Base(metaRel)
		videoRel, videoInfo, ok, hadErr := resolveRebuiltVideo(rootFS, folderRel, metaBase, meta.Video, seenSymlinks)
		if !ok {
			if hadErr {
				resp.Errors++
			}
			resp.Skipped++
			continue
		}

		folder := rootClean
		if folderRel != "" && folderRel != "." {
			folder = filepath.Join(rootClean, filepath.FromSlash(folderRel))
		}
		cleanVideo := filepath.Clean(filepath.Join(rootClean, filepath.FromSlash(videoRel)))

		provider := strings.TrimSpace(meta.Provider)
		if provider == "" {
			provider = strings.TrimSpace(meta.Source)
		}
		slug := strings.TrimSpace(meta.Slug)
		if slug == "" {
			slug = strings.TrimSpace(meta.Code)
		}
		if slug == "" {
			slug = strings.TrimSuffix(filepath.Base(cleanVideo), filepath.Ext(cleanVideo))
		}
		title := strings.TrimSpace(meta.Title)
		if title == "" {
			title = slug
		}

		finishedAt := videoInfo.ModTime()
		if meta.DownloadedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, meta.DownloadedAt); err == nil {
				finishedAt = parsed
			}
		}
		fin := finishedAt

		var cover string
		if strings.HasPrefix(meta.Cover, "http://") || strings.HasPrefix(meta.Cover, "https://") {
			cover = meta.Cover
		}

		checkRef := func(name string) bool {
			if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || filepath.Base(name) != name {
				return false
			}
			refRel := name
			if folderRel != "" && folderRel != "." {
				refRel = folderRel + "/" + name
			}
			st, err := rootFS.Lstat(filepath.FromSlash(refRel))
			return err == nil && st.Mode()&os.ModeSymlink == 0 && st.Mode().IsRegular()
		}

		var refFiles []string
		for _, candidate := range []string{metaBase, meta.Poster, meta.Cover, meta.Fanart, meta.Thumb, "poster.jpg", "fanart.jpg", "thumb.jpg"} {
			trimmed := strings.TrimSpace(candidate)
			if trimmed == "" || strings.Contains(trimmed, "://") {
				continue
			}
			name := filepath.Base(trimmed)
			if checkRef(name) && !containsString(refFiles, name) {
				refFiles = append(refFiles, name)
			}
		}
		stem := strings.TrimSuffix(filepath.Base(cleanVideo), filepath.Ext(cleanVideo))
		if nfo := stem + ".nfo"; stem != "" {
			if checkRef(nfo) && !containsString(refFiles, nfo) {
				refFiles = append(refFiles, nfo)
			}
		}

		code := strings.TrimSpace(meta.Code)
		if site, ok := a.catalog().Site(provider); ok {
			if !site.ShouldExtractCode() {
				code = ""
			} else if code == "" {
				if c, _ := urltool.SplitCode(slug); c != "" && urltool.LooksLikeCode(c) {
					code = c
				}
			}
		}

		streamKey := strings.TrimSpace(meta.StreamKey)
		if streamKey == "" {
			streamKey = strings.TrimSpace(meta.StreamID)
		}

		mediaSnap, _ := json.Marshal(resolve.Media{
			Code:        code,
			Title:       title,
			URL:         strings.TrimSpace(meta.URL),
			Slug:        slug,
			Provider:    provider,
			Site:        strings.TrimSpace(meta.Site),
			Kind:        "single",
			AssetID:     strings.TrimSpace(meta.StreamID),
			Cast:        meta.Cast,
			Genres:      meta.Genres,
			Studio:      strings.TrimSpace(meta.Studio),
			Director:    strings.TrimSpace(meta.Director),
			ReleaseDate: strings.TrimSpace(meta.ReleaseDate),
			Cover:       cover,
		})

		tk := &task.Task{
			ID:           task.NewID(),
			URL:          strings.TrimSpace(meta.URL),
			Title:        title,
			Code:         code,
			Slug:         slug,
			Provider:     provider,
			Kind:         "single",
			Cover:        cover,
			Quality:      strings.TrimSpace(meta.Quality),
			StreamKey:    streamKey,
			OutDir:       rootClean,
			Folder:       folder,
			Out:          cleanVideo,
			Size:         videoInfo.Size(),
			Bytes:        videoInfo.Size(),
			Status:       task.StatusDone,
			Phase:        "done",
			Message:      "完成",
			Created:      finishedAt,
			Finished:     &fin,
			RefMetaFiles: refFiles,
			Media:        mediaSnap,
		}
		added, _, _ := a.opts.Tasks.AddUnique(tk, func(existing task.Task) (string, bool) {
			if strings.TrimSpace(existing.Out) == "" {
				return "", false
			}
			if filepath.Clean(existing.Out) == cleanVideo {
				return "duplicate output", true
			}
			return "", false
		})
		if added == nil {
			resp.Skipped++
			continue
		}
		resp.Added++
	}

	if resp.Added > 0 {
		if err := a.opts.Tasks.SaveNow(); err != nil {
			return resp, apperr.Wrap(apperr.CodeIO, "保存重建的任务列表失败", err)
		}
	}
	return resp, nil
}

// TaskCoverInfo 返回任务所属下载目录、本地海报路径与状态（供 /api/v1/tasks/{id}/cover 读取）。
func (a *App) TaskCoverInfo(id string) (outDir, path string, status task.Status, err error) {
	if a.opts.Tasks == nil {
		return "", "", "", apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	tk, ok := a.opts.Tasks.Get(id)
	if !ok {
		return "", "", "", apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	outDir = strings.TrimSpace(tk.OutDir)
	if outDir == "" {
		outDir = a.OutDirAbs()
	}
	folder := strings.TrimSpace(tk.Folder)
	if folder == "" && tk.Out != "" {
		folder = filepath.Dir(tk.Out)
	}
	if folder == "" {
		return outDir, "", tk.Status, apperr.New(apperr.CodeNotFound, "封面不存在")
	}
	folderRoot, err := os.OpenRoot(folder)
	if err != nil {
		return outDir, "", tk.Status, apperr.New(apperr.CodeNotFound, "封面不存在")
	}
	defer folderRoot.Close()
	for _, name := range []string{"poster.jpg", "thumb.jpg", "fanart.jpg"} {
		if st, err := folderRoot.Lstat(name); err == nil && st.Mode()&os.ModeSymlink == 0 && st.Mode().IsRegular() && st.Size() > 0 {
			return outDir, filepath.Join(folder, name), tk.Status, nil
		}
	}
	return outDir, "", tk.Status, apperr.New(apperr.CodeNotFound, "封面不存在")
}

// TaskCoverPath 返回已完成任务目录内的本地海报路径（供 /api/v1/tasks/{id}/cover 读取）。
func (a *App) TaskCoverPath(id string) (string, error) {
	_, path, _, err := a.TaskCoverInfo(id)
	return path, err
}

func readBoundedRegularFile(rootFS *os.Root, relSlash string, maxBytes int64) ([]byte, error) {
	relOS := filepath.FromSlash(relSlash)
	st, err := rootFS.Lstat(relOS)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	if st.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	f, err := rootFS.Open(relOS)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return raw, nil
}

func isAllowedRebuildVideoExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, allowed := range allowedRebuildVideoExts {
		if ext == allowed {
			return true
		}
	}
	return false
}

type rebuildCandidateStatus int

const (
	rebuildCandidateOK rebuildCandidateStatus = iota
	rebuildCandidateMissing
	rebuildCandidateRejected
)

func resolveRebuiltVideo(rootFS *os.Root, folderRel, metaFileName, declaredVideo string, seenSymlinks map[string]struct{}) (string, os.FileInfo, bool, bool) {
	checkCandidate := func(name string) (string, os.FileInfo, rebuildCandidateStatus, bool) {
		name = strings.TrimSpace(name)
		if name == "" {
			return "", nil, rebuildCandidateMissing, false
		}
		if filepath.IsAbs(name) || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || filepath.Clean(name) != name || filepath.Base(name) != name {
			return "", nil, rebuildCandidateRejected, false
		}
		if !isAllowedRebuildVideoExt(name) {
			return "", nil, rebuildCandidateRejected, false
		}
		relSlash := name
		if folderRel != "" && folderRel != "." {
			relSlash = folderRel + "/" + name
		}
		st, err := rootFS.Lstat(filepath.FromSlash(relSlash))
		if err != nil {
			if os.IsNotExist(err) {
				return "", nil, rebuildCandidateMissing, false
			}
			return "", nil, rebuildCandidateRejected, false
		}
		if st.Mode()&os.ModeSymlink != 0 {
			_, counted := seenSymlinks[relSlash]
			return "", nil, rebuildCandidateRejected, counted
		}
		if !st.Mode().IsRegular() || st.Size() <= 0 {
			return "", nil, rebuildCandidateRejected, false
		}
		return relSlash, st, rebuildCandidateOK, false
	}

	if strings.TrimSpace(declaredVideo) != "" {
		rel, st, status, counted := checkCandidate(declaredVideo)
		switch status {
		case rebuildCandidateOK:
			return rel, st, true, false
		case rebuildCandidateRejected:
			return "", nil, false, !counted
		}
	}

	if strings.HasSuffix(strings.ToLower(metaFileName), ".metadata.json") {
		stem := metaFileName[:len(metaFileName)-len(".metadata.json")]
		for _, ext := range allowedRebuildVideoExts {
			if rel, st, status, _ := checkCandidate(stem + ext); status == rebuildCandidateOK {
				return rel, st, true, false
			}
		}
	}

	dirRel := folderRel
	if dirRel == "" {
		dirRel = "."
	}
	entries, err := fs.ReadDir(rootFS.FS(), dirRel)
	if err != nil {
		return "", nil, false, true
	}
	var videos []string
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if isAllowedRebuildVideoExt(e.Name()) {
			videos = append(videos, e.Name())
		}
	}
	if len(videos) == 1 {
		rel, st, status, counted := checkCandidate(videos[0])
		if status == rebuildCandidateOK {
			return rel, st, true, false
		}
		if status == rebuildCandidateRejected {
			return "", nil, false, !counted
		}
	}
	return "", nil, false, false
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
