package app

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/ffmpeg"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

// TasksList 返回任务列表与汇总统计。
func (a *App) TasksList() TasksListView {
	cfg := a.configSnapshot()
	if a.opts.Tasks == nil {
		return TasksListView{
			Tasks:    []task.Task{},
			MaxTasks: cfg.Download.MaxTasks,
			OutDir:   cfg.OutDirAbs(),
		}
	}
	list := a.opts.Tasks.List()
	cat := a.catalog()
	for i := range list {
		if site, ok := cat.Site(list[i].Provider); ok {
			if !site.ShouldExtractCode() {
				list[i].Code = ""
			} else if list[i].Code == "" && list[i].Slug != "" {
				if code, _ := urltool.SplitCode(list[i].Slug); code != "" && urltool.LooksLikeCode(code) {
					list[i].Code = code
				}
			}
		}
	}
	return TasksListView{
		Tasks:    list,
		Stats:    a.opts.Tasks.StatsOf(),
		MaxTasks: cfg.Download.MaxTasks,
		OutDir:   cfg.OutDirAbs(),
	}
}

// CreateTasks 支持三种互斥建任务模式：
// 1. 快照模式（resolve_id + streams）：所有单片单流/多流详情页统一走此模式，过期返回 409 不降级重解析；
// 2. 剧集模式（episodes + url 或 resolve_id）；
// 3. 批量/快捷直加模式（url / urls，禁止携带 streams）。
func (a *App) CreateTasks(ctx context.Context, req CreateTasksReq) (CreateTasksResp, error) {
	if a.opts.Tasks == nil {
		return CreateTasksResp{}, apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	req.ResolveID = strings.TrimSpace(req.ResolveID)
	req.MultiStream = strings.ToLower(strings.TrimSpace(req.MultiStream))
	switch req.MultiStream {
	case "", "ask", "first", "all":
	default:
		return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "不支持的多流策略: "+req.MultiStream)
	}
	req.Referer = strings.TrimSpace(req.Referer)
	if req.Referer != "" {
		ru, err := url.Parse(req.Referer)
		if err != nil || (ru.Scheme != "http" && ru.Scheme != "https") || ru.Host == "" {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "Referer 需要有效的 http(s) 链接")
		}
	}
	hasEpisodes := len(req.Episodes) > 0
	hasStreams := len(req.Streams) > 0
	urls := make([]string, 0, len(req.URLs)+1)
	seenInputURL := make(map[string]struct{}, len(req.URLs)+1)
	appendUniqueURL := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" {
			return
		}
		norm := canonicalBatchURL(u)
		if _, dup := seenInputURL[norm]; dup {
			return
		}
		seenInputURL[norm] = struct{}{}
		urls = append(urls, u)
	}
	appendUniqueURL(req.URL)
	for _, u := range req.URLs {
		appendUniqueURL(u)
	}

	if hasStreams && hasEpisodes {
		return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "streams 与 episodes 不能同时提交")
	}
	isSnapshotStreams := (req.ResolveID != "" && !hasEpisodes) || hasStreams
	if isSnapshotStreams {
		if len(urls) > 0 {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "快照模式不能与 url/urls 混用")
		}
		return a.createTasksFromSnapshot(ctx, req)
	}

	if req.ResolveID != "" && hasEpisodes {
		if len(urls) > 0 {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "剧集快照模式不能与 url/urls 混用")
		}
		if a.snapshots == nil {
			return CreateTasksResp{}, apperr.New(apperr.CodeConflict, "解析快照已过期，请刷新页面后重试")
		}
		snapMedia, _, _, err := a.snapshots.Get(req.ResolveID)
		if err != nil {
			return CreateTasksResp{}, err
		}
		if snapMedia.Kind != "series" {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "该快照不是剧集")
		}
		urls = []string{snapMedia.URL}
		req.Provider = snapMedia.Provider
	}

	if len(urls) == 0 {
		return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "没有链接")
	}
	if len(urls) > 50 {
		return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "一次最多 50 条链接")
	}
	itemCount := len(urls)
	if hasEpisodes {
		itemCount = len(urls) * len(req.Episodes)
	}
	op, release, err := a.creations.acquire(ctx, req, itemCount)
	if err != nil {
		return CreateTasksResp{}, err
	}
	defer release()
	defer a.opts.Tasks.Pump()

	created := make([]map[string]string, 0, len(urls))
	skipped := make([]map[string]string, 0)
	failed := make([]map[string]string, 0)
	needStreams := make([]NeedStreamsItem, 0)

	limiter := newBatchHostLimiter(len(urls) > 1 || len(req.Episodes) > 1 || req.AllEpisodes)

	enqueueStreams := func(urlIdx, epIdx int, rawURL string, resolved resolve.Media, ignoreParams []string, probes map[string]StreamProbe, isEpisode bool) {
		applyDirectBatchDefaults(&resolved, rawURL, req.Referer)
		isMultiAll := resolved.StreamMode == profile.SelectAll && len(resolved.Streams) > 1
		if isMultiAll && (req.MultiStream == "" || req.MultiStream == "ask") {
			subID := ""
			if a.snapshots != nil {
				subID = a.snapshots.Put(resolved, ignoreParams, probes)
			}
			needStreams = append(needStreams, NeedStreamsItem{
				URL: rawURL, Title: resolved.Title, Provider: resolved.Provider,
				ResolveID: subID, Streams: resolved.Streams,
			})
			msg := "页面包含多条流，请先选流"
			if isEpisode {
				msg = "该集包含多条流，请先选流"
			}
			failed = append(failed, map[string]string{"url": rawURL, "code": "need_streams", "resolve_id": subID, "message": msg})
			return
		}

		var targets []resolve.Stream
		if isMultiAll && req.MultiStream == "all" {
			targets = resolved.Streams
		} else {
			sel, _ := resolved.EffectiveStream()
			targets = []resolve.Stream{sel}
		}

		for _, sel := range targets {
			entryKey := taskEntryKey{url: urlIdx, episode: epIdx, stream: sel.ID}
			if len(targets) == 1 && !isMultiAll {
				entryKey.stream = ""
			}
			if entry, ok := op.entries[entryKey]; ok {
				if _, exists := a.opts.Tasks.Get(entry.id); exists {
					created = append(created, entry.response())
					continue
				}
				delete(op.entries, entryKey)
			}
			selectedMedia := cloneMedia(resolved)
			if sel.URL != "" {
				st := sel
				if st.Referer == "" {
					st.Referer = resolved.StreamReferer(st)
				}
				selectedMedia.Selected = &st
				selectedMedia.Streams = []resolve.Stream{st}
			}
			if len(targets) > 1 && sel.Label != "" {
				selectedMedia.Title = resolved.Title + " · " + sel.Label
			}
			t, dup, reason := a.enqueueMediaTask(selectedMedia, req, "", false, ignoreParams)
			if reason != "" {
				skipped = append(skipped, skippedResp(dup, rawURL, sel.ID, sel.Key, reason))
				continue
			}
			created = append(created, op.record(entryKey, t, rawURL, sel.ID, sel.Key))
		}
	}

	for i, u := range urls {
		if err := ctx.Err(); err != nil {
			return CreateTasksResp{}, err
		}
		key := taskEntryKey{url: i, episode: -1}
		if entry, ok := op.entries[key]; ok {
			if _, exists := a.opts.Tasks.Get(entry.id); exists {
				created = append(created, entry.response())
				continue
			}
			delete(op.entries, key)
		}
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			failed = append(failed, map[string]string{"url": u, "code": string(apperr.CodeInvalidInput), "message": "需要 http(s) 链接"})
			continue
		}
		if !req.Force && !hasEpisodes && req.MultiStream != "all" {
			if dup, reason, found := a.findExistingTaskForBatchURL(u, req.Provider); found {
				skipped = append(skipped, skippedResp(dup, u, "", dup.StreamKey, reason))
				continue
			}
		}
		media, ok := op.series[i]
		if !ok {
			if msg := limiter.checkTripped(u); msg != "" {
				failed = append(failed, map[string]string{"url": u, "code": "rate_limited", "message": msg})
				continue
			}
			if err := limiter.pace(ctx, u); err != nil {
				return CreateTasksResp{}, err
			}
			resolved, _, probes, ignoreParams, err := a.resolveURL(ctx, u, req.Provider, false, false)
			if err != nil {
				limiter.recordErr(u, err)
				errCode := string(apperr.CodeOf(err))
				if isRateLimitOrBlockErr(err) {
					errCode = string(apperr.CodeBlocked)
				}
				failed = append(failed, map[string]string{"url": u, "code": errCode, "message": apperr.MessageOf(err)})
				continue
			}
			limiter.recordOK(u)
			epList := make([]string, 0, len(resolved.Episodes))
			for _, ep := range resolved.Episodes {
				if epURL := strings.TrimSpace(ep.URL); epURL != "" {
					epList = append(epList, epURL)
				}
			}
			media = seriesInfo{title: resolved.Title, provider: resolved.Provider, episodes: epList}
			if resolved.Kind != "series" {
				if err := ctx.Err(); err != nil {
					return CreateTasksResp{}, err
				}
				enqueueStreams(i, -1, u, resolved, ignoreParams, probes, false)
				continue
			}
			op.series[i] = media
		}
		episodeURLs := req.Episodes
		if len(episodeURLs) == 0 && req.AllEpisodes && len(media.episodes) > 0 {
			episodeURLs = media.episodes
		}
		if len(episodeURLs) == 0 {
			failed = append(failed, map[string]string{"url": u, "code": "need_episodes", "message": "这是剧集，请先选集"})
			continue
		}
		for j, epURL := range episodeURLs {
			if err := ctx.Err(); err != nil {
				return CreateTasksResp{}, err
			}
			key := taskEntryKey{url: i, episode: j}
			if entry, ok := op.entries[key]; ok {
				if _, exists := a.opts.Tasks.Get(entry.id); exists {
					created = append(created, entry.response())
					continue
				}
				delete(op.entries, key)
			}
			if msg := limiter.checkTripped(epURL); msg != "" {
				failed = append(failed, map[string]string{"url": epURL, "code": "rate_limited", "message": msg})
				continue
			}
			if err := limiter.pace(ctx, epURL); err != nil {
				return CreateTasksResp{}, err
			}
			epMedia, _, probes, ignoreParams, err := a.resolveURL(ctx, epURL, media.provider, false, false)
			if err != nil {
				limiter.recordErr(epURL, err)
				errCode := string(apperr.CodeOf(err))
				if isRateLimitOrBlockErr(err) {
					errCode = string(apperr.CodeBlocked)
				}
				failed = append(failed, map[string]string{"url": epURL, "code": errCode, "message": apperr.MessageOf(err)})
				continue
			}
			limiter.recordOK(epURL)
			if err := ctx.Err(); err != nil {
				return CreateTasksResp{}, err
			}
			if epMedia.Title == "" {
				epMedia.Title = media.title
			} else if media.title != "" && !strings.HasPrefix(epMedia.Title, media.title) {
				epMedia.Title = media.title + " " + epMedia.Title
			}
			enqueueStreams(i, j, epURL, epMedia, ignoreParams, probes, true)
		}
	}
	if err := ctx.Err(); err != nil {
		return CreateTasksResp{}, err
	}
	return CreateTasksResp{Created: created, Skipped: skipped, Failed: failed, NeedStreams: needStreams}, nil
}

func (a *App) createTasksFromSnapshot(ctx context.Context, req CreateTasksReq) (CreateTasksResp, error) {
	if len(req.Streams) == 0 {
		return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "请选择至少一条流")
	}
	seenID := make(map[string]bool, len(req.Streams))
	for _, sel := range req.Streams {
		id := strings.TrimSpace(sel.ID)
		if id == "" {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "缺少流 ID")
		}
		if seenID[id] {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "流 ID 重复: "+id)
		}
		seenID[id] = true
	}

	// 幂等优先：先查已完成记录重放，不因 15min 快照过期误报 409。
	op, release, err := a.creations.acquire(ctx, req, len(req.Streams))
	if err != nil {
		return CreateTasksResp{}, err
	}
	defer release()
	defer a.opts.Tasks.Pump()

	allReplayed := true
	replayed := make([]map[string]string, 0, len(req.Streams))
	for _, sel := range req.Streams {
		key := taskEntryKey{url: 0, episode: -1, stream: strings.TrimSpace(sel.ID)}
		if entry, ok := op.entries[key]; ok {
			if _, exists := a.opts.Tasks.Get(entry.id); exists {
				replayed = append(replayed, entry.response())
				continue
			}
			delete(op.entries, key)
		}
		allReplayed = false
		break
	}
	if allReplayed && len(replayed) == len(req.Streams) {
		return CreateTasksResp{Created: replayed, Failed: []map[string]string{}}, nil
	}

	if a.snapshots == nil {
		return CreateTasksResp{}, apperr.New(apperr.CodeConflict, "解析快照已过期，请刷新页面后重试")
	}
	snapMedia, ignoreParams, probed, err := a.snapshots.Get(req.ResolveID)
	if err != nil {
		return CreateTasksResp{}, err
	}
	streamByID := make(map[string]resolve.Stream, len(snapMedia.Streams))
	for _, st := range snapMedia.Streams {
		streamByID[st.ID] = st
	}
	resolvedSelections := make([]struct {
		stream        resolve.Stream
		quality       string
		strictQuality bool
	}, 0, len(req.Streams))
	for _, sel := range req.Streams {
		id := strings.TrimSpace(sel.ID)
		st, ok := streamByID[id]
		if !ok {
			return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, "无效的流 ID: "+id)
		}
		q := strings.TrimSpace(sel.Quality)
		if q == "" {
			q = "auto"
		}
		strict := !strings.EqualFold(q, "auto")
		if strict {
			if p, hasProbe := probed[id]; hasProbe && len(p.Variants) > 0 {
				if !hasPlayableQuality(p.Variants, q) {
					return CreateTasksResp{}, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("流 %s 不支持清晰度 %s", id, q))
				}
			}
		}
		resolvedSelections = append(resolvedSelections, struct {
			stream        resolve.Stream
			quality       string
			strictQuality bool
		}{stream: st, quality: q, strictQuality: strict})
	}

	created := make([]map[string]string, 0, len(resolvedSelections))
	skipped := make([]map[string]string, 0)
	failed := make([]map[string]string, 0)
	for _, item := range resolvedSelections {
		if err := ctx.Err(); err != nil {
			return CreateTasksResp{}, err
		}
		key := taskEntryKey{url: 0, episode: -1, stream: item.stream.ID}
		if entry, ok := op.entries[key]; ok {
			if _, exists := a.opts.Tasks.Get(entry.id); exists {
				created = append(created, entry.response())
				continue
			}
			delete(op.entries, key)
		}
		cloned := cloneMedia(snapMedia)
		st := item.stream
		if st.Referer == "" {
			st.Referer = snapMedia.StreamReferer(st)
		}
		cloned.Selected = &st
		cloned.Streams = []resolve.Stream{st}
		if len(snapMedia.Streams) > 1 && st.Label != "" {
			cloned.Title = snapMedia.Title + " · " + st.Label
		}
		t, dup, reason := a.enqueueMediaTask(cloned, req, item.quality, item.strictQuality, ignoreParams)
		if reason != "" {
			skipped = append(skipped, skippedResp(dup, snapMedia.URL, st.ID, st.Key, reason))
			continue
		}
		created = append(created, op.record(key, t, snapMedia.URL, st.ID, st.Key))
	}
	return CreateTasksResp{Created: created, Skipped: skipped, Failed: failed}, nil
}

func hasPlayableQuality(variants []hls.Variant, want string) bool {
	for _, v := range variants {
		if !v.ProbeOK || v.Error != "" || v.Segments <= 0 {
			continue
		}
		if strings.EqualFold(v.Label, want) || strings.EqualFold(fmt.Sprintf("%dp", v.Height), want) {
			return true
		}
	}
	return false
}

func skippedResp(dup task.Task, rawURL, streamID, streamKey, reason string) map[string]string {
	m := map[string]string{
		"id": dup.ID, "url": rawURL, "title": dup.Title, "status": string(dup.Status), "message": reason,
	}
	if streamID != "" {
		m["stream_id"] = streamID
	}
	if streamKey != "" {
		m["stream_key"] = streamKey
	}
	return m
}

func (a *App) findDuplicateTask(media resolve.Media, force bool) (task.Task, string) {
	if a.opts.Tasks == nil {
		return task.Task{}, ""
	}
	cat := a.catalog()
	site, haveSite := cat.Site(media.Provider)
	ignoreParams := a.effectiveIgnoreQueryParams(site, haveSite)
	check := a.duplicateChecker(media, force, ignoreParams)
	var dup task.Task
	var dupReason string
	hasDup := false
	for _, existing := range a.opts.Tasks.List() {
		reason, prefer := check(existing)
		if reason == "" {
			continue
		}
		if !hasDup || prefer {
			dup = existing
			dupReason = reason
			hasDup = true
			if prefer {
				break
			}
		}
	}
	if hasDup {
		return dup, dupReason
	}
	return task.Task{}, ""
}

func (a *App) duplicateChecker(media resolve.Media, force bool, ignoreParams []string) func(existing task.Task) (string, bool) {
	targetURL := favoriteURL(media.URL)
	newStream, hasNewStream := media.EffectiveStream()
	newStreamKey := ""
	if hasNewStream && newStream.URL != "" {
		newStreamKey = resolve.ComputeStreamKey(newStream.URL, ignoreParams)
	}
	return func(existing task.Task) (string, bool) {
		urlMatch := targetURL != "" && favoriteURL(existing.URL) == targetURL
		slugMatch := existing.Provider != "" && existing.Slug != "" &&
			strings.EqualFold(existing.Provider, media.Provider) &&
			strings.EqualFold(existing.Slug, media.Slug)
		if !urlMatch && !slugMatch {
			return "", false
		}
		if newStreamKey != "" {
			existingKey := existingTaskStreamKey(existing, ignoreParams)
			if existingKey != "" && existingKey != newStreamKey {
				return "", false
			}
		}
		if existing.Status == task.StatusRunning || existing.Status == task.StatusQueued {
			return "已在下载队列中", true
		}
		if !force {
			if existing.Status == task.StatusDone {
				return "已下载", true
			}
			return "任务已存在，可继续或重试", false
		}
		return "", false
	}
}

func (a *App) findExistingTaskForBatchURL(rawURL, provider string) (task.Task, string, bool) {
	if a == nil || a.opts.Tasks == nil {
		return task.Task{}, "", false
	}
	targetURL := favoriteURL(rawURL)
	if targetURL == "" {
		return task.Task{}, "", false
	}
	cat := a.catalog()
	var site profile.Site
	var haveSite bool
	if provider != "" {
		site, haveSite = cat.Site(provider)
	}
	if !haveSite {
		site, haveSite = cat.SiteForURL(rawURL)
	}
	var sitePolicy profile.StreamPolicy
	if haveSite {
		sitePolicy = site.Resolve.Streams
	}
	if eff, err := profile.MergeStreamPolicy(a.configSnapshot().Resolve.Streams, sitePolicy); err == nil && eff.Select == profile.SelectAll {
		return task.Task{}, "", false
	}
	var best task.Task
	var bestReason string
	bestRank := 99
	for _, existing := range a.opts.Tasks.List() {
		if favoriteURL(existing.URL) != targetURL {
			continue
		}
		var reason string
		var rank int
		switch existing.Status {
		case task.StatusRunning, task.StatusQueued:
			reason, rank = "已在下载队列中", 0
		case task.StatusDone:
			reason, rank = "已下载", 1
		default:
			reason, rank = "任务已存在，可继续或重试", 2
		}
		if rank < bestRank {
			best, bestReason, bestRank = existing, reason, rank
			if rank == 0 {
				break
			}
		}
	}
	if bestReason == "" {
		return task.Task{}, "", false
	}
	return best, bestReason, true
}

func existingTaskStreamKey(existing task.Task, ignoreParams []string) string {
	if len(existing.Media) > 0 {
		var em resolve.Media
		if json.Unmarshal(existing.Media, &em) == nil {
			if s, ok := em.EffectiveStream(); ok && s.URL != "" {
				return resolve.ComputeStreamKey(s.URL, ignoreParams)
			}
		}
	}
	return existing.StreamKey
}

func (a *App) enqueueMediaTask(media resolve.Media, req CreateTasksReq, qualityOverride string, strictQuality bool, ignoreParams []string) (*task.Task, task.Task, string) {
	t := a.buildTask(media, req, qualityOverride, strictQuality)
	checkDisk := req.CheckDisk == nil || *req.CheckDisk
	if !req.Force && checkDisk {
		if existingPath := findExistingDiskVideo(t.OutDir, t.Layout, t.Quality, media); existingPath != "" {
			return nil, task.Task{Title: media.Title, Status: task.StatusDone, Out: existingPath}, "磁盘已有成品"
		}
	}
	return a.opts.Tasks.AddUnique(t, a.duplicateChecker(media, req.Force, ignoreParams))
}

func (a *App) makeTask(media resolve.Media, req CreateTasksReq) *task.Task {
	return a.opts.Tasks.Add(a.buildTask(media, req, "", false))
}

func (a *App) buildTask(media resolve.Media, req CreateTasksReq, qualityOverride string, strictQuality bool) *task.Task {
	cfg := a.configSnapshot()
	quality := strings.TrimSpace(qualityOverride)
	if quality == "" {
		quality = strings.TrimSpace(req.Quality)
	}
	if quality == "" {
		quality = cfg.Download.Quality
	}
	jobs := req.Jobs
	if jobs <= 0 {
		jobs = cfg.Download.Jobs
	}
	if jobs > 64 {
		jobs = 64
	}
	metadata := cfg.Media.Metadata
	if req.Metadata != nil {
		metadata = *req.Metadata
	}
	nfo := cfg.Media.NFO
	if req.NFO != nil {
		nfo = *req.NFO
	}
	remux := cfg.Media.Remux
	if req.Remux != nil {
		remux = *req.Remux
	}
	transcode := ffmpeg.NormalizeMode(cfg.Media.Transcode)
	if strings.TrimSpace(req.Transcode) != "" {
		transcode = ffmpeg.NormalizeMode(req.Transcode)
	}
	keepParts := cfg.Media.KeepParts
	if req.KeepParts != nil {
		keepParts = *req.KeepParts
	}

	limit := cfg.Download.Limit
	if req.Limit != nil {
		limit = max(0, *req.Limit)
	}

	var streamKey, streamLabel string
	if s, ok := media.EffectiveStream(); ok {
		streamKey = s.Key
		streamLabel = s.Label
	}

	status := task.StatusQueued
	phase := "queued"
	message := "排队中"
	if req.Paused {
		status = task.StatusPaused
		phase = "paused"
		message = "已暂停"
	}

	raw, _ := json.Marshal(media)
	id := task.NewID()
	return &task.Task{
		ID: id, PartsKey: id, URL: media.URL, Title: media.Title, Code: strings.TrimSpace(media.Code), Slug: media.Slug,
		Provider: media.Provider, Kind: media.Kind, Cover: media.Cover,
		Layout: config.NormalizeLayout(cfg.Media.Layout), Quality: quality, StrictQuality: strictQuality,
		StreamKey: streamKey, StreamLabel: streamLabel,
		Jobs: jobs, Limit: limit, OutDir: cfg.OutDirAbs(),
		Metadata: metadata, NFO: nfo, Remux: remux,
		Transcode: transcode, KeepParts: keepParts,
		Status: status, Phase: phase, Message: message, AutoResume: false,
		Media: raw,
	}
}

// CancelTask 暂停任务。
func (a *App) CancelTask(id string) error {
	if a.opts.Tasks == nil {
		return apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	if err := a.opts.Tasks.Cancel(id); err != nil {
		return apperr.Wrap(apperr.CodeConflict, "暂停失败", err)
	}
	return nil
}

// RetryTask 重新排队已结束或暂停的任务。
func (a *App) RetryTask(id string) error {
	if a.opts.Tasks == nil {
		return apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	if err := a.opts.Tasks.Retry(id); err != nil {
		return apperr.Wrap(apperr.CodeConflict, "重试失败", err)
	}
	return nil
}

// PrioritizeTask 将任务置顶到排队最前并触发调度。
func (a *App) PrioritizeTask(id string) error {
	if a.opts.Tasks == nil {
		return apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	if err := a.opts.Tasks.Prioritize(id); err != nil {
		return apperr.Wrap(apperr.CodeConflict, "置顶失败", err)
	}
	return nil
}

// RecordTaskPlay 记录一次任务播放（更新 Frecency 分值并落盘）。
func (a *App) RecordTaskPlay(id string) error {
	if a.opts.Tasks == nil {
		return apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	if err := a.opts.Tasks.RecordPlay(id); err != nil {
		return apperr.Wrap(apperr.CodeNotFound, "任务不存在", err)
	}
	return nil
}

const CodeForbidden apperr.Code = "forbidden"

func (a *App) DeleteTask(id string, deleteFiles bool) error {
	if deleteFiles && !a.configSnapshot().Download.AllowDeleteFiles {
		return apperr.New(CodeForbidden, "需先在设置中开启「允许删除本地文件」")
	}
	if a.opts.Tasks == nil {
		return apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	a.evictLiveSession(id)
	var removed bool
	if deleteFiles {
		a.sealTaskParts(id)
		var err error
		removed, err = a.opts.Tasks.RemoveWithCleanup(id, a.deleteTaskFiles)
		a.unsealTaskParts(id, removed)
		if err != nil {
			return apperr.Wrap(apperr.CodeIO, "清理任务文件失败", err)
		}
	} else {
		removed = a.opts.Tasks.Remove(id)
	}
	if !removed {
		return apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	return nil
}

func (a *App) RetryFailedTasks() int {
	if a.opts.Tasks == nil {
		return 0
	}
	return a.opts.Tasks.RetryFailed()
}

func (a *App) PauseAllTasks() int {
	if a.opts.Tasks == nil {
		return 0
	}
	return a.opts.Tasks.PauseAll()
}

func (a *App) ResumeAllTasks() int {
	if a.opts.Tasks == nil {
		return 0
	}
	return a.opts.Tasks.ResumeAll()
}

func (a *App) ClearDoneTasks() int {
	if a.opts.Tasks == nil {
		return 0
	}
	return a.opts.Tasks.ClearDone()
}

// BatchTaskAction 批量执行 cancel / retry / delete 操作。
func (a *App) BatchTaskAction(req BatchTaskActionReq) (BatchTaskActionResp, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "cancel" && action != "retry" && action != "delete" {
		return BatchTaskActionResp{}, apperr.New(apperr.CodeInvalidInput, "不支持的批量操作")
	}
	if action == "delete" && req.DeleteFiles && !a.configSnapshot().Download.AllowDeleteFiles {
		return BatchTaskActionResp{}, apperr.New(CodeForbidden, "需先在设置中开启「允许删除本地文件」")
	}
	seen := make(map[string]bool, len(req.IDs))
	ids := make([]string, 0, len(req.IDs))
	for _, raw := range req.IDs {
		id := strings.TrimSpace(raw)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return BatchTaskActionResp{}, apperr.New(apperr.CodeInvalidInput, "没有选中的任务")
	}
	var resp BatchTaskActionResp
	for _, id := range ids {
		var err error
		switch action {
		case "cancel":
			err = a.CancelTask(id)
		case "retry":
			err = a.RetryTask(id)
		case "delete":
			err = a.DeleteTask(id, req.DeleteFiles)
		}
		if err != nil {
			resp.Failed = append(resp.Failed, map[string]string{"id": id, "message": apperr.MessageOf(err)})
		} else {
			resp.Count++
		}
	}
	return resp, nil
}

func insideTaskDir(dir, path string) (string, bool) {
	if dir == "" || path == "" {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return rel, err == nil && rel != "." && !strings.HasPrefix(rel, "..") && filepath.IsLocal(rel)
}

var partsKeyUnsafe = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

func (a *App) deleteTaskFiles(t task.Task, remaining []task.Task) error {
	if strings.TrimSpace(t.OutDir) == "" {
		t.OutDir = a.OutDirAbs()
	}
	return deleteTaskFiles(t, remaining)
}

func deleteTaskFiles(t task.Task, remaining []task.Task) error {
	if t.OutDir == "" {
		return nil
	}
	root, err := os.OpenRoot(filepath.Clean(t.OutDir))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()

	protected := make(map[string]bool)
	protect := func(path string) {
		if rel, ok := insideTaskDir(t.OutDir, path); ok {
			protected[rel] = true
		}
	}
	sharedParts := false
	for _, other := range remaining {
		protect(other.Out)
		protect(other.TargetOut)
		protect(other.Folder)
		for _, name := range other.MetaFiles {
			protect(metadataPath(other.Folder, name))
		}
		for _, name := range other.RefMetaFiles {
			protect(metadataPath(other.Folder, name))
		}
		sharedParts = sharedParts || other.PartsKey == t.PartsKey
	}

	var cleanupErr error
	removeFile := func(path string) {
		rel, ok := insideTaskDir(t.OutDir, path)
		if !ok || protected[rel] || !withoutSymlinks(root, rel) {
			return
		}
		if info, err := root.Lstat(rel); err == nil && info.Mode().IsRegular() {
			if err := root.Remove(rel); err != nil && !os.IsNotExist(err) {
				cleanupErr = errors.Join(cleanupErr, err)
			}
		}
	}
	removeFile(t.Out)
	if _, ok := insideTaskDir(t.OutDir, t.Folder); ok {
		for _, name := range t.MetaFiles {
			path := metadataPath(t.Folder, name)
			if _, ok := insideTaskDir(t.Folder, path); ok {
				removeFile(path)
				if dir := filepath.Dir(path); dir != t.Folder {
					removeEmptyTaskDir(root, t.OutDir, dir, protected)
				}
			}
		}
	}

	if t.PartsKey != "" && !sharedParts {
		key := strings.Trim(partsKeyUnsafe.ReplaceAllString(strings.TrimSpace(t.PartsKey), "_"), ". ")
		key = key[:min(120, len(key))]
		hash := sha1.Sum([]byte(t.PartsKey))
		prefix := fmt.Sprintf("task_%s_%x_", key, hash[:12])
		var dirs []string
		err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if os.IsNotExist(walkErr) {
					return nil
				}
				return walkErr
			}
			if !entry.IsDir() {
				return nil
			}
			rel := filepath.FromSlash(path)
			if filepath.Base(filepath.Dir(rel)) == "parts" {
				if candidate, ok := insideTaskDir(t.OutDir, filepath.Join(t.OutDir, rel)); ok && strings.HasPrefix(entry.Name(), prefix) {
					dirs = append(dirs, candidate)
				}
				return fs.SkipDir
			}
			if strings.Count(path, "/") >= 3 {
				return fs.SkipDir
			}
			return nil
		})
		cleanupErr = errors.Join(cleanupErr, err)
		for _, rel := range dirs {
			if !containsProtectedPath(rel, protected) && withoutSymlinks(root, rel) {
				download.SealPartsDir(filepath.Join(t.OutDir, rel))
				cleanupErr = errors.Join(cleanupErr, root.RemoveAll(rel))
				for dir := filepath.Dir(rel); dir != "." && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
					if !removeEmptyTaskDir(root, t.OutDir, filepath.Join(t.OutDir, dir), protected) {
						break
					}
				}
			}
		}
	}
	removeEmptyTaskDir(root, t.OutDir, t.Folder, protected)
	return cleanupErr
}

func metadataPath(folder, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	if folder == "" {
		return ""
	}
	return filepath.Join(folder, name)
}

func withoutSymlinks(root *os.Root, path string) bool {
	for path != "." {
		info, err := root.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		path = filepath.Dir(path)
	}
	return true
}

func containsProtectedPath(dir string, protected map[string]bool) bool {
	for path := range protected {
		if _, inside := insideTaskDir(dir, path); path == dir || inside {
			return true
		}
	}
	return false
}

func removeEmptyTaskDir(root *os.Root, outDir, path string, protected map[string]bool) bool {
	rel, ok := insideTaskDir(outDir, path)
	if !ok || containsProtectedPath(rel, protected) || !withoutSymlinks(root, rel) {
		return false
	}
	if info, err := root.Lstat(rel); err == nil && info.IsDir() {
		return root.Remove(rel) == nil
	}
	return false
}

var quickAddURL = regexp.MustCompile(`(?i)https?://[^\s<>"“”‘’，。；！？、【】]+`)

func (a *App) QuickAdd(ctx context.Context, req QuickAddReq) (QuickAddResp, error) {
	var urls []string
	seen := make(map[string]bool)
	for _, raw := range quickAddURL.FindAllString(req.URL+" "+req.Text, -1) {
		raw = strings.TrimRight(raw, ".,;!?'")
		for _, pair := range [][2]string{{"(", ")"}, {"[", "]"}, {"（", "）"}} {
			for strings.HasSuffix(raw, pair[1]) && strings.Count(raw, pair[1]) > strings.Count(raw, pair[0]) {
				raw = strings.TrimSuffix(raw, pair[1])
			}
		}
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Hostname() == "" {
			continue
		}
		key := favoriteURL(parsed.String())
		if !seen[key] {
			seen[key] = true
			urls = append(urls, key)
		}
	}
	if len(urls) == 0 {
		return QuickAddResp{}, apperr.New(apperr.CodeInvalidInput, "未检测到有效 http(s) 链接")
	}
	resp, err := a.CreateTasks(ctx, CreateTasksReq{URLs: urls, Quality: req.Quality})
	if err != nil {
		return QuickAddResp{}, err
	}
	result := QuickAddResp{OK: len(resp.Created) > 0, CreateTasksResp: resp}
	switch {
	case len(resp.Created) == 1:
		result.Message = "已加入下载：" + resp.Created[0]["title"]
	case result.OK:
		result.Message = fmt.Sprintf("已加入下载：%d 个任务", len(resp.Created))
	case len(resp.Skipped) > 0:
		result.Message = resp.Skipped[0]["message"]
	case len(resp.Failed) > 0:
		result.Message = resp.Failed[0]["message"]
	}
	return result, nil
}

// TaskStreamInfo 返回任务所属下载目录、当前可播放文件路径与状态。
func (a *App) TaskStreamInfo(id string) (outDir, path string, status task.Status, err error) {
	if a.opts.Tasks == nil {
		return "", "", "", apperr.New(apperr.CodeInternal, "任务管理器未初始化")
	}
	t, ok := a.opts.Tasks.Get(id)
	if !ok {
		return "", "", "", apperr.New(apperr.CodeNotFound, "任务不存在")
	}
	if t.Out == "" {
		return "", "", t.Status, apperr.New(apperr.CodeNotFound, "任务还没有可播放文件")
	}
	if _, err := os.Stat(t.Out); err != nil {
		return "", "", t.Status, apperr.New(apperr.CodeNotFound, "文件不存在")
	}
	outDir = strings.TrimSpace(t.OutDir)
	if outDir == "" {
		outDir = a.OutDirAbs()
	}
	return outDir, t.Out, t.Status, nil
}

// TaskStreamPath 返回任务当前可播放文件的路径。
func (a *App) TaskStreamPath(id string) (string, task.Status, error) {
	_, path, status, err := a.TaskStreamInfo(id)
	return path, status, err
}
