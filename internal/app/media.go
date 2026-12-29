package app

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/download"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/platform"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/search"
	"github.com/redcontritio/papaya-down/internal/storage"
	"github.com/redcontritio/papaya-down/internal/strategy"
	"github.com/redcontritio/papaya-down/internal/task"
	"github.com/redcontritio/papaya-down/internal/transport"
)

// Search 按分类并行搜索已启用站点。
func (a *App) Search(ctx context.Context, req SearchReq) (SearchResp, error) {
	req.Q = strings.TrimSpace(req.Q)
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	if req.Page <= 1 && req.Provider == "" && req.Q != "" {
		a.RecordSearchHistory(req.Q, req.Group, req.Kind)
		a.TouchBookmarkForSearch(req.Q, req.Group, req.Kind)
	}
	req.Group = strings.TrimSpace(req.Group)
	if req.Q != "" && req.Group == "" {
		return SearchResp{}, apperr.New(apperr.CodeInvalidInput, "必须指定分类 group")
	}
	return a.searchRaw(ctx, req)
}

func (a *App) searchRaw(ctx context.Context, req SearchReq) (SearchResp, error) {
	if req.Q == "" {
		return SearchResp{}, apperr.New(apperr.CodeInvalidInput, "搜索词为空")
	}
	req.Group = strings.TrimSpace(req.Group)
	cat := a.catalog()
	if len(cat.Sites) == 0 {
		return SearchResp{}, apperr.New(apperr.CodeNoSites, "还没有配置站点").Hintf("先在站点页导入站点包")
	}
	builder := strategy.Builder{Fetch: a.opts.Client, Cat: cat}
	providers := make([]search.Provider, 0, len(cat.Sites))
	for _, site := range a.enabledSites() {
		if req.Provider != "" && site.ID != req.Provider {
			continue
		}
		if req.Group != "" && site.Group != req.Group {
			continue
		}
		p, err := builder.SearchProvider(site)
		if err != nil {
			log.Printf("构造搜索源失败 %s: %v", site.ID, err)
			continue
		}
		if p != nil {
			providers = append(providers, p)
		}
	}
	if len(providers) == 0 {
		return SearchResp{}, apperr.New(apperr.CodeNotFound, "当前 group 没有可用的搜索源")
	}
	req.Page = max(1, req.Page)
	reg := search.NewRegistry(providers)
	sections := reg.Search(publicCtx(ctx), search.Query{
		Text: req.Q, Group: req.Group, Kind: req.Kind, Page: req.Page,
		Sort: req.Sort, Filter: req.Filter, Lang: req.Lang,
		Languages: a.configSnapshot().Languages,
	}, 25*time.Second)
	hasMore := false
	for _, section := range sections {
		hasMore = hasMore || section.HasMore
	}
	return SearchResp{
		Page:     req.Page,
		HasMore:  hasMore,
		Query:    req.Q,
		Group:    req.Group,
		Sections: sections,
	}, nil
}

// Resolve 解析页面链接、签发不可变快照 resolve_id 并返回媒体信息与清晰度列表。
func (a *App) Resolve(ctx context.Context, req ResolveReq) (ResolveResp, error) {
	req.URL = strings.TrimSpace(req.URL)
	media, variants, probes, ignoreParams, err := a.resolveURL(ctx, req.URL, req.Provider, true, req.BypassCache)
	if err != nil {
		switch apperr.CodeOf(err) {
		case apperr.CodeInvalidInput, apperr.CodeBlocked, transport.CodeTimeout:
			return ResolveResp{}, err
		}
		code := apperr.CodeNoStream
		if apperr.IsCanceled(err) {
			code = apperr.CodeCanceled
		}
		return ResolveResp{}, apperr.Wrap(code, "解析失败", err)
	}
	resolveID := ""
	if a.snapshots != nil {
		resolveID = a.snapshots.Put(media, ignoreParams, probes)
	}
	return ResolveResp{
		ResolveID:    resolveID,
		Media:        media,
		Variants:     variants,
		StreamProbes: probes,
		OutDir:       a.OutDirAbs(),
	}, nil
}

// ProbeStream 仅针对服务端不可变解析快照中的指定流执行轻量单次探测（禁止任意 URL/Header）。
func (a *App) ProbeStream(ctx context.Context, req ProbeStreamReq) (ProbeStreamResp, error) {
	if a.snapshots == nil {
		return ProbeStreamResp{}, apperr.New(apperr.CodeInternal, "快照服务未初始化")
	}
	media, stream, _, _, err := a.snapshots.Stream(req.ResolveID, req.StreamID)
	if err != nil {
		return ProbeStreamResp{}, err
	}
	if a.opts.Client == nil {
		return ProbeStreamResp{}, apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	probe := a.probeStreamOnce(ctx, media, stream, false)
	a.snapshots.RecordProbe(req.ResolveID, stream.ID, probe)
	return ProbeStreamResp{
		ResolveID: req.ResolveID,
		StreamID:  stream.ID,
		OK:        probe.OK,
		Error:     probe.Error,
		Variants:  probe.Variants,
	}, nil
}

func (a *App) effectiveIgnoreQueryParams(site profile.Site, haveSite bool) []string {
	cfg := a.configSnapshot()
	var sitePolicy profile.StreamPolicy
	if haveSite {
		sitePolicy = site.Resolve.Streams
	}
	if eff, err := profile.MergeStreamPolicy(cfg.Resolve.Streams, sitePolicy); err == nil {
		return eff.IgnoreQueryParams
	}
	return nil
}

func (a *App) resolveURL(ctx context.Context, rawURL, provider string, probeVariants, bypassCache bool) (resolve.Media, []hls.Variant, map[string]StreamProbe, []string, error) {
	ctx, targetErr := mediaTarget(ctx, rawURL)
	cat := a.catalog()
	site, haveSite := profile.Site{}, false
	if provider != "" {
		site, haveSite = cat.Site(provider)
	}
	if !haveSite {
		site, haveSite = cat.SiteForURL(rawURL)
	}
	direct := strategy.NewDirect()
	isPage := direct.Score(rawURL) == 0
	if !haveSite && isPage {
		if u, err := url.Parse(rawURL); err == nil {
			if match, ok := cat.SiteForHost(u.Host); ok && len(match.Search.Hosts) > 1 {
				site, haveSite = match, true
			}
		}
	}
	candidates := []string{rawURL}
	if haveSite && isPage {
		candidates = a.mirrorURLs(rawURL, site)
	}
	multiMirror := len(candidates) > 1
	targetCode := apperr.CodeOf(targetErr)
	if targetErr != nil && (!multiMirror || (targetCode != apperr.CodeNetwork && targetCode != apperr.CodeInvalidInput)) {
		return resolve.Media{}, nil, nil, nil, targetErr
	}
	if multiMirror {
		provider = site.ID
	}
	cfg := a.configSnapshot()
	builder := strategy.Builder{Fetch: a.opts.Client, Cat: cat, GlobalStreams: cfg.Resolve.Streams}
	resolvers := []resolve.Resolver{direct}
	for _, st := range a.enabledSites() {
		rsv, err := builder.Resolver(st)
		if err != nil {
			log.Printf("构造解析器失败 %s: %v", st.ID, err)
			continue
		}
		resolvers = append(resolvers, rsv)
	}
	if a.opts.Client != nil {
		resolvers = append(resolvers, strategy.NewGlobalSniffer(a.opts.Client, cfg.Resolve.Streams))
	}
	reg := resolve.NewRegistry(resolvers)
	fetch := a.pageFetcher(cat, site, haveSite, multiMirror, bypassCache)
	var fallback resolve.Media
	var fallbackVariants []hls.Variant
	var fallbackProbes map[string]StreamProbe
	err := targetErr
	blocked := false
	for i, candidate := range candidates {
		candidateErr := targetErr
		if i > 0 {
			candidateErr = transport.ValidateTarget(ctx, candidate)
			if apperr.CodeOf(candidateErr) == apperr.CodeInvalidInput {
				continue
			}
		}
		var media resolve.Media
		if candidateErr == nil {
			media, candidateErr = reg.Resolve(ctx, candidate, provider, fetch)
		}
		if candidateErr == nil {
			resolvedSite, hasResolvedSite := cat.Site(media.Provider)
			ignoreParams := a.effectiveIgnoreQueryParams(resolvedSite, hasResolvedSite)
			variants := []hls.Variant{}
			probes := map[string]StreamProbe{}
			if stream, ok := media.EffectiveStream(); probeVariants && ok && stream.URL != "" && media.Kind != "series" && a.opts.Client != nil {
				probe := a.probeStreamOnce(ctx, media, stream, multiMirror)
				variants = probe.Variants
				if stream.ID != "" {
					probes[stream.ID] = probe
				}
				// 多流 all 模式下首流探测失败不丢弃整页（S2 可能可用）；仅单流/first 模式下尝试换镜像。
				isMultiAll := media.StreamMode == profile.SelectAll && len(media.Streams) > 1
				if multiMirror && !isMultiAll && !probe.OK {
					if ctx.Err() != nil {
						return resolve.Media{}, nil, nil, nil, ctx.Err()
					}
					if fallback.URL == "" {
						fallback, fallbackVariants, fallbackProbes = media, variants, probes
					}
					continue
				}
			}
			if multiMirror {
				a.rememberMirror(site, candidate)
			}
			return media, variants, probes, ignoreParams, nil
		}
		err = candidateErr
		if resolve.IsFilteredEmpty(err) {
			break
		}
		if !multiMirror {
			break
		}
		if ctx.Err() != nil {
			return resolve.Media{}, nil, nil, nil, ctx.Err()
		}
		retry, challenged := mirrorFailure(err, i > 0 || targetCode == apperr.CodeInvalidInput)
		blocked = blocked || challenged
		if !retry {
			if fallback.URL == "" && targetCode != apperr.CodeInvalidInput {
				return resolve.Media{}, nil, nil, nil, err
			}
			break
		}
	}
	if fallback.URL != "" {
		resolvedSite, hasResolvedSite := cat.Site(fallback.Provider)
		return fallback, fallbackVariants, fallbackProbes, a.effectiveIgnoreQueryParams(resolvedSite, hasResolvedSite), nil
	}
	if targetCode == apperr.CodeInvalidInput {
		return resolve.Media{}, nil, nil, nil, targetErr
	}
	if blocked {
		err = apperr.Wrap(apperr.CodeBlocked, "站点触发校验，所有镜像均暂时不可用，可在设置中配置代理后重试", err)
	}
	return resolve.Media{}, nil, nil, nil, err
}

func (a *App) probeStreamOnce(ctx context.Context, media resolve.Media, stream resolve.Stream, multiMirror bool) StreamProbe {
	probeCtx, err := mediaTarget(ctx, stream.URL)
	if err != nil {
		return StreamProbe{OK: false, Error: apperr.MessageOf(err), Variants: []hls.Variant{}}
	}
	if a.probeSem != nil {
		select {
		case a.probeSem <- struct{}{}:
			defer func() { <-a.probeSem }()
		case <-probeCtx.Done():
			return StreamProbe{OK: false, Error: "探测已取消", Variants: []hls.Variant{}}
		}
	}
	if multiMirror {
		var cancel context.CancelFunc
		probeCtx, cancel = context.WithTimeout(probeCtx, mirrorTimeout)
		defer cancel()
	}
	info, err := hls.ProbeVariants(probeCtx, a.opts.Client, stream.URL, media.StreamReferer(stream))
	if err != nil {
		log.Printf("探测清晰度失败 %s: %v", media.URL, err)
		return StreamProbe{OK: false, Error: err.Error(), Variants: []hls.Variant{}}
	}
	ok := slices.ContainsFunc(info.Variants, func(v hls.Variant) bool { return v.ProbeOK })
	return StreamProbe{OK: ok, Variants: info.Variants}
}

func (a *App) mirrorURLs(rawURL string, site profile.Site) []string {
	candidates := []string{rawURL}
	hosts := site.Search.Hosts
	if len(hosts) < 2 {
		return candidates
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return candidates
	}
	requestedHost := mirrorHost(u, hosts)
	if !slices.Contains(hosts, requestedHost) && !strings.EqualFold(requestedHost, profile.HostOfURL(site.Search.Base)) {
		return candidates
	}
	a.mirrorMu.Lock()
	preferred := a.preferredHost[site.ID]
	a.mirrorMu.Unlock()

	u.User = nil
	appendHost := func(host string) {
		u.Host = host
		candidates = append(candidates, u.String())
	}
	if preferred != requestedHost && slices.Contains(hosts, preferred) {
		appendHost(preferred)
	}
	for _, host := range hosts {
		if host != requestedHost && host != preferred {
			appendHost(host)
		}
	}
	return candidates
}

func (a *App) rememberMirror(site profile.Site, candidate string) {
	u, err := url.Parse(candidate)
	if err != nil {
		return
	}
	host := mirrorHost(u, site.Search.Hosts)
	if !slices.Contains(site.Search.Hosts, host) {
		return
	}
	a.mirrorMu.Lock()
	defer a.mirrorMu.Unlock()
	if a.preferredHost == nil {
		a.preferredHost = make(map[string]string)
	}
	a.preferredHost[site.ID] = host
}

func mirrorHost(u *url.URL, hosts []string) string {
	host := strings.ToLower(u.Host)
	if slices.Contains(hosts, host) {
		return host
	}
	return strings.ToLower(u.Hostname())
}

func mirrorFailure(err error, skipInvalid bool) (retry, blocked bool) {
	var resolution *resolve.Error
	if errors.As(err, &resolution) {
		if len(resolution.Attempts) == 0 {
			return true, false
		}
		for _, attempt := range resolution.Attempts {
			canRetry, challenged := mirrorFailure(attempt.Cause, skipInvalid)
			retry = retry || canRetry
			blocked = blocked || challenged
		}
		return retry, blocked
	}
	switch apperr.CodeOf(err) {
	case apperr.CodeInvalidInput:
		return skipInvalid, false
	case apperr.CodeBlocked:
		return true, true
	case apperr.CodeHTTPStatus:
		for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(cause) {
			if cause.Error() == "HTTP 403" {
				return true, true
			}
		}
		return true, false
	case apperr.CodeNetwork, apperr.CodeNoStream, apperr.CodeParse, apperr.CodeInternal, transport.CodeTimeout:
		return true, false
	default:
		return false, false
	}
}

const mirrorTimeout = 10 * time.Second

func (a *App) pageFetcher(cat *profile.Catalog, site profile.Site, haveSite, multiMirror, bypassCache bool) resolve.Fetcher {
	tpl := "https://{host}/"
	host := ""
	tries, timeout := 3, 30*time.Second
	if multiMirror {
		tries, timeout = 1, mirrorTimeout
	}
	if haveSite {
		if strings.TrimSpace(site.Resolve.Referer) != "" {
			tpl = site.Resolve.Referer
		}
		host = cat.DefaultHost(site)
	}
	return func(ctx context.Context, rawurl string) (resolve.Page, error) {
		cfg := a.configSnapshot()
		ttl := time.Duration(cfg.Cache.PageTTLMinutes) * time.Minute
		h := host
		if multiMirror || h == "" {
			h = profile.HostOfURL(rawurl)
		}
		ref := cat.Render(tpl, map[string]string{"host": h})
		cacheKey := pageCacheKey(rawurl, ref, cfg)
		if ttl > 0 && !bypassCache {
			if cached, ok := a.pages.Get(cacheKey); ok {
				return resolve.Page{URL: rawurl, FinalURL: cached.FinalURL, Body: []byte(cached.HTML)}, nil
			}
		}
		if a.opts.Client == nil {
			return resolve.Page{}, fmt.Errorf("传输层未初始化")
		}
		html, finalURL, err := a.opts.Client.GetTextWithURL(ctx, transport.Request{
			URL: rawurl, Referer: ref, Tries: tries, Timeout: timeout,
		})
		if err != nil {
			return resolve.Page{}, err
		}
		if ttl > 0 {
			a.pages.Set(cacheKey, cachedPage{HTML: html, FinalURL: finalURL}, ttl)
		}
		return resolve.Page{URL: rawurl, FinalURL: finalURL, Body: []byte(html)}, nil
	}
}

func pageCacheKey(rawurl, ref string, cfg config.Config) string {
	return fmt.Sprintf("%s|ref=%s|proxy=%s|v=%d", rawurl, ref, cfg.Download.Proxy, cfg.Version)
}

// FetchCover 拉取并按 TTL 缓存封面图片，返回字节与 Content-Type。
func (a *App) FetchCover(ctx context.Context, rawURL, pageURL string) ([]byte, string, error) {
	rawURL = strings.TrimSpace(rawURL)
	ctx, err := mediaTarget(ctx, rawURL)
	if err != nil {
		return nil, "", err
	}
	referer := refererFromPage(pageURL)
	cfg := a.configSnapshot()
	cacheDir := filepath.Join(cfg.CacheDir(a.StateDir()), "cover")
	_ = os.MkdirAll(cacheDir, 0o755)
	key := urlCacheKey(rawURL) + ".img"
	path := filepath.Join(cacheDir, key)
	ttl := time.Duration(cfg.Cache.CoverTTLMinutes) * time.Minute

	if ttl > 0 && a.coverCache != nil && a.coverCache.Touch(cacheDir, key, ttl) {
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, "", apperr.Wrap(apperr.CodeIO, "读取封面缓存失败", err)
		}
		ctype, err := coverContentType(body)
		if err != nil {
			a.coverCache.Delete(cacheDir, key)
			return nil, "", err
		}
		return body, ctype, nil
	}
	if a.opts.Client == nil {
		return nil, "", apperr.New(apperr.CodeInternal, "传输层未初始化")
	}
	body, err := a.opts.Client.Get(ctx, rawURL, transport.Request{Referer: referer, Tries: 2, Timeout: 30 * time.Second})
	if err != nil {
		return nil, "", mediaFetchError("抓取封面失败", err)
	}
	ctype, err := coverContentType(body)
	if err != nil {
		return nil, "", err
	}
	if ttl > 0 {
		if writeMediaCache(path, body) == nil {
			if a.coverCache != nil {
				a.coverCache.Put(cacheDir, key, int64(len(body)), ttl)
			} else {
				pruneCacheDir(cacheDir, maxCoverCacheTotalBytes)
			}
		}
	}
	return body, ctype, nil
}

func coverContentType(body []byte) (string, error) {
	switch mime := http.DetectContentType(body); mime {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return mime, nil
	}
	if len(body) >= 16 && string(body[4:8]) == "ftyp" {
		size := int64(binary.BigEndian.Uint32(body[:4]))
		if size >= 16 && size <= int64(len(body)) && size%4 == 0 {
			isAVIF := func(brand []byte) bool {
				return string(brand) == "avif" || string(brand) == "avis"
			}
			if isAVIF(body[8:12]) {
				return "image/avif", nil
			}
			for i := int64(16); i < size; i += 4 {
				if isAVIF(body[i : i+4]) {
					return "image/avif", nil
				}
			}
		}
	}
	return "", apperr.New(apperr.CodeInvalidInput, "封面格式不受支持")
}

func urlCacheKey(rawURL string) string {
	sum := sha1.Sum([]byte(rawURL))
	return hex.EncodeToString(sum[:])
}

func writeMediaCache(path string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".media-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(body)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func publicCtx(ctx context.Context) context.Context {
	if os.Getenv("PAPAYA_DOWN_ALLOW_PRIVATE_URLS") != "1" {
		ctx = transport.WithPublicTargets(ctx)
	}
	return ctx
}

func mediaTarget(ctx context.Context, rawURL string) (context.Context, error) {
	ctx = publicCtx(ctx)
	return ctx, transport.ValidateTarget(ctx, rawURL)
}

func mediaFetchError(message string, err error) error {
	if code := apperr.CodeOf(err); code == apperr.CodeInvalidInput || code == transport.CodeTimeout || code == apperr.CodeCanceled {
		return err
	}
	return apperr.Wrap(apperr.CodeNetwork, message, err)
}

var diskFreeBytes = platform.FreeBytes

// TaskRunnerOptions 配置下载执行器的可选扩展能力。
type TaskRunnerOptions struct {
	Sink             storage.Sink
	Scheduler        *download.Scheduler
	WaitPriority     func(ctx context.Context) error
	IsPriorityActive func() bool
	ReadCache        func(segURL string) ([]byte, bool)
	OnLayoutReady    func(taskID string, layout *download.PartsLayout)
	OnLayoutDone     func(taskID string)
}

// TaskRunner 将 task.Manager 与 download.Run 连接起来（默认使用 storage.LocalSink）。
func TaskRunner(client *transport.Client, mgr *task.Manager, outdir func() string) task.Runner {
	return TaskRunnerWithOptions(client, mgr, outdir, TaskRunnerOptions{Sink: storage.LocalSink{}})
}

// TaskRunnerWithSink 将 task.Manager、download.Run 与可插拔成品投递目标 storage.Sink 连接起来。
func TaskRunnerWithSink(client *transport.Client, mgr *task.Manager, outdir func() string, sink storage.Sink) task.Runner {
	return TaskRunnerWithOptions(client, mgr, outdir, TaskRunnerOptions{Sink: sink})
}

// TaskRunnerWithOptions 将 task.Manager、download.Run、播放优先闸门、HLS 缓存与 Sink 连接起来。
func TaskRunnerWithOptions(client *transport.Client, mgr *task.Manager, outdir func() string, opts TaskRunnerOptions) task.Runner {
	sink := opts.Sink
	if sink == nil {
		sink = storage.LocalSink{}
	}
	return func(ctx context.Context, t *task.Task) task.Result {
		ctx = publicCtx(ctx)
		if opts.OnLayoutDone != nil {
			defer opts.OnLayoutDone(t.ID)
		}
		var m resolve.Media
		if len(t.Media) == 0 {
			return task.Result{Err: errors.New("任务缺少 media 快照")}
		}
		if err := json.Unmarshal(t.Media, &m); err != nil {
			return task.Result{Err: err}
		}
		target := t.OutDir
		if target == "" && outdir != nil {
			target = outdir()
		}
		if target == "" {
			target = "downloads"
		}
		if reserve := mgr.MinFreeGB(); reserve > 0 {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return task.Result{Err: err}
			}
			if free := diskFreeBytes(target); free >= 0 && uint64(free) < uint64(reserve)<<30 {
				freeGB := math.Floor(float64(free)*100/(1<<30)) / 100
				return task.Result{Err: fmt.Errorf("磁盘剩余空间不足（当前 %.2f GB < 保留阈值 %d GB），已暂停下载", freeGB, reserve)}
			}
		}
		var targetOut string
		if current, ok := mgr.Get(t.ID); ok && current.Out != "" && !mgr.HasOtherTaskOutput(t.ID, current.Out) {
			name := filepath.Base(current.Out)
			if !strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".tmp.mp4") {
				targetOut = current.Out
			}
		}
		var progressMu sync.Mutex
		var done, total int
		res, err := download.Run(ctx, client, m, download.Request{
			PartsKey:      t.PartsKey,
			OutputKey:     t.ID,
			TargetOut:     targetOut,
			Scheduler:        opts.Scheduler,
			WaitPriority:     opts.WaitPriority,
			IsPriorityActive: opts.IsPriorityActive,
			ReadCache:     opts.ReadCache,
			OnLayoutReady: func(layout *download.PartsLayout) {
				if opts.OnLayoutReady != nil {
					opts.OnLayoutReady(t.ID, layout)
				}
			},
			OnFinalized:   func(out string) { mgr.PublishFinalOutput(t, out) },
			OutDir:        target,
			Quality:       t.Quality,
			StrictQuality: t.StrictQuality,
			Layout:        t.Layout,
			Jobs:          t.Jobs,
			Limit:         t.Limit,
			Remux:         t.Remux,
			Metadata:      t.Metadata,
			NFO:           t.NFO,
			Transcode:     t.Transcode,
			KeepParts:     t.KeepParts,
		}, func(p download.Progress) {
			progressMu.Lock()
			if p.Total > 0 {
				total = p.Total
			}
			done = max(done, p.Done)
			if p.Phase == "incomplete" {
				done = p.Done
			}
			progressMu.Unlock()
			mgr.Report(t.ID, task.Progress{
				Phase: p.Phase, Message: p.Message, Done: p.Done, Total: p.Total,
				Cached: p.Cached, Bytes: p.Bytes, Speed: p.Speed, ETA: p.ETA, Out: p.Out,
			})
		})
		if err != nil && ctx.Err() == nil && !apperr.IsCanceled(err) {
			message := err.Error()
			cause := err
			for next := errors.Unwrap(cause); next != nil; next = errors.Unwrap(cause) {
				cause = next
			}
			if cause.Error() != message {
				message += ": " + cause.Error()
			}
			log.Printf("下载任务失败 id=%s slug=%q done=%d/%d err=%q", t.ID, t.Slug, done, total, message)
		}
		if errors.Is(err, download.ErrIncomplete) {
			return task.Result{Interrupted: true}
		}
		if err != nil {
			return task.Result{
				File: res.File, Folder: res.Folder, Size: res.Size, MetaFiles: res.MetaFiles, RefMetaFiles: res.RefMetaFiles, Err: err,
			}
		}
		bundleMeta := append(append([]string(nil), res.MetaFiles...), res.RefMetaFiles...)
		delivered, derr := sink.Deliver(ctx, storage.Bundle{
			OutDir:    target,
			Folder:    res.Folder,
			File:      res.File,
			MetaFiles: bundleMeta,
			Size:      res.Size,
		}, func(doneBytes, totalBytes int64, speed float64) {
			if mgr == nil {
				return
			}
			mgr.Report(t.ID, task.Progress{
				Phase:   "upload",
				Message: "投递中 (" + sink.Name() + ")",
				Bytes:   doneBytes,
				Speed:   speed,
			})
		})
		if derr != nil {
			return task.Result{
				File: res.File, Folder: res.Folder, Size: res.Size, MetaFiles: res.MetaFiles, RefMetaFiles: res.RefMetaFiles, Err: derr,
			}
		}
		return task.Result{
			File: delivered.File, Folder: delivered.Folder, Size: delivered.Size, MetaFiles: res.MetaFiles, RefMetaFiles: res.RefMetaFiles,
		}
	}
}

func refererFromPage(page string) string {
	page = strings.TrimSpace(page)
	if page == "" {
		return ""
	}
	h := profile.HostOfURL(page)
	if h == "" {
		return ""
	}
	scheme := "https"
	if strings.HasPrefix(page, "http://") {
		scheme = "http"
	}
	return scheme + "://" + h + "/"
}

var unsafeFileRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeFile(s string) string {
	s = unsafeFileRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._-")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}
