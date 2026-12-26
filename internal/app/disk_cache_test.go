package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCacheBytes(t *testing.T, dir, name string, size int) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiskCacheS3FIFOScanResistanceAndGhost(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	c := newDiskCache(300) // smallBudget = 30
	c.now = func() time.Time { return now }

	// 写入 hot、cold1、cold2（各 100B，总计 300B 刚好满额）
	for _, name := range []string{"hot.mp4", "cold1.mp4", "cold2.mp4"} {
		writeCacheBytes(t, dir, name, 100)
		c.Put(dir, name, 100, 30*24*time.Hour)
	}
	// hot 命中一次，freq 变为 1；cold1/cold2 保持 freq=0
	if !c.Touch(dir, "hot.mp4", 30*24*time.Hour) {
		t.Fatal("expected hot.mp4 cache hit")
	}

	// 新写入 scan1（100B）：应把 hot 晋升到 Main，淘汰一次性的 cold1 并记入 Ghost
	writeCacheBytes(t, dir, "scan1.mp4", 100)
	c.Put(dir, "scan1.mp4", 100, 30*24*time.Hour)

	if _, err := os.Stat(filepath.Join(dir, "cold1.mp4")); !os.IsNotExist(err) {
		t.Fatalf("expected cold1.mp4 evicted, err=%v", err)
	}
	for _, keep := range []string{"hot.mp4", "cold2.mp4", "scan1.mp4"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Fatalf("expected %s kept, err=%v", keep, err)
		}
	}
	if queue, _ := c.findLocked("hot.mp4"); queue != 2 {
		t.Fatalf("expected hot.mp4 promoted to Main (queue=2), got %d", queue)
	}

	// 再次写入刚进 Ghost 的 cold1：应直接进入 Main（而非 Small）
	writeCacheBytes(t, dir, "cold1.mp4", 100)
	c.Put(dir, "cold1.mp4", 100, 30*24*time.Hour)
	if queue, _ := c.findLocked("cold1.mp4"); queue != 2 {
		t.Fatalf("expected ghost-readmitted cold1.mp4 in Main (queue=2), got %d", queue)
	}
	// 原本在 Small 队头的 cold2（freq=0）应被淘汰，hot 留在 Main
	if _, err := os.Stat(filepath.Join(dir, "cold2.mp4")); !os.IsNotExist(err) {
		t.Fatalf("expected cold2.mp4 evicted, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hot.mp4")); err != nil {
		t.Fatalf("expected hot.mp4 kept in Main, err=%v", err)
	}
}

func TestDiskCacheFixedTTLNotExtendedByTouch(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ttl := 30 * 24 * time.Hour

	c := newDiskCache(1024)
	c.now = func() time.Time { return now }

	writeCacheBytes(t, dir, "clip.mp4", 128)
	c.Put(dir, "clip.mp4", 128, ttl)

	// 第 29 天命中，不应续期 CreatedAt
	now = now.Add(29 * 24 * time.Hour)
	if !c.Touch(dir, "clip.mp4", ttl) {
		t.Fatal("expected hit at day 29")
	}

	// 第 30 天到期，Touch 返回 false 并清理磁盘文件
	now = now.Add(24 * time.Hour)
	if c.Touch(dir, "clip.mp4", ttl) {
		t.Fatal("expected expired miss at day 30")
	}
	if _, err := os.Stat(filepath.Join(dir, "clip.mp4")); !os.IsNotExist(err) {
		t.Fatalf("expected expired file deleted, err=%v", err)
	}
}

func TestDiskCachePersistenceReconcileAndLargeEntry(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ttl := 30 * 24 * time.Hour

	c1 := newDiskCache(200) // smallBudget = 20
	c1.now = func() time.Time { return now }

	// 单文件 150B > smallBudget(20B) 但 <= maxBytes(200B)：不得自我淘汰
	writeCacheBytes(t, dir, "big.mp4", 150)
	c1.Put(dir, "big.mp4", 150, ttl)
	if _, err := os.Stat(filepath.Join(dir, "big.mp4")); err != nil {
		t.Fatalf("large item was self-evicted: %v", err)
	}
	if !c1.Touch(dir, "big.mp4", ttl) {
		t.Fatal("expected big.mp4 hit")
	}
	c1.Flush()

	// 重启后新实例从 .s3fifo.json 恢复队列与 freq，且对账磁盘新增文件
	writeCacheBytes(t, dir, "untracked.mp4", 40)
	c2 := newDiskCache(200)
	c2.now = func() time.Time { return now }
	c2.Prune(dir, ttl)

	small := c2.small.slice()
	if len(small) != 2 || small[0].Key != "big.mp4" || small[0].Freq != 1 {
		t.Fatalf("unexpected reconciled small queue: %+v", small)
	}
	// 统计接口应忽略隐藏文件 .s3fifo.json
	bytes, count := cacheDirStats(dir)
	if bytes != 190 || count != 2 {
		t.Fatalf("cacheDirStats = (%d, %d), want (190, 2)", bytes, count)
	}
}

func TestDiskCacheDebouncedFlushAndClearCancelsTimer(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ttl := 24 * time.Hour

	c := newDiskCache(1024)
	c.now = func() time.Time { return now }
	c.flushDelay = 40 * time.Millisecond

	writeCacheBytes(t, dir, "a.seg", 100)
	c.Put(dir, "a.seg", 100, ttl)

	// Put must NOT rewrite .s3fifo.json synchronously.
	indexPath := filepath.Join(dir, s3fifoIndexFile)
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("expected no synchronous .s3fifo.json write on Put, err=%v", err)
	}

	// Wait for debounced async flush.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(indexPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("expected debounced flush to create .s3fifo.json: %v", err)
	}

	// Put another entry then immediately Clear: pending flush timer must be canceled
	// and must not recreate .s3fifo.json afterward.
	writeCacheBytes(t, dir, "b.seg", 100)
	c.Put(dir, "b.seg", 100, ttl)
	if err := c.Clear(dir); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("expected .s3fifo.json absent after Clear, err=%v", err)
	}
}

func TestDiskCacheRunningBytesAccuracy(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ttl := 24 * time.Hour

	c := newDiskCache(500)
	c.now = func() time.Time { return now }
	c.flushDelay = time.Hour // keep async timer quiet until Flush
	defer c.Flush()

	writeCacheBytes(t, dir, "a.seg", 100)
	c.Put(dir, "a.seg", 100, ttl)
	writeCacheBytes(t, dir, "b.seg", 150)
	c.Put(dir, "b.seg", 150, ttl)
	if c.small.bytes != 250 || c.main.bytes != 0 {
		t.Fatalf("running bytes = (small=%d, main=%d), want (250, 0)", c.small.bytes, c.main.bytes)
	}

	// Overwrite existing entry with new size updates running total accurately.
	writeCacheBytes(t, dir, "a.seg", 200)
	c.Put(dir, "a.seg", 200, ttl)
	if c.small.bytes != 350 || c.main.bytes != 0 {
		t.Fatalf("after resize = (small=%d, main=%d), want (350, 0)", c.small.bytes, c.main.bytes)
	}

	// Delete updates running total accurately.
	c.Delete(dir, "b.seg")
	if c.small.bytes != 200 || c.small.len != 1 {
		t.Fatalf("after delete = (small=%d, len=%d), want (200, 1)", c.small.bytes, c.small.len)
	}

	// TTL expiry via Touch removes entry and zeroes running bytes.
	now = now.Add(25 * time.Hour)
	if c.Touch(dir, "a.seg", ttl) {
		t.Fatal("expected a.seg expired")
	}
	if c.small.bytes != 0 || c.main.bytes != 0 || len(c.entries) != 0 {
		t.Fatalf("after TTL expire = (small=%d, main=%d, entries=%d), want all 0", c.small.bytes, c.main.bytes, len(c.entries))
	}
}

func TestPruneKeepsPendingHits(t *testing.T) {
	dir := t.TempDir()
	c := newDiskCache(1024)
	writeCacheBytes(t, dir, "clip", 10)
	c.Put(dir, "clip", 10, 0)
	c.Flush()
	c.Touch(dir, "clip", 0)
	c.Prune(dir, 0)
	if _, ent := c.findLocked("clip"); ent == nil || ent.Freq != 1 {
		t.Fatalf("lost pending hit: %+v", ent)
	}
}
