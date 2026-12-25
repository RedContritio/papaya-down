package app

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redcontritio/papaya-down/internal/apperr"
)

const (
	maxBookmarks     = 200
	maxBookmarkRunes = 120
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
	slices.SortStableFunc(bookmarks, func(left, right Bookmark) int {
		return cmp.Compare(right.CreatedAt, left.CreatedAt)
	})
	a.bookmarks = bookmarks[:min(len(bookmarks), maxBookmarks)]
}

func (a *App) ListBookmarks() []Bookmark {
	a.bookmarksMu.Lock()
	defer a.bookmarksMu.Unlock()
	return append([]Bookmark{}, a.bookmarks...)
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

	bookmark := Bookmark{Query: query, Label: label, Kind: kind, Group: group, CreatedAt: time.Now().UnixMilli()}
	if len(a.bookmarks) > 0 {
		bookmark.CreatedAt = max(bookmark.CreatedAt, a.bookmarks[0].CreatedAt)
	}
	index := slices.IndexFunc(a.bookmarks, func(existing Bookmark) bool {
		return strings.ToLower(existing.Query) == queryKey && strings.ToLower(existing.Group) == groupKey &&
			normalizeBookmarkKind(existing.Kind) == kind
	})
	if index >= 0 {
		existing := a.bookmarks[index]
		existing.Label, existing.Kind, existing.CreatedAt = bookmark.Label, bookmark.Kind, bookmark.CreatedAt
		bookmark = existing
	} else {
		bookmark.ID = rand.Text()
	}

	next := make([]Bookmark, 1, len(a.bookmarks)+1)
	next[0] = bookmark
	for i, existing := range a.bookmarks {
		if i != index {
			next = append(next, existing)
		}
	}
	next = next[:min(len(next), maxBookmarks)]
	if err := a.saveBookmarks(next); err != nil {
		return Bookmark{}, nil, err
	}
	return bookmark, slices.Clone(next), nil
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
