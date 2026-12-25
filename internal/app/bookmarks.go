package app

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redcontritio/papaya-down/internal/apperr"
)

const (
	maxBookmarks       = 200
	maxBookmarkRunes   = 120
	bookmarkHalfLifeMs = float64(7 * 24 * time.Hour / time.Millisecond)
)

type AddBookmarkReq struct {
	Query string `json:"query"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Group string `json:"group"`
}

func (a *App) bookmarksPath() string {
	return filepath.Join(a.StateDir(), "bookmarks.json")
}

func (a *App) loadBookmarks() {
	path := a.bookmarksPath()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		log.Printf("读取收藏失败: %v", err)
		return
	}
	var bookmarks []Bookmark
	if err := json.Unmarshal(data, &bookmarks); err != nil {
		backup := fmt.Sprintf("%s.corrupt.%d", path, time.Now().UnixNano())
		if err := os.Rename(path, backup); err != nil {
			log.Printf("隔离损坏的收藏文件失败: %v", err)
		}
		return
	}
	for i := range bookmarks {
		bookmarks[i].Kind = normalizeBookmarkKind(bookmarks[i].Kind)
	}
	sortBookmarks(bookmarks, time.Now().UnixMilli())
	a.bookmarks = bookmarks[:min(len(bookmarks), maxBookmarks)]
}

func bookmarkRefTime(b Bookmark) int64 {
	if b.LastUsedAt > 0 {
		return b.LastUsedAt
	}
	return b.CreatedAt
}

// bookmarkEffectiveScore 按 7 天半衰期计算快捷收藏在 nowMs 时刻的 Frecency 分值。
// 兼容旧版未记录 score 的条目（默认以初始分 1.0 + created_at 计算）。
func bookmarkEffectiveScore(b Bookmark, nowMs int64) float64 {
	base := b.Score
	if base <= 0 || math.IsNaN(base) || math.IsInf(base, 0) {
		base = 1.0
	}
	ref := bookmarkRefTime(b)
	if ref <= 0 || nowMs <= ref {
		return base
	}
	return base * math.Exp2(-float64(nowMs-ref)/bookmarkHalfLifeMs)
}

func sortBookmarks(list []Bookmark, nowMs int64) {
	slices.SortStableFunc(list, func(left, right Bookmark) int {
		ls := bookmarkEffectiveScore(left, nowMs)
		rs := bookmarkEffectiveScore(right, nowMs)
		if math.Abs(rs-ls) > 1e-9 {
			return cmp.Compare(rs, ls)
		}
		if c := cmp.Compare(bookmarkRefTime(right), bookmarkRefTime(left)); c != 0 {
			return c
		}
		if c := cmp.Compare(right.CreatedAt, left.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(left.ID, right.ID)
	})
}

func nextBookmarkTimestamp(list []Bookmark, nowMs int64) int64 {
	ts := nowMs
	for _, b := range list {
		if b.CreatedAt >= ts {
			ts = b.CreatedAt + 1
		}
		if b.LastUsedAt >= ts {
			ts = b.LastUsedAt + 1
		}
	}
	return ts
}

func (a *App) ListBookmarks() []Bookmark {
	a.bookmarksMu.Lock()
	defer a.bookmarksMu.Unlock()
	out := append([]Bookmark{}, a.bookmarks...)
	sortBookmarks(out, time.Now().UnixMilli())
	return out
}

func normalizeBookmarkKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "cast", "genre", "studio", "director", "series", "keyword":
		return kind
	default:
		return "keyword"
	}
}

func (a *App) AddBookmark(req AddBookmarkReq) (Bookmark, []Bookmark, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" || utf8.RuneCountInString(query) > maxBookmarkRunes {
		return Bookmark{}, nil, apperr.New(apperr.CodeInvalidInput, "收藏搜索词须为 1 至 120 个字符")
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = query
	}
	if utf8.RuneCountInString(label) > maxBookmarkRunes {
		label = string([]rune(label)[:maxBookmarkRunes])
	}
	kind := normalizeBookmarkKind(req.Kind)
	group := strings.TrimSpace(req.Group)
	queryKey, groupKey := strings.ToLower(query), strings.ToLower(group)

	a.bookmarksMu.Lock()
	defer a.bookmarksMu.Unlock()

	nowMs := nextBookmarkTimestamp(a.bookmarks, time.Now().UnixMilli())
	bookmark := Bookmark{
		Query:      query,
		Label:      label,
		Kind:       kind,
		Group:      group,
		CreatedAt:  nowMs,
		Score:      1.0,
		LastUsedAt: nowMs,
	}
	index := slices.IndexFunc(a.bookmarks, func(existing Bookmark) bool {
		return strings.ToLower(existing.Query) == queryKey && strings.ToLower(existing.Group) == groupKey &&
			normalizeBookmarkKind(existing.Kind) == kind
	})
	if index >= 0 {
		existing := a.bookmarks[index]
		existing.Label = bookmark.Label
		existing.Kind = bookmark.Kind
		existing.CreatedAt = nowMs
		existing.Score = bookmarkEffectiveScore(existing, nowMs) + 1.0
		existing.LastUsedAt = nowMs
		bookmark = existing
	} else {
		bookmark.ID = rand.Text()
	}

	next := make([]Bookmark, 0, len(a.bookmarks)+1)
	next = append(next, bookmark)
	for i, existing := range a.bookmarks {
		if i != index {
			next = append(next, existing)
		}
	}
	sortBookmarks(next, nowMs)
	next = next[:min(len(next), maxBookmarks)]
	if err := a.saveBookmarks(next); err != nil {
		return Bookmark{}, nil, err
	}
	return bookmark, slices.Clone(next), nil
}

// TouchBookmarkForSearch 在发起新搜索时为命中的快捷收藏累计一次 Frecency 使用记录。
func (a *App) TouchBookmarkForSearch(query, group, kind string) bool {
	return a.touchBookmarkAt(query, group, kind, time.Now().UnixMilli())
}

func (a *App) touchBookmarkAt(query, group, kind string, nowMs int64) bool {
	queryKey := strings.ToLower(strings.TrimSpace(query))
	if queryKey == "" {
		return false
	}
	groupKey := strings.ToLower(strings.TrimSpace(group))
	kindNorm := normalizeBookmarkKind(kind)

	a.bookmarksMu.Lock()
	defer a.bookmarksMu.Unlock()

	idx := -1
	for i, b := range a.bookmarks {
		if strings.ToLower(b.Query) == queryKey && strings.ToLower(b.Group) == groupKey &&
			normalizeBookmarkKind(b.Kind) == kindNorm {
			idx = i
			break
		}
	}
	if idx < 0 && kindNorm == "keyword" {
		// series 标签实际以 keyword 模式搜索，优先匹配 series，其次匹配同词同组的其他类型标签。
		fallback := -1
		for i, b := range a.bookmarks {
			if strings.ToLower(b.Query) != queryKey || strings.ToLower(b.Group) != groupKey {
				continue
			}
			if normalizeBookmarkKind(b.Kind) == "series" {
				idx = i
				break
			}
			if fallback < 0 {
				fallback = i
			}
		}
		if idx < 0 {
			idx = fallback
		}
	}
	if idx < 0 {
		return false
	}

	next := slices.Clone(a.bookmarks)
	ts := max(nowMs, bookmarkRefTime(next[idx]))
	next[idx].Score = bookmarkEffectiveScore(next[idx], ts) + 1.0
	next[idx].LastUsedAt = ts
	sortBookmarks(next, ts)
	if err := a.saveBookmarks(next); err != nil {
		log.Printf("更新收藏使用热度失败: %v", err)
		a.bookmarks = next
	}
	return true
}

func (a *App) DeleteBookmark(id string) ([]Bookmark, error) {
	a.bookmarksMu.Lock()
	defer a.bookmarksMu.Unlock()

	index := slices.IndexFunc(a.bookmarks, func(bookmark Bookmark) bool {
		return bookmark.ID == id
	})
	if index < 0 {
		return nil, apperr.New(apperr.CodeNotFound, "收藏不存在")
	}
	next := slices.Delete(slices.Clone(a.bookmarks), index, index+1)
	if err := a.saveBookmarks(next); err != nil {
		return nil, err
	}
	return slices.Clone(next), nil
}

func (a *App) saveBookmarks(bookmarks []Bookmark) error {
	if err := writeBookmarks(a.bookmarksPath(), bookmarks); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "保存收藏失败", err)
	}
	a.bookmarks = bookmarks
	return nil
}

func writeBookmarks(path string, bookmarks []Bookmark) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".bookmarks-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(bookmarks)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
