// Package task 维护下载任务模型与并发闸门调度。
package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redcontritio/papaya-down/internal/resolve"
)

const (
	playHalfLifeMs = float64(7 * 24 * time.Hour / time.Millisecond)
	playDebounceMs = int64(10 * time.Second / time.Millisecond)
)

// Status 是任务状态。
type Status string

const (
	StatusQueued  Status = "queued"
	StatusRunning Status = "running"
	StatusPaused  Status = "paused"
	StatusDone    Status = "done"
	StatusError   Status = "error"
)

// Task 是一个下载任务。Meta 不落 JSON，留给下载器使用。
type Task struct {
	ID        string     `json:"id"`
	PartsKey  string     `json:"parts_key,omitempty"`
	URL       string     `json:"url"`
	Title     string     `json:"title"`
	Code      string     `json:"code,omitempty"`
	Slug      string     `json:"slug"`
	Provider  string     `json:"provider"`
	Kind      string     `json:"kind"`
	Cover     string     `json:"cover,omitempty"`
	Layout        string     `json:"layout,omitempty"`
	Quality       string     `json:"quality"`
	StrictQuality bool       `json:"strict_quality,omitempty"`
	StreamKey     string     `json:"stream_key,omitempty"`
	StreamLabel   string     `json:"stream_label,omitempty"`
	Jobs          int        `json:"jobs"`
	Limit     int        `json:"limit"`
	Metadata  bool       `json:"metadata"`
	NFO       bool       `json:"nfo"`
	Remux     bool       `json:"remux"`
	Transcode string     `json:"transcode"`
	KeepParts bool       `json:"keep_parts"`
	Status    Status     `json:"status"`
	Phase     string     `json:"phase"`
	Message   string     `json:"message"`
	Done      int        `json:"done"`
	Total     int        `json:"total"`
	Bytes     int64      `json:"bytes"`
	Speed     float64    `json:"speed"`
	ETA       float64    `json:"eta,omitempty"`
	Cached    int        `json:"cached"`
	OutDir    string     `json:"outdir,omitempty"`
	Out       string     `json:"out,omitempty"`
	TargetOut string     `json:"target_out,omitempty"`
	Folder    string     `json:"folder,omitempty"`
	Size      int64      `json:"size,omitempty"`
	Error        string     `json:"error,omitempty"`
	MetaFiles    []string   `json:"meta_files,omitempty"`
	RefMetaFiles []string   `json:"ref_meta_files,omitempty"`
	Created      time.Time  `json:"created"`
	Finished   *time.Time `json:"finished,omitempty"`
	Priority   int64      `json:"priority,omitempty"`
	AutoResume bool       `json:"auto_resume"`
	PlayScore  float64    `json:"play_score,omitempty"`
	LastPlayed int64      `json:"last_played_at,omitempty"`

	// Media 是 resolve 结果的快照（JSON 原样保存），重启后续传/重试不再重新解析。
	Media       json.RawMessage `json:"media,omitempty"`
	Meta        map[string]any  `json:"-"`
	finishedRun  chan struct{}
	removing     bool
	yielding     bool
	userPaused   bool
	slotReleased bool
}

// Progress 是下载器上报的一次进度快照。
type Progress struct {
	Phase   string
	Message string
	Done    int
	Total   int
	Cached  int
	Bytes   int64
	Speed   float64
	ETA     float64
	Out     string
}

// Result 是下载器跑完一个任务的结果。
type Result struct {
	File         string
	Folder       string
	Size         int64
	MetaFiles    []string
	RefMetaFiles []string
	Err          error
	// Interrupted 表示"分片没下完"，任务标记为 paused，可续传。
	Interrupted bool
}

// Runner 执行一个任务；必须响应 ctx 取消。
type Runner func(ctx context.Context, t *Task) Result

// Manager 管理任务与 max_tasks 闸门。
type Manager struct {
	mu                  sync.RWMutex
	cleanupMu           sync.Mutex
	tasks               map[string]*Task
	cancels             map[string]context.CancelFunc
	runner              Runner
	limit               func() int
	activeRunners       int
	postDownloadRunners int
	minFreeGB           atomic.Int64

	saveMu              sync.Mutex
	persistPath         string
	rev                 uint64
	savedRev            uint64
	lastProgressPersist time.Time
	stopping            bool
	wg                  sync.WaitGroup
	stopOnce            sync.Once
	stopCh              chan struct{}
}

// New 创建管理器；limit 动态返回同时运行上限。
func New(limit func() int) *Manager {
	if limit == nil {
		limit = func() int { return 2 }
	}
	return &Manager{
		tasks:               map[string]*Task{},
		cancels:             map[string]context.CancelFunc{},
		limit:               limit,
		lastProgressPersist: time.Now(),
		stopCh:              make(chan struct{}),
	}
}

func (m *Manager) SetMinFreeGB(reserve int) {
	m.minFreeGB.Store(int64(reserve))
}

func (m *Manager) MinFreeGB() int {
	return int(m.minFreeGB.Load())
}

// SetRunner 注入下载执行器。
func (m *Manager) SetRunner(r Runner) {
	m.mu.Lock()
	m.runner = r
	m.mu.Unlock()
}

// NewID 生成短任务 id。
func NewID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// AddUnique 在 Manager 锁内原子查重并入队：若 check 返回非空原因则不入队并返回已存在任务。
func (m *Manager) AddUnique(t *Task, check func(existing Task) (reason string, prefer bool)) (*Task, Task, string) {
	if t.ID == "" {
		t.ID = NewID()
	}
	if t.Created.IsZero() {
		t.Created = time.Now()
	}
	if t.Status == "" {
		t.Status = StatusQueued
	}
	if t.Phase == "" {
		t.Phase = "queued"
	}
	m.cleanupMu.Lock()
	defer m.cleanupMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopping {
		return nil, Task{}, "服务正在退出"
	}
	if check != nil {
		var dup Task
		var dupReason string
		hasDup := false
		for _, existing := range m.tasks {
			if existing.removing {
				continue
			}
			reason, prefer := check(*existing)
			if reason == "" {
				continue
			}
			if !hasDup || prefer {
				dup = *existing
				dupReason = reason
				hasDup = true
				if prefer {
					break
				}
			}
		}
		if hasDup {
			return nil, dup, dupReason
		}
	}
	if current := m.tasks[t.ID]; !m.stopping && (current == nil || !current.removing) {
		m.tasks[t.ID] = t
		m.rev++
	}
	return t, Task{}, ""
}

// Add 入队一个任务。
func (m *Manager) Add(t *Task) *Task {
	if t.ID == "" {
		t.ID = NewID()
	}
	if t.Created.IsZero() {
		t.Created = time.Now()
	}
	if t.Status == "" {
		t.Status = StatusQueued
	}
	if t.Phase == "" {
		t.Phase = "queued"
	}
	m.cleanupMu.Lock()
	defer m.cleanupMu.Unlock()
	m.mu.Lock()
	if current := m.tasks[t.ID]; !m.stopping && (current == nil || !current.removing) {
		m.tasks[t.ID] = t
		m.rev++
	}
	m.mu.Unlock()
	return t
}

// List 返回按创建时间升序排列的任务副本（同时间戳按 ID 兜底，避免 map 遍历顺序抖动）。
func (m *Manager) List() []Task {
	m.mu.RLock()
	out := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, *t)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return taskCreatedBefore(&out[i], &out[j])
	})
	return out
}

func taskCreatedBefore(a, b *Task) bool {
	if a.Created.Equal(b.Created) {
		return a.ID < b.ID
	}
	return a.Created.Before(b.Created)
}

func taskQueueBefore(a, b *Task) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	return taskCreatedBefore(a, b)
}

// Get 取任务副本。
func (m *Manager) Get(id string) (Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	if !ok {
		return Task{}, false
	}
	return *t, true
}

func (m *Manager) HasOtherTaskOutput(id, outPath string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for otherID, t := range m.tasks {
		if otherID != id && t.Out == outPath {
			return true
		}
	}
	return false
}

func (m *Manager) PublishFinalOutput(t *Task, out string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks[t.ID] == t && t.Status == StatusRunning {
		t.Out = out
		t.TargetOut = out
		m.rev++
	}
}

// Stats 是任务状态计数。
type Stats struct {
	Running int `json:"running"`
	Queued  int `json:"queued"`
	Paused  int `json:"paused"`
	Done    int `json:"done"`
	Error   int `json:"error"`
	Total   int `json:"total"`
}

// StatsOf 统计各状态数量。
func (m *Manager) StatsOf() Stats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var s Stats
	for _, t := range m.tasks {
		s.Total++
		switch t.Status {
		case StatusRunning:
			s.Running++
		case StatusQueued:
			s.Queued++
		case StatusPaused:
			s.Paused++
		case StatusDone:
			s.Done++
		case StatusError:
			s.Error++
		}
	}
	return s
}

// Remove 删除任务；运行中的先取消。
func (m *Manager) Remove(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.removeLocked(id)
}

func (m *Manager) removeLocked(id string) bool {
	t, ok := m.tasks[id]
	if !ok || t.removing {
		return false
	}
	if cancel, ok := m.cancels[id]; ok {
		cancel()
		delete(m.cancels, id)
	}
	delete(m.tasks, id)
	m.rev++
	return true
}

func (m *Manager) RemoveWithCleanup(id string, cleanup func(removed Task, remaining []Task) error) (bool, error) {
	m.mu.Lock()
	t := m.tasks[id]
	if t == nil || t.removing {
		m.mu.Unlock()
		return false, nil
	}
	t.removing = true
	finished := t.finishedRun
	if cancel := m.cancels[id]; cancel != nil {
		cancel()
	}
	m.mu.Unlock()
	if finished != nil {
		<-finished
	}

	m.cleanupMu.Lock()
	defer m.cleanupMu.Unlock()

	m.mu.RLock()
	cur := m.tasks[id]
	if cur != t {
		m.mu.RUnlock()
		return false, nil
	}
	removedCopy := *cur
	remaining := make([]Task, 0, len(m.tasks)-1)
	for otherID, other := range m.tasks {
		if otherID != id {
			remaining = append(remaining, *other)
		}
	}
	m.mu.RUnlock()

	var err error
	if cleanup != nil {
		err = cleanup(removedCopy, remaining)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks[id] != t {
		return false, err
	}
	t.removing = false
	if err != nil {
		return false, err
	}
	m.removeLocked(id)
	return true, nil
}

func (m *Manager) ClearDone() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for id, t := range m.tasks {
		if t.Status == StatusDone && !t.removing {
			delete(m.tasks, id)
			count++
		}
	}
	if count > 0 {
		m.rev++
	}
	return count
}

// Cancel 暂停任务。排队中的直接标记已暂停；运行中的发取消信号并保留进度。
func (m *Manager) Cancel(id string) error {
	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("任务不存在")
	}
	switch t.Status {
	case StatusRunning:
		t.userPaused = true
		t.AutoResume = false
		if cancel, ok := m.cancels[id]; ok {
			cancel()
		}
		t.Message = "正在暂停…"
	case StatusQueued:
		t.Status = StatusPaused
		t.Phase = "paused"
		t.AutoResume = false
		t.Message = "已暂停"
		t.Speed = 0
		t.ETA = 0
		now := time.Now()
		t.Finished = &now
	default:
		m.mu.Unlock()
		return errors.New("任务已结束，无法暂停")
	}
	m.rev++
	m.mu.Unlock()
	return nil
}

// Retry 把结束的任务重新排队。
func (m *Manager) Retry(id string) error {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return errors.New("服务正在退出")
	}
	t, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("任务不存在")
	}
	if t.Status == StatusRunning || t.removing {
		m.mu.Unlock()
		return errors.New("任务正在运行")
	}
	m.retryLocked(t)
	m.mu.Unlock()
	m.Pump()
	return nil
}

// Prioritize 将任务置顶到最高优先级；并发已满时无损抢占优先级最低的运行中任务回队列。
func (m *Manager) Prioritize(id string) error {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return errors.New("服务正在退出")
	}
	t, ok := m.tasks[id]
	if !ok || t.removing {
		m.mu.Unlock()
		return errors.New("任务不存在")
	}
	if t.Status == StatusDone {
		m.mu.Unlock()
		return errors.New("任务已完成")
	}
	var maxPriority int64
	for _, cur := range m.tasks {
		if cur.Priority > maxPriority {
			maxPriority = cur.Priority
		}
	}
	t.Priority = maxPriority + 1
	if t.Status == StatusRunning {
		m.rev++
		m.mu.Unlock()
		return nil
	}
	if t.Status != StatusQueued {
		m.retryLocked(t)
	} else {
		m.rev++
	}
	t.Message = "排队中"

	maxLimit := max(1, m.limit())
	var running []*Task
	for _, cur := range m.tasks {
		if cur.Status == StatusRunning && !cur.removing && !cur.yielding && !cur.slotReleased && m.cancels[cur.ID] != nil {
			running = append(running, cur)
		}
	}
	if len(running) >= maxLimit {
		sort.Slice(running, func(i, j int) bool { return taskQueueBefore(running[i], running[j]) })
		for i := len(running) - 1; i >= 0; i-- {
			victim := running[i]
			if isPostDownloadPhase(victim.Phase) {
				continue
			}
			victim.yielding = true
			victim.Message = "排队中"
			m.rev++
			m.cancels[victim.ID]()
			break
		}
	}
	m.mu.Unlock()
	m.Pump()
	return nil
}

func (m *Manager) retryLocked(t *Task) {
	t.Status = StatusQueued
	t.Phase = "queued"
	t.AutoResume = false
	t.Message = "排队中"
	t.Error = ""
	t.Speed = 0
	t.ETA = 0
	t.Finished = nil
	m.rev++
}

func (m *Manager) RetryFailed() int {
	m.mu.Lock()
	count := 0
	if !m.stopping {
		for _, t := range m.tasks {
			if t.removing {
				continue
			}
			if t.Status == StatusError {
				m.retryLocked(t)
				count++
			}
		}
	}
	m.mu.Unlock()
	m.Pump()
	return count
}

// PauseAll 原子暂停全部运行中与排队中任务（锁内先将 queued 全部标记为 paused，避免运行中任务退出时触发队首启动）。
func (m *Manager) PauseAll() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	now := time.Now()
	for _, t := range m.tasks {
		if t.removing {
			continue
		}
		switch t.Status {
		case StatusQueued:
			ts := now
			t.Status = StatusPaused
			t.Phase = "paused"
			t.AutoResume = false
			t.Message = "已暂停"
			t.Speed = 0
			t.ETA = 0
			t.Finished = &ts
			m.rev++
			count++
		case StatusRunning:
			if t.userPaused {
				continue
			}
			t.userPaused = true
			t.AutoResume = false
			t.Message = "正在暂停…"
			if cancel, ok := m.cancels[t.ID]; ok {
				cancel()
			}
			m.rev++
			count++
		}
	}
	return count
}

// ResumeAll 将全部已暂停任务重新排队并触发调度（不触碰 error 失败任务）。
func (m *Manager) ResumeAll() int {
	m.mu.Lock()
	count := 0
	if !m.stopping {
		for _, t := range m.tasks {
			if t.removing || t.Status != StatusPaused {
				continue
			}
			m.retryLocked(t)
			count++
		}
	}
	m.mu.Unlock()
	if count > 0 {
		m.Pump()
	}
	return count
}

// RecordPlay 按 7 天半衰期 Frecency 记录一次任务播放，用于已完成分组内自动排序。
func (m *Manager) RecordPlay(id string) error {
	return m.recordPlayAt(id, time.Now().UnixMilli())
}

func (m *Manager) recordPlayAt(id string, nowMs int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok || t.removing {
		return errors.New("任务不存在")
	}
	if t.LastPlayed > 0 && nowMs < t.LastPlayed {
		nowMs = t.LastPlayed
	}
	if t.PlayScore > 0 && t.LastPlayed > 0 && nowMs-t.LastPlayed < playDebounceMs {
		t.LastPlayed = nowMs
		m.rev++
		return nil
	}
	decayed := 0.0
	if t.PlayScore > 0 && !math.IsNaN(t.PlayScore) && !math.IsInf(t.PlayScore, 0) {
		if t.LastPlayed > 0 && nowMs > t.LastPlayed {
			decayed = t.PlayScore * math.Exp2(-float64(nowMs-t.LastPlayed)/playHalfLifeMs)
		} else {
			decayed = t.PlayScore
		}
	}
	t.PlayScore = decayed + 1.0
	t.LastPlayed = nowMs
	m.rev++
	return nil
}

// ResumePaused 把因上次中断而暂停且保留 media 快照的任务重新排队并触发调度。
func (m *Manager) ResumePaused() int {
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return 0
	}
	resumed := 0
	for _, t := range m.tasks {
		if t.removing || t.Status != StatusPaused || !t.AutoResume || len(t.Media) == 0 {
			continue
		}
		t.Status = StatusQueued
		t.Phase = "queued"
		t.AutoResume = false
		t.Message = "排队中"
		t.Error = ""
		t.Speed = 0
		t.ETA = 0
		t.Finished = nil
		resumed++
	}
	if resumed > 0 {
		m.rev++
	}
	m.mu.Unlock()
	if resumed > 0 {
		m.Pump()
	}
	return resumed
}

// Update 在锁内修改任务。
func (m *Manager) Update(id string, fn func(*Task)) {
	m.mu.Lock()
	if t, ok := m.tasks[id]; ok {
		fn(t)
		m.rev++
	}
	m.mu.Unlock()
}

func isPostDownloadPhase(phase string) bool {
	switch phase {
	case "finalize", "remux", "transcode", "meta", "upload":
		return true
	default:
		return false
	}
}

// Report 更新进度字段；Total==0 且非 incomplete 阶段（如 probe/finalize/remux）保留已有段数与字节数。
// 当任务进入封装/转码/写元数据/上传等后处理阶段时，立即释放下载并发额度并触发 Pump。
// 仅在关键持久状态变化（Phase/Status/Out/Total）或下载中距上次持久进度 >=30s 时递增落盘版本。
func (m *Manager) Report(id string, p Progress) {
	released := false
	m.mu.Lock()
	if t, ok := m.tasks[id]; ok {
		prevPhase := t.Phase
		prevStatus := t.Status
		prevOut := t.Out
		prevTotal := t.Total

		if p.Phase != "" {
			t.Phase = p.Phase
		}
		if p.Message != "" {
			t.Message = p.Message
		}
		if p.Total > 0 || p.Phase == "incomplete" {
			t.Done = p.Done
			t.Total = p.Total
			t.Cached = p.Cached
			t.Bytes = p.Bytes
		}
		t.Speed = p.Speed
		t.ETA = p.ETA
		if p.Out != "" {
			t.Out = p.Out
		}
		if t.Status == StatusRunning && !t.slotReleased && isPostDownloadPhase(p.Phase) {
			t.slotReleased = true
			if m.activeRunners > 0 {
				m.activeRunners--
			}
			m.postDownloadRunners++
			released = true
		}
		durableChanged := t.Phase != prevPhase || t.Status != prevStatus || t.Out != prevOut || t.Total != prevTotal
		if durableChanged {
			m.rev++
			if t.Phase == "download" {
				m.lastProgressPersist = time.Now()
			}
		} else if t.Phase == "download" {
			now := time.Now()
			if m.lastProgressPersist.IsZero() || now.Sub(m.lastProgressPersist) >= 30*time.Second {
				m.rev++
				m.lastProgressPersist = now
			}
		}
	}
	m.mu.Unlock()
	if released {
		m.Pump()
	}
}

// Pump 按 max_tasks 把排队任务放出去；后处理任务积压达到上限时暂停派发新下载。
func (m *Manager) Pump() {
	m.mu.Lock()
	runner := m.runner
	if runner == nil || m.stopping {
		m.mu.Unlock()
		return
	}
	maxLimit := max(1, m.limit())
	postCap := max(2, maxLimit)
	if m.postDownloadRunners >= postCap {
		m.mu.Unlock()
		return
	}
	var queued []*Task
	for _, t := range m.tasks {
		if t.Status == StatusQueued && !t.removing {
			queued = append(queued, t)
		}
	}
	sort.Slice(queued, func(i, j int) bool { return taskQueueBefore(queued[i], queued[j]) })
	slots := maxLimit - m.activeRunners
	if slots <= 0 || len(queued) == 0 {
		m.mu.Unlock()
		return
	}
	if slots > len(queued) {
		slots = len(queued)
	}
	batch := make([]struct {
		t   *Task
		ctx context.Context
	}, 0, slots)
	for _, t := range queued[:slots] {
		ctx, cancel := context.WithCancel(context.Background())
		t.Status = StatusRunning
		t.Phase = "download"
		t.Message = "开始下载"
		t.yielding = false
		t.userPaused = false
		t.slotReleased = false
		m.cancels[t.ID] = cancel
		t.finishedRun = make(chan struct{})
		m.rev++
		batch = append(batch, struct {
			t   *Task
			ctx context.Context
		}{t: t, ctx: ctx})
	}
	m.activeRunners += len(batch)
	m.wg.Add(len(batch))
	m.mu.Unlock()

	for _, item := range batch {
		go m.execute(item.ctx, item.t, runner)
	}
}

func (m *Manager) execute(ctx context.Context, t *Task, runner Runner) {
	defer m.wg.Done()
	finished := t.finishedRun
	res := runner(ctx, t)
	now := time.Now()

	m.mu.Lock()
	stopping := m.stopping
	cur := m.tasks[t.ID]
	if cur == t {
		if cancel := m.cancels[t.ID]; cancel != nil {
			cancel()
		}
		delete(m.cancels, t.ID)
		incomplete := res.Err != nil || res.Interrupted
		yielded := cur.yielding && incomplete && !stopping && !cur.removing && !cur.userPaused
		pausedByUser := cur.userPaused && incomplete && !stopping && !cur.removing
		switch {
		case yielded:
			cur.Status = StatusQueued
			cur.Phase = "queued"
			cur.AutoResume = false
			cur.Message = "排队中"
			cur.Error = ""
			cur.Speed = 0
			cur.ETA = 0
			cur.Finished = nil
		case pausedByUser:
			cur.Status = StatusPaused
			cur.Phase = "paused"
			cur.AutoResume = false
			cur.Message = "已暂停，已保留进度"
			cur.Speed = 0
			cur.ETA = 0
		case res.Interrupted:
			cur.Status = StatusPaused
			cur.Phase = "paused"
			cur.AutoResume = true
			cur.Message = "分片未下完，已保留进度可续传"
			cur.Speed = 0
			cur.ETA = 0
		case stopping && res.Err != nil && errors.Is(res.Err, context.Canceled):
			cur.Status = StatusPaused
			cur.Phase = "paused"
			cur.AutoResume = true
			cur.Speed = 0
			cur.ETA = 0
			cur.Message = "服务退出中断，可续传"
		case res.Err != nil && errors.Is(res.Err, context.Canceled):
			cur.Status = StatusPaused
			cur.Phase = "paused"
			cur.AutoResume = false
			cur.Message = "已暂停，已保留进度"
			cur.Speed = 0
			cur.ETA = 0
		case res.Err != nil:
			cur.Status = StatusError
			cur.Phase = "error"
			cur.AutoResume = false
			cur.Speed = 0
			cur.ETA = 0
			cur.Error = truncate(res.Err.Error(), 300)
			cur.Message = "失败: " + cur.Error
		default:
			cur.Status = StatusDone
			cur.Phase = "done"
			cur.AutoResume = false
			cur.Speed = 0
			cur.ETA = 0
			cur.Message = "完成"
		}
		if !yielded && res.File != "" {
			cur.Out = res.File
			cur.Folder = res.Folder
			cur.Size = res.Size
			cur.MetaFiles = res.MetaFiles
			cur.RefMetaFiles = res.RefMetaFiles
		}
		if !stopping && !yielded {
			cur.Finished = &now
		}
		m.rev++
	}
	t.yielding = false
	t.userPaused = false
	t.finishedRun = nil
	if !t.slotReleased {
		if m.activeRunners > 0 {
			m.activeRunners--
		}
	} else if m.postDownloadRunners > 0 {
		m.postDownloadRunners--
	}
	t.slotReleased = false
	close(finished)
	m.mu.Unlock()
	m.Pump()
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// StartPersister 加载 tasks.json 并启动定时落盘。
func (m *Manager) StartPersister(path string) error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if err := m.loadTasks(path); err != nil {
		var corrupt *corruptTasksError
		if !errors.As(err, &corrupt) {
			return err
		}
		backup := fmt.Sprintf("%s.corrupt.%d", path, time.Now().UnixNano())
		if err := os.Rename(path, backup); err != nil {
			return fmt.Errorf("隔离损坏的任务文件失败: %w", err)
		}
	}
	m.persistPath = path
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = m.SaveNow()
			case <-m.stopCh:
				return
			}
		}
	}()
	return nil
}

// Stop 取消运行中任务、停止落盘协程并做最后一次保存。
func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopping = true
	for _, cancel := range m.cancels {
		cancel()
	}
	m.mu.Unlock()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	select {
	case <-done:
	case <-timeout.C:
	}

	m.stopOnce.Do(func() { close(m.stopCh) })
	_ = m.SaveNow()
}

// SaveNow 把任务快照原子写入 tasks.json（经临时文件 fsync + rename 保障掉电安全）。
func (m *Manager) SaveNow() error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if m.persistPath == "" {
		return nil
	}
	m.mu.RLock()
	rev := m.rev
	if rev == m.savedRev {
		m.mu.RUnlock()
		return nil
	}
	recs := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		recs = append(recs, *t)
	}
	m.mu.RUnlock()
	sort.Slice(recs, func(i, j int) bool { return recs[i].Created.Before(recs[j].Created) })
	body, err := json.MarshalIndent(map[string]any{"version": 1, "tasks": recs}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.persistPath)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(m.persistPath)+"-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.persistPath); err != nil {
		return err
	}
	cleanupTmp = false
	m.mu.Lock()
	if rev > m.savedRev {
		m.savedRev = rev
	}
	m.mu.Unlock()
	return nil
}

type corruptTasksError struct{ error }

// HasRunning 返回当前是否有正在执行的下载/封装任务。
func (m *Manager) HasRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.activeRunners > 0 || m.postDownloadRunners > 0 {
		return true
	}
	for _, t := range m.tasks {
		if t.Status == StatusRunning {
			return true
		}
	}
	return false
}

// ParseTasksJSON 解析并归一化 tasks.json 内容（进行中/排队任务转为 paused + AutoResume=true）。
func ParseTasksJSON(b []byte) ([]Task, bool, error) {
	var payload *struct {
		Version int               `json:"version"`
		Tasks   []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return nil, false, &corruptTasksError{err}
	}
	if payload == nil {
		return nil, false, &corruptTasksError{errors.New("任务文件为空")}
	}
	now := time.Now()
	out := make([]Task, 0, len(payload.Tasks))
	migrated := false
	seen := make(map[string]struct{}, len(payload.Tasks))
	for _, rawTask := range payload.Tasks {
		var t Task
		if err := json.Unmarshal(rawTask, &t); err != nil || t.ID == "" {
			continue
		}
		if _, dup := seen[t.ID]; dup {
			continue
		}
		seen[t.ID] = struct{}{}
		var rawFields map[string]json.RawMessage
		_ = json.Unmarshal(rawTask, &rawFields)
		if t.Created.IsZero() {
			t.Created = now
		}
		switch string(t.Status) {
		case "canceled":
			t.Status = StatusPaused
			t.Phase = "paused"
			t.AutoResume = false
			migrated = true
		case string(StatusRunning), string(StatusQueued):
			t.Status = StatusPaused
			t.Phase = "paused"
			t.AutoResume = true
			t.Message = "上次中断，可续传"
			t.Speed = 0
			t.ETA = 0
			migrated = true
		case string(StatusPaused):
			if _, hasAutoResume := rawFields["auto_resume"]; !hasAutoResume {
				t.AutoResume = true
			}
		}
		if t.Status == StatusDone && t.Out != "" {
			if st, err := os.Stat(t.Out); err == nil && st.Mode().IsRegular() && st.Size() > 0 && (t.Size != st.Size() || t.Bytes != st.Size()) {
				t.Size = st.Size()
				t.Bytes = st.Size()
				migrated = true
			}
		}
		if migrateLegacyTaskMedia(&t) {
			migrated = true
		}
		t.Meta = nil
		out = append(out, t)
	}
	return out, migrated, nil
}

// ReplaceAll 在无运行中任务时以备份快照整体替换任务列表并立即落盘。
func (m *Manager) ReplaceAll(tasks []Task) error {
	m.cleanupMu.Lock()
	defer m.cleanupMu.Unlock()
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		return errors.New("任务管理器已停止")
	}
	if m.activeRunners > 0 || m.postDownloadRunners > 0 {
		m.mu.Unlock()
		return errors.New("有任务正在运行")
	}
	for _, cur := range m.tasks {
		if cur.Status == StatusRunning {
			m.mu.Unlock()
			return errors.New("有任务正在运行")
		}
	}
	next := make(map[string]*Task, len(tasks))
	for _, t := range tasks {
		if t.ID == "" {
			continue
		}
		cp := t
		next[cp.ID] = &cp
	}
	m.tasks = next
	m.rev++
	m.mu.Unlock()
	return m.SaveNow()
}

func (m *Manager) loadTasks(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	tasks, migrated, err := ParseTasksJSON(b)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if migrated {
		m.rev++
	}
	for _, t := range tasks {
		cp := t
		m.tasks[cp.ID] = &cp
	}
	return nil
}

func migrateLegacyTaskMedia(t *Task) bool {
	if len(t.Media) == 0 {
		return false
	}
	var media resolve.Media
	if err := json.Unmarshal(t.Media, &media); err != nil {
		return false
	}
	changed := false
	if media.Selected == nil {
		if s, ok := media.EffectiveStream(); ok && s.URL != "" {
			media.Selected = &s
			if media.Referer == "" {
				media.Referer = media.EffectiveReferer()
			}
			if media.AssetID == "" {
				media.AssetID = media.EffectiveAssetID()
			}
			changed = true
		}
	}
	if media.Selected != nil && media.Selected.Key == "" && media.Selected.URL != "" {
		media.Selected.Key = resolve.ComputeStreamKey(media.Selected.URL, nil)
		changed = true
	}
	if t.StreamKey == "" && media.Selected != nil && media.Selected.Key != "" {
		t.StreamKey = media.Selected.Key
		changed = true
	}
	if t.Code == "" {
		if code := strings.TrimSpace(media.Code); code != "" {
			t.Code = code
			changed = true
		}
	}
	if changed {
		if encoded, err := json.Marshal(media); err == nil {
			t.Media = encoded
		}
	}
	return changed
}
