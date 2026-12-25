package app

import (
	"cmp"
	"crypto/rand"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redcontritio/papaya-down/internal/apperr"
)

const (
	maxSearchHistory     = 30
	maxHistoryQueryRunes = 120
)

func (a *App) searchHistoryPath() string {
	return filepath.Join(a.StateDir(), "search_history.json")
}

func (a *App) loadSearchHistory() {
	history := loadStateList[SearchHistoryItem](a.searchHistoryPath())
	slices.SortStableFunc(history, func(left, right SearchHistoryItem) int {
		return cmp.Compare(right.SearchedAt, left.SearchedAt)
	})
	a.history = history[:min(len(history), maxSearchHistory)]
}

func (a *App) ListSearchHistory() []SearchHistoryItem {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	return append([]SearchHistoryItem{}, a.history...)
}

func normalizeHistoryKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "keyword" {
		return ""
	}
	return kind
}

func (a *App) RecordSearchHistory(query, group, kind string) []SearchHistoryItem {
	query = strings.TrimSpace(query)
	queryKey := strings.ToLower(query)
	if query == "" || strings.HasPrefix(queryKey, "http://") || strings.HasPrefix(queryKey, "https://") ||
		utf8.RuneCountInString(query) > maxHistoryQueryRunes {
		return a.ListSearchHistory()
	}
	group = strings.TrimSpace(group)
	groupKey := strings.ToLower(group)
	kind = normalizeHistoryKind(kind)

	a.historyMu.Lock()
	defer a.historyMu.Unlock()

	item := SearchHistoryItem{Query: query, Group: group, Kind: kind, SearchedAt: time.Now().UnixMilli()}
	if len(a.history) > 0 {
		item.SearchedAt = max(item.SearchedAt, a.history[0].SearchedAt)
	}
	index := slices.IndexFunc(a.history, func(existing SearchHistoryItem) bool {
		return strings.ToLower(existing.Query) == queryKey && strings.ToLower(existing.Group) == groupKey && normalizeHistoryKind(existing.Kind) == kind
	})
	if index >= 0 {
		existing := a.history[index]
		item.ID, item.Query, item.Group = existing.ID, existing.Query, existing.Group
	} else {
		item.ID = rand.Text()
	}

	next := make([]SearchHistoryItem, 1, len(a.history)+1)
	next[0] = item
	for i, existing := range a.history {
		if i != index {
			next = append(next, existing)
		}
	}
	next = next[:min(len(next), maxSearchHistory)]
	if err := a.saveSearchHistory(next); err != nil {
		log.Print(err)
		a.history = next
	}
	return slices.Clone(next)
}

func (a *App) DeleteSearchHistory(id string) ([]SearchHistoryItem, error) {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()

	index := slices.IndexFunc(a.history, func(item SearchHistoryItem) bool {
		return item.ID == id
	})
	if index < 0 {
		return nil, apperr.New(apperr.CodeNotFound, "搜索历史不存在")
	}
	next := slices.Delete(slices.Clone(a.history), index, index+1)
	if err := a.saveSearchHistory(next); err != nil {
		return nil, err
	}
	return slices.Clone(next), nil
}

func (a *App) ClearSearchHistory() ([]SearchHistoryItem, error) {
	a.historyMu.Lock()
	defer a.historyMu.Unlock()

	next := []SearchHistoryItem{}
	if err := a.saveSearchHistory(next); err != nil {
		return nil, err
	}
	return next, nil
}

func (a *App) saveSearchHistory(history []SearchHistoryItem) error {
	if err := writeStateList(a.searchHistoryPath(), history); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "保存搜索历史失败", err)
	}
	a.history = history
	return nil
}
