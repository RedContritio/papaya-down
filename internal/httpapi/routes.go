package httpapi

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/app"
	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/task"
)

const maxMultipartBytes = 8<<20 + 64<<10

// ---------------- health / bootstrap / settings ----------------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.Health())
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if s.opts.Token == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if !tokenEqual(strings.TrimSpace(req.Token), s.opts.Token) {
		writeErrorStatus(w, http.StatusUnauthorized, apperr.New(apperr.CodeAuth, "访问口令不正确"))
		return
	}
	s.setSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func serveHostFile(w http.ResponseWriter, r *http.Request, dir, name string) {
	if dir == "" || name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	st, err := root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	f, err := root.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

func (s *Server) handleHostScript(w http.ResponseWriter, r *http.Request) {
	if s.opts.HostScript == "" {
		http.NotFound(w, r)
		return
	}
	serveHostFile(w, r, filepath.Dir(s.opts.HostScript), filepath.Base(s.opts.HostScript))
}

func (s *Server) handleHostAsset(w http.ResponseWriter, r *http.Request) {
	if s.opts.HostScript == "" {
		http.NotFound(w, r)
		return
	}
	name := r.PathValue("name")
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".js" && ext != ".mjs" {
		http.NotFound(w, r)
		return
	}
	serveHostFile(w, r, filepath.Dir(s.opts.HostScript), name)
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	view := s.app.Bootstrap(r.Context())
	view.Channel = channelFromContext(r.Context())
	view.HostScript = s.opts.HostScript != ""
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	view := s.app.Bootstrap(r.Context())
	view.Channel = channelFromContext(r.Context())
	view.HostScript = s.opts.HostScript != ""
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var patch app.SettingsPatch
	if err := decodeJSON(r, &patch); err != nil {
		writeError(w, err)
		return
	}
	view, err := s.app.UpdateSettings(r.Context(), patch)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleExportBackup(w http.ResponseWriter, r *http.Request) {
	blob, err := s.app.ExportBackup()
	if err != nil {
		writeError(w, err)
		return
	}
	name := "papaya-down-backup-" + time.Now().Format("20060102-150405") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(blob)
}

func (s *Server) handleSaveBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir string `json:"dir"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	res, err := s.app.SaveBackupToDir(req.Dir)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	ctype := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ctype, "multipart/form-data") {
		const maxBackupUploadBytes = 16<<20 + 64<<10
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupUploadBytes)
		if err := r.ParseMultipartForm(maxBackupUploadBytes); err != nil {
			writeError(w, apperr.Wrap(apperr.CodeInvalidInput, "解析备份文件失败", err))
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			writeError(w, apperr.Wrap(apperr.CodeInvalidInput, "缺少上传字段 file", err))
			return
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
		if err != nil {
			writeError(w, apperr.Wrap(apperr.CodeIO, "读取备份文件失败", err))
			return
		}
		if len(data) > 16<<20 {
			writeError(w, apperr.New(apperr.CodeInvalidInput, "备份文件不能超过 16 MiB"))
			return
		}
		res, err := s.app.RestoreBackupBytes(r.Context(), data)
		if err != nil {
			writeError(w, err)
			return
		}
		res.Bootstrap.Channel = channelFromContext(r.Context())
		res.Bootstrap.HostScript = s.opts.HostScript != ""
		writeJSON(w, http.StatusOK, res)
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.RestoreBackupPath(r.Context(), req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	res.Bootstrap.Channel = channelFromContext(r.Context())
	res.Bootstrap.HostScript = s.opts.HostScript != ""
	writeJSON(w, http.StatusOK, res)
}

// ---------------- sites ----------------

func (s *Server) handleSitesList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.SitesList())
}

func (s *Server) handleSitesImport(w http.ResponseWriter, r *http.Request) {
	ctype := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ctype, "multipart/form-data") {
		s.handleSitesImportMultipart(w, r)
		return
	}
	var req struct {
		Path      string `json:"path"`
		Overwrite *bool  `json:"overwrite"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	overwrite := true
	if req.Overwrite != nil {
		overwrite = *req.Overwrite
	}
	res, err := s.app.ImportSitePath(req.Path, overwrite)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSitesImportMultipart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxMultipartBytes)
	if err := r.ParseMultipartForm(maxMultipartBytes); err != nil {
		writeError(w, apperr.Wrap(apperr.CodeInvalidInput, "解析上传文件失败", err))
		return
	}
	f, fh, err := r.FormFile("file")
	if err != nil {
		writeError(w, apperr.Wrap(apperr.CodeInvalidInput, "缺少上传字段 file", err))
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 8<<20+1))
	if err != nil {
		writeError(w, apperr.Wrap(apperr.CodeIO, "读取上传文件失败", err))
		return
	}
	overwrite := true
	if v := strings.TrimSpace(r.FormValue("overwrite")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			overwrite = b
		}
	}
	res, err := s.app.ImportSiteBytes(fh.Filename, data, overwrite)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSitesExport(w http.ResponseWriter, r *http.Request) {
	blob, err := s.app.ExportSites()
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="papaya-down-sites.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(blob)
}

func (s *Server) handleSiteUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Enabled  *bool `json:"enabled"`
		Priority *int  `json:"priority"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.UpdateSite(id, req.Enabled, req.Priority)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": res.Sites, "groups": res.Groups})
}

func (s *Server) handleSiteDelete(w http.ResponseWriter, r *http.Request) {
	res, err := s.app.DeleteSite(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": res.Sites, "groups": res.Groups})
}

// ---------------- search / resolve ----------------

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req app.SearchReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.Search(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var req app.ResolveReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.Resolve(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleProbeStream(w http.ResponseWriter, r *http.Request) {
	var req app.ProbeStreamReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.ProbeStream(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------------- tasks ----------------

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.app.TasksList())
}

func (s *Server) handleCreateTasks(w http.ResponseWriter, r *http.Request) {
	var req app.CreateTasksReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.CreateTasks(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	if err := s.app.CancelTask(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRetryTask(w http.ResponseWriter, r *http.Request) {
	if err := s.app.RetryTask(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePrioritizeTask(w http.ResponseWriter, r *http.Request) {
	if err := s.app.PrioritizeTask(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	deleteFiles := r.URL.Query().Get("delete_files")
	if err := s.app.DeleteTask(r.PathValue("id"), deleteFiles == "1" || strings.EqualFold(deleteFiles, "true")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTaskStream(w http.ResponseWriter, r *http.Request) {
	path, status, err := s.app.TaskStreamPath(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	if status != task.StatusDone {
		writeError(w, apperr.New(app.CodeForbidden, "任务尚未完成"))
		return
	}
	ctype, ok := videoContentType(path)
	if !ok {
		writeError(w, apperr.New(app.CodeForbidden, "不支持的视频文件类型"))
		return
	}
	serveRootFileRange(w, r, s.app.OutDirAbs(), path, ctype, nil)
}

func (s *Server) handleTaskCover(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path, err := s.app.TaskCoverPath(id)
	if err != nil {
		writeError(w, err)
		return
	}
	status, ok := s.taskStatus(id)
	if !ok {
		writeError(w, apperr.New(apperr.CodeNotFound, "任务不存在"))
		return
	}
	if status != task.StatusDone {
		writeError(w, apperr.New(app.CodeForbidden, "任务尚未完成"))
		return
	}
	ctype, ok := imageContentType(path)
	if !ok {
		writeError(w, apperr.New(app.CodeForbidden, "不支持的图片文件类型"))
		return
	}
	serveRootFileRange(w, r, s.app.OutDirAbs(), path, ctype, map[string]string{
		"Cache-Control": "private, max-age=3600",
	})
}

func (s *Server) handleTaskLivePlaylist(w http.ResponseWriter, r *http.Request) {
	body, err := s.app.TaskLivePlaylist(r.Context(), r.PathValue("id"))
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (s *Server) handleTaskLiveInit(w http.ResponseWriter, r *http.Request) {
	stream, err := s.app.OpenTaskLiveInit(r.Context(), r.PathValue("id"))
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	serveHLSStream(w, stream)
}

func (s *Server) handleTaskLiveSegment(w http.ResponseWriter, r *http.Request) {
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 {
		writeError(w, apperr.New(apperr.CodeInvalidInput, "无效的分片索引"))
		return
	}
	stream, err := s.app.OpenTaskLiveSegment(r.Context(), r.PathValue("id"), index)
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	serveHLSStream(w, stream)
}

func (s *Server) handleHLSPlaylist(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	body, err := s.app.ProxyHLSPlaylist(r.Context(), query.Get("url"), query.Get("referer"))
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (s *Server) handleHLSSegment(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	stream, err := s.app.OpenHLSSegment(r.Context(), query.Get("url"), query.Get("referer"), r.Header.Get("Range"))
	if errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	serveHLSStream(w, stream)
}

func serveHLSStream(w http.ResponseWriter, stream *app.HLSStream) {
	defer stream.Close()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(60 * time.Second))
	w.Header().Set("Content-Type", stream.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	status := http.StatusOK
	if stream.Upstream != nil {
		status = stream.Upstream.StatusCode
		for _, key := range []string{"Content-Range", "Accept-Ranges", "Content-Length"} {
			if value := stream.Upstream.Header.Get(key); value != "" {
				w.Header().Set(key, value)
			}
		}
	} else if stream.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(stream.ContentLength, 10))
	}
	w.WriteHeader(status)
	_, _ = io.Copy(w, stream.Reader)
}

// ---------------- cover / preview / hwtest / selftest ----------------

func (s *Server) handleCover(w http.ResponseWriter, r *http.Request) {
	body, ctype, err := s.app.FetchCover(r.Context(), r.URL.Query().Get("url"), r.URL.Query().Get("page"))
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	preview, err := s.app.OpenPreview(r.Context(), query.Get("url"), query.Get("slug"), query.Get("page"), r.Header.Get("Range"), r.Header.Get("If-Range"))
	if err != nil {
		writeError(w, err)
		return
	}
	defer preview.Close()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	if preview.Status == http.StatusRequestedRangeNotSatisfiable {
		if preview.ContentRange != "" {
			w.Header().Set("Content-Range", preview.ContentRange)
		}
		w.WriteHeader(preview.Status)
		return
	}
	w.Header().Set("Content-Type", preview.ContentType)
	if preview.File != nil {
		http.ServeContent(w, r, filepath.Base(preview.File.Name()), preview.ModTime, preview.File)
		return
	}
	for _, key := range []string{"Content-Range", "Content-Length", "Accept-Ranges"} {
		if value := preview.Upstream.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
	w.WriteHeader(preview.Upstream.StatusCode)
	if r.Method != http.MethodHead {
		preview.Stream(r.Context(), w)
	}
}

func (s *Server) handleHwTest(w http.ResponseWriter, r *http.Request) {
	res, err := s.app.HwTest(r.Context(), r.URL.Query().Get("force") == "1")
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSelftest(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.app.SelftestStatus())
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	_ = decodeJSON(r, &req)
	if req.Action != "run" {
		writeError(w, apperr.New(apperr.CodeInvalidInput, "action 只支持 run"))
		return
	}
	writeJSON(w, http.StatusOK, s.app.TriggerSelftest())
}

// ---------------- diag / path ----------------

func (s *Server) handleGetDiag(w http.ResponseWriter, r *http.Request) {
	n := 200
	if v := r.URL.Query().Get("n"); v != "" {
		if x, err := strconv.Atoi(v); err == nil {
			n = x
		}
	}
	res, err := s.app.GetDiag(n)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetCache(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.app.CacheStats())
}

func (s *Server) handleClearCache(w http.ResponseWriter, _ *http.Request) {
	stats, err := s.app.ClearCache()
	if err != nil {
		writeError(w, apperr.Wrap(apperr.CodeIO, "清理缓存失败", err))
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handlePostDiag(w http.ResponseWriter, r *http.Request) {
	var rec map[string]any
	if err := decodeJSON(r, &rec); err != nil {
		writeError(w, err)
		return
	}
	if rec == nil {
		writeError(w, apperr.New(apperr.CodeInvalidInput, "需要诊断记录对象"))
		return
	}
	skipped, err := s.app.AppendDiag(rec)
	if err != nil {
		writeError(w, err)
		return
	}
	if skipped {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "skipped": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type pathReq struct {
	Path string `json:"path"`
}

func (s *Server) handlePathCheck(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.app.CheckPath(req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePathList(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	_ = decodeJSON(r, &req)
	res, err := s.app.ListDir(req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePathMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	target, err := s.app.CreateDir(req.Parent, req.Name)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": target, "name": filepath.Base(target)})
}

func (s *Server) handlePathReveal(w http.ResponseWriter, r *http.Request) {
	var req pathReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	target, err := s.app.RevealPath(req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": target})
}

func (s *Server) taskStatus(id string) (task.Status, bool) {
	for _, tk := range s.app.TasksList().Tasks {
		if tk.ID == id {
			return tk.Status, true
		}
	}
	return "", false
}

func videoContentType(name string) (string, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".m4v":
		return "video/mp4", true
	case ".ts":
		return "video/mp2t", true
	case ".mkv":
		return "video/x-matroska", true
	case ".webm":
		return "video/webm", true
	case ".mov":
		return "video/quicktime", true
	default:
		return "", false
	}
}

func imageContentType(name string) (string, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".png":
		return "image/png", true
	case ".webp":
		return "image/webp", true
	default:
		return "", false
	}
}

func resolveRelUnderRoot(rootDir, targetPath string) (string, string, error) {
	rootAbs, err := filepath.Abs(strings.TrimSpace(rootDir))
	if err != nil {
		return "", "", apperr.Wrap(app.CodeForbidden, "文件路径无效", err)
	}
	targetAbs, err := filepath.Abs(strings.TrimSpace(targetPath))
	if err != nil {
		return "", "", apperr.Wrap(app.CodeForbidden, "文件路径无效", err)
	}
	rootClean := filepath.Clean(rootAbs)
	targetClean := filepath.Clean(targetAbs)
	if rel, ok := strictRelPath(rootClean, targetClean); ok {
		return rootClean, rel, nil
	}
	if evalRoot, err := filepath.EvalSymlinks(rootClean); err == nil {
		evalRoot = filepath.Clean(evalRoot)
		if rel, ok := strictRelPath(evalRoot, targetClean); ok {
			return evalRoot, rel, nil
		}
	}
	return "", "", apperr.New(app.CodeForbidden, "文件路径超出下载目录范围")
}

func strictRelPath(base, target string) (string, bool) {
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "" || rel == "." || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func serveRootFileRange(w http.ResponseWriter, r *http.Request, outDir, targetPath, contentType string, extraHeaders map[string]string) {
	rootDir, rel, err := resolveRelUnderRoot(outDir, targetPath)
	if err != nil {
		writeError(w, err)
		return
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, apperr.Wrap(apperr.CodeNotFound, "文件不存在", err))
			return
		}
		writeError(w, apperr.Wrap(app.CodeForbidden, "无法访问下载目录", err))
		return
	}
	defer root.Close()

	st, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, apperr.Wrap(apperr.CodeNotFound, "文件不存在", err))
			return
		}
		writeError(w, apperr.Wrap(app.CodeForbidden, "拒绝访问该文件", err))
		return
	}
	if !st.Mode().IsRegular() {
		writeError(w, apperr.New(app.CodeForbidden, "拒绝访问非常规文件"))
		return
	}
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, apperr.Wrap(apperr.CodeNotFound, "文件不存在", err))
			return
		}
		writeError(w, apperr.Wrap(app.CodeForbidden, "拒绝访问该文件", err))
		return
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
		writeError(w, apperr.New(app.CodeForbidden, "拒绝访问该文件"))
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	http.ServeContent(w, r, filepath.Base(rel), fst.ModTime(), f)
}

func (s *Server) handleListBookmarks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"bookmarks": s.app.ListBookmarks()})
}

func (s *Server) handleAddBookmark(w http.ResponseWriter, r *http.Request) {
	var req app.AddBookmarkReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	bookmark, bookmarks, err := s.app.AddBookmark(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bookmark": bookmark, "bookmarks": bookmarks})
}

func (s *Server) handleDeleteBookmark(w http.ResponseWriter, r *http.Request) {
	bookmarks, err := s.app.DeleteBookmark(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bookmarks": bookmarks})
}

func (s *Server) handleListFavorites(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"favorites": s.app.ListFavorites()})
}

func (s *Server) handleAddFavorite(w http.ResponseWriter, r *http.Request) {
	var req app.AddFavoriteReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	favorite, favorites, err := s.app.AddFavorite(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"favorite": favorite, "favorites": favorites})
}

func (s *Server) handleDeleteFavorite(w http.ResponseWriter, r *http.Request) {
	favorites, err := s.app.DeleteFavorite(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"favorites": favorites})
}

func (s *Server) handleListSearchHistory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"history": s.app.ListSearchHistory()})
}

func (s *Server) handleDeleteSearchHistory(w http.ResponseWriter, r *http.Request) {
	history, err := s.app.DeleteSearchHistory(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": history})
}

func (s *Server) handleClearSearchHistory(w http.ResponseWriter, r *http.Request) {
	history, err := s.app.ClearSearchHistory()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": history})
}

func (s *Server) handleTestProxy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Proxy string `json:"proxy"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.app.TestProxy(r.Context(), req.Proxy))
}

func (s *Server) handleRetryFailedTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"count": s.app.RetryFailedTasks()})
}

func (s *Server) handlePauseAllTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"count": s.app.PauseAllTasks()})
}

func (s *Server) handleResumeAllTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"count": s.app.ResumeAllTasks()})
}

func (s *Server) handleRecordTaskPlay(w http.ResponseWriter, r *http.Request) {
	if err := s.app.RecordTaskPlay(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleClearDoneTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"count": s.app.ClearDoneTasks()})
}

func (s *Server) handleRebuildTasks(w http.ResponseWriter, _ *http.Request) {
	res, err := s.app.RebuildCompletedTasks()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBatchTaskAction(w http.ResponseWriter, r *http.Request) {
	var req app.BatchTaskActionReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	resp, err := s.app.BatchTaskAction(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleQuickAdd(w http.ResponseWriter, r *http.Request) {
	var req app.QuickAddReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	resp, err := s.app.QuickAdd(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
