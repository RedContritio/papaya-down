package download

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/transport"
)

func TestSchedulerGlobalLimitAndFairness(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(2)
	defer sched.Close()

	// Fill both global slots with task-a.
	s1, err := sched.Acquire(context.Background(), "task-a", "cdn.example", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := sched.Acquire(context.Background(), "task-a", "cdn.example", 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Enqueue task-a waiter FIRST, then task-b waiter SECOND.
	// Because task-b has 0 in-flight (vs task-a's 1 after releasing s1), task-b MUST win the freed slot!
	order := make(chan string, 2)
	gotA := make(chan *Slot, 1)
	gotB := make(chan *Slot, 1)
	go func() {
		sl, err := sched.Acquire(context.Background(), "task-a", "cdn.example", 0, nil)
		if err == nil {
			order <- "task-a"
			gotA <- sl
		}
	}()
	// Wait until task-a waiter is queued before queuing task-b.
	for {
		sched.mu.Lock()
		n := len(sched.waiters)
		sched.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	go func() {
		sl, err := sched.Acquire(context.Background(), "task-b", "cdn.example", 0, nil)
		if err == nil {
			order <- "task-b"
			gotB <- sl
		}
	}()
	for {
		sched.mu.Lock()
		n := len(sched.waiters)
		sched.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	s1.Release(OutcomeOK)
	first := <-order
	if first != "task-b" {
		t.Fatalf("first granted waiter = %q, want task-b (least-in-flight fairness)", first)
	}
	sb := <-gotB
	s2.Release(OutcomeOK)
	second := <-order
	if second != "task-a" {
		t.Fatalf("second granted waiter = %q, want task-a", second)
	}
	sa := <-gotA
	sb.Release(OutcomeOK)
	sa.Release(OutcomeOK)

	sched.mu.Lock()
	leaked := sched.inFlight
	sched.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("leaked inFlight = %d", leaked)
	}
}

func TestSchedulerHotReloadLimit(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(2)
	defer sched.Close()

	s1, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	gotThird := make(chan *Slot, 1)
	go func() {
		sl, err := sched.Acquire(context.Background(), "t2", "cdn.example", 0, nil)
		if err == nil {
			gotThird <- sl
		}
	}()

	select {
	case sl := <-gotThird:
		sl.Release(OutcomeNeutral)
		t.Fatal("third slot granted before SetLimit(3)")
	case <-time.After(30 * time.Millisecond):
	}

	sched.SetLimit(3)
	var s3 *Slot
	select {
	case s3 = <-gotThird:
	case <-time.After(time.Second):
		t.Fatal("third slot did not wake after SetLimit(3)")
	}

	// Lower limit to 1: next acquire must wait until all 3 slots drain to 0.
	sched.SetLimit(1)
	s1.Release(OutcomeOK)
	s2.Release(OutcomeOK)

	gotFourth := make(chan *Slot, 1)
	go func() {
		sl, err := sched.Acquire(context.Background(), "t3", "cdn.example", 0, nil)
		if err == nil {
			gotFourth <- sl
		}
	}()
	select {
	case sl := <-gotFourth:
		sl.Release(OutcomeNeutral)
		t.Fatal("fourth slot granted while 1 slot still active under limit=1")
	case <-time.After(30 * time.Millisecond):
	}

	s3.Release(OutcomeOK)
	select {
	case s4 := <-gotFourth:
		s4.Release(OutcomeOK)
	case <-time.After(time.Second):
		t.Fatal("fourth slot did not wake after active count dropped below new limit")
	}
}

func TestSchedulerHostAIMDAndCooldown(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(8)
	sched.baseCooldown = 60 * time.Millisecond
	sched.maxCooldown = 240 * time.Millisecond
	sched.recoverStep = 4
	sched.jitter = false
	defer sched.Close()

	// Acquire 4 concurrent slots in wave 0 and fail all 4 with throttle:
	// must trigger ONLY ONE wave (limit 8 -> 4, waveEpoch == 1 for all 4).
	slots := make([]*Slot, 4)
	for i := range slots {
		sl, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		slots[i] = sl
	}
	var epochs []uint64
	for _, sl := range slots {
		epochs = append(epochs, sl.Release(OutcomeThrottle))
	}
	for i, ep := range epochs {
		if ep != 1 {
			t.Fatalf("slot %d waveEpoch = %d, want 1", i, ep)
		}
	}

	// Unrelated host must not be blocked by cdn.example's cooldown.
	otherSlot, err := sched.Acquire(context.Background(), "t2", "other.example", 0, nil)
	if err != nil {
		t.Fatalf("other host blocked during cdn.example cooldown: %v", err)
	}
	otherSlot.Release(OutcomeOK)

	// Next acquire on cdn.example must invoke onCooldown and wait out ~60ms.
	var cooled atomic.Bool
	start := time.Now()
	sl, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, func() {
		cooled.Store(true)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cooled.Load() {
		t.Fatal("expected onCooldown callback during host cooldown")
	}
	if elapsed := time.Since(start); elapsed < 45*time.Millisecond {
		t.Fatalf("cooldown elapsed too fast: %v", elapsed)
	}

	// After wave 1 halving, cdn.example effective limit is 4 (1 already held, 3 more allowed, 5th blocks).
	extra := []*Slot{sl}
	for range 3 {
		x, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		extra = append(extra, x)
	}
	ctx5, cancel5 := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer cancel5()
	if fifth, err := sched.Acquire(ctx5, "t1", "cdn.example", 0, nil); err == nil {
		fifth.Release(OutcomeNeutral)
		t.Fatal("5th slot granted despite AIMD halved host limit=4")
	}

	// Release all 4 with OutcomeOK -> hits recoverStep=4 -> limit recovers from 4 to 5!
	for _, x := range extra {
		x.Release(OutcomeOK)
	}
	recovered := make([]*Slot, 0, 5)
	for i := range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		x, err := sched.Acquire(ctx, "t1", "cdn.example", 0, nil)
		cancel()
		if err != nil {
			t.Fatalf("slot %d after AIMD recovery failed: %v", i, err)
		}
		recovered = append(recovered, x)
	}
	for _, x := range recovered {
		x.Release(OutcomeOK)
	}
}

func TestSchedulerCancelRaceNoLeak(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(2)
	defer sched.Close()

	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(1+id%5)*time.Millisecond)
			defer cancel()
			sl, err := sched.Acquire(ctx, fmt.Sprintf("task-%d", id%4), "cdn.example", 0, nil)
			if err == nil {
				time.Sleep(time.Millisecond)
				sl.Release(OutcomeOK)
			}
		}(i)
	}
	wg.Wait()

	sched.mu.Lock()
	inFlight := sched.inFlight
	waiters := len(sched.waiters)
	sched.mu.Unlock()
	if inFlight != 0 || waiters != 0 {
		t.Fatalf("after cancel storm: inFlight=%d waiters=%d", inFlight, waiters)
	}
}

type concurrencyTrackingClient struct {
	*fixtureClient
	delay    time.Duration
	inFlight atomic.Int32
	peak     atomic.Int32
}

func (c *concurrencyTrackingClient) Get(ctx context.Context, rawURL string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(rawURL, ".ts") {
		cur := c.inFlight.Add(1)
		for {
			prev := c.peak.Load()
			if cur <= prev || c.peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer c.inFlight.Add(-1)
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.fixtureClient.Get(ctx, rawURL, req)
}

func TestRunMultiTaskSharesGlobalScheduler(t *testing.T) {
	t.Parallel()
	fixture, item, want := tsDownloadFixture(12)
	client := &concurrencyTrackingClient{fixtureClient: fixture, delay: 15 * time.Millisecond}
	sched := NewScheduler(3)
	defer sched.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			res, err := Run(context.Background(), client, item, Request{
				OutDir:    t.TempDir(),
				OutputKey: fmt.Sprintf("task-%d", id),
				PartsKey:  fmt.Sprintf("task-%d", id),
				Scheduler: sched,
				Jobs:      16, // per-task snapshot value must not multiply past global scheduler limit 3
			}, nil)
			if err != nil {
				errs <- err
				return
			}
			requireDownloadedFile(t, res.File, want)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Run failed: %v", err)
	}
	if peak := client.peak.Load(); peak > 3 {
		t.Fatalf("global segment concurrency across 3 tasks = %d, want <= 3", peak)
	}
}

type throttleWaveClient struct {
	*fixtureClient
	mu          sync.Mutex
	waveSize    int
	waveArrived int
	waveGate    chan struct{}
	alwaysFail  bool
	err         error
	blockedSeen atomic.Int32
}

func (c *throttleWaveClient) Get(ctx context.Context, rawURL string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(rawURL, ".ts") {
		c.mu.Lock()
		if c.alwaysFail {
			c.mu.Unlock()
			c.blockedSeen.Add(1)
			return nil, c.err
		}
		if c.waveSize > 0 && c.waveArrived < c.waveSize {
			c.waveArrived++
			gate := c.waveGate
			if c.waveArrived == c.waveSize {
				close(gate)
			}
			c.mu.Unlock()
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			c.blockedSeen.Add(1)
			return nil, c.err
		}
		c.mu.Unlock()
	}
	return c.fixtureClient.Get(ctx, rawURL, req)
}

func TestRunThrottleWaveRecoveryAndBreaker(t *testing.T) {
	t.Run("recovers after transient 403 wave without tripping breaker", func(t *testing.T) {
		fixture, item, want := tsDownloadFixture(24)
		sched := NewScheduler(8)
		sched.baseCooldown = 50 * time.Millisecond
		sched.maxCooldown = 100 * time.Millisecond
		sched.jitter = false
		defer sched.Close()

		client := &throttleWaveClient{
			fixtureClient: fixture,
			waveSize:      8, // barrier: all 8 concurrent workers in wave 1 hit 403 together
			waveGate:      make(chan struct{}),
			err:           apperr.Wrap(apperr.CodeBlocked, "请求失败", errors.New("HTTP 403")),
		}
		var sawCooldownMsg atomic.Bool
		res, err := Run(context.Background(), client, item, Request{
			OutDir:    t.TempDir(),
			OutputKey: "recover-task",
			Scheduler: sched,
			Jobs:      8,
		}, func(p Progress) {
			if p.Message == "源站限流，重试中" {
				sawCooldownMsg.Store(true)
			}
		})
		if err != nil {
			t.Fatalf("Run failed on transient 403 wave: %v", err)
		}
		requireDownloadedFile(t, res.File, want)
		if client.blockedSeen.Load() != 8 {
			t.Fatalf("blockedSeen = %d, want 8", client.blockedSeen.Load())
		}
		if !sawCooldownMsg.Load() {
			t.Fatal("expected cooldown status message during throttle backoff")
		}
	})

	t.Run("aborts cleanly after persistent throttle waves", func(t *testing.T) {
		fixture, item, _ := tsDownloadFixture(40)
		sched := NewScheduler(4)
		sched.baseCooldown = 25 * time.Millisecond
		sched.maxCooldown = 50 * time.Millisecond
		sched.jitter = false
		defer sched.Close()

		throttleErr := apperr.Wrap(apperr.CodeBlocked, "请求失败", errors.New("HTTP 403"))
		client := &throttleWaveClient{
			fixtureClient: fixture,
			alwaysFail:    true,
			err:           throttleErr,
		}
		_, err := Run(context.Background(), client, item, Request{
			OutDir:    t.TempDir(),
			OutputKey: "persistent-throttle",
			Scheduler: sched,
			Jobs:      4,
		}, nil)
		if !errors.Is(err, throttleErr) {
			t.Fatalf("Run error = %v, want %v", err, throttleErr)
		}
	})
}

type variantErrClient struct {
	*fixtureClient
	variantErr error
}

func (c variantErrClient) Get(ctx context.Context, rawURL string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(rawURL, "720p.m3u8") {
		return nil, c.variantErr
	}
	return c.fixtureClient.Get(ctx, rawURL, req)
}

func TestResolveVariantPlaylistDistinguishesTimeoutFromMissing(t *testing.T) {
	const master = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1280x720\n720p.m3u8\n"
	item := resolve.Media{Slug: "strict-err", Meta: map[string]any{
		"sources": map[string]any{"master": fixtureBase + "master.m3u8"},
	}}

	t.Run("timeout reports fetch failure not missing quality", func(t *testing.T) {
		fc := &fixtureClient{calls: make(map[string]int), bodies: map[string]string{"master.m3u8": master}}
		client := variantErrClient{
			fixtureClient: fc,
			variantErr:    apperr.Wrap(transport.CodeTimeout, "请求超时", context.DeadlineExceeded),
		}
		_, err := ResolvePartsLayout(context.Background(), client, item, Request{
			OutDir: t.TempDir(), Quality: "720p", StrictQuality: true,
		})
		if err == nil || !strings.Contains(err.Error(), "获取 720p 播放列表失败") || strings.Contains(err.Error(), "指定的清晰度 720p 不可用") {
			t.Fatalf("err = %v, want fetch failure message", err)
		}
	})

	t.Run("http 404 reports missing quality", func(t *testing.T) {
		fc := &fixtureClient{calls: make(map[string]int), bodies: map[string]string{"master.m3u8": master}}
		client := variantErrClient{
			fixtureClient: fc,
			variantErr:    apperr.Wrap(apperr.CodeHTTPStatus, "请求失败", errors.New("HTTP 404")),
		}
		_, err := ResolvePartsLayout(context.Background(), client, item, Request{
			OutDir: t.TempDir(), Quality: "720p", StrictQuality: true,
		})
		if err == nil || !strings.Contains(err.Error(), "指定的清晰度 720p 不可用") {
			t.Fatalf("err = %v, want missing quality message", err)
		}
	})
}

func TestSchedulerCloseWakesCooldownWaiterAndStopsTimers(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(4)
	sched.baseCooldown = 10 * time.Second
	sched.maxCooldown = 10 * time.Second
	sched.jitter = false

	sl, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	sl.Release(OutcomeThrottle)

	waitDone := make(chan error, 1)
	go func() {
		_, err := sched.Acquire(context.Background(), "t1", "cdn.example", 0, nil)
		waitDone <- err
	}()
	for {
		sched.mu.Lock()
		n := len(sched.waiters)
		sched.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	sched.Close()
	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter after Close returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cooldown waiter hung after Scheduler.Close()")
	}

	if _, err := sched.Acquire(context.Background(), "t2", "cdn.example", 0, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire after Close = %v, want context.Canceled", err)
	}
	sched.mu.Lock()
	for host, h := range sched.hosts {
		if h.timer != nil {
			sched.mu.Unlock()
			t.Fatalf("dangling timer on host %q after Close", host)
		}
	}
	sched.mu.Unlock()
}

func TestSchedulerStaleTimerDoesNotClobberNewWaveTimer(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(4)
	defer sched.Close()

	sched.mu.Lock()
	h := sched.hostStateLocked("cdn.example")
	h.cooldownUntil = time.Now().Add(20 * time.Millisecond)
	sched.armCooldownTimerLocked("cdn.example", h, time.Now())
	staleGen := h.timerGen

	// Re-arm for a newer wave with a longer cooldown.
	h.cooldownUntil = time.Now().Add(2 * time.Second)
	sched.armCooldownTimerLocked("cdn.example", h, time.Now())
	newTimer := h.timer
	newGen := h.timerGen
	sched.mu.Unlock()

	if newGen == staleGen {
		t.Fatal("expected timerGen to advance on re-arm")
	}

	// Wait past the old 20ms timer so any leaked/stale AfterFunc callback would have executed.
	time.Sleep(50 * time.Millisecond)

	sched.mu.Lock()
	stillTracked := sched.hosts["cdn.example"] == h && h.timer == newTimer && h.timerGen == newGen
	sched.mu.Unlock()
	if !stillTracked {
		t.Fatal("stale timer callback clobbered new wave timer")
	}
}

type keyThrottleFixtureClient struct {
	*fixtureClient
	mu           sync.Mutex
	keyFailures  int
	keyThrottle  error
	keyAttempts  atomic.Int32
}

func (c *keyThrottleFixtureClient) Get(ctx context.Context, rawURL string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(rawURL, "key.bin") {
		c.keyAttempts.Add(1)
		c.mu.Lock()
		fail := c.keyFailures > 0
		if fail {
			c.keyFailures--
		}
		c.mu.Unlock()
		if fail {
			return nil, c.keyThrottle
		}
		return []byte(c.bodies["key.bin"]), nil
	}
	return c.fixtureClient.Get(ctx, rawURL, req)
}

func encryptAES128Test(t *testing.T, plain, key, iv []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out
}

func TestRunCachedEncryptedSegmentKeyThrottle(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 16)
	const segCount = 6
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:1\n")
	pl.WriteString(`#EXT-X-KEY:METHOD=AES-128,URI="https://keys.example/key.bin"` + "\n")

	cache := make(map[string][]byte, segCount)
	var want bytes.Buffer
	for i := range segCount {
		plain := fmt.Appendf(nil, "plain-segment-%02d", i)
		want.Write(plain)
		enc := encryptAES128Test(t, plain, key, hls.IVFromSeq(uint64(i)))
		segName := fmt.Sprintf("seg%d.ts", i)
		pl.WriteString("#EXTINF:1.0,\n" + segName + "\n")
		cache[fixtureBase+segName] = enc
	}
	pl.WriteString("#EXT-X-ENDLIST\n")

	fc := &fixtureClient{
		calls: make(map[string]int),
		bodies: map[string]string{
			"media.m3u8": pl.String(),
			"key.bin":    string(key),
		},
	}
	client := &keyThrottleFixtureClient{
		fixtureClient: fc,
		keyFailures:   2, // fail first 2 waves, succeed on wave 3
		keyThrottle:   apperr.Wrap(apperr.CodeBlocked, "请求失败", errors.New("HTTP 403")),
	}
	sched := NewScheduler(4)
	sched.baseCooldown = 30 * time.Millisecond
	sched.maxCooldown = 80 * time.Millisecond
	sched.jitter = false
	defer sched.Close()

	item := resolve.Media{Slug: "cached-enc", Meta: map[string]any{
		"sources": map[string]any{"master": fixtureBase + "media.m3u8"},
	}}
	res, err := Run(context.Background(), client, item, Request{
		OutDir:    t.TempDir(),
		OutputKey: "cached-enc-task",
		Scheduler: sched,
		Jobs:      4,
		ReadCache: func(segURL string) ([]byte, bool) {
			b, ok := cache[segURL]
			return b, ok
		},
	}, nil)
	if err != nil {
		t.Fatalf("Run failed on transient key throttle for cached encrypted segments: %v", err)
	}
	requireDownloadedFile(t, res.File, want.String())
	if client.keyAttempts.Load() < 3 {
		t.Fatalf("keyAttempts = %d, want >= 3", client.keyAttempts.Load())
	}
}

func TestErrChainContainsJoinedErrors(t *testing.T) {
	joined404 := errors.Join(errors.New("other"), apperr.Wrap(apperr.CodeHTTPStatus, "请求失败", errors.New("HTTP 404")))
	if !isPlaylistMissingErr(joined404) {
		t.Fatal("expected isPlaylistMissingErr to match joined HTTP 404 error")
	}
	joined403 := errors.Join(errors.New("other"), apperr.Wrap(apperr.CodeHTTPStatus, "请求失败", errors.New("HTTP 403")))
	if !isThrottleErr(joined403) {
		t.Fatal("expected isThrottleErr to match joined HTTP 403 error")
	}
}

func TestRunEncryptedEmptySegmentJobsOneNoDeadlock(t *testing.T) {
	key := bytes.Repeat([]byte{0x33}, 16)
	const segCount = 100
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:1\n")
	pl.WriteString(`#EXT-X-KEY:METHOD=AES-128,URI="` + fixtureBase + `key.bin"` + "\n")
	bodies := map[string]string{
		"key.bin": string(key),
	}
	var want bytes.Buffer
	for i := range segCount {
		name := fmt.Sprintf("seg%d.ts", i)
		pl.WriteString("#EXTINF:1.0,\n" + name + "\n")
		if i == 0 {
			// Segment 0 returns an empty body before key is cached; must NOT deadlock at Jobs=1.
			bodies[name] = ""
			continue
		}
		plain := fmt.Appendf(nil, "enc-seg-%03d", i)
		want.Write(plain)
		bodies[name] = string(encryptAES128Test(t, plain, key, hls.IVFromSeq(uint64(i))))
	}
	pl.WriteString("#EXT-X-ENDLIST\n")
	bodies["media.m3u8"] = pl.String()

	fc := &fixtureClient{calls: make(map[string]int), bodies: bodies}
	sched := NewScheduler(1)
	defer sched.Close()

	item := resolve.Media{Slug: "enc-empty-j1", Meta: map[string]any{
		"sources": map[string]any{"master": fixtureBase + "media.m3u8"},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := Run(ctx, fc, item, Request{
		OutDir:    t.TempDir(),
		OutputKey: "enc-empty-j1",
		Scheduler: sched,
		Jobs:      1,
	}, nil)
	if err != nil {
		t.Fatalf("Run failed (possible deadlock or bad empty handling): %v", err)
	}
	if res.SkippedEmpty != 1 {
		t.Fatalf("SkippedEmpty = %d, want 1", res.SkippedEmpty)
	}
	requireDownloadedFile(t, res.File, want.String())
}

type blockingKeyClient struct {
	*fixtureClient
	keyStarted chan struct{}
	releaseKey chan struct{}
	segCalls   atomic.Int32
}

func (c *blockingKeyClient) Get(ctx context.Context, rawURL string, req transport.Request) ([]byte, error) {
	if strings.HasSuffix(rawURL, "key.bin") {
		select {
		case c.keyStarted <- struct{}{}:
		default:
		}
		select {
		case <-c.releaseKey:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if strings.HasSuffix(rawURL, ".ts") {
		c.segCalls.Add(1)
	}
	return c.fixtureClient.Get(ctx, rawURL, req)
}

func TestRunEncryptedSlowKeyNoUnboundedSegmentDownloads(t *testing.T) {
	key := bytes.Repeat([]byte{0x55}, 16)
	const segCount = 20
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:1\n")
	pl.WriteString(`#EXT-X-KEY:METHOD=AES-128,URI="` + fixtureBase + `key.bin"` + "\n")
	bodies := map[string]string{"key.bin": string(key)}
	var want bytes.Buffer
	for i := range segCount {
		name := fmt.Sprintf("seg%d.ts", i)
		pl.WriteString("#EXTINF:1.0,\n" + name + "\n")
		plain := fmt.Appendf(nil, "slow-key-seg-%02d", i)
		want.Write(plain)
		bodies[name] = string(encryptAES128Test(t, plain, key, hls.IVFromSeq(uint64(i))))
	}
	pl.WriteString("#EXT-X-ENDLIST\n")
	bodies["media.m3u8"] = pl.String()

	fc := &fixtureClient{calls: make(map[string]int), bodies: bodies}
	client := &blockingKeyClient{
		fixtureClient: fc,
		keyStarted:    make(chan struct{}, 1),
		releaseKey:    make(chan struct{}),
	}
	sched := NewScheduler(8)
	defer sched.Close()
	item := resolve.Media{Slug: "slow-key", Meta: map[string]any{
		"sources": map[string]any{"master": fixtureBase + "media.m3u8"},
	}}

	type runRes struct {
		res Result
		err error
	}
	done := make(chan runRes, 1)
	go func() {
		res, err := Run(context.Background(), client, item, Request{
			OutDir:    t.TempDir(),
			OutputKey: "slow-key",
			Scheduler: sched,
			Jobs:      8,
		}, nil)
		done <- runRes{res, err}
	}()

	select {
	case <-client.keyStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("key fetch did not start")
	}
	time.Sleep(40 * time.Millisecond)
	if got := client.segCalls.Load(); got != 0 {
		close(client.releaseKey)
		t.Fatalf("segments downloaded while key still pending = %d, want 0", got)
	}
	close(client.releaseKey)

	out := <-done
	if out.err != nil {
		t.Fatalf("Run: %v", out.err)
	}
	requireDownloadedFile(t, out.res.File, want.String())
}

func TestSchedulerCancelDoesNotInvokeOnCooldownAfterReturn(t *testing.T) {
	t.Parallel()
	sched := NewScheduler(1)
	sched.baseCooldown = 100 * time.Millisecond
	sched.maxCooldown = 100 * time.Millisecond
	sched.jitter = false
	defer sched.Close()

	// Task B holds the only slot.
	slotB, err := sched.Acquire(context.Background(), "task-b", "cdn.example", 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Task A queues on the same host with onCooldown guarded by returned flag.
	var returned atomic.Bool
	var lateCallback atomic.Bool
	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan error, 1)
	go func() {
		_, err := sched.Acquire(ctxA, "task-a", "cdn.example", 0, func() {
			if returned.Load() {
				lateCallback.Store(true)
			}
		})
		returned.Store(true)
		doneA <- err
	}()
	for {
		sched.mu.Lock()
		n := len(sched.waiters)
		sched.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	// Cancel Task A and wait until Acquire has returned, then Task B triggers throttle.
	cancelA()
	if err := <-doneA; !errors.Is(err, context.Canceled) {
		t.Fatalf("task-a Acquire = %v, want context.Canceled", err)
	}
	slotB.Release(OutcomeThrottle)
	time.Sleep(20 * time.Millisecond)
	if lateCallback.Load() {
		t.Fatal("onCooldown fired after Acquire had already returned")
	}
}

func TestRunProgressiveFMP4SchedulerCloseNoDeadlock(t *testing.T) {
	fc, item := newDownloadFixture("")
	segStarted := make(chan struct{}, 1)
	gate := &segmentGateClient{
		fixtureClient: fc,
		url:           fixtureBase + "seg0.m4s",
		started:       segStarted,
		release:       make(chan struct{}),
	}
	sched := NewScheduler(1)

	done := make(chan error, 1)
	go func() {
		_, err := Run(context.Background(), gate, item, Request{
			OutDir:       t.TempDir(),
			OutputKey:    "prog-close",
			Scheduler:    sched,
			Jobs:         1,
			OnStageReady: func(string) {},
		}, nil)
		done <- err
	}()

	select {
	case <-segStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("seg0 never started")
	}
	// Close scheduler while seg0 is in-flight; once seg0 completes, seg1's Acquire returns Canceled
	// and progressive pumpFMP4 MUST terminate instead of deadlocking.
	sched.Close()
	close(gate.release)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("progressive fMP4 Run deadlocked after Scheduler.Close()")
	}
}

func TestRunInitWaitsHostCooldown(t *testing.T) {
	t.Parallel()
	fc, item := newDownloadFixture("")
	sched := NewScheduler(4)
	sched.baseCooldown = 60 * time.Millisecond
	sched.maxCooldown = 60 * time.Millisecond
	sched.jitter = false
	defer sched.Close()

	// Put fixture host into cooldown before starting fMP4 Run.
	sl, err := sched.Acquire(context.Background(), "other-task", "video.example.invalid", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	sl.Release(OutcomeThrottle)

	started := time.Now()
	var sawCooldown atomic.Bool
	if _, err := Run(context.Background(), fc, item, Request{
		OutDir:    t.TempDir(),
		OutputKey: "init-cool",
		Scheduler: sched,
		Jobs:      2,
		Limit:     1,
	}, func(p Progress) {
		if p.Message == "源站限流，重试中" {
			sawCooldown.Store(true)
		}
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 45*time.Millisecond {
		t.Fatalf("fMP4 init did not wait for host cooldown: elapsed=%v", elapsed)
	}
	if !sawCooldown.Load() {
		t.Fatal("expected cooldown status message while waiting for init.mp4 host cooldown")
	}
}

func TestRunSharedCacheDoesNotResetNetworkFailureStreak(t *testing.T) {
	t.Parallel()
	fixture, item, _ := tsDownloadFixture(60)
	netErr := errors.New("upstream broken")
	client := failingSegmentClient{fixtureClient: fixture, failures: make(map[string]int), err: netErr}
	cache := make(map[string][]byte)
	for i := range 60 {
		name := fmt.Sprintf("seg%d.ts", i)
		if i%2 == 0 {
			cache[fixtureBase+name] = []byte(fixture.bodies[name])
		} else {
			client.failures[name] = 1
		}
	}
	_, err := Run(context.Background(), client, item, Request{
		OutDir: t.TempDir(),
		Jobs:   1,
		ReadCache: func(segURL string) ([]byte, bool) {
			b, ok := cache[segURL]
			return b, ok
		},
	}, nil)
	if !errors.Is(err, netErr) {
		t.Fatalf("Run error = %v, want %v", err, netErr)
	}
	// With Jobs=1 (breakerThreshold=16), interleaved cache hits must NOT reset consecutiveFails,
	// so network calls should stop right at 16 instead of trying all 30 odd segments.
	netCalls := 0
	for i := 1; i < 60; i += 2 {
		netCalls += fixture.calls[fmt.Sprintf("seg%d.ts", i)]
	}
	if netCalls != 16 {
		t.Fatalf("network segment calls = %d, want 16 (shared cache hits reset failure streak)", netCalls)
	}
}
