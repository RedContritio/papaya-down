package task

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func requireTask(t *testing.T, m *Manager, id string, status Status) Task {
	t.Helper()
	got, ok := m.Get(id)
	if !ok || got.Status != status {
		t.Fatalf("Get(%q) = %+v, %t; want status %q", id, got, ok, status)
	}
	return got
}

func TestManagerTasks(t *testing.T) {
	m := New(nil)
	added := m.Add(&Task{Title: "new"})
	if added.ID == "" || added.Created.IsZero() || added.Status != StatusQueued || added.Phase != "queued" {
		t.Fatalf("Add defaults = %+v", added)
	}
	statuses := []Status{StatusRunning, StatusPaused, StatusDone, StatusError}
	for i := len(statuses) - 1; i >= 0; i-- {
		status := statuses[i]
		m.Add(&Task{ID: string(status), Status: status, Created: time.Unix(int64(i+1), 0)})
	}
	list := m.List()
	if len(list) != len(statuses)+1 {
		t.Fatalf("List has %d entries, want %d", len(list), len(statuses)+1)
	}
	for i, status := range statuses {
		if list[i].ID != string(status) {
			t.Errorf("List()[%d].ID = %q, want %q", i, list[i].ID, status)
		}
	}
	copy := requireTask(t, m, added.ID, StatusQueued)
	copy.Title = "changed through Get"
	list[len(list)-1].Title = "changed through List"
	if got := requireTask(t, m, added.ID, StatusQueued); got.Title != "new" {
		t.Errorf("stored title = %q, want new", got.Title)
	}
	if got, want := m.StatsOf(), (Stats{Running: 1, Queued: 1, Paused: 1, Done: 1, Error: 1, Total: 5}); got != want {
		t.Errorf("StatsOf() = %+v, want %+v", got, want)
	}
	if !m.Remove(added.ID) || m.Remove(added.ID) {
		t.Fatal("Remove should succeed once")
	}
	if _, ok := m.Get(added.ID); ok {
		t.Fatal("Get found a removed task")
	}
	if got, want := m.StatsOf(), (Stats{Running: 1, Paused: 1, Done: 1, Error: 1, Total: 4}); got != want {
		t.Errorf("StatsOf() after Remove = %+v, want %+v", got, want)
	}
}

func TestManagerListEqualCreated(t *testing.T) {
	m := New(nil)
	created := time.Unix(1, 0)
	for _, id := range []string{"c", "a", "b"} {
		m.Add(&Task{ID: id, Created: created})
	}

	want := []string{"a", "b", "c"}
	for attempt := range 100 {
		got := m.List()
		if len(got) != len(want) {
			t.Fatalf("List has %d entries, want %d", len(got), len(want))
		}
		for i, id := range want {
			if got[i].ID != id {
				t.Fatalf("List call %d: task %d has ID %q, want %q", attempt+1, i, got[i].ID, id)
			}
		}
	}
}

func TestManagerConcurrencyGate(t *testing.T) {
	m := New(func() int { return 2 })
	defer m.Stop()
	release := make(map[string]chan struct{})
	ids := []string{"first", "second", "third", "fourth"}
	for i := len(ids) - 1; i >= 0; i-- {
		id := ids[i]
		release[id] = make(chan struct{})
		m.Add(&Task{ID: id, Created: time.Unix(int64(i), 0)})
	}
	started := make(chan string, len(ids))
	m.SetRunner(func(ctx context.Context, job *Task) Result {
		started <- job.ID
		select {
		case <-release[job.ID]:
			return Result{File: job.ID + ".mp4", Size: 12}
		case <-ctx.Done():
			return Result{Err: ctx.Err()}
		}
	})

	m.Pump()
	m.Pump()
	first, second := awaitRunnerEvent(t, started), awaitRunnerEvent(t, started)
	if !((first == "first" && second == "second") || (first == "second" && second == "first")) {
		t.Fatalf("first runners = %q, %q", first, second)
	}
	requireTask(t, m, "first", StatusRunning)
	requireTask(t, m, "second", StatusRunning)
	requireTask(t, m, "third", StatusQueued)
	requireTask(t, m, "fourth", StatusQueued)

	for i, id := range ids[:2] {
		close(release[id])
		want := ids[i+2]
		if got := awaitRunnerEvent(t, started); got != want {
			t.Fatalf("next runner = %q, want %q", got, want)
		}
		if got := requireTask(t, m, id, StatusDone); got.Out != id+".mp4" || got.Size != 12 || got.Finished == nil {
			t.Errorf("completed task = %+v", got)
		}
		requireTask(t, m, want, StatusRunning)
		if got := m.StatsOf(); got != (Stats{Running: 2, Queued: 1 - i, Done: i + 1, Total: 4}) {
			t.Errorf("stats after releasing %q = %+v", id, got)
		}
	}
	close(release["third"])
	close(release["fourth"])
	m.wg.Wait()
	if len(started) != 0 {
		t.Errorf("unexpected extra runners: %d", len(started))
	}
	if got := m.StatsOf(); got != (Stats{Done: 4, Total: 4}) {
		t.Errorf("final stats = %+v", got)
	}
}

func TestManagerCancelAndRemoveRunning(t *testing.T) {
	m := New(func() int { return 1 })
	defer m.Stop()
	started := make(chan string, 3)
	canceled := make(chan string, 3)
	m.SetRunner(func(ctx context.Context, job *Task) Result {
		started <- job.ID
		<-ctx.Done()
		canceled <- job.ID
		return Result{Err: ctx.Err()}
	})
	for i, id := range []string{"running", "queued", "remove"} {
		m.Add(&Task{ID: id, Created: time.Unix(int64(i), 0)})
	}
	m.Pump()
	if awaitRunnerEvent(t, started) != "running" {
		t.Fatal("expected only the first runner to start")
	}
	requireTask(t, m, "queued", StatusQueued)
	if err := m.Cancel("queued"); err != nil {
		t.Fatal(err)
	}
	if got := requireTask(t, m, "queued", StatusPaused); got.Phase != "paused" || got.AutoResume || got.Finished == nil {
		t.Errorf("canceled queued task = %+v", got)
	}
	if err := m.Cancel("running"); err != nil {
		t.Fatal(err)
	}
	if got := awaitRunnerEvent(t, canceled); got != "running" {
		t.Fatalf("canceled runner = %q, want running", got)
	}
	if got := awaitRunnerEvent(t, started); got != "remove" {
		t.Fatalf("next runner = %q, want remove", got)
	}
	if got := requireTask(t, m, "running", StatusPaused); got.Phase != "paused" || got.AutoResume || got.Finished == nil {
		t.Errorf("canceled running task = %+v", got)
	}
	if !m.Remove("remove") {
		t.Fatal("Remove failed for running task")
	}
	if got := awaitRunnerEvent(t, canceled); got != "remove" {
		t.Fatalf("canceled runner = %q, want remove", got)
	}
	m.wg.Wait()
	if _, ok := m.Get("remove"); ok {
		t.Fatal("removed task reappeared after runner exited")
	}
	for _, id := range []string{"missing", "queued"} {
		if err := m.Cancel(id); err == nil {
			t.Errorf("Cancel(%q) succeeded unexpectedly", id)
		}
	}
}

func TestManagerRetry(t *testing.T) {
	for _, status := range []Status{StatusError, StatusPaused} {
		t.Run(string(status), func(t *testing.T) {
			m := New(func() int { return 1 })
			defer m.Stop()
			started := make(chan string, 2)
			m.SetRunner(func(ctx context.Context, job *Task) Result {
				started <- job.ID
				<-ctx.Done()
				return Result{Err: ctx.Err()}
			})
			m.Add(&Task{ID: "blocker", Created: time.Unix(1, 0)})
			finished := time.Unix(2, 0)
			m.Add(&Task{ID: "retry", Status: status, Phase: string(status), Error: "failed",
				Finished: &finished, Speed: 50, ETA: 2, Done: 3, Cached: 2})
			m.Pump()
			if got := awaitRunnerEvent(t, started); got != "blocker" {
				t.Fatalf("first runner = %q, want blocker", got)
			}
			if err := m.Retry("retry"); err != nil {
				t.Fatal(err)
			}
			got := requireTask(t, m, "retry", StatusQueued)
			if got.Phase != "queued" || got.Error != "" || got.Finished != nil || got.Speed != 0 || got.ETA != 0 ||
				got.Done != 3 || got.Cached != 2 {
				t.Errorf("retried task = %+v", got)
			}
			for _, id := range []string{"blocker", "missing"} {
				if err := m.Retry(id); err == nil {
					t.Errorf("Retry(%q) succeeded unexpectedly", id)
				}
			}
			if err := m.Cancel("blocker"); err != nil {
				t.Fatal(err)
			}
			if got := awaitRunnerEvent(t, started); got != "retry" {
				t.Fatalf("next runner = %q, want retry", got)
			}
			requireTask(t, m, "retry", StatusRunning)
		})
	}
}

func TestManagerPersistenceAndResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	m := New(func() int { return 1 })
	defer m.Stop()
	if err := m.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	snapshot := json.RawMessage(`{"slug":"saved"}`)
	m.Add(&Task{ID: "with-media", Created: time.Unix(1, 0), Media: snapshot, Meta: map[string]any{"ephemeral": true}, Done: 2})
	m.Add(&Task{ID: "without-media", Created: time.Unix(2, 0), Speed: 30, ETA: 9})
	m.Add(&Task{ID: "finished", Status: StatusDone})
	m.SetRunner(func(ctx context.Context, _ *Task) Result {
		<-ctx.Done()
		return Result{Err: ctx.Err()}
	})
	m.Pump()
	m.Report("with-media", Progress{Done: 2, Total: 3, Speed: 10, ETA: 4})
	requireTask(t, m, "with-media", StatusRunning)
	requireTask(t, m, "without-media", StatusQueued)
	if err := m.SaveNow(); err != nil {
		t.Fatal(err)
	}

	reloaded := New(nil)
	defer reloaded.Stop()
	if err := reloaded.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"with-media", "without-media"} {
		got := requireTask(t, reloaded, id, StatusPaused)
		if got.Phase != "paused" || got.Speed != 0 || got.ETA != 0 {
			t.Errorf("reloaded task = %+v", got)
		}
	}
	got := requireTask(t, reloaded, "with-media", StatusPaused)
	var media map[string]string
	if err := json.Unmarshal(got.Media, &media); err != nil || media["slug"] != "saved" || got.Meta != nil || got.Done != 2 {
		t.Fatalf("reloaded snapshot = %+v, decoded media = %v, error = %v", got, media, err)
	}
	requireTask(t, reloaded, "finished", StatusDone)

	if n := reloaded.ResumePaused(); n != 1 {
		t.Fatalf("ResumePaused() = %d, want 1", n)
	}
	requireTask(t, reloaded, "with-media", StatusQueued)
	requireTask(t, reloaded, "without-media", StatusPaused)
	if n := reloaded.ResumePaused(); n != 0 {
		t.Errorf("second ResumePaused() = %d, want 0", n)
	}
}

func TestManagerStopPersistsPaused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	m := New(nil)
	defer m.Stop()
	if err := m.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 1)
	exited := make(chan error, 1)
	m.SetRunner(func(ctx context.Context, job *Task) Result {
		started <- job.ID
		<-ctx.Done()
		exited <- ctx.Err()
		return Result{Err: ctx.Err()}
	})
	m.Add(&Task{ID: "active", Media: json.RawMessage(`{"slug":"active"}`)})
	m.Pump()
	if got := awaitRunnerEvent(t, started); got != "active" {
		t.Fatalf("started runner = %q, want active", got)
	}
	m.Report("active", Progress{Done: 2, Total: 4, Speed: 20, ETA: 5})
	m.Stop()
	if len(exited) != 1 || <-exited != context.Canceled {
		t.Fatal("Stop returned without canceling the runner")
	}
	got := requireTask(t, m, "active", StatusPaused)
	if got.Phase != "paused" || got.Speed != 0 || got.ETA != 0 || got.Finished != nil || got.Done != 2 {
		t.Errorf("stopped task = %+v", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Version int
		Tasks   []Task
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || len(saved.Tasks) != 1 || saved.Tasks[0].ID != "active" ||
		saved.Tasks[0].Status != StatusPaused || saved.Tasks[0].Done != 2 {
		t.Errorf("persisted snapshot = %+v", saved)
	}
}

func awaitRunnerEvent(t *testing.T, events <-chan string) string {
	t.Helper()
	select {
	case id := <-events:
		return id
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runner")
		return ""
	}
}

func TestRemovingRunnerKeepsSlotUntilExit(t *testing.T) {
	m := New(func() int { return 1 })
	defer m.Stop()
	started := make(chan string, 2)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	m.SetRunner(func(ctx context.Context, job *Task) Result {
		started <- job.ID
		if job.ID == "first" {
			<-ctx.Done()
			<-release
		}
		return Result{Err: ctx.Err()}
	})
	m.Add(&Task{ID: "first", Created: time.Unix(1, 0)})
	m.Add(&Task{ID: "second", Created: time.Unix(2, 0)})
	m.Pump()
	if got := awaitRunnerEvent(t, started); got != "first" {
		t.Fatalf("first runner = %q", got)
	}
	if !m.Remove("first") {
		t.Fatal("remove failed")
	}
	m.Pump()
	requireTask(t, m, "second", StatusQueued)
	close(release)
	if got := awaitRunnerEvent(t, started); got != "second" {
		t.Fatalf("next runner = %q", got)
	}
}

func TestStartPersisterQuarantinesCorruptJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	const corrupt = `{"tasks":`
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(nil)
	if err := m.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	m.Add(&Task{ID: "new", OutDir: "/original"})
	m.Stop()

	backups, err := filepath.Glob(path + ".corrupt.*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, %v", backups, err)
	}
	if body, err := os.ReadFile(backups[0]); err != nil || string(body) != corrupt {
		t.Fatalf("quarantined JSON = %q, %v", body, err)
	}
	reloaded := New(nil)
	if err := reloaded.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	defer reloaded.Stop()
	if got := requireTask(t, reloaded, "new", StatusPaused); got.OutDir != "/original" {
		t.Fatalf("output directory = %q", got.OutDir)
	}
}

func TestReportPreservesDownloadCountsAcrossPhases(t *testing.T) {
	m := New(nil)
	id := m.Add(&Task{Status: StatusRunning}).ID
	download := Progress{Phase: "download", Done: 4, Total: 5, Cached: 2, Bytes: 128}
	m.Report(id, download)
	for i, phase := range []string{"probe", "remux"} {
		p := Progress{Phase: phase, Message: phase + " message", Speed: float64(i + 1), ETA: float64(2 - i)}
		m.Report(id, p)
		got := requireTask(t, m, id, StatusRunning)
		if got.Done != download.Done || got.Total != download.Total || got.Cached != download.Cached || got.Bytes != download.Bytes ||
			got.Phase != p.Phase || got.Message != p.Message || got.Speed != p.Speed || got.ETA != p.ETA {
			t.Errorf("Report(%s) = %+v", phase, got)
		}
	}
}

func TestManagerConcurrentLimitFIFO(t *testing.T) {
	limit := 2
	m := New(func() int { return limit })
	defer m.Stop()

	started := make(chan string, 4)
	m.SetRunner(func(ctx context.Context, job *Task) Result {
		started <- job.ID
		<-ctx.Done()
		return Result{Interrupted: true}
	})
	created := time.Now()
	for _, id := range []string{"c", "b", "a"} {
		m.Add(&Task{ID: id, Created: created})
	}
	m.Pump()
	got := []string{awaitRunnerEvent(t, started), awaitRunnerEvent(t, started)}
	if got[0] != "a" && got[1] != "a" || got[0] != "b" && got[1] != "b" {
		t.Fatalf("first batch = %v, want a and b", got)
	}
	requireTask(t, m, "a", StatusRunning)
	requireTask(t, m, "b", StatusRunning)
	requireTask(t, m, "c", StatusQueued)

	limit = 3
	m.Pump()
	if id := awaitRunnerEvent(t, started); id != "c" {
		t.Fatalf("third runner = %q, want c", id)
	}
	requireTask(t, m, "c", StatusRunning)
}

func TestManagerPrioritize(t *testing.T) {
	persistPath := t.TempDir() + "/tasks.json"
	m := New(func() int { return 2 })
	if err := m.StartPersister(persistPath); err != nil {
		t.Fatalf("StartPersister: %v", err)
	}
	defer m.Stop()

	started := make(chan string, 16)
	m.SetRunner(func(ctx context.Context, job *Task) Result {
		started <- job.ID
		<-ctx.Done()
		return Result{Err: ctx.Err()}
	})

	base := time.Now()
	for i, id := range []string{"a", "b", "c", "d"} {
		m.Add(&Task{ID: id, Created: base.Add(time.Duration(i) * time.Second)})
	}
	m.Add(&Task{ID: "p", Created: base.Add(10 * time.Second), Status: StatusPaused, Phase: "paused", AutoResume: true})
	m.Add(&Task{ID: "k", Created: base.Add(11 * time.Second), Status: StatusPaused, Phase: "paused", AutoResume: false})
	m.Add(&Task{ID: "e", Created: base.Add(12 * time.Second), Status: StatusError, Phase: "error"})
	m.Add(&Task{ID: "done", Created: base.Add(13 * time.Second), Status: StatusDone, Phase: "done"})

	m.Pump()
	first := []string{awaitRunnerEvent(t, started), awaitRunnerEvent(t, started)}
	if !((first[0] == "a" && first[1] == "b") || (first[0] == "b" && first[1] == "a")) {
		t.Fatalf("initial running = %v, want a and b", first)
	}

	if err := m.Prioritize("done"); err == nil {
		t.Fatal("Prioritize(done) should fail")
	}
	if err := m.Prioritize("missing"); err == nil {
		t.Fatal("Prioritize(missing) should fail")
	}

	// 记录 b 的下载进度，置顶 d 应无损抢占优先级最低的运行中任务 b 回队列，并立即启动 d。
	m.Report("b", Progress{Phase: "download", Done: 5, Total: 20, Bytes: 512, Speed: 1024})
	if err := m.Prioritize("d"); err != nil {
		t.Fatalf("Prioritize(d): %v", err)
	}
	if id := awaitRunnerEvent(t, started); id != "d" {
		t.Fatalf("preempting runner = %q, want d", id)
	}
	gotB := requireTask(t, m, "b", StatusQueued)
	if gotB.Phase != "queued" || gotB.Done != 5 || gotB.Total != 20 || gotB.Bytes != 512 || gotB.Speed != 0 || gotB.Finished != nil {
		t.Fatalf("yielded b = %+v", gotB)
	}
	requireTask(t, m, "a", StatusRunning)
	requireTask(t, m, "d", StatusRunning)

	// 置顶 c：当前运行中是 a (priority 0) 和 d (priority 1)，应抢占 a。
	if err := m.Prioritize("c"); err != nil {
		t.Fatalf("Prioritize(c): %v", err)
	}
	if id := awaitRunnerEvent(t, started); id != "c" {
		t.Fatalf("second preempting runner = %q, want c", id)
	}
	requireTask(t, m, "a", StatusQueued)
	requireTask(t, m, "c", StatusRunning)
	requireTask(t, m, "d", StatusRunning)

	// 置顶运行中任务 d，提高其优先级保护其不被下一次抢占。
	if err := m.Prioritize("d"); err != nil {
		t.Fatalf("Prioritize(running d): %v", err)
	}
	// 置顶暂停任务 p：此时运行中 c (priority 2) < d (priority 3)，应抢占 c。
	if err := m.Prioritize("p"); err != nil {
		t.Fatalf("Prioritize(paused p): %v", err)
	}
	if id := awaitRunnerEvent(t, started); id != "p" {
		t.Fatalf("paused preempting runner = %q, want p", id)
	}
	requireTask(t, m, "c", StatusQueued)
	requireTask(t, m, "d", StatusRunning)
	gotP := requireTask(t, m, "p", StatusRunning)

	if err := m.SaveNow(); err != nil {
		t.Fatalf("SaveNow: %v", err)
	}

	// RetryFailed 只应重试 error 任务 e，不得拉起任何 paused。
	m.Add(&Task{ID: "p2", Created: base.Add(20 * time.Second), Status: StatusPaused, Phase: "paused"})
	if n := m.RetryFailed(); n != 1 {
		t.Fatalf("RetryFailed() = %d, want 1", n)
	}
	requireTask(t, m, "e", StatusQueued)
	requireTask(t, m, "p2", StatusPaused)
	requireTask(t, m, "k", StatusPaused)

	reloaded := New(func() int { return 1 })
	if err := reloaded.StartPersister(persistPath); err != nil {
		t.Fatalf("reload StartPersister: %v", err)
	}
	defer reloaded.Stop()
	if got, ok := reloaded.Get("p"); !ok || got.Priority != gotP.Priority {
		t.Fatalf("reloaded priority = %+v (ok=%v), want %d", got, ok, gotP.Priority)
	}
}

func TestManagerPauseAllAndResumeAll(t *testing.T) {
	m := New(func() int { return 1 })
	started := make(chan string, 8)
	m.SetRunner(func(ctx context.Context, tk *Task) Result {
		started <- tk.ID
		<-ctx.Done()
		return Result{Err: ctx.Err()}
	})
	defer m.Stop()

	base := time.Now().Add(-time.Minute)
	m.Add(&Task{ID: "r1", Created: base, Status: StatusQueued, Phase: "queued"})
	m.Add(&Task{ID: "q1", Created: base.Add(time.Second), Status: StatusQueued, Phase: "queued"})
	m.Add(&Task{ID: "q2", Created: base.Add(2 * time.Second), Status: StatusQueued, Phase: "queued"})
	m.Add(&Task{ID: "err1", Created: base.Add(3 * time.Second), Status: StatusError, Phase: "error"})
	m.Add(&Task{ID: "done1", Created: base.Add(4 * time.Second), Status: StatusDone, Phase: "done"})
	m.Pump()

	if id := awaitRunnerEvent(t, started); id != "r1" {
		t.Fatalf("first started = %q, want r1", id)
	}

	// PauseAll pauses r1 + q1 + q2 atomically without letting q1/q2 start.
	if n := m.PauseAll(); n != 3 {
		t.Fatalf("PauseAll() = %d, want 3", n)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if tk, ok := m.Get("r1"); ok && tk.Status == StatusPaused {
			break
		}
		if time.Now().After(deadline) {
			requireTask(t, m, "r1", StatusPaused)
		}
		time.Sleep(5 * time.Millisecond)
	}
	requireTask(t, m, "q1", StatusPaused)
	requireTask(t, m, "q2", StatusPaused)
	requireTask(t, m, "err1", StatusError)
	requireTask(t, m, "done1", StatusDone)
	for _, id := range []string{"r1", "q1", "q2"} {
		if tk, _ := m.Get(id); tk.AutoResume {
			t.Fatalf("paused task %s should have AutoResume=false", id)
		}
	}
	select {
	case unexpected := <-started:
		t.Fatalf("queued task %q unexpectedly started during PauseAll", unexpected)
	default:
	}

	// PauseAll again when nothing is active is a no-op.
	if n := m.PauseAll(); n != 0 {
		t.Fatalf("second PauseAll() = %d, want 0", n)
	}

	// ResumeAll resumes only paused tasks (r1, q1, q2), leaving err1 and done1 untouched.
	if n := m.ResumeAll(); n != 3 {
		t.Fatalf("ResumeAll() = %d, want 3", n)
	}
	if id := awaitRunnerEvent(t, started); id != "r1" {
		t.Fatalf("resumed first started = %q, want r1", id)
	}
	requireTask(t, m, "q1", StatusQueued)
	requireTask(t, m, "q2", StatusQueued)
	requireTask(t, m, "err1", StatusError)
	requireTask(t, m, "done1", StatusDone)
}

func TestManagerRecordPlayFrecencyAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	m := New(nil)
	if err := m.StartPersister(path); err != nil {
		t.Fatalf("StartPersister: %v", err)
	}
	defer m.Stop()

	m.Add(&Task{ID: "t1", Status: StatusDone, Phase: "done"})
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	dayMs := int64(24 * time.Hour / time.Millisecond)

	if err := m.recordPlayAt("t1", t0); err != nil {
		t.Fatalf("recordPlayAt 1: %v", err)
	}
	tk, _ := m.Get("t1")
	if tk.PlayScore != 1.0 || tk.LastPlayed != t0 {
		t.Fatalf("after 1st play = (%v, %d), want (1.0, %d)", tk.PlayScore, tk.LastPlayed, t0)
	}

	// Within 10s debounce window does not double-count score.
	if err := m.recordPlayAt("t1", t0+3000); err != nil {
		t.Fatalf("recordPlayAt debounce: %v", err)
	}
	tk, _ = m.Get("t1")
	if tk.PlayScore != 1.0 {
		t.Fatalf("debounced PlayScore = %v, want 1.0", tk.PlayScore)
	}

	// After 7 days (1 half-life), score decays to 0.5 then +1.0 = 1.5.
	t7 := t0 + 3000 + 7*dayMs
	if err := m.recordPlayAt("t1", t7); err != nil {
		t.Fatalf("recordPlayAt +7d: %v", err)
	}
	tk, _ = m.Get("t1")
	if tk.PlayScore < 1.49 || tk.PlayScore > 1.51 || tk.LastPlayed != t7 {
		t.Fatalf("after +7d play = (%v, %d), want (~1.5, %d)", tk.PlayScore, tk.LastPlayed, t7)
	}

	if err := m.SaveNow(); err != nil {
		t.Fatalf("SaveNow: %v", err)
	}
	reloaded := New(nil)
	if err := reloaded.StartPersister(path); err != nil {
		t.Fatalf("reload StartPersister: %v", err)
	}
	defer reloaded.Stop()
	got, ok := reloaded.Get("t1")
	if !ok || got.PlayScore != tk.PlayScore || got.LastPlayed != tk.LastPlayed {
		t.Fatalf("reloaded task = %+v (ok=%v), want PlayScore=%v LastPlayed=%d", got, ok, tk.PlayScore, tk.LastPlayed)
	}
	if err := m.RecordPlay("missing"); err == nil {
		t.Fatalf("expected error for missing task")
	}
}

func TestManagerLoadLegacyCanceledMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	raw := `{"version":1,"tasks":[
		{"id":"user-paused","status":"canceled","phase":"canceled","media":{"slug":"u"}},
		{"id":"sys-paused","status":"paused","phase":"paused","media":{"slug":"s"}},
		{"id":"explicit-paused","status":"paused","phase":"paused","auto_resume":false,"media":{"slug":"e"}}
	]}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(nil)
	defer m.Stop()
	if err := m.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	if got := requireTask(t, m, "user-paused", StatusPaused); got.AutoResume || got.Phase != "paused" {
		t.Fatalf("legacy canceled = %+v, want paused with AutoResume=false", got)
	}
	if got := requireTask(t, m, "sys-paused", StatusPaused); !got.AutoResume {
		t.Fatalf("legacy paused = %+v, want AutoResume=true", got)
	}
	if got := requireTask(t, m, "explicit-paused", StatusPaused); got.AutoResume {
		t.Fatalf("explicit auto_resume=false = %+v, want AutoResume=false", got)
	}
	if n := m.ResumePaused(); n != 1 {
		t.Fatalf("ResumePaused() = %d, want 1", n)
	}
	requireTask(t, m, "sys-paused", StatusQueued)
	requireTask(t, m, "user-paused", StatusPaused)
	requireTask(t, m, "explicit-paused", StatusPaused)
}

func TestManagerSaveOwnerOnlyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file mode check skipped on Windows")
	}
	path := filepath.Join(t.TempDir(), "tasks.json")
	m := New(nil)
	defer m.Stop()
	if err := m.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	m.Add(&Task{Title: "perm-check"})
	if err := m.SaveNow(); err != nil {
		t.Fatalf("SaveNow() error = %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("tasks.json perm = %#o, want 0600", perm)
	}
}

func TestManualPausePersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.json")
	started := make(chan string, 4)
	release := make(chan struct{})

	m := New(func() int { return 2 })
	m.SetRunner(func(ctx context.Context, tk *Task) Result {
		started <- tk.ID
		select {
		case <-ctx.Done():
			return Result{Interrupted: true}
		case <-release:
			return Result{File: "/tmp/" + tk.ID + ".mp4"}
		}
	})
	if err := m.StartPersister(path); err != nil {
		t.Fatalf("StartPersister: %v", err)
	}

	mediaRaw := json.RawMessage(`{"slug":"demo","url":"https://example.com/demo"}`)
	m.Add(&Task{ID: "run-pause", Title: "Running Manual Pause", Media: mediaRaw})
	m.Add(&Task{ID: "run-keep", Title: "Running Keep", Media: mediaRaw})
	m.Add(&Task{ID: "q-pause", Title: "Queued Manual Pause", Media: mediaRaw})
	m.Add(&Task{ID: "q-keep", Title: "Queued Keep", Media: mediaRaw})
	m.Pump()

	for i := 0; i < 2; i++ {
		<-started
	}

	// 手动暂停 1 个运行中任务和 1 个排队中任务
	if err := m.Cancel("run-pause"); err != nil {
		t.Fatalf("Cancel(run-pause): %v", err)
	}
	if err := m.Cancel("q-pause"); err != nil {
		t.Fatalf("Cancel(q-pause): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok := m.Get("run-pause"); ok && got.Status == StatusPaused {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	requireTask(t, m, "run-pause", StatusPaused)
	requireTask(t, m, "q-pause", StatusPaused)

	// 落盘并校验 JSON 显式包含 "auto_resume":false
	if err := m.SaveNow(); err != nil {
		t.Fatalf("SaveNow: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(raw), `"auto_resume": false`) {
		t.Fatalf("tasks.json missing explicit auto_resume: false:\n%s", string(raw))
	}

	// 模拟进程直接重启（先强制停掉旧 manager，但用重启前的持久化快照恢复）
	snap := append([]byte(nil), raw...)
	close(release)
	m.Stop()
	if err := os.WriteFile(path, snap, 0o600); err != nil {
		t.Fatalf("restore snapshot: %v", err)
	}

	// 新实例加载并执行开机恢复
	reloaded := New(func() int { return 2 })
	resumed := make(chan string, 4)
	reloaded.SetRunner(func(ctx context.Context, tk *Task) Result {
		resumed <- tk.ID
		return Result{File: "/tmp/" + tk.ID + ".mp4"}
	})
	if err := reloaded.StartPersister(path); err != nil {
		t.Fatalf("reload StartPersister: %v", err)
	}
	defer reloaded.Stop()

	if got := requireTask(t, reloaded, "run-pause", StatusPaused); got.AutoResume {
		t.Fatalf("run-pause after reload = %+v, want AutoResume=false", got)
	}
	if got := requireTask(t, reloaded, "q-pause", StatusPaused); got.AutoResume {
		t.Fatalf("q-pause after reload = %+v, want AutoResume=false", got)
	}
	if got := requireTask(t, reloaded, "run-keep", StatusPaused); !got.AutoResume {
		t.Fatalf("run-keep after reload = %+v, want AutoResume=true", got)
	}
	if got := requireTask(t, reloaded, "q-keep", StatusPaused); !got.AutoResume {
		t.Fatalf("q-keep after reload = %+v, want AutoResume=true", got)
	}

	if n := reloaded.ResumePaused(); n != 2 {
		t.Fatalf("ResumePaused() = %d, want 2", n)
	}
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case id := <-resumed:
			seen[id] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for resumed tasks, got %v", seen)
		}
	}
	if !seen["run-keep"] || !seen["q-keep"] || seen["run-pause"] || seen["q-pause"] {
		t.Fatalf("unexpected resumed set: %v", seen)
	}
	requireTask(t, reloaded, "run-pause", StatusPaused)
	requireTask(t, reloaded, "q-pause", StatusPaused)
}

func TestFinalizeReleasesDownloadSlotImmediately(t *testing.T) {
	m := New(func() int { return 1 })
	defer m.Stop()

	task1Downloading := make(chan struct{})
	enterFinalize := make(chan struct{})
	finishTask1 := make(chan struct{})
	task2Started := make(chan struct{})
	task3Started := make(chan struct{})
	finishTask2 := make(chan struct{})

	m.SetRunner(func(ctx context.Context, tk *Task) Result {
		switch tk.ID {
		case "t1":
			close(task1Downloading)
			<-enterFinalize
			m.Report(tk.ID, Progress{Phase: "finalize", Message: "封装中"})
			<-finishTask1
			return Result{File: "/tmp/t1.mp4"}
		case "t2":
			close(task2Started)
			<-finishTask2
			return Result{File: "/tmp/t2.mp4"}
		case "t3":
			close(task3Started)
			return Result{File: "/tmp/t3.mp4"}
		default:
			return Result{File: "/tmp/" + tk.ID + ".mp4"}
		}
	})

	m.Add(&Task{ID: "t1", Title: "T1"})
	m.Add(&Task{ID: "t2", Title: "T2"})
	m.Add(&Task{ID: "t3", Title: "T3"})
	m.Pump()

	<-task1Downloading
	// While t1 is still downloading, t2 must remain queued.
	select {
	case <-task2Started:
		t.Fatalf("t2 started while t1 was still downloading")
	case <-time.After(60 * time.Millisecond):
	}

	// Once t1 enters finalize, its download slot is released immediately and t2 starts.
	close(enterFinalize)
	select {
	case <-task2Started:
	case <-time.After(2 * time.Second):
		t.Fatalf("t2 did not start after t1 entered finalize")
	}

	// Finishing t1 must NOT double-decrement activeRunners (t3 must still wait for t2).
	close(finishTask1)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok := m.Get("t1"); ok && got.Status == StatusDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	requireTask(t, m, "t1", StatusDone)

	select {
	case <-task3Started:
		t.Fatalf("t3 started while t2 still held the only download slot (double decrement bug)")
	case <-time.After(80 * time.Millisecond):
	}

	// Now finishing t2 releases the slot and starts t3.
	close(finishTask2)
	select {
	case <-task3Started:
	case <-time.After(2 * time.Second):
		t.Fatalf("t3 did not start after t2 finished")
	}
}

func TestRemoveWithCleanupRunsOutsideLockAndPreservesOnError(t *testing.T) {
	m := New(nil)
	m.Add(&Task{ID: "t1", Title: "T1", Status: StatusDone})
	m.Add(&Task{ID: "t2", Title: "T2", Status: StatusDone})
	m.Add(&Task{ID: "t3", Title: "T3", Status: StatusDone})

	inCleanup := make(chan struct{})
	releaseCleanup := make(chan struct{})
	var concurrent atomic.Int32
	var maxConcurrent atomic.Int32

	errCh := make(chan error, 1)
	removedCh := make(chan bool, 1)
	go func() {
		removed, err := m.RemoveWithCleanup("t1", func(removed Task, remaining []Task) error {
			cur := concurrent.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer concurrent.Add(-1)
			close(inCleanup)
			<-releaseCleanup
			return errors.New("disk busy")
		})
		removedCh <- removed
		errCh <- err
	}()

	<-inCleanup
	// Manager lock MUST NOT be held while cleanup is executing.
	listDone := make(chan struct{})
	go func() {
		_ = m.List()
		_, _ = m.Get("t2")
		_ = m.StatsOf()
		close(listDone)
	}()
	select {
	case <-listDone:
	case <-time.After(1 * time.Second):
		t.Fatal("Manager methods blocked while RemoveWithCleanup ran cleanup")
	}

	// Second concurrent RemoveWithCleanup must serialize via cleanupMu.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		removed, err := m.RemoveWithCleanup("t2", func(removed Task, remaining []Task) error {
			cur := concurrent.Add(1)
			for {
				prev := maxConcurrent.Load()
				if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer concurrent.Add(-1)
			return nil
		})
		if err != nil || !removed {
			t.Errorf("second RemoveWithCleanup = (%v, %v), want (true, nil)", removed, err)
		}
	}()
	time.Sleep(40 * time.Millisecond)
	close(releaseCleanup)

	removed := <-removedCh
	err := <-errCh
	wg.Wait()

	if err == nil || removed {
		t.Fatalf("failed RemoveWithCleanup = (%v, %v), want (false, err)", removed, err)
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("max concurrent cleanup = %d, want 1", maxConcurrent.Load())
	}
	// Task t1 must still exist and have removing cleared so a retry succeeds.
	if _, ok := m.Get("t1"); !ok {
		t.Fatal("task t1 was removed despite cleanup error")
	}
	if !m.Remove("t1") {
		t.Fatal("task t1 remained stuck in removing=true after cleanup error")
	}
	if _, ok := m.Get("t2"); ok {
		t.Fatal("task t2 should have been removed")
	}
}

func TestPostDownloadRunnerCapAndUploadPhase(t *testing.T) {
	m := New(func() int { return 1 })
	defer m.Stop()

	t1Finalize := make(chan struct{})
	t1Finish := make(chan struct{})
	t2Started := make(chan struct{})
	t2Upload := make(chan struct{})
	t2Finish := make(chan struct{})
	t3Started := make(chan struct{})

	m.SetRunner(func(ctx context.Context, tk *Task) Result {
		switch tk.ID {
		case "t1":
			<-t1Finalize
			m.Report(tk.ID, Progress{Phase: "finalize", Message: "封装中"})
			<-t1Finish
			return Result{File: "/tmp/t1.mp4"}
		case "t2":
			close(t2Started)
			<-t2Upload
			m.Report(tk.ID, Progress{Phase: "upload", Message: "上传中"})
			<-t2Finish
			return Result{File: "/tmp/t2.mp4"}
		case "t3":
			close(t3Started)
			return Result{File: "/tmp/t3.mp4"}
		default:
			return Result{}
		}
	})

	base := time.Now()
	m.Add(&Task{ID: "t1", Created: base})
	m.Add(&Task{ID: "t2", Created: base.Add(time.Second)})
	m.Add(&Task{ID: "t3", Created: base.Add(2 * time.Second)})
	m.Pump()

	// t1 enters finalize -> postDownloadRunners=1 < cap(2) -> t2 starts.
	close(t1Finalize)
	select {
	case <-t2Started:
	case <-time.After(2 * time.Second):
		t.Fatal("t2 did not start after t1 entered finalize")
	}

	// t2 enters upload -> postDownloadRunners=2 == cap(2) -> t3 MUST pause until a post-download task completes!
	close(t2Upload)
	time.Sleep(80 * time.Millisecond)
	select {
	case <-t3Started:
		t.Fatal("t3 started despite postDownloadRunners reaching cap(2)")
	default:
	}

	// Finishing t1 drops postDownloadRunners from 2 -> 1, immediately waking t3!
	close(t1Finish)
	select {
	case <-t3Started:
	case <-time.After(2 * time.Second):
		t.Fatal("t3 did not start after t1 finished post-processing")
	}
	close(t2Finish)
	m.wg.Wait()
}

func TestPrioritizeProtectsUploadPhase(t *testing.T) {
	if !isPostDownloadPhase("upload") {
		t.Fatal("expected upload to be a post-download phase")
	}
	m := New(func() int { return 1 })
	defer m.Stop()

	canceled := atomic.Bool{}
	started := make(chan struct{})
	m.SetRunner(func(ctx context.Context, tk *Task) Result {
		if tk.ID == "uploader" {
			close(started)
			<-ctx.Done()
			canceled.Store(true)
			return Result{Err: ctx.Err()}
		}
		return Result{}
	})
	m.Add(&Task{ID: "uploader", Created: time.Unix(1, 0)})
	m.Add(&Task{ID: "queued", Created: time.Unix(2, 0)})
	m.Pump()
	<-started

	// Force Phase="upload" without releasing slot to verify Prioritize switch protects "upload".
	m.Update("uploader", func(tk *Task) { tk.Phase = "upload" })
	if err := m.Prioritize("queued"); err != nil {
		t.Fatalf("Prioritize: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if canceled.Load() {
		t.Fatal("Prioritize preempted a task in upload phase")
	}
}

func TestReportDurableRevisionAndCrashSafeSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tasks.json")
	m := New(nil)
	defer m.Stop()
	if err := m.StartPersister(path); err != nil {
		t.Fatal(err)
	}
	m.Add(&Task{ID: "d1", Status: StatusRunning, Phase: "download", Total: 100})
	if err := m.SaveNow(); err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	baseRev := m.rev
	m.mu.RUnlock()

	// Volatile download tick (Done/Bytes/Speed/ETA change, Phase/Status/Out/Total unchanged) must NOT bump rev.
	m.Report("d1", Progress{Phase: "download", Done: 10, Total: 100, Bytes: 4096, Speed: 1024, ETA: 50})
	m.mu.RLock()
	afterVolatile := m.rev
	m.mu.RUnlock()
	if afterVolatile != baseRev {
		t.Fatalf("volatile progress tick bumped rev from %d to %d", baseRev, afterVolatile)
	}

	// Changing Total bumps rev immediately.
	m.Report("d1", Progress{Phase: "download", Done: 11, Total: 101, Bytes: 5000})
	m.mu.RLock()
	afterTotal := m.rev
	m.mu.RUnlock()
	if afterTotal != baseRev+1 {
		t.Fatalf("Total change rev = %d, want %d", afterTotal, baseRev+1)
	}

	// Simulating >=30s elapsed during download bumps rev.
	m.mu.Lock()
	m.lastProgressPersist = time.Now().Add(-31 * time.Second)
	m.mu.Unlock()
	m.Report("d1", Progress{Phase: "download", Done: 50, Total: 101, Bytes: 20000})
	m.mu.RLock()
	afterPeriodic := m.rev
	m.mu.RUnlock()
	if afterPeriodic != afterTotal+1 {
		t.Fatalf("periodic 30s tick rev = %d, want %d", afterPeriodic, afterTotal+1)
	}

	// Changing Phase bumps rev immediately.
	m.Report("d1", Progress{Phase: "finalize"})
	m.mu.RLock()
	afterPhase := m.rev
	m.mu.RUnlock()
	if afterPhase != afterPeriodic+1 {
		t.Fatalf("Phase change rev = %d, want %d", afterPhase, afterPeriodic+1)
	}

	if err := m.SaveNow(); err != nil {
		t.Fatalf("SaveNow: %v", err)
	}
	if tmps, err := filepath.Glob(filepath.Join(dir, ".*.tmp")); err != nil || len(tmps) != 0 {
		t.Fatalf("leftover temp files after SaveNow: %v, %v", tmps, err)
	}
}

func TestAddUniqueRejectsWhenStopping(t *testing.T) {
	m := New(nil)
	m.Stop()
	added, existing, reason := m.AddUnique(&Task{ID: "late"}, nil)
	if added != nil || existing.ID != "" || reason != "服务正在退出" {
		t.Fatalf("AddUnique when stopping = (%v, %+v, %q), want (nil, empty, 服务正在退出)", added, existing, reason)
	}
	if _, ok := m.Get("late"); ok {
		t.Fatal("task should not be inserted when stopping")
	}
}

func TestCleanupProtectsPendingRemoval(t *testing.T) {
	m := New(nil)
	m.Add(&Task{ID: "a", Status: StatusDone})
	m.Add(&Task{ID: "b", Status: StatusDone, removing: true})
	m.RemoveWithCleanup("a", func(_ Task, remaining []Task) error {
		if len(remaining) != 1 || remaining[0].ID != "b" {
			t.Fatalf("missing owner: %v", remaining)
		}
		return nil
	})
}
