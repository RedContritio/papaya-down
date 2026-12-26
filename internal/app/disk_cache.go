package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	s3fifoIndexFile            = ".s3fifo.json"
	s3fifoMaxFreq              = 3
	s3fifoMaxGhost             = 2048
	defaultDiskCacheFlushDelay = 5 * time.Second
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

type s3Node struct {
	prev, next *s3Node
	queue      uint8 // 1 = small, 2 = main
	ent        s3Entry
}

type s3List struct {
	head, tail *s3Node
	len        int
	bytes      int64
}

func (l *s3List) pushBack(n *s3Node, queue uint8) {
	n.queue = queue
	n.prev = l.tail
	n.next = nil
	if l.tail != nil {
		l.tail.next = n
	} else {
		l.head = n
	}
	l.tail = n
	l.len++
	l.bytes += n.ent.Size
}

func (l *s3List) popFront() *s3Node {
	n := l.head
	if n == nil {
		return nil
	}
	l.remove(n)
	return n
}

func (l *s3List) remove(n *s3Node) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		l.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		l.tail = n.prev
	}
	n.prev = nil
	n.next = nil
	n.queue = 0
	l.len--
	l.bytes -= n.ent.Size
}

func (l *s3List) reset() {
	l.head = nil
	l.tail = nil
	l.len = 0
	l.bytes = 0
}

func (l *s3List) slice() []s3Entry {
	if l.len == 0 {
		return nil
	}
	out := make([]s3Entry, 0, l.len)
	for n := l.head; n != nil; n = n.next {
		out = append(out, n.ent)
	}
	return out
}

type s3GhostNode struct {
	prev, next *s3GhostNode
	key        string
}

type s3GhostList struct {
	head, tail *s3GhostNode
	len        int
}

func (g *s3GhostList) pushBack(n *s3GhostNode) {
	n.prev = g.tail
	n.next = nil
	if g.tail != nil {
		g.tail.next = n
	} else {
		g.head = n
	}
	g.tail = n
	g.len++
}

func (g *s3GhostList) popFront() *s3GhostNode {
	n := g.head
	if n == nil {
		return nil
	}
	g.remove(n)
	return n
}

func (g *s3GhostList) remove(n *s3GhostNode) {
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		g.head = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		g.tail = n.prev
	}
	n.prev = nil
	n.next = nil
	g.len--
}

func (g *s3GhostList) reset() {
	g.head = nil
	g.tail = nil
	g.len = 0
}

func (g *s3GhostList) slice() []string {
	if g.len == 0 {
		return nil
	}
	out := make([]string, 0, g.len)
	for n := g.head; n != nil; n = n.next {
		out = append(out, n.key)
	}
	return out
}

// diskCache 实现带固定 TTL 的字节限额 S3-FIFO 磁盘缓存（Small 10% + Main 90% + Ghost）。
// 索引保存在目录内隐藏文件 .s3fifo.json 中，与文件 ModTime 解耦，启动或异常重启时自动与磁盘对账。
type diskCache struct {
	mu         sync.Mutex
	maxBytes   int64
	now        func() time.Time
	flushDelay time.Duration

	dir          string
	loaded       bool
	small        s3List
	main         s3List
	entries      map[string]*s3Node
	ghost        s3GhostList
	ghostMap     map[string]*s3GhostNode
	minCreatedAt int64

	dirty      bool
	flushTimer *time.Timer
	flushGen   uint64
}

func newDiskCache(maxBytes int64) *diskCache {
	return &diskCache{
		maxBytes:   maxBytes,
		now:        time.Now,
		flushDelay: defaultDiskCacheFlushDelay,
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

// Flush 同步将脏索引落盘并取消待执行的延迟写定时器。
func (c *diskCache) Flush() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked()
}

func (c *diskCache) flushLocked() {
	if c.flushTimer != nil {
		c.flushTimer.Stop()
		c.flushTimer = nil
	}
	c.flushGen++
	if !c.dirty || c.dir == "" {
		c.dirty = false
		return
	}
	c.saveLocked(c.dir)
	c.dirty = false
}

func (c *diskCache) markDirtyLocked() {
	c.dirty = true
	if c.flushTimer != nil {
		return
	}
	delay := c.flushDelay
	if delay <= 0 {
		delay = defaultDiskCacheFlushDelay
	}
	c.flushGen++
	gen := c.flushGen
	c.flushTimer = time.AfterFunc(delay, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.flushGen != gen {
			return
		}
		c.flushTimer = nil
		if c.dirty && c.dir != "" {
			c.saveLocked(c.dir)
			c.dirty = false
		}
	})
}

func (c *diskCache) trackCreatedAtLocked(createdAt int64) {
	if createdAt > 0 && (c.minCreatedAt == 0 || createdAt < c.minCreatedAt) {
		c.minCreatedAt = createdAt
	}
}

func (c *diskCache) insertNodeLocked(queue uint8, ent s3Entry) *s3Node {
	if c.entries == nil {
		c.entries = make(map[string]*s3Node)
	}
	node := &s3Node{ent: ent}
	if queue == 2 {
		c.main.pushBack(node, 2)
	} else {
		c.small.pushBack(node, 1)
	}
	c.entries[ent.Key] = node
	c.trackCreatedAtLocked(ent.CreatedAt)
	return node
}

func (c *diskCache) removeNodeLocked(node *s3Node) {
	if node == nil {
		return
	}
	if node.queue == 1 {
		c.small.remove(node)
	} else if node.queue == 2 {
		c.main.remove(node)
	}
	delete(c.entries, node.ent.Key)
}

func (c *diskCache) removeGhostLocked(key string) bool {
	if gnode, ok := c.ghostMap[key]; ok {
		c.ghost.remove(gnode)
		delete(c.ghostMap, key)
		return true
	}
	return false
}

// Touch 记录一次缓存命中并检查 TTL；若条目不存在或已过期（同时清理磁盘文件）返回 false。
func (c *diskCache) Touch(dir, key string, ttl time.Duration) bool {
	if dir == "" || key == "" || strings.HasPrefix(key, ".") {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLoadedLocked(dir, "")

	node := c.entries[key]
	inserted := false
	if node == nil {
		st, err := os.Stat(filepath.Join(dir, key))
		if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 {
			return false
		}
		node = c.insertNodeLocked(1, s3Entry{
			Key:       key,
			Size:      st.Size(),
			CreatedAt: st.ModTime().UnixNano(),
		})
		inserted = true
	}

	now := c.currentTime()
	if ttl > 0 && now.Sub(time.Unix(0, node.ent.CreatedAt)) >= ttl {
		c.removeNodeLocked(node)
		removeCacheFile(dir, key)
		c.markDirtyLocked()
		return false
	}
	if node.ent.Freq < s3fifoMaxFreq {
		node.ent.Freq++
		c.markDirtyLocked()
	} else if inserted {
		c.markDirtyLocked()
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
	if node := c.entries[key]; node != nil {
		delta := size - node.ent.Size
		if node.queue == 1 {
			c.small.bytes += delta
		} else if node.queue == 2 {
			c.main.bytes += delta
		}
		node.ent.Size = size
		node.ent.CreatedAt = createdAt
		if node.ent.Freq < s3fifoMaxFreq {
			node.ent.Freq++
		}
		c.trackCreatedAtLocked(createdAt)
	} else if c.removeGhostLocked(key) {
		c.insertNodeLocked(2, s3Entry{Key: key, Size: size, CreatedAt: createdAt})
	} else {
		c.insertNodeLocked(1, s3Entry{Key: key, Size: size, CreatedAt: createdAt})
	}

	c.evictLocked(dir, now, ttl, key)
	c.markDirtyLocked()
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
	if node := c.entries[key]; node != nil {
		c.removeNodeLocked(node)
		changed = true
	}
	if c.removeGhostLocked(key) {
		changed = true
	}
	removeCacheFile(dir, key)
	if changed {
		c.markDirtyLocked()
	}
}

// Prune 与磁盘文件全量对账，按 TTL 与 S3-FIFO 容量上限淘汰多余文件并同步落盘。
func (c *diskCache) Prune(dir string, ttl time.Duration) {
	if dir == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked()
	c.reconcileLocked(dir, "")
	c.evictLocked(dir, c.currentTime(), ttl, "")
	c.dirty = true
	c.flushLocked()
}

// Clear 清空内存队列、索引文件及目录内全部缓存文件。
func (c *diskCache) Clear(dir string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dir != "" && c.dir != dir {
		c.flushLocked()
	} else {
		if c.flushTimer != nil {
			c.flushTimer.Stop()
			c.flushTimer = nil
		}
		c.flushGen++
		c.dirty = false
	}
	c.resetStateLocked(dir, false)
	if dir != "" {
		if root, err := os.OpenRoot(dir); err == nil {
			_ = root.Remove(s3fifoIndexFile)
			_ = root.Close()
		}
	}
	return clearCacheDir(dir)
}

func (c *diskCache) resetStateLocked(dir string, loaded bool) {
	c.dir = dir
	c.loaded = loaded
	c.small.reset()
	c.main.reset()
	c.entries = make(map[string]*s3Node)
	c.ghost.reset()
	c.ghostMap = make(map[string]*s3GhostNode)
	c.minCreatedAt = 0
}

func (c *diskCache) ensureLoadedLocked(dir, excludeUntracked string) {
	if c.loaded && c.dir == dir {
		return
	}
	if c.loaded && c.dir != "" && c.dir != dir {
		c.flushLocked()
	}
	c.reconcileLocked(dir, excludeUntracked)
}

func (c *diskCache) reconcileLocked(dir, excludeUntracked string) {
	c.resetStateLocked(dir, true)

	var st s3State
	if b, err := os.ReadFile(filepath.Join(dir, s3fifoIndexFile)); err == nil {
		_ = json.Unmarshal(b, &st)
	}

	items, err := os.ReadDir(dir)
	if err != nil {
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

	loadQueue := func(in []s3Entry, queue uint8) {
		for _, ent := range in {
			if ent.Key == "" {
				continue
			}
			if _, dup := c.entries[ent.Key]; dup {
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
			c.insertNodeLocked(queue, ent)
		}
	}
	loadQueue(st.Small, 1)
	loadQueue(st.Main, 2)

	// 磁盘上有但索引漏记的文件，按写入时间从旧到新补进 Small 队列。
	type missingFile struct {
		key     string
		size    int64
		modTime time.Time
	}
	var missing []missingFile
	for name, dm := range onDisk {
		if _, ok := c.entries[name]; !ok && name != excludeUntracked {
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
		c.insertNodeLocked(1, s3Entry{
			Key:       mf.key,
			Size:      mf.size,
			CreatedAt: mf.modTime.UnixNano(),
		})
	}

	// 去重并裁剪 Ghost（不含当前仍在缓存中的 key）。
	for _, k := range st.Ghost {
		if k == "" {
			continue
		}
		if _, live := c.entries[k]; live {
			continue
		}
		if _, dup := c.ghostMap[k]; dup {
			continue
		}
		c.pushGhostLocked(k)
	}
}

func (c *diskCache) evictLocked(dir string, now time.Time, ttl time.Duration, protectKey string) {
	// 1. 仅当存在可能已过 TTL 的条目时才执行过期扫描，常规 Put 保持 O(1)。
	if ttl > 0 && c.minCreatedAt > 0 && now.Sub(time.Unix(0, c.minCreatedAt)) >= ttl {
		c.minCreatedAt = 0
		c.sweepExpiredLocked(dir, &c.small, now, ttl, protectKey)
		c.sweepExpiredLocked(dir, &c.main, now, ttl, protectKey)
	}
	if c.maxBytes <= 0 {
		return
	}

	smallBudget := max(c.maxBytes/10, 1)
	maxSteps := 4*(c.small.len+c.main.len) + 16

	for steps := 0; c.small.bytes+c.main.bytes > c.maxBytes && steps < maxSteps; steps++ {
		canEvictSmall := c.small.len > 0 && !(c.small.len == 1 && c.small.head.ent.Key == protectKey)
		canEvictMain := c.main.len > 0 && !(c.main.len == 1 && c.main.head.ent.Key == protectKey)

		if c.small.bytes > smallBudget && canEvictSmall {
			node := c.small.popFront()
			if node.ent.Key == protectKey {
				c.small.pushBack(node, 1)
				continue
			}
			if node.ent.Freq > 0 {
				node.ent.Freq = 0
				c.main.pushBack(node, 2)
			} else {
				delete(c.entries, node.ent.Key)
				removeCacheFile(dir, node.ent.Key)
				c.pushGhostLocked(node.ent.Key)
			}
			continue
		}

		if canEvictMain {
			node := c.main.popFront()
			if node.ent.Key == protectKey {
				c.main.pushBack(node, 2)
				continue
			}
			if node.ent.Freq > 0 {
				node.ent.Freq--
				c.main.pushBack(node, 2)
			} else {
				delete(c.entries, node.ent.Key)
				removeCacheFile(dir, node.ent.Key)
			}
			continue
		}

		if canEvictSmall {
			node := c.small.popFront()
			if node.ent.Key == protectKey {
				c.small.pushBack(node, 1)
				continue
			}
			if node.ent.Freq > 0 {
				node.ent.Freq--
				c.small.pushBack(node, 1)
			} else {
				delete(c.entries, node.ent.Key)
				removeCacheFile(dir, node.ent.Key)
				c.pushGhostLocked(node.ent.Key)
			}
			continue
		}
		break
	}
}

func (c *diskCache) sweepExpiredLocked(dir string, list *s3List, now time.Time, ttl time.Duration, protectKey string) {
	for node := list.head; node != nil; {
		next := node.next
		if node.ent.Key != protectKey && now.Sub(time.Unix(0, node.ent.CreatedAt)) >= ttl {
			list.remove(node)
			delete(c.entries, node.ent.Key)
			removeCacheFile(dir, node.ent.Key)
		} else {
			c.trackCreatedAtLocked(node.ent.CreatedAt)
		}
		node = next
	}
}

func (c *diskCache) findLocked(key string) (queue int, ent *s3Entry) {
	if node := c.entries[key]; node != nil {
		return int(node.queue), &node.ent
	}
	return 0, nil
}

func (c *diskCache) pushGhostLocked(key string) {
	if c.ghostMap == nil {
		c.ghostMap = make(map[string]*s3GhostNode)
	}
	if old, ok := c.ghostMap[key]; ok {
		c.ghost.remove(old)
		delete(c.ghostMap, key)
	}
	node := &s3GhostNode{key: key}
	c.ghost.pushBack(node)
	c.ghostMap[key] = node
	for c.ghost.len > s3fifoMaxGhost {
		evicted := c.ghost.popFront()
		if evicted != nil {
			delete(c.ghostMap, evicted.key)
		}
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
		Small:   c.small.slice(),
		Main:    c.main.slice(),
		Ghost:   c.ghost.slice(),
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
