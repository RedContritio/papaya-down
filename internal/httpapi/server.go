// Package httpapi 是 papaya-down 的薄 HTTP 传输与静态资源适配层。
// 全部业务逻辑收敛在 internal/app；本包只负责路由、分通道鉴权、multipart/Range 与 SPA 托管。
package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/app"
	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/transport"
	"github.com/redcontritio/papaya-down/web"
)

const cookieName = "papaya_down_token"

type channelCtxKey struct{}
type baseStrippedCtxKey struct{}

// ChannelGateway 表示通过反向代理或宿主网关 Unix socket 接入。
// ChannelDirect 表示通过独立 TCP 端口直连接入。
const (
	ChannelGateway = "gateway"
	ChannelDirect  = "direct"
)

// Options 是 HTTP 外壳的依赖。
type Options struct {
	App        *app.App
	Web        fs.FS
	BasePath   string
	Token      string
	Verbose    bool
	HostScript string
}

// Server 是 HTTP 入口，可按通道分别生成鉴权或免鉴权 Handler（如 Unix socket 免密 + TCP 局域网按口令）。
type Server struct {
	opts Options
	app  *app.App
	mux  *http.ServeMux
	base string
}

// New 组装路由。
func New(opts Options) *Server {
	if opts.Web == nil {
		opts.Web = web.Content()
	}
	opts.BasePath = "/" + strings.Trim(opts.BasePath, "/")
	if opts.BasePath == "/" {
		opts.BasePath = ""
	}
	s := &Server{opts: opts, app: opts.App, mux: http.NewServeMux(), base: opts.BasePath}
	s.routes()
	return s
}

// Handler 返回按通道控制是否启用口令鉴权的 http.Handler。
// 例如：宿主网关 Unix socket 传 requireAuth=false；独立 TCP 端口传 requireAuth=true。
func (s *Server) Handler(requireAuth bool) http.Handler {
	ch := ChannelDirect
	if !requireAuth {
		ch = ChannelGateway
	}
	return s.HandlerWithChannel(requireAuth, ch)
}

// HandlerWithChannel 返回带显式通道标识与鉴权策略的 http.Handler。
func (s *Server) HandlerWithChannel(requireAuth bool, channel string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if channel != "" {
			r = r.WithContext(context.WithValue(r.Context(), channelCtxKey{}, channel))
		}
		s.serve(w, r, requireAuth)
	})
}

func channelFromContext(ctx context.Context) string {
	v, _ := ctx.Value(channelCtxKey{}).(string)
	return v
}

// ServeHTTP 默认按是否配置 Token 决定是否鉴权。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, s.opts.Token != "")
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, requireAuth bool) {
	start := time.Now()
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("panic: %v", rec)
			writeError(w, apperr.New(apperr.CodeInternal, "服务内部错误"))
		}
		if s.opts.Verbose {
			log.Printf("%s %s %s %s", r.RemoteAddr, r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	}()

	if s.base != "" {
		switch {
		case r.URL.Path == s.base:
			target := s.base + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		case strings.HasPrefix(r.URL.Path, s.base+"/"):
			clone := r.Clone(context.WithValue(r.Context(), baseStrippedCtxKey{}, true))
			u := *r.URL
			u.Path = strings.TrimPrefix(r.URL.Path, s.base)
			clone.URL = &u
			r = clone
		}
	}

	if err := checkCSRF(r); err != nil {
		writeError(w, err)
		return
	}

	if requireAuth && s.opts.Token != "" {
		if s.checkOrSetToken(w, r) {
			// 已通过鉴权或刚写入 cookie
		} else if isProtectedPath(r.URL.Path) {
			writeErrorStatus(w, http.StatusUnauthorized, apperr.New(apperr.CodeAuth, "需要访问口令"))
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func isProtectedPath(p string) bool {
	if p == "/api/v1/auth/login" {
		return false
	}
	return strings.HasPrefix(p, "/api/")
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func isUploadPath(p string) bool {
	return p == "/api/v1/sites/import" || p == "/api/v1/backup/restore"
}

func checkCSRF(r *http.Request) error {
	if isSafeMethod(r.Method) || !strings.HasPrefix(r.URL.Path, "/api/") {
		return nil
	}
	if rawCT := strings.TrimSpace(r.Header.Get("Content-Type")); rawCT != "" {
		mediaType, _, err := mime.ParseMediaType(rawCT)
		if err != nil {
			mediaType, _, _ = strings.Cut(rawCT, ";")
			mediaType = strings.ToLower(strings.TrimSpace(mediaType))
		}
		switch mediaType {
		case "application/json":
		case "multipart/form-data":
			if !isUploadPath(r.URL.Path) {
				return apperr.New(app.CodeForbidden, "不支持的请求内容类型")
			}
		case "application/x-www-form-urlencoded", "text/plain":
			return apperr.New(app.CodeForbidden, "不支持的请求内容类型")
		default:
			return apperr.New(app.CodeForbidden, "不支持的请求内容类型")
		}
	}

	var originURL *url.URL
	if rawOrigin := strings.TrimSpace(r.Header.Get("Origin")); rawOrigin != "" {
		if strings.EqualFold(rawOrigin, "null") {
			return apperr.New(app.CodeForbidden, "拒绝跨站请求")
		}
		u, err := url.Parse(rawOrigin)
		if err != nil || u.Host == "" || u.User != nil ||
			u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "http" && u.Scheme != "https") {
			return apperr.New(app.CodeForbidden, "拒绝跨站请求")
		}
		originURL = u
	}

	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" {
		// 遵循 Fetch Metadata / Go net/http.CrossOriginProtection 语义：
		// Sec-Fetch-Site 由浏览器在发往反代前生成且网页不可伪造，same-origin / none
		// 即可确认同源，避免反代剥离端口（如 nginx proxy_set_header Host $host）或改写 Host 误拒。
		if strings.EqualFold(sfs, "same-origin") || strings.EqualFold(sfs, "none") {
			return nil
		}
		return apperr.New(app.CodeForbidden, "拒绝跨站请求")
	}

	if originURL != nil && !sameOriginHost(originURL, r.Host, channelFromContext(r.Context()) == ChannelGateway) {
		return apperr.New(app.CodeForbidden, "拒绝跨站请求")
	}
	return nil
}

func sameOriginHost(originURL *url.URL, reqHost string, allowPortlessReqHost bool) bool {
	oh, op, ok := canonicalHostPort(originURL.Host, originURL.Scheme)
	if !ok {
		return false
	}
	rh, rp, ok := canonicalHostPort(reqHost, originURL.Scheme)
	if !ok {
		return false
	}
	if oh != rh {
		return false
	}
	if op == rp {
		return true
	}
	return allowPortlessReqHost && rp == ""
}

func canonicalHostPort(raw, scheme string) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", false
	}
	host := raw
	port := ""
	switch {
	case strings.HasPrefix(raw, "["):
		if h, p, err := net.SplitHostPort(raw); err == nil {
			host, port = h, p
		} else if strings.HasSuffix(raw, "]") {
			host = raw[1 : len(raw)-1]
		} else {
			return "", "", false
		}
	case strings.Count(raw, ":") == 1:
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", false
		}
		host, port = h, p
	case strings.Contains(raw, ":"):
		host = raw
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return "", "", false
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	return host, port, true
}

func sessionCookieValue(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = mac.Write([]byte("papaya-down-session-v1"))
	return "v1." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    sessionCookieValue(s.opts.Token),
		Path:     s.cookiePath(r),
		MaxAge:   365 * 24 * 3600,
		SameSite: http.SameSiteLaxMode,
		HttpOnly: true,
	})
}

func (s *Server) checkOrSetToken(w http.ResponseWriter, r *http.Request) bool {
	if s.opts.Token == "" {
		return true
	}
	if q := r.URL.Query().Get("token"); q != "" && tokenEqual(q, s.opts.Token) {
		s.setSessionCookie(w, r)
		return true
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		if tokenEqual(strings.TrimSpace(auth[7:]), s.opts.Token) {
			return true
		}
	}
	if hdr := strings.TrimSpace(r.Header.Get("X-Papaya-Down-Token")); hdr != "" && tokenEqual(hdr, s.opts.Token) {
		return true
	}
	if c, err := r.Cookie(cookieName); err == nil && tokenEqual(c.Value, sessionCookieValue(s.opts.Token)) {
		return true
	}
	return false
}

func tokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) cookiePath(r *http.Request) string {
	// 局域网根路径直连与网关前缀共存时，写 "/" 保证两种入口下 Cookie 都生效。
	_ = r
	return "/"
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /host.js", s.handleHostScript)
	s.mux.HandleFunc("GET /host/{name}", s.handleHostAsset)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("GET /api/v1/bootstrap", s.handleBootstrap)
	s.mux.HandleFunc("GET /api/v1/bookmarks", s.handleListBookmarks)
	s.mux.HandleFunc("POST /api/v1/bookmarks", s.handleAddBookmark)
	s.mux.HandleFunc("DELETE /api/v1/bookmarks/{id}", s.handleDeleteBookmark)
	s.mux.HandleFunc("GET /api/v1/favorites", s.handleListFavorites)
	s.mux.HandleFunc("POST /api/v1/favorites", s.handleAddFavorite)
	s.mux.HandleFunc("DELETE /api/v1/favorites/{id}", s.handleDeleteFavorite)
	s.mux.HandleFunc("GET /api/v1/history", s.handleListSearchHistory)
	s.mux.HandleFunc("DELETE /api/v1/history", s.handleClearSearchHistory)
	s.mux.HandleFunc("DELETE /api/v1/history/{id}", s.handleDeleteSearchHistory)
	s.mux.HandleFunc("POST /api/v1/search", s.handleSearch)
	s.mux.HandleFunc("POST /api/v1/resolve", s.handleResolve)
	s.mux.HandleFunc("POST /api/v1/probe", s.handleProbeStream)
	s.mux.HandleFunc("GET /api/v1/sites", s.handleSitesList)
	s.mux.HandleFunc("POST /api/v1/sites/import", s.handleSitesImport)
	s.mux.HandleFunc("GET /api/v1/sites/export", s.handleSitesExport)
	s.mux.HandleFunc("PUT /api/v1/sites/{id}", s.handleSiteUpdate)
	s.mux.HandleFunc("DELETE /api/v1/sites/{id}", s.handleSiteDelete)
	s.mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	s.mux.HandleFunc("PUT /api/v1/settings", s.handlePutSettings)
	s.mux.HandleFunc("GET /api/v1/backup", s.handleExportBackup)
	s.mux.HandleFunc("POST /api/v1/backup/save", s.handleSaveBackup)
	s.mux.HandleFunc("POST /api/v1/backup/restore", s.handleRestoreBackup)
	s.mux.HandleFunc("POST /api/v1/proxy/test", s.handleTestProxy)
	s.mux.HandleFunc("GET /api/v1/tasks", s.handleTasks)
	s.mux.HandleFunc("POST /api/v1/tasks", s.handleCreateTasks)
	s.mux.HandleFunc("POST /api/v1/tasks/retry-failed", s.handleRetryFailedTasks)
	s.mux.HandleFunc("POST /api/v1/tasks/pause-all", s.handlePauseAllTasks)
	s.mux.HandleFunc("POST /api/v1/tasks/resume-all", s.handleResumeAllTasks)
	s.mux.HandleFunc("POST /api/v1/tasks/clear-done", s.handleClearDoneTasks)
	s.mux.HandleFunc("POST /api/v1/tasks/rebuild", s.handleRebuildTasks)
	s.mux.HandleFunc("POST /api/v1/tasks/batch", s.handleBatchTaskAction)
	s.mux.HandleFunc("POST /api/v1/quick-add", s.handleQuickAdd)
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/cancel", s.handleCancelTask)
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/retry", s.handleRetryTask)
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/prioritize", s.handlePrioritizeTask)
	s.mux.HandleFunc("POST /api/v1/tasks/{id}/play", s.handleRecordTaskPlay)
	s.mux.HandleFunc("DELETE /api/v1/tasks/{id}", s.handleDeleteTask)
	s.mux.HandleFunc("GET /api/v1/tasks/{id}/stream", s.handleTaskStream)
	s.mux.HandleFunc("GET /api/v1/tasks/{id}/cover", s.handleTaskCover)
	s.mux.HandleFunc("GET /api/v1/tasks/{id}/live.m3u8", s.handleTaskLivePlaylist)
	s.mux.HandleFunc("GET /api/v1/tasks/{id}/live-init", s.handleTaskLiveInit)
	s.mux.HandleFunc("GET /api/v1/tasks/{id}/live-seg/{index}", s.handleTaskLiveSegment)
	s.mux.HandleFunc("GET /api/v1/hls/playlist", s.handleHLSPlaylist)
	s.mux.HandleFunc("GET /api/v1/hls/segment", s.handleHLSSegment)
	s.mux.HandleFunc("GET /api/v1/cover", s.handleCover)
	s.mux.HandleFunc("GET /api/v1/preview", s.handlePreview)
	s.mux.HandleFunc("GET /api/v1/hwtest", s.handleHwTest)
	s.mux.HandleFunc("GET /api/v1/selftest", s.handleSelftest)
	s.mux.HandleFunc("POST /api/v1/selftest", s.handleSelftest)
	s.mux.HandleFunc("GET /api/v1/diag", s.handleGetDiag)
	s.mux.HandleFunc("POST /api/v1/diag", s.handlePostDiag)
	s.mux.HandleFunc("GET /api/v1/cache", s.handleGetCache)
	s.mux.HandleFunc("DELETE /api/v1/cache", s.handleClearCache)
	s.mux.HandleFunc("POST /api/v1/path/check", s.handlePathCheck)
	s.mux.HandleFunc("POST /api/v1/path/list", s.handlePathList)
	s.mux.HandleFunc("POST /api/v1/path/mkdir", s.handlePathMkdir)
	s.mux.HandleFunc("POST /api/v1/path/reveal", s.handlePathReveal)
	s.mux.HandleFunc("/", s.handleStatic)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErrorStatus(w, http.StatusMethodNotAllowed, apperr.New(apperr.CodeInvalidInput, "只支持 GET"))
		return
	}
	if s.opts.Web == nil {
		writeError(w, apperr.New(apperr.CodeNotFound, "前端资源缺失"))
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if strings.HasPrefix(name, "api/") {
		writeError(w, apperr.New(apperr.CodeNotFound, "接口不存在"))
		return
	}
	if st, err := fs.Stat(s.opts.Web, name); err == nil && !st.IsDir() {
		http.ServeFileFS(w, r, s.opts.Web, name)
		return
	}
	// SPA 兜底：只有"像页面"的请求回 index.html；带尾斜杠的子路径（如 /tasks/）先规范化去掉尾斜杠，
	// 避免 index.html 内的相对资源路径（./assets/...）解析到子目录下。
	if path.Ext(name) == "" {
		if r.URL.Path != "/" && strings.HasSuffix(r.URL.Path, "/") {
			prefix := ""
			if stripped, _ := r.Context().Value(baseStrippedCtxKey{}).(bool); stripped {
				prefix = s.base
			}
			target := prefix + strings.TrimRight(r.URL.Path, "/")
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
		if st, err := fs.Stat(s.opts.Web, "index.html"); err == nil && !st.IsDir() {
			http.ServeFileFS(w, r, s.opts.Web, "index.html")
			return
		}
	}
	writeError(w, apperr.New(apperr.CodeNotFound, "资源不存在"))
}

// ---------------- JSON helpers ----------------

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":{"code":"internal","message":"序列化失败"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, err error) {
	status := apperr.HTTPStatus(err)
	switch apperr.CodeOf(err) {
	case transport.CodeTimeout:
		status = http.StatusGatewayTimeout
	case app.CodeForbidden:
		status = http.StatusForbidden
	}
	writeErrorStatus(w, status, err)
}

func writeErrorStatus(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, errorBody{Error: errorDetail{
		Code:    string(apperr.CodeOf(err)),
		Message: apperr.MessageOf(err),
		Hint:    apperr.HintOf(err),
	}})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return apperr.Wrap(apperr.CodeInvalidInput, "请求体不是合法 JSON", err)
	}
	return nil
}
