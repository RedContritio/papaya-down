// Package transport provides HTTP clients, public target validation, and download rate limiting.
package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/imroc/req/v3"
	utls "github.com/refraction-networking/utls"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/urltool"
)

const CodeTimeout apperr.Code = "timeout"

const (
	DefaultTimeout    = 60 * time.Second
	DefaultTries      = 6
	DefaultBlockTries = 2
)

var BlockedStatus = map[int]bool{
	http.StatusForbidden:          true,
	http.StatusTooManyRequests:    true,
	http.StatusServiceUnavailable: true,
}

type Request struct {
	URL          string
	Headers      map[string]string
	Referer      string
	Tries        int
	BlockedTries int
	Timeout      time.Duration // 单次请求总时长上限
	IdleTimeout  time.Duration // 无数据空闲超时，收到响应头及每次读到 >0 字节时重置
	MaxBytes       int64
	NoFallback     bool
	RetryForbidden bool                              // 是否将 HTTP 403 视为短时风控进行有限次退避重试
	DownloadPool   bool                              // 是否使用隔离的大流量下载连接池（无 CookieJar，支持僵死连接轮换）
	OnBytes        func(int)                         // 流式读回调，每次 Read 返回 n>0 时触发，用于实时测速
	RateLimiter    func(context.Context, int) error  // 流式限速回调，每次 Read 返回 n>0 时扣减令牌（期间暂停空闲超时计时）
}

type Client struct {
	mu              sync.RWMutex
	browser         *req.Client
	public          *req.Client
	streamBrowser   *req.Client
	streamPublic    *req.Client
	downloadBrowser *req.Client
	downloadPublic  *req.Client
	proxy           string
	timeout         time.Duration
	limiter         *Limiter

	dlResetMu        sync.Mutex
	dlTimeoutStreak  int
	dlLastReset      time.Time
	dlResetInterval  time.Duration
	dlResetThreshold int
	dlResetCount     atomic.Int64
}

func New(timeout time.Duration) (*Client, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	c := &Client{
		timeout:          timeout,
		limiter:          NewLimiter(),
		dlResetInterval:  15 * time.Second,
		dlResetThreshold: 3,
	}
	c.browser, c.public = newClients(nil)
	c.streamBrowser, c.streamPublic = newStreamClients(nil)
	c.downloadBrowser, c.downloadPublic = newStreamClients(nil)
	return c, nil
}

func newClients(proxy *url.URL) (*req.Client, *req.Client) {
	browser := req.C().ImpersonateChrome().SetTLSFingerprint(utls.HelloChrome_133).DisableAutoDecode().SetTimeout(0).SetProxy(nil)
	browser.Headers = nil
	public := req.C().ImpersonateChrome().SetTLSFingerprint(utls.HelloChrome_133).DisableAutoDecode().SetTimeout(0).SetProxy(nil).
		SetRedirectPolicy(req.DefaultRedirectPolicy(), func(r *http.Request, _ []*http.Request) error {
			return ValidatePublicURL(r.Context(), r.URL.String())
		})
	public.Headers = nil
	for _, client := range []*req.Client{browser, public} {
		client.GetTransport().SetIdleConnTimeout(30 * time.Second).
			SetHTTP2ReadIdleTimeout(15 * time.Second).
			SetHTTP2PingTimeout(10 * time.Second)
	}
	if proxy != nil {
		proxyFunc := http.ProxyURL(proxy)
		browser.SetProxy(proxyFunc)
		public.SetProxy(proxyFunc)
	} else {
		public.SetDial(publicDialer().DialContext)
	}
	return browser, public
}

func newStreamClients(proxy *url.URL) (*req.Client, *req.Client) {
	browser, public := newClients(proxy)
	return browser.SetCookieJar(nil), public.SetCookieJar(nil)
}

func (c *Client) SetProxy(raw string) error {
	raw = strings.TrimSpace(raw)
	var proxy *url.URL
	if raw != "" {
		var err error
		proxy, err = url.Parse(raw)
		if err != nil || proxy.Hostname() == "" {
			return apperr.New(apperr.CodeInvalidInput, "代理地址格式不对")
		}
		switch proxy.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return apperr.New(apperr.CodeInvalidInput, "不支持的代理协议")
		}
	}
	c.mu.Lock()
	if c.proxy == raw {
		c.mu.Unlock()
		return nil
	}
	oldBrowser, oldPublic := c.browser, c.public
	oldStreamBrowser, oldStreamPublic := c.streamBrowser, c.streamPublic
	oldDownloadBrowser, oldDownloadPublic := c.downloadBrowser, c.downloadPublic
	c.browser, c.public = newClients(proxy)
	c.streamBrowser, c.streamPublic = newStreamClients(proxy)
	c.downloadBrowser, c.downloadPublic = newStreamClients(proxy)
	c.proxy = raw
	c.mu.Unlock()
	oldBrowser.GetClient().CloseIdleConnections()
	oldPublic.GetClient().CloseIdleConnections()
	oldStreamBrowser.GetClient().CloseIdleConnections()
	oldStreamPublic.GetClient().CloseIdleConnections()
	oldDownloadBrowser.GetClient().CloseIdleConnections()
	oldDownloadPublic.GetClient().CloseIdleConnections()
	c.dlResetMu.Lock()
	c.dlTimeoutStreak = 0
	c.dlLastReset = time.Time{}
	c.dlResetMu.Unlock()
	return nil
}

// ResetDownloadPool 轮换独立的大流量下载连接池并清理旧空闲连接，用于打破半开 HTTP/2 连接连环超时。
// force=false 时按防抖间隔限流，防止多协程同时超时引起连接池惊群重建。
func (c *Client) ResetDownloadPool(force bool) bool {
	c.dlResetMu.Lock()
	interval := c.dlResetInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	now := time.Now()
	if !force && !c.dlLastReset.IsZero() && now.Sub(c.dlLastReset) < interval {
		c.dlResetMu.Unlock()
		return false
	}
	c.dlLastReset = now
	c.dlTimeoutStreak = 0
	c.dlResetMu.Unlock()

	c.mu.Lock()
	var proxyURL *url.URL
	if c.proxy != "" {
		if parsed, err := url.Parse(c.proxy); err == nil {
			proxyURL = parsed
		}
	}
	oldBrowser, oldPublic := c.downloadBrowser, c.downloadPublic
	c.downloadBrowser, c.downloadPublic = newStreamClients(proxyURL)
	c.mu.Unlock()
	if oldBrowser != nil {
		oldBrowser.GetClient().CloseIdleConnections()
	}
	if oldPublic != nil {
		oldPublic.GetClient().CloseIdleConnections()
	}
	c.dlResetCount.Add(1)
	return true
}

func (c *Client) recordDownloadOutcome(timedOut bool) {
	c.dlResetMu.Lock()
	if !timedOut {
		c.dlTimeoutStreak = 0
		c.dlResetMu.Unlock()
		return
	}
	c.dlTimeoutStreak++
	threshold := c.dlResetThreshold
	if threshold <= 0 {
		threshold = 3
	}
	shouldReset := c.dlTimeoutStreak >= threshold
	c.dlResetMu.Unlock()
	if shouldReset {
		c.ResetDownloadPool(false)
	}
}

func (c *Client) Proxy() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.proxy
}

func (c *Client) SetRateLimit(bps uint64) { c.limiter.SetRate(bps) }

func (c *Client) Limiter() *Limiter { return c.limiter }

func (c *Client) Consume(n int) { c.limiter.Consume(n) }

func (c *Client) ConsumeCtx(ctx context.Context, n int) error {
	return c.limiter.ConsumeCtx(ctx, n)
}

func (c *Client) Get(ctx context.Context, rawURL string, opts Request) ([]byte, error) {
	opts.URL = rawURL
	return c.GetBytes(ctx, opts)
}

func (c *Client) GetBytes(ctx context.Context, opts Request) ([]byte, error) {
	body, _, err := c.GetBytesWithURL(ctx, opts)
	return body, err
}

func (c *Client) GetText(ctx context.Context, opts Request) (string, error) {
	body, _, err := c.GetTextWithURL(ctx, opts)
	return body, err
}

func (c *Client) GetTextWithURL(ctx context.Context, opts Request) (string, string, error) {
	body, finalURL, err := c.GetBytesWithURL(ctx, opts)
	return string(body), finalURL, err
}

func (c *Client) GetBytesWithURL(ctx context.Context, opts Request) ([]byte, string, error) {
	var body []byte
	resp, err := c.do(ctx, http.MethodGet, opts, nil, false, func(resp *http.Response) error {
		var err error
		body, err = readBody(resp.Body, opts.MaxBytes)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return body, resp.Request.URL.String(), nil
}

func (c *Client) DoStream(ctx context.Context, opts Request) (*http.Response, error) {
	return c.do(ctx, http.MethodGet, opts, nil, true, nil)
}

func (c *Client) Head(ctx context.Context, opts Request) (*http.Response, error) {
	return c.do(ctx, http.MethodHead, opts, nil, false, nil)
}

func (c *Client) PostForm(ctx context.Context, opts Request, form url.Values) ([]byte, error) {
	var body []byte
	_, err := c.do(ctx, http.MethodPost, opts, form, false, func(resp *http.Response) error {
		var err error
		body, err = readBody(resp.Body, opts.MaxBytes)
		return err
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

type idleGuard struct {
	mu       sync.Mutex
	timer    *time.Timer
	timeout  time.Duration
	onExpire func()
	gen      uint64
	paused   bool
	stopped  bool
}

func newIdleGuard(timeout time.Duration, onExpire func()) *idleGuard {
	g := &idleGuard{
		timeout:  timeout,
		onExpire: onExpire,
	}
	g.armLocked()
	return g
}

func (g *idleGuard) armLocked() {
	g.gen++
	gen := g.gen
	g.timer = time.AfterFunc(g.timeout, func() {
		g.fire(gen)
	})
}

func (g *idleGuard) fire(gen uint64) {
	g.mu.Lock()
	if g.stopped || g.paused || g.gen != gen {
		g.mu.Unlock()
		return
	}
	g.stopped = true
	fn := g.onExpire
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (g *idleGuard) reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.stopped && !g.paused {
		if g.timer != nil && g.timer.Stop() {
			g.timer.Reset(g.timeout)
		} else {
			g.armLocked()
		}
	}
	g.mu.Unlock()
}

func (g *idleGuard) pause() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.stopped {
		g.paused = true
		g.gen++
		if g.timer != nil {
			g.timer.Stop()
			g.timer = nil
		}
	}
	g.mu.Unlock()
}

func (g *idleGuard) resume() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.stopped && g.paused {
		g.paused = false
		g.armLocked()
	}
	g.mu.Unlock()
}

func (g *idleGuard) stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.stopped {
		g.stopped = true
		g.gen++
		if g.timer != nil {
			g.timer.Stop()
			g.timer = nil
		}
	}
	g.mu.Unlock()
}

type streamBody struct {
	io.ReadCloser
	ctx     context.Context
	idle    *idleGuard
	onBytes func(int)
	limiter func(context.Context, int) error
}

func (b *streamBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		if b.idle != nil {
			b.idle.reset()
		}
		if b.onBytes != nil {
			b.onBytes(n)
		}
		if b.limiter != nil {
			if b.idle != nil {
				b.idle.pause()
			}
			rlErr := b.limiter(b.ctx, n)
			if b.idle != nil {
				b.idle.resume()
			}
			if rlErr != nil {
				return n, rlErr
			}
		}
	}
	return n, err
}

func (c *Client) selectClient(ctx context.Context, stream, downloadPool bool) *req.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	browser, public := c.browser, c.public
	switch {
	case stream:
		browser, public = c.streamBrowser, c.streamPublic
	case downloadPool:
		browser, public = c.downloadBrowser, c.downloadPublic
	}
	if publicOnly(ctx) {
		return public
	}
	return browser
}

func (c *Client) do(parent context.Context, method string, opts Request, form url.Values, stream bool, read func(*http.Response) error) (*http.Response, error) {
	if err := parent.Err(); err != nil {
		return nil, requestContextError(parent, err)
	}
	rawURL := strings.TrimSpace(opts.URL)
	if _, err := targetHost(parent, rawURL); err != nil {
		return nil, err
	}
	timeout := c.timeout
	if opts.Timeout > 0 {
		timeout = opts.Timeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	keepBody := false
	defer func() {
		if !keepBody {
			cancel()
		}
	}()

	tries := opts.Tries
	if tries <= 0 {
		tries = DefaultTries
	}
	headers := buildHeaders(opts, rawURL)
	var last error
	lastBlocked := false
	blocked := 0
	for i := 0; i < tries; i++ {
		if err := ctx.Err(); err != nil {
			return nil, requestContextError(parent, err)
		}
		client := c.selectClient(ctx, stream, opts.DownloadPool)
		attemptCtx, attemptCancel := ctx, context.CancelCauseFunc(func(error) {})
		var idle *idleGuard
		if !stream && opts.IdleTimeout > 0 {
			attemptCtx, attemptCancel = context.WithCancelCause(ctx)
			idle = newIdleGuard(opts.IdleTimeout, func() { attemptCancel(context.DeadlineExceeded) })
		}
		request := client.R().SetContext(attemptCtx).SetHeaders(headers).DisableAutoReadResponse()
		if method == http.MethodPost {
			request.SetFormDataFromValues(form)
		}
		response, err := request.Send(method, rawURL)
		attemptBlocked := false
		if err == nil {
			resp := response.Response
			if ctxErr := ctx.Err(); ctxErr != nil {
				idle.stop()
				resp.Body.Close()
				attemptCancel(nil)
				return nil, requestContextError(parent, ctxErr)
			}
			status := resp.StatusCode
			isBlockedStatus := status == http.StatusTooManyRequests ||
				status == http.StatusServiceUnavailable ||
				(opts.RetryForbidden && status == http.StatusForbidden)
			if opts.BlockedTries > 0 && isBlockedStatus {
				blocked++
				if blocked == opts.BlockedTries {
					idle.stop()
					resp.Body.Close()
					attemptCancel(nil)
					return nil, apperr.Wrap(apperr.CodeBlocked, "请求失败: "+rawURL, fmt.Errorf("HTTP %d", status))
				}
			}
			transient := status == http.StatusRequestTimeout || isBlockedStatus || status >= 500 && status < 600
			switch {
			case read == nil && (!transient || i+1 == tries):
				idle.stop()
				attemptCancel(nil)
				if opts.DownloadPool && !stream {
					c.recordDownloadOutcome(false)
				}
				resp.Body = cancelBody{resp.Body, cancel}
				keepBody = true
				return resp, nil
			case read != nil && (status == http.StatusOK || method == http.MethodPost && status >= 200 && status < 300):
				if idle != nil {
					idle.reset()
				}
				if idle != nil || opts.OnBytes != nil || opts.RateLimiter != nil {
					resp.Body = &streamBody{
						ReadCloser: resp.Body,
						ctx:        attemptCtx,
						idle:       idle,
						onBytes:    opts.OnBytes,
						limiter:    opts.RateLimiter,
					}
				}
				err = read(resp)
				idle.stop()
				resp.Body.Close()
				if err == nil {
					attemptCancel(nil)
					if ctxErr := ctx.Err(); ctxErr != nil {
						return nil, requestContextError(parent, ctxErr)
					}
					if opts.DownloadPool && !stream {
						c.recordDownloadOutcome(false)
					}
					return resp, nil
				}
			default:
				idle.stop()
				resp.Body.Close()
				err = fmt.Errorf("HTTP %d", status)
				attemptBlocked = isBlockedStatus
				if !transient {
					attemptCancel(nil)
					return nil, apperr.Wrap(apperr.CodeHTTPStatus, "请求失败: "+rawURL, err)
				}
			}
		}
		idle.stop()
		attemptErr := context.Cause(attemptCtx)
		attemptCancel(nil)
		if err := ctx.Err(); err != nil {
			if opts.DownloadPool && !stream && parent.Err() == nil {
				c.recordDownloadOutcome(true)
			}
			return nil, requestContextError(parent, err)
		}
		if apperr.CodeOf(err) == apperr.CodeInvalidInput || errors.Is(err, errBodyTooLarge) {
			return nil, err
		}
		if attemptErr == context.DeadlineExceeded {
			err = attemptErr
		}
		if opts.DownloadPool && !stream && (attemptErr == context.DeadlineExceeded || IsTimeout(err)) {
			c.recordDownloadOutcome(true)
		}
		last = err
		lastBlocked = attemptBlocked
		if i+1 < tries {
			if err := sleepCtx(ctx, backoff(i)); err != nil {
				return nil, requestContextError(parent, err)
			}
		}
	}
	if ctx.Err() != nil || IsTimeout(last) {
		return nil, requestContextError(parent, last)
	}
	if lastBlocked {
		return nil, apperr.Wrap(apperr.CodeBlocked, "请求失败: "+rawURL, last)
	}
	return nil, apperr.Wrap(apperr.CodeNetwork, "请求失败: "+rawURL, last)
}

func requestContextError(parent context.Context, err error) error {
	if parent.Err() != nil {
		return apperr.Wrap(apperr.CodeCanceled, "请求已取消", parent.Err())
	}
	return apperr.Wrap(CodeTimeout, "请求超时", err)
}

var errBodyTooLarge = errors.New("响应体超过大小上限")

func readBody(r io.Reader, limit int64) ([]byte, error) {
	const maxBytes = 64 << 20
	if limit <= 0 || limit > maxBytes {
		limit = maxBytes
	}
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(body)) > limit {
		return nil, apperr.Wrap(apperr.CodeNetwork, "读取响应失败", errBodyTooLarge)
	}
	return body, err
}

func buildHeaders(req Request, rawurl string) map[string]string {
	h := map[string]string{
		"User-Agent":                "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36",
		"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8",
		"Accept-Language":           "zh-CN,zh;q=0.9,en;q=0.8",
		"Sec-Ch-Ua":                 `"Chromium";v="133", "Not(A:Brand";v="24"`,
		"Sec-Ch-Ua-Mobile":          "?0",
		"Sec-Ch-Ua-Platform":        `"macOS"`,
		"Sec-Fetch-Dest":            "document",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Site":            "none",
		"Sec-Fetch-User":            "?1",
		"Upgrade-Insecure-Requests": "1",
	}
	ref := strings.TrimSpace(req.Referer)
	caller := make(map[string]string, len(req.Headers))
	for k, v := range req.Headers {
		k = http.CanonicalHeaderKey(k)
		if k == "Origin" || k == "Host" {
			continue
		}
		caller[k] = v
	}
	if v, ok := caller["Referer"]; ok {
		ref = strings.TrimSpace(v)
	}
	if ref != "" && !SelfReferer(rawurl, ref) {
		h["Referer"] = ref
		h["Accept"] = "*/*"
		h["Sec-Fetch-Dest"] = "empty"
		h["Sec-Fetch-Mode"] = "cors"
		h["Sec-Fetch-Site"] = "cross-site"
		delete(h, "Sec-Fetch-User")
		delete(h, "Upgrade-Insecure-Requests")
	}
	delete(caller, "Referer")
	for k, v := range caller {
		h[k] = v
	}
	return h
}

// SelfReferer 判断 Referer 是否与目标同源。
func SelfReferer(rawurl, ref string) bool {
	return strings.EqualFold(urltool.HostOf(rawurl), urltool.HostOf(ref))
}

func backoff(i int) time.Duration {
	d := 1200 * time.Millisecond * time.Duration(i+1)
	if d > 20*time.Second {
		d = 20 * time.Second
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// IsTimeout 判断是否超时类错误。
func IsTimeout(err error) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
