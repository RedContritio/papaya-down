package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	s3fifoIndexFile = ".s3fifo.json"
	s3fifoMaxFreq   = 3
	s3fifoMaxGhost  = 2048
)

type s3Entry struct {
	Key       string `json:"k"`
	Size      int64  `json:"s"`
	Freq      uint8  `json:"f,omitempty"`
	CreatedAt int64  `json:"c"`
}

type s3State struct {
	Version int       `json:"v"`
	Small   []s3Entry `json:"small,omitempty"`
	Main    []s3Entry `json:"main,omitempty"`
	Ghost   []string  `json:"ghost,omitempty"`
}

// diskCache 实现带固定 TTL 的字节限额 S3-FIFO 磁盘缓存（Small 10% + Main 90% + Ghost）。
// 索引保存在目录内隐藏文件 .s3fifo.json 中，与文件 ModTime 解耦，启动或异常重启时自动与磁盘对账。
type diskCache struct {
	mu       sync.Mutex
	maxBytes int64
	now      func() time.Time

	dir    string
	loaded bool
	small  []s3Entry
	main   []s3Entry
	ghost  []string
}

func newDiskCache(maxBytes int64) *diskCache {
	return &diskCache{
		maxBytes: maxBytes,
		now:      time.Now,
	}
}

// SetMaxBytes 动态更新字节容量上限。
func (c *diskCache) SetMaxBytes(maxBytes int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.maxBytes = maxBytes
	c.mu.Unlock()
}

func (c *diskCache) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Touch 记录一次缓存命中并检查 TTL；若条目不存在或已过期（同时清理磁盘文件）返回 false。
func (c *diskCache) Touch(dir, key string, ttl time.Duration) bool {
	if dir == "" || key == "" || strings.HasPrefix(key, ".") {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLoadedLocked(dir, "")

	queue, idx := c.findLocked(key)
	if queue == 0 {
		st, err := os.Stat(filepath.Join(dir, key))
		if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
			return false
		}
		c.small = append(c.small, s3Entry{
			Key:       key,
			Size:      st.Size(),
			CreatedAt: st.ModTime().UnixNano(),
		})
		queue, idx = 1, len(c.small)-1
	}

	now := c.currentTime()
	var ent *s3Entry
	if queue == 1 {
		ent = &c.small[idx]
	} else {
		ent = &c.main[idx]
	}
	if ttl > 0 && now.Sub(time.Unix(0, ent.CreatedAt)) >= ttl {
		c.removeIndexEntryLocked(queue, idx)
		removeCacheFile(dir, key)
		c.saveLocked(dir)
		return false
	}
	if ent.Freq < s3fifoMaxFreq {
		ent.Freq++
		c.saveLocked(dir)
	}
	return true
}

// Put 写入或刷新一个缓存条目，按 S3-FIFO 规则放入 Small（或命中 Ghost 直接进 Main）并执行淘汰。
func (c *diskCache) Put(dir, key string, size int64, ttl time.Duration) {
	if dir == "" || key == "" || strings.HasPrefix(key, ".") {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLoadedLocked(dir, key)

	now := c.currentTime()
	createdAt := now.UnixNano()
	if queue, idx := c.findLocked(key); queue != 0 {
		var ent *s3Entry
		if queue == 1 {
			ent = &c.small[idx]
		} else {
			ent = &c.main[idx]
		}
		ent.Size = size
		ent.CreatedAt = createdAt
		if ent.Freq < s3fifoMaxFreq {
			ent.Freq++
		}
	} else if gIdx := slices.Index(c.ghost, key); gIdx >= 0 {
		c.ghost = append(c.ghost[:gIdx], c.ghost[gIdx+1:]...)
		c.main = append(c.main, s3Entry{Key: key, Size: size, CreatedAt: createdAt})
	} else {
		c.small = append(c.small, s3Entry{Key: key, Size: size, CreatedAt: createdAt})
	}

	c.evictLocked(dir, now, ttl, key)
	c.saveLocked(dir)
}

// Delete 删除指定条目的索引与磁盘文件。
func (c *diskCache) Delete(dir, key string) {
	if dir == "" || key == "" || strings.HasPrefix(key, ".") {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLoadedLocked(dir, "")

	changed := false
	if queue, idx := c.findLocked(key); queue != 0 {
		c.removeIndexEntryLocked(queue, idx)
		changed = true
	}
	if gIdx := slices.Index(c.ghost, key); gIdx >= 0 {
		c.ghost = append(c.ghost[:gIdx], c.ghost[gIdx+1:]...)
		changed = true
	}
	removeCacheFile(dir, key)
	if changed {
		c.saveLocked(dir)
	}
}

// Prune 与磁盘文件全量对账，按 TTL 与 S3-FIFO 容量上限淘汰多余文件。
func (c *diskCache) Prune(dir string, ttl time.Duration) {
	if dir == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reconcileLocked(dir, "")
	c.evictLocked(dir, c.currentTime(), ttl, "")
	c.saveLocked(dir)
}

// Clear 清空内存队列、索引文件及目录内全部缓存文件。
func (c *diskCache) Clear(dir string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.small = nil
	c.main = nil
	c.ghost = nil
	c.loaded = false
	c.dir = dir
	if dir != "" {
		if root, err := os.OpenRoot(dir); err == nil {
			_ = root.Remove(s3fifoIndexFile)
			_ = root.Close()
		}
	}
	return clearCacheDir(dir)
}

func (c *diskCache) ensureLoadedLocked(dir, excludeUntracked string) {
	if c.loaded && c.dir == dir {
		return
	}
	c.reconcileLocked(dir, excludeUntracked)
}

func (c *diskCache) reconcileLocked(dir, excludeUntracked string) {
	c.dir = dir
	c.loaded = true
	c.small = nil
	c.main = nil
	c.ghost = nil

	if b, err := os.ReadFile(filepath.Join(dir, s3fifoIndexFile)); err == nil {
		var st s3State
		if json.Unmarshal(b, &st) == nil {
			c.small = st.Small
			c.main = st.Main
			c.ghost = st.Ghost
		}
	}

	items, err := os.ReadDir(dir)
	if err != nil {
		c.small = nil
		c.main = nil
		return
	}
	type diskMeta struct {
		size    int64
		modTime time.Time
	}
	onDisk := make(map[string]diskMeta, len(items))
	for _, item := range items {
		name := item.Name()
		if strings.HasPrefix(name, ".") || item.IsDir() {
			continue
		}
		info, err := item.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		onDisk[name] = diskMeta{size: info.Size(), modTime: info.ModTime()}
	}

	seen := make(map[string]bool, len(onDisk))
	filterQueue := func(in []s3Entry) []s3Entry {
		out := make([]s3Entry, 0, len(in))
		for _, ent := range in {
			if ent.Key == "" || seen[ent.Key] {
				continue
			}
			dm, ok := onDisk[ent.Key]
			if !ok {
				continue
			}
			ent.Size = dm.size
			if ent.CreatedAt <= 0 {
				ent.CreatedAt = dm.modTime.UnixNano()
			}
			if ent.Freq > s3fifoMaxFreq {
				ent.Freq = s3fifoMaxFreq
			}
			seen[ent.Key] = true
			out = append(out, ent)
		}
		return out
	}
	c.small = filterQueue(c.small)
	c.main = filterQueue(c.main)

	// 磁盘上有但索引漏记的文件，按写入时间从旧到新补进 Small 队列。
	type missingFile struct {
		key     string
		size    int64
		modTime time.Time
	}
	var missing []missingFile
	for name, dm := range onDisk {
		if !seen[name] && name != excludeUntracked {
			missing = append(missing, missingFile{key: name, size: dm.size, modTime: dm.modTime})
		}
	}
	sort.Slice(missing, func(i, j int) bool {
		if missing[i].modTime.Equal(missing[j].modTime) {
			return missing[i].key < missing[j].key
		}
		return missing[i].modTime.Before(missing[j].modTime)
	})
	for _, mf := range missing {
		c.small = append(c.small, s3Entry{
			Key:       mf.key,
			Size:      mf.size,
			CreatedAt: mf.modTime.UnixNano(),
		})
		seen[mf.key] = true
	}

	// 去重并裁剪 Ghost（不含当前仍在缓存中的 key）。
	cleanGhost := make([]string, 0, len(c.ghost))
	ghostSeen := make(map[string]bool, len(c.ghost))
	for _, k := range c.ghost {
		if k == "" || seen[k] || ghostSeen[k] {
			continue
		}
		ghostSeen[k] = true
		cleanGhost = append(cleanGhost, k)
	}
	if len(cleanGhost) > s3fifoMaxGhost {
		cleanGhost = cleanGhost[len(cleanGhost)-s3fifoMaxGhost:]
	}
	c.ghost = cleanGhost
}

func (c *diskCache) evictLocked(dir string, now time.Time, ttl time.Duration, protectKey string) {
	// 1. 先清理已过 TTL 的条目。
	if ttl > 0 {
		c.small = c.sweepExpiredLocked(dir, c.small, now, ttl, protectKey)
		c.main = c.sweepExpiredLocked(dir, c.main, now, ttl, protectKey)
	}
	if c.maxBytes <= 0 {
		return
	}

	smallBytes := sumEntryBytes(c.small)
	mainBytes := sumEntryBytes(c.main)
	smallBudget := max(c.maxBytes/10, 1)
	maxSteps := 4*(len(c.small)+len(c.main)) + 16

	for steps := 0; smallBytes+mainBytes > c.maxBytes && steps < maxSteps; steps++ {
		canEvictSmall := len(c.small) > 0 && !(len(c.small) == 1 && c.small[0].Key == protectKey)
		canEvictMain := len(c.main) > 0 && !(len(c.main) == 1 && c.main[0].Key == protectKey)

		if smallBytes > smallBudget && canEvictSmall {
			ent := c.small[0]
			c.small = c.small[1:]
			smallBytes -= ent.Size
			if ent.Key == protectKey {
				c.small = append(c.small, ent)
				smallBytes += ent.Size
				continue
			}
			if ent.Freq > 0 {
				ent.Freq = 0
				c.main = append(c.main, ent)
				mainBytes += ent.Size
			} else {
				removeCacheFile(dir, ent.Key)
				c.pushGhostLocked(ent.Key)
			}
			continue
		}

		if canEvictMain {
			ent := c.main[0]
			c.main = c.main[1:]
			mainBytes -= ent.Size
			if ent.Key == protectKey {
				c.main = append(c.main, ent)
				mainBytes += ent.Size
				continue
			}
			if ent.Freq > 0 {
				ent.Freq--
				c.main = append(c.main, ent)
				mainBytes += ent.Size
			} else {
				removeCacheFile(dir, ent.Key)
			}
			continue
		}

		if canEvictSmall {
			ent := c.small[0]
			c.small = c.small[1:]
			smallBytes -= ent.Size
			if ent.Key == protectKey {
				c.small = append(c.small, ent)
				smallBytes += ent.Size
				continue
			}
			if ent.Freq > 0 {
				ent.Freq--
				c.small = append(c.small, ent)
				smallBytes += ent.Size
			} else {
				removeCacheFile(dir, ent.Key)
				c.pushGhostLocked(ent.Key)
			}
			continue
		}
		break
	}
}

func (c *diskCache) sweepExpiredLocked(dir string, q []s3Entry, now time.Time, ttl time.Duration, protectKey string) []s3Entry {
	out := q[:0]
	for _, ent := range q {
		if ent.Key != protectKey && now.Sub(time.Unix(0, ent.CreatedAt)) >= ttl {
			removeCacheFile(dir, ent.Key)
			continue
		}
		out = append(out, ent)
	}
	return out
}

func (c *diskCache) findLocked(key string) (queue int, idx int) {
	for i := range c.small {
		if c.small[i].Key == key {
			return 1, i
		}
	}
	for i := range c.main {
		if c.main[i].Key == key {
			return 2, i
		}
	}
	return 0, -1
}

func (c *diskCache) removeIndexEntryLocked(queue, idx int) {
	if queue == 1 {
		c.small = append(c.small[:idx], c.small[idx+1:]...)
	} else if queue == 2 {
		c.main = append(c.main[:idx], c.main[idx+1:]...)
	}
}

func (c *diskCache) pushGhostLocked(key string) {
	if gIdx := slices.Index(c.ghost, key); gIdx >= 0 {
		c.ghost = append(c.ghost[:gIdx], c.ghost[gIdx+1:]...)
	}
	c.ghost = append(c.ghost, key)
	if len(c.ghost) > s3fifoMaxGhost {
		c.ghost = c.ghost[len(c.ghost)-s3fifoMaxGhost:]
	}
}

func (c *diskCache) saveLocked(dir string) {
	if dir == "" {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	body, err := json.Marshal(s3State{
		Version: 1,
		Small:   c.small,
		Main:    c.main,
		Ghost:   c.ghost,
	})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".s3fifo-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, filepath.Join(dir, s3fifoIndexFile)); err != nil {
		_ = os.Remove(tmpName)
	}
}

func sumEntryBytes(q []s3Entry) int64 {
	var total int64
	for _, ent := range q {
		total += ent.Size
	}
	return total
}

func removeCacheFile(dir, key string) {
	if dir == "" || key == "" || strings.HasPrefix(key, ".") {
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	st, err := root.Lstat(key)
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	_ = root.Remove(key)
}
