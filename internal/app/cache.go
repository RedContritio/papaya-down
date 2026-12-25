package app

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxPreviewCacheTotalBytes int64 = 512 << 20 // 512 MB
	maxCoverCacheTotalBytes   int64 = 128 << 20 // 128 MB
)

type cachedPage struct {
	HTML     string
	FinalURL string
}

type pageCacheEntry struct {
	cachedPage
	expires time.Time
}

// pageCache 是有界内存 TTL 页面缓存，用于减少重复解析同一详情页的延迟。
type pageCache struct {
	mu      sync.Mutex
	maxSize int
	items   map[string]pageCacheEntry
}

func newPageCache(maxSize int) *pageCache {
	if maxSize <= 0 {
		maxSize = 128
	}
	return &pageCache{
		maxSize: maxSize,
		items:   make(map[string]pageCacheEntry, 32),
	}
}

func (c *pageCache) Get(key string) (cachedPage, bool) {
	if c == nil || key == "" {
		return cachedPage{}, false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.items[key]
	if !ok {
		return cachedPage{}, false
	}
	if !ent.expires.After(now) {
		delete(c.items, key)
		return cachedPage{}, false
	}
	return ent.cachedPage, true
}

func (c *pageCache) Set(key string, page cachedPage, ttl time.Duration) {
	if c == nil || key == "" || ttl <= 0 || page.HTML == "" {
		return
	}
	now := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= c.maxSize {
		for k, v := range c.items {
			if !v.expires.After(now) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= c.maxSize {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range c.items {
				if oldestKey == "" || v.expires.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.expires
				}
			}
			if oldestKey != "" {
				delete(c.items, oldestKey)
			}
		}
	}
	c.items[key] = pageCacheEntry{cachedPage: page, expires: now.Add(ttl)}
}

func (c *pageCache) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

func (c *pageCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.items = make(map[string]pageCacheEntry, 32)
	c.mu.Unlock()
}

func pruneCacheDir(dir string, maxBytes int64) {
	if dir == "" || maxBytes <= 0 {
		return
	}
	newDiskCache(maxBytes).Prune(dir, 0)
}

func cacheDirStats(dir string) (bytes int64, count int) {
	if dir == "" {
		return 0, 0
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, item := range items {
		if strings.HasPrefix(item.Name(), ".") || item.IsDir() {
			continue
		}
		info, err := item.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		bytes += info.Size()
		count++
	}
	return bytes, count
}

func clearCacheDir(dir string) error {
	if dir == "" {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	items, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, item := range items {
		name := item.Name()
		if item.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		st, err := root.Lstat(name)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		_ = root.Remove(name)
	}
	return nil
}

func (a *App) previewCacheDir() string {
	cfg := a.configSnapshot()
	return filepath.Join(cfg.CacheDir(a.StateDir()), "preview")
}

func (a *App) coverCacheDir() string {
	cfg := a.configSnapshot()
	return filepath.Join(cfg.CacheDir(a.StateDir()), "cover")
}

// CacheStats 返回试看片、封面与 HLS 分片磁盘缓存占用。
func (a *App) CacheStats() CacheStatsView {
	pBytes, pFiles := cacheDirStats(a.previewCacheDir())
	cBytes, cFiles := cacheDirStats(a.coverCacheDir())
	hBytes, hFiles := cacheDirStats(a.hlsCacheDir())
	return CacheStatsView{
		PreviewBytes: pBytes,
		CoverBytes:   cBytes,
		HLSBytes:     hBytes,
		TotalBytes:   pBytes + cBytes + hBytes,
		Files:        pFiles + cFiles + hFiles,
	}
}

func (a *App) previewCacheTTL() time.Duration {
	cfg := a.configSnapshot()
	if cfg.Cache.PreviewTTLDays <= 0 {
		return 0
	}
	return time.Duration(cfg.Cache.PreviewTTLDays) * 24 * time.Hour
}

func (a *App) coverCacheTTL() time.Duration {
	cfg := a.configSnapshot()
	if cfg.Cache.CoverTTLMinutes <= 0 {
		return 0
	}
	return time.Duration(cfg.Cache.CoverTTLMinutes) * time.Minute
}

// ClearCache 清空试看片、封面磁盘缓存与页面内存缓存。
func (a *App) ClearCache() (CacheStatsView, error) {
	a.previewCacheMu.Lock()
	var errP error
	if a.previewCache != nil {
		errP = a.previewCache.Clear(a.previewCacheDir())
	} else {
		errP = clearCacheDir(a.previewCacheDir())
	}
	a.previewCacheMu.Unlock()
	var errC error
	if a.coverCache != nil {
		errC = a.coverCache.Clear(a.coverCacheDir())
	} else {
		errC = clearCacheDir(a.coverCacheDir())
	}
	var errH error
	if a.hlsCache != nil {
		errH = a.hlsCache.Clear(a.hlsCacheDir())
	} else {
		errH = clearCacheDir(a.hlsCacheDir())
	}
	a.pages.Clear()
	if errP != nil {
		return a.CacheStats(), errP
	}
	if errC != nil {
		return a.CacheStats(), errC
	}
	if errH != nil {
		return a.CacheStats(), errH
	}
	return a.CacheStats(), nil
}
