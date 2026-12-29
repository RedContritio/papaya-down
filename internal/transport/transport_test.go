package transport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
)

func TestGetWithPerRequestTimeoutReadsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("hello-body"))
	}))
	defer srv.Close()
	c, err := New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body, err := c.Get(context.Background(), srv.URL, Request{Tries: 1, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(body) != "hello-body" {
		t.Fatalf("body = %q", string(body))
	}
}

func TestGetRetriesTransientStatus(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("retried"))
	}))
	defer srv.Close()

	c, err := New(3 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body, err := c.Get(context.Background(), srv.URL, Request{Tries: 2})
	if err != nil || string(body) != "retried" || requests.Load() != 2 {
		t.Fatalf("Get = %q, %v with %d requests", body, err, requests.Load())
	}
}

func TestGetPermanentStatusAndBodyLimit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   apperr.Code
		tries  int
	}{
		{"bad request", http.StatusBadRequest, apperr.CodeHTTPStatus, 3},
		{"forbidden", http.StatusForbidden, apperr.CodeHTTPStatus, 3},
		{"not found", http.StatusNotFound, apperr.CodeHTTPStatus, 3},
		{"gone", http.StatusGone, apperr.CodeHTTPStatus, 3},
		{"too large", http.StatusOK, apperr.CodeNetwork, 3},
		{"last attempt", http.StatusInternalServerError, apperr.CodeNetwork, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("hello"))
			}))
			defer srv.Close()
			c, err := New(time.Second)
			if err != nil {
				t.Fatal(err)
			}
			body, err := c.Get(context.Background(), srv.URL, Request{
				Tries: tc.tries, Timeout: 500 * time.Millisecond, MaxBytes: 4,
				NoFallback: tc.tries == 1,
			})
			if body != nil || apperr.CodeOf(err) != tc.code || requests.Load() != 1 {
				t.Fatalf("Get = %q, %v (%s) with %d requests", body, err, apperr.CodeOf(err), requests.Load())
			}
		})
	}
}

func TestBuildHeaders(t *testing.T) {
	const target = "https://cdn.example/media"
	h := buildHeaders(Request{Referer: "https://origin.example/watch"}, target)
	for key, want := range map[string]string{
		"Accept": "*/*", "Sec-Fetch-Dest": "empty", "Sec-Fetch-Mode": "cors",
		"Sec-Fetch-Site": "cross-site", "Referer": "https://origin.example/watch",
	} {
		if h[key] != want {
			t.Errorf("%s = %q, want %q", key, h[key], want)
		}
	}
	for _, key := range []string{"Sec-Fetch-User", "Upgrade-Insecure-Requests"} {
		if _, ok := h[key]; ok {
			t.Errorf("unexpected %s", key)
		}
	}
	h = buildHeaders(Request{Headers: map[string]string{
		"referer": "https://origin.example/watch", "accept": "image/avif", "sec-fetch-user": "?1",
	}}, target)
	if h["Accept"] != "image/avif" || h["Sec-Fetch-User"] != "?1" || h["Sec-Fetch-Site"] != "cross-site" {
		t.Fatalf("caller headers = %v", h)
	}
	h = buildHeaders(Request{Referer: target}, target)
	if h["Sec-Fetch-Mode"] != "navigate" || h["Referer"] != "" {
		t.Fatalf("navigation headers = %v", h)
	}
}

func TestConsumeCtx(t *testing.T) {
	limiter := NewRateLimiter()
	limiter.SetBytesPerSec(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := limiter.ConsumeCtx(ctx, 20); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ConsumeCtx = %v", err)
	}
}

func TestPublicDialerRejectsPrivateIP(t *testing.T) {
	_, err := publicDialer().DialContext(context.Background(), "tcp", "127.0.0.1:80")
	if apperr.CodeOf(err) != apperr.CodeInvalidInput {
		t.Fatalf("DialContext = %v", err)
	}
}

func TestGetDistinguishesAttemptAndCallerDeadlines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, err := New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(context.Background(), srv.URL, Request{Timeout: 50 * time.Millisecond, NoFallback: true})
	if apperr.CodeOf(err) != CodeTimeout || apperr.IsCanceled(err) {
		t.Fatalf("attempt timeout = %v (%s)", err, apperr.CodeOf(err))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = c.Get(ctx, srv.URL, Request{Timeout: time.Second})
	if apperr.CodeOf(err) != apperr.CodeCanceled {
		t.Fatalf("caller deadline = %v (%s)", err, apperr.CodeOf(err))
	}
}

func TestGetWithFinalURL(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "retry"}[retry], func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/original" {
					if requests.Add(1) == 1 && retry {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					http.Redirect(w, r, "/redirected/list.m3u8", http.StatusFound)
					return
				}
				_, _ = io.WriteString(w, "#EXTM3U")
			}))
			defer srv.Close()
			c, err := New(3 * time.Second)
			if err != nil {
				t.Fatal(err)
			}
			body, finalURL, err := c.GetTextWithURL(context.Background(), Request{URL: srv.URL + "/original", Tries: 2})
			if err != nil || body != "#EXTM3U" || finalURL != srv.URL+"/redirected/list.m3u8" {
				t.Fatalf("GetTextWithURL = %q, %q, %v", body, finalURL, err)
			}
		})
	}
}

func TestDoStreamRangeAndPublicTargets(t *testing.T) {
	var reached atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/video", http.StatusFound)
			return
		}
		for header, want := range map[string]string{
			"Referer": "https://example.com/page", "Sec-Fetch-Site": "cross-site",
			"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Sec-Fetch-User": "",
		} {
			if got := r.Header.Get(header); got != want {
				t.Errorf("%s = %q, want %q", header, got, want)
			}
		}
		http.ServeContent(w, r, "video.mp4", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer srv.Close()
	c, err := New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{URL: srv.URL + "/redirect", Referer: "https://example.com/page", Headers: map[string]string{"Range": "bytes=2-5"}, MaxBytes: 1}
	resp, err := c.DoStream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusPartialContent || string(body) != "2345" || resp.Request.URL.Path != "/video" {
		t.Fatalf("stream = %d, %q, %v, %s", resp.StatusCode, body, err, resp.Request.URL)
	}
	if _, err := c.DoStream(WithPublicTargetOnly(context.Background()), req); apperr.CodeOf(err) != apperr.CodeInvalidInput {
		t.Fatalf("guard error = %v", err)
	}
	if reached.Load() != 2 {
		t.Fatalf("server received %d requests", reached.Load())
	}
}

func TestDoStreamReturnsBeforeBodyAndHonorsTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c, err := New(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.DoStream(context.Background(), Request{URL: srv.URL, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := resp.Body.Read(make([]byte, 1)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("body read error = %v", err)
	}
}

type streamRoundTripper func(*http.Request) (*http.Response, error)

func (f streamRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDoStreamRejectsPrivateRedirect(t *testing.T) {
	c, err := New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const original = "https://example.com/video"
	c.streamPublic.GetClient().Transport = streamRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != original {
			t.Fatalf("unexpected request to %s", req.URL)
		}
		return &http.Response{
			StatusCode: http.StatusFound, Header: http.Header{"Location": {"http://127.0.0.1/video"}},
			Body: http.NoBody, Request: req,
		}, nil
	})
	ctx := WithPublicTargetOnly(context.Background())
	if _, err := c.DoStream(ctx, Request{URL: original}); apperr.CodeOf(err) != apperr.CodeInvalidInput {
		t.Fatalf("redirect guard error = %v", err)
	}
}

func TestBlockedRetryBudget(t *testing.T) {
	var requests atomic.Int32
	statuses := []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempt := int(requests.Add(1))
		if attempt <= len(statuses) {
			w.WriteHeader(statuses[attempt-1])
		}
	}))
	defer srv.Close()
	client, err := New(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetBytes(context.Background(), Request{URL: srv.URL, Tries: 5, BlockedTries: 2})
	if apperr.CodeOf(err) != apperr.CodeBlocked || requests.Load() != 3 {
		t.Fatalf("GetBytes error = %v, requests = %d", err, requests.Load())
	}
}

func TestDisableRateWakesWaiter(t *testing.T) {
	limiter := NewLimiter()
	limiter.SetRate(1)
	if err := limiter.ConsumeCtx(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- limiter.ConsumeCtx(ctx, 10) }()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for limiter.bucket.Tokens() >= 0 {
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("waiter never reserved tokens")
		}
	}
	limiter.SetRate(0)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter remained blocked after the limit was disabled")
	}
	cancel()
	if err := limiter.ConsumeCtx(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("ConsumeCtx with canceled caller = %v", err)
	}
}

func TestDoStreamDoesNotReuseCookies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie := r.Header.Get("Cookie"); cookie != "" {
			t.Errorf("upstream Cookie = %q", cookie)
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "preview", Path: "/"})
	}))
	defer srv.Close()
	client, err := New(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		resp, err := client.DoStream(context.Background(), Request{URL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGetIdleTimeoutAllowsSteadyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 6 {
			if sleepCtx(r.Context(), 40*time.Millisecond) != nil {
				return
			}
			_, _ = io.WriteString(w, "chunk")
			w.(http.Flusher).Flush()
		}
	}))
	defer srv.Close()

	c, err := New(0)
	if err != nil {
		t.Fatal(err)
	}
	body, err := c.Get(context.Background(), srv.URL, Request{
		Tries: 1, IdleTimeout: 100 * time.Millisecond, Timeout: 2 * time.Second,
	})
	if err != nil || string(body) != strings.Repeat("chunk", 6) {
		t.Fatalf("Get = %q, %v; want all six chunks", body, err)
	}
}

func TestGetIdleTimeoutRetriesStalls(t *testing.T) {
	for _, tc := range []struct {
		name    string
		partial bool
		exhaust bool
	}{
		{name: "before headers"},
		{name: "mid-body", partial: true},
		{name: "all attempts stall", exhaust: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 || tc.exhaust {
					if tc.partial {
						_, _ = io.WriteString(w, "part1")
						w.(http.Flusher).Flush()
					}
					<-r.Context().Done()
					return
				}
				_, _ = io.WriteString(w, "complete")
			}))
			defer srv.Close()

			c, err := New(0)
			if err != nil {
				t.Fatal(err)
			}
			body, err := c.Get(context.Background(), srv.URL, Request{
				Tries: 2, IdleTimeout: 100 * time.Millisecond, Timeout: 5 * time.Second,
			})
			if requests.Load() != 2 {
				t.Fatalf("Get = %q, %v after %d requests; want two requests", body, err, requests.Load())
			}
			if tc.exhaust {
				if apperr.CodeOf(err) != CodeTimeout || apperr.IsCanceled(err) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Get error = %v (%s); want idle timeout", err, apperr.CodeOf(err))
				}
			} else if err != nil || string(body) != "complete" {
				t.Fatalf("Get = %q, %v; want complete body", body, err)
			}
		})
	}
}

func TestGetReportsBytesBeforeBodyCompletes(t *testing.T) {
	const first, last = "first", "last"
	firstRead := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-firstRead:
			_, _ = io.WriteString(w, last)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	c, err := New(0)
	if err != nil {
		t.Fatal(err)
	}
	var received int
	body, err := c.Get(context.Background(), srv.URL, Request{
		Tries: 1, Timeout: 3 * time.Second,
		OnBytes: func(n int) {
			received += n
			if received == len(first) {
				close(firstRead)
			}
		},
	})
	if err != nil || string(body) != first+last || received != len(first+last) {
		t.Fatalf("Get = %q, %v; reported %d bytes", body, err, received)
	}
}

func TestGetStreamingRateLimiterPausesIdleTimeout(t *testing.T) {
	firstLimited := make(chan struct{})
	var firstOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "chunk-0-")
		w.(http.Flusher).Flush()
		select {
		case <-firstLimited:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "chunk-1-")
		w.(http.Flusher).Flush()
		time.Sleep(15 * time.Millisecond)
		_, _ = io.WriteString(w, "chunk-2")
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()

	c, err := New(0)
	if err != nil {
		t.Fatal(err)
	}
	var limiterCalls atomic.Int32
	body, err := c.Get(context.Background(), srv.URL, Request{
		Tries:       1,
		IdleTimeout: 60 * time.Millisecond,
		Timeout:     5 * time.Second,
		RateLimiter: func(ctx context.Context, n int) error {
			limiterCalls.Add(1)
			firstOnce.Do(func() { close(firstLimited) })
			// Intentionally exceed IdleTimeout while holding for tokens; must NOT trigger IdleTimeout.
			return sleepCtx(ctx, 100*time.Millisecond)
		},
	})
	if err != nil {
		t.Fatalf("Get failed under slow streaming rate limiter: %v", err)
	}
	if string(body) != "chunk-0-chunk-1-chunk-2" {
		t.Fatalf("body = %q", string(body))
	}
	if limiterCalls.Load() < 2 {
		t.Fatalf("limiterCalls = %d, want >= 2 streaming calls", limiterCalls.Load())
	}
}

func TestIdleGuardNoSpuriousCancelDuringPause(t *testing.T) {
	var expired atomic.Bool
	g := newIdleGuard(20*time.Millisecond, func() { expired.Store(true) })
	defer g.stop()

	g.mu.Lock()
	staleGen := g.gen
	g.mu.Unlock()

	g.pause()
	// Simulate an already-scheduled timer callback firing while paused.
	g.fire(staleGen)
	if expired.Load() {
		t.Fatal("stale timer callback fired while idleGuard was paused")
	}
	time.Sleep(35 * time.Millisecond)
	if expired.Load() {
		t.Fatal("idleGuard fired while paused")
	}
	g.resume()
	g.fire(staleGen)
	if expired.Load() {
		t.Fatal("stale generation callback fired after resume")
	}
	g.stop()
}

func TestGetRetryForbiddenExhaustedReturnsBlocked(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	c, err := New(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(context.Background(), srv.URL, Request{
		Tries:          2,
		BlockedTries:   0,
		RetryForbidden: true,
	})
	if apperr.CodeOf(err) != apperr.CodeBlocked || requests.Load() != 2 {
		t.Fatalf("err = %v (%s), requests = %d; want CodeBlocked after 2 tries", err, apperr.CodeOf(err), requests.Load())
	}
}

func TestSetProxyConcurrentWithResetDownloadPool(t *testing.T) {
	c, err := New(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.dlResetInterval = time.Millisecond

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			proxies := []string{"", "http://127.0.0.1:7890", "socks5://127.0.0.1:1080"}
			for j := range 10 {
				if err := c.SetProxy(proxies[(id+j)%len(proxies)]); err != nil {
					t.Errorf("SetProxy: %v", err)
				}
			}
		}(i)
		go func() {
			defer wg.Done()
			for range 10 {
				c.ResetDownloadPool(false)
			}
		}()
	}
	wg.Wait()
	if err := c.SetProxy(""); err != nil {
		t.Fatal(err)
	}
	c.dlResetMu.Lock()
	streak := c.dlTimeoutStreak
	c.dlResetMu.Unlock()
	if streak != 0 {
		t.Fatalf("dlTimeoutStreak after SetProxy = %d, want 0", streak)
	}
}

func TestGetStreamingRateLimiterRespectsCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "payload")
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()

	c, err := New(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err = c.Get(ctx, srv.URL, Request{
		Tries:       1,
		IdleTimeout: 500 * time.Millisecond,
		Timeout:     5 * time.Second,
		RateLimiter: func(rctx context.Context, n int) error {
			<-rctx.Done()
			return rctx.Err()
		},
	})
	if apperr.CodeOf(err) != apperr.CodeCanceled {
		t.Fatalf("err = %v (%s), want canceled", err, apperr.CodeOf(err))
	}
}

func TestGetRetryForbidden(t *testing.T) {
	t.Run("retries 403 and succeeds when RetryForbidden enabled", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) <= 2 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "ok-after-403")
		}))
		defer srv.Close()

		c, err := New(10 * time.Second)
		if err != nil {
			t.Fatal(err)
		}
		body, err := c.Get(context.Background(), srv.URL, Request{
			Tries:          4,
			BlockedTries:   3,
			RetryForbidden: true,
		})
		if err != nil || string(body) != "ok-after-403" || requests.Load() != 3 {
			t.Fatalf("Get = %q, %v after %d requests", body, err, requests.Load())
		}
	})

	t.Run("stops at BlockedTries with CodeBlocked on persistent 403", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		c, err := New(10 * time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Get(context.Background(), srv.URL, Request{
			Tries:          5,
			BlockedTries:   2,
			RetryForbidden: true,
		})
		if apperr.CodeOf(err) != apperr.CodeBlocked || requests.Load() != 2 {
			t.Fatalf("err = %v (%s), requests = %d; want CodeBlocked after 2", err, apperr.CodeOf(err), requests.Load())
		}
	})
}

func TestDownloadPoolIsolationAndTimeoutReset(t *testing.T) {
	t.Run("does not reuse cookies across download pool requests", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cookie := r.Header.Get("Cookie"); cookie != "" {
				t.Errorf("download pool leaked Cookie = %q", cookie)
			}
			http.SetCookie(w, &http.Cookie{Name: "__cf_bm", Value: "bot", Path: "/"})
			_, _ = io.WriteString(w, "seg")
		}))
		defer srv.Close()

		c, err := New(2 * time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			body, err := c.Get(context.Background(), srv.URL, Request{Tries: 1, DownloadPool: true})
			if err != nil || string(body) != "seg" {
				t.Fatalf("Get = %q, %v", body, err)
			}
		}
	})

	t.Run("rotates download pool after consecutive idle timeouts with debounce", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		c, err := New(0)
		if err != nil {
			t.Fatal(err)
		}
		c.dlResetThreshold = 2
		c.dlResetInterval = 200 * time.Millisecond

		origDL := c.downloadBrowser
		_, err = c.Get(context.Background(), srv.URL, Request{
			Tries:        3,
			IdleTimeout:  40 * time.Millisecond,
			Timeout:      5 * time.Second,
			DownloadPool: true,
		})
		if apperr.CodeOf(err) != CodeTimeout {
			t.Fatalf("err = %v, want CodeTimeout", err)
		}
		if c.dlResetCount.Load() != 1 {
			t.Fatalf("dlResetCount = %d, want 1 (debounced)", c.dlResetCount.Load())
		}
		c.mu.RLock()
		newDL := c.downloadBrowser
		c.mu.RUnlock()
		if newDL == origDL {
			t.Fatal("expected downloadBrowser to be rotated after consecutive idle timeouts")
		}

		// Triggering more timeouts immediately within dlResetInterval must be debounced.
		c.dlResetInterval = 10 * time.Second
		c.dlResetThreshold = 1
		c.recordDownloadOutcome(true)
		c.recordDownloadOutcome(true)
		if c.dlResetCount.Load() != 1 {
			t.Fatalf("dlResetCount after debounced timeouts = %d, want 1", c.dlResetCount.Load())
		}
	})
}
