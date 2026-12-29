package download

import (
	"context"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultGlobalJobs     = 16
	defaultBaseCooldown   = 3 * time.Second
	defaultMaxCooldown    = 30 * time.Second
	defaultRecoverStep    = 16
	defaultHostIdleTTL    = 5 * time.Minute
	minThrottledHostLimit = 2
)

// SlotOutcome 表示一次分片网络请求结束后的调度反馈。
type SlotOutcome int

const (
	OutcomeNeutral SlotOutcome = iota
	OutcomeOK
	OutcomeThrottle
)

type hostState struct {
	inFlight      int
	limit         int // 0 表示不额外限制（直接受 globalLimit 约束）
	successStreak int
	cleanStreak   int // 当前波次冷却结束后的连续成功数，用于衰减 cooldownLevel
	cooldownUntil time.Time
	cooldownLevel int
	waveEpoch     uint64
	lastActive    time.Time
	timer         *time.Timer
	timerUntil    time.Time
	timerGen      uint64
}

type slotWaiter struct {
	seq        uint64
	taskKey    string
	host       string
	localCap   int
	ready      chan struct{}
	cooldownCh chan struct{}
	granted    bool
	closed     bool
	epoch      uint64
	notified   bool
}

// Scheduler 是全局分片下载并发调度器：
//   - 用单一全局并发上限（对应配置 download.jobs）控制全进程分片并发，支持热更新；
//   - 多任务间按「最少在飞分片优先 + FIFO」公平分配槽位；
//   - 正常情况不加额外单域名限制；仅当某 Host 出现 403/429/503 或超时风控时，
//     按 AIMD 对该 Host 临时减半并发并进入共享冷却，稳定后逐步恢复。
type Scheduler struct {
	mu           sync.Mutex
	closed       bool
	globalLimit  int
	inFlight     int
	seq          uint64
	waveSeq      uint64
	taskInFlight map[string]int
	hosts        map[string]*hostState
	waiters      []*slotWaiter

	baseCooldown time.Duration
	maxCooldown  time.Duration
	recoverStep  int
	hostIdleTTL  time.Duration
	jitter       bool
}

// NewScheduler 创建一个全局分片并发调度器。
func NewScheduler(globalLimit int) *Scheduler {
	if globalLimit <= 0 {
		globalLimit = defaultGlobalJobs
	}
	return &Scheduler{
		globalLimit:  globalLimit,
		taskInFlight: make(map[string]int),
		hosts:        make(map[string]*hostState),
		baseCooldown: defaultBaseCooldown,
		maxCooldown:  defaultMaxCooldown,
		recoverStep:  defaultRecoverStep,
		hostIdleTTL:  defaultHostIdleTTL,
		jitter:       true,
	}
}

// SetLimit 热更新全局并发上限；调大时立即唤醒等待中的任务，调小时等待在飞请求自然回落。
func (s *Scheduler) SetLimit(globalLimit int) {
	if s == nil {
		return
	}
	if globalLimit <= 0 {
		globalLimit = 1
	}
	s.mu.Lock()
	s.globalLimit = globalLimit
	now := time.Now()
	for host, h := range s.hosts {
		if h.limit >= s.globalLimit {
			h.limit = 0
		}
		s.gcHostLocked(host, h, now)
	}
	if !s.closed {
		s.dispatchLocked(now)
	}
	s.mu.Unlock()
}

// Limit 返回当前全局并发上限。
func (s *Scheduler) Limit() int {
	if s == nil {
		return defaultGlobalJobs
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.globalLimit
}

// Close 标记调度器关闭、停止全部冷却定时器并唤醒所有等待中的协程，防止退出后死锁或残留定时器。
func (s *Scheduler) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	for _, h := range s.hosts {
		h.timerGen++
		h.cooldownUntil = time.Time{}
		if h.timer != nil {
			h.timer.Stop()
			h.timer = nil
			h.timerUntil = time.Time{}
		}
	}
	waiters := s.waiters
	s.waiters = nil
	for _, w := range waiters {
		w.closed = true
		close(w.ready)
	}
	s.mu.Unlock()
}

// Slot 代表已获得的一个分片网络下载槽位；Release 幂等。
type Slot struct {
	s        *Scheduler
	taskKey  string
	host     string
	epoch    uint64
	released atomic.Bool
}

// Release 归还槽位并上报请求结果；若 outcome == OutcomeThrottle，返回当前 Host 的风控波次编号。
func (sl *Slot) Release(outcome SlotOutcome) uint64 {
	if sl == nil || sl.s == nil {
		return 0
	}
	if !sl.released.CompareAndSwap(false, true) {
		return 0
	}
	return sl.s.release(sl.taskKey, sl.host, sl.epoch, outcome)
}

// Acquire 为指定任务与目标 Host 申请一个全局分片下载槽位。
// localCap > 0 时额外限制单任务在飞并发（如尾轮补下重试）；<= 0 表示仅受全局上限与 Host AIMD 约束。
// 若目标 Host 正处于风控冷却中，会在等待前触发一次 onCooldown 回调。
func (s *Scheduler) Acquire(ctx context.Context, taskKey, host string, localCap int, onCooldown func()) (*Slot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	host = normalizeHost(host)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, context.Canceled
	}
	now := time.Now()
	if h := s.hosts[host]; h != nil {
		s.decayIdleHostLocked(h, now)
	}
	if s.canGrantImmediateLocked(now, taskKey, host, localCap) {
		epoch := s.grantDirectLocked(taskKey, host, now)
		s.mu.Unlock()
		return &Slot{s: s, taskKey: taskKey, host: host, epoch: epoch}, nil
	}

	inCooldown := false
	if h := s.hosts[host]; h != nil && now.Before(h.cooldownUntil) {
		inCooldown = true
		s.armCooldownTimerLocked(host, h, now)
	}

	s.seq++
	var cooldownCh chan struct{}
	if onCooldown != nil {
		cooldownCh = make(chan struct{}, 1)
	}
	w := &slotWaiter{
		seq:        s.seq,
		taskKey:    taskKey,
		host:       host,
		localCap:   localCap,
		ready:      make(chan struct{}),
		cooldownCh: cooldownCh,
		notified:   inCooldown,
	}
	s.waiters = append(s.waiters, w)
	s.dispatchLocked(now)
	grantedNow := w.granted
	grantedEpoch := w.epoch
	s.mu.Unlock()

	if grantedNow {
		if ctx.Err() != nil {
			s.release(taskKey, host, grantedEpoch, OutcomeNeutral)
			return nil, ctx.Err()
		}
		return &Slot{s: s, taskKey: taskKey, host: host, epoch: grantedEpoch}, nil
	}

	if inCooldown && onCooldown != nil && ctx.Err() == nil {
		onCooldown()
	}

	for {
		select {
		case <-w.ready:
			if w.closed || !w.granted {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, context.Canceled
			}
			if ctx.Err() != nil {
				s.release(taskKey, host, w.epoch, OutcomeNeutral)
				return nil, ctx.Err()
			}
			return &Slot{s: s, taskKey: taskKey, host: host, epoch: w.epoch}, nil
		case <-w.cooldownCh:
			if ctx.Err() == nil && onCooldown != nil {
				onCooldown()
			}
		case <-ctx.Done():
			s.mu.Lock()
			if w.granted {
				epoch := w.epoch
				s.mu.Unlock()
				s.release(taskKey, host, epoch, OutcomeNeutral)
				return nil, ctx.Err()
			}
			s.removeWaiterLocked(w)
			if h := s.hosts[host]; h != nil {
				s.gcHostLocked(host, h, time.Now())
			}
			s.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (s *Scheduler) release(taskKey, host string, slotEpoch uint64, outcome SlotOutcome) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if s.inFlight > 0 {
		s.inFlight--
	}
	if n := s.taskInFlight[taskKey] - 1; n > 0 {
		s.taskInFlight[taskKey] = n
	} else {
		delete(s.taskInFlight, taskKey)
	}

	var waveEpoch uint64
	if h := s.hosts[host]; h != nil {
		if h.inFlight > 0 {
			h.inFlight--
		}
		h.lastActive = now
		switch outcome {
		case OutcomeOK:
			if !now.Before(h.cooldownUntil) && slotEpoch == h.waveEpoch {
				step := s.recoverStep
				if step <= 0 {
					step = defaultRecoverStep
				}
				if h.cooldownLevel > 0 {
					h.cleanStreak++
					resetNeed := min(step, 4)
					if resetNeed < 1 {
						resetNeed = 1
					}
					if h.cleanStreak >= resetNeed {
						h.cooldownLevel = 0
						h.cleanStreak = 0
					}
				}
				if h.limit > 0 {
					h.successStreak++
					if h.successStreak >= step {
						h.successStreak = 0
						h.limit++
						if h.limit >= s.globalLimit {
							h.limit = 0
						}
					}
				}
			}
		case OutcomeThrottle:
			if !now.Before(h.cooldownUntil) && slotEpoch == h.waveEpoch {
				// 新的风控波次：AIMD 减半并发 + 进入共享冷却窗口。
				s.waveSeq++
				h.waveEpoch = s.waveSeq
				h.cooldownLevel++
				h.successStreak = 0
				h.cleanStreak = 0
				cur := h.limit
				if cur <= 0 || cur > s.globalLimit {
					cur = s.globalLimit
				}
				nextLimit := cur / 2
				if nextLimit < minThrottledHostLimit {
					nextLimit = minThrottledHostLimit
				}
				if nextLimit < s.globalLimit {
					h.limit = nextLimit
				} else {
					h.limit = 0
				}
				h.cooldownUntil = now.Add(s.cooldownDurationLocked(h.cooldownLevel))
				s.armCooldownTimerLocked(host, h, now)
				for _, w := range s.waiters {
					if w.host == host && !w.notified && w.cooldownCh != nil {
						w.notified = true
						select {
						case w.cooldownCh <- struct{}{}:
						default:
						}
					}
				}
			}
			waveEpoch = h.waveEpoch
		}
		s.gcHostLocked(host, h, now)
	}
	if len(s.hosts) > 32 {
		s.sweepIdleHostsLocked(now)
	}

	if !s.closed {
		s.dispatchLocked(now)
	}
	return waveEpoch
}

func (s *Scheduler) canGrantImmediateLocked(now time.Time, taskKey, host string, localCap int) bool {
	if len(s.waiters) > 0 || s.inFlight >= s.globalLimit {
		return false
	}
	if localCap > 0 && s.taskInFlight[taskKey] >= localCap {
		return false
	}
	return s.hostAllowsLocked(now, host)
}

func (s *Scheduler) hostAllowsLocked(now time.Time, host string) bool {
	h := s.hosts[host]
	if h == nil {
		return true
	}
	if now.Before(h.cooldownUntil) {
		return false
	}
	if h.limit > 0 && h.inFlight >= h.limit {
		return false
	}
	return true
}

func (s *Scheduler) grantDirectLocked(taskKey, host string, now time.Time) uint64 {
	s.inFlight++
	s.taskInFlight[taskKey]++
	h := s.hostStateLocked(host)
	s.decayIdleHostLocked(h, now)
	h.inFlight++
	h.lastActive = now
	return h.waveEpoch
}

func (s *Scheduler) dispatchLocked(now time.Time) {
	if s.closed {
		return
	}
	for s.inFlight < s.globalLimit && len(s.waiters) > 0 {
		bestIdx := -1
		var bestInFlight int
		var bestSeq uint64
		for i, w := range s.waiters {
			if w.localCap > 0 && s.taskInFlight[w.taskKey] >= w.localCap {
				continue
			}
			if h := s.hosts[w.host]; h != nil {
				s.decayIdleHostLocked(h, now)
				if now.Before(h.cooldownUntil) {
					s.armCooldownTimerLocked(w.host, h, now)
					continue
				}
			}
			if !s.hostAllowsLocked(now, w.host) {
				continue
			}
			tf := s.taskInFlight[w.taskKey]
			if bestIdx < 0 || tf < bestInFlight || (tf == bestInFlight && w.seq < bestSeq) {
				bestIdx = i
				bestInFlight = tf
				bestSeq = w.seq
			}
		}
		if bestIdx < 0 {
			break
		}
		w := s.waiters[bestIdx]
		s.waiters = append(s.waiters[:bestIdx], s.waiters[bestIdx+1:]...)
		w.epoch = s.grantDirectLocked(w.taskKey, w.host, now)
		w.granted = true
		close(w.ready)
	}
}

func (s *Scheduler) removeWaiterLocked(target *slotWaiter) {
	for i, w := range s.waiters {
		if w == target {
			s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
			return
		}
	}
}

func (s *Scheduler) hostStateLocked(host string) *hostState {
	h := s.hosts[host]
	if h == nil {
		h = &hostState{}
		s.hosts[host] = h
	}
	return h
}

func (s *Scheduler) armCooldownTimerLocked(host string, h *hostState, now time.Time) {
	if s.closed {
		return
	}
	d := h.cooldownUntil.Sub(now)
	if d <= 0 {
		return
	}
	if h.timer != nil && h.timerUntil.Equal(h.cooldownUntil) {
		return
	}
	if h.timer != nil {
		h.timer.Stop()
	}
	h.timerGen++
	gen := h.timerGen
	h.timerUntil = h.cooldownUntil
	h.timer = time.AfterFunc(d, func() {
		s.mu.Lock()
		if !s.closed {
			if cur := s.hosts[host]; cur == h && cur.timerGen == gen {
				cur.timer = nil
				cur.timerUntil = time.Time{}
				now := time.Now()
				s.dispatchLocked(now)
				s.gcHostLocked(host, cur, now)
			}
		}
		s.mu.Unlock()
	})
}

func (s *Scheduler) cooldownDurationLocked(level int) time.Duration {
	base := s.baseCooldown
	if base <= 0 {
		base = defaultBaseCooldown
	}
	maxD := s.maxCooldown
	if maxD < base {
		maxD = base
	}
	d := base
	for i := 1; i < level && d < maxD; i++ {
		if d > maxD/2 {
			d = maxD
			break
		}
		d *= 2
	}
	if d > maxD {
		d = maxD
	}
	if s.jitter && d >= 50*time.Millisecond {
		// ±20% 抖动，避免多任务同时醒来产生尖峰
		span := int64(d / 5)
		delta := rand.Int64N(span*2+1) - span
		d += time.Duration(delta)
	}
	return d
}

func (s *Scheduler) decayIdleHostLocked(h *hostState, now time.Time) {
	if h == nil || h.inFlight > 0 || h.lastActive.IsZero() {
		return
	}
	ttl := s.hostIdleTTL
	if ttl <= 0 {
		ttl = defaultHostIdleTTL
	}
	if !now.Before(h.cooldownUntil) && now.Sub(h.lastActive) >= ttl {
		h.limit = 0
		h.cooldownLevel = 0
		h.successStreak = 0
		h.cleanStreak = 0
	}
}

func (s *Scheduler) sweepIdleHostsLocked(now time.Time) {
	for host, h := range s.hosts {
		s.gcHostLocked(host, h, now)
	}
}

func (s *Scheduler) gcHostLocked(host string, h *hostState, now time.Time) {
	if h.inFlight > 0 || h.timer != nil || now.Before(h.cooldownUntil) {
		return
	}
	s.decayIdleHostLocked(h, now)
	if h.limit > 0 || h.cooldownLevel > 0 {
		return
	}
	for _, w := range s.waiters {
		if w.host == host {
			return
		}
	}
	delete(s.hosts, host)
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSpace(host))
}
