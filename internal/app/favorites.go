package app

import (
	"cmp"
	"crypto/rand"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redcontritio/papaya-down/internal/apperr"
)

const (
	maxFavorites          = 500
	maxFavoriteTitleRunes = 300
)

func (a *App) favoritesPath() string {
	return filepath.Join(a.StateDir(), "favorites.json")
}

func (a *App) loadFavorites() {
	favorites := loadStateList[Favorite](a.favoritesPath())
	slices.SortStableFunc(favorites, func(left, right Favorite) int {
		return cmp.Compare(right.CreatedAt, left.CreatedAt)
	})
	a.favorites = favorites[:min(len(favorites), maxFavorites)]
}

func (a *App) ListFavorites() []Favorite {
	a.favoritesMu.Lock()
	defer a.favoritesMu.Unlock()
	return append([]Favorite{}, a.favorites...)
}

func favoriteURL(raw string) string {
	canonical, _, _ := strings.Cut(strings.TrimSpace(raw), "#")
	return canonical
}

func (a *App) AddFavorite(req AddFavoriteReq) (Favorite, []Favorite, error) {
	raw := favoriteURL(req.URL)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return Favorite{}, nil, apperr.New(apperr.CodeInvalidInput, "需要有效的 HTTP 或 HTTPS 链接")
	}

	code, slug := strings.TrimSpace(req.Code), strings.TrimSpace(req.Slug)
	title := cmp.Or(strings.TrimSpace(req.Title), code, slug, raw)
	if utf8.RuneCountInString(title) > maxFavoriteTitleRunes {
		title = string([]rune(title)[:maxFavoriteTitleRunes])
	}

	a.favoritesMu.Lock()
	defer a.favoritesMu.Unlock()

	favorite := Favorite{
		URL: raw, Provider: strings.TrimSpace(req.Provider), Group: strings.TrimSpace(req.Group),
		Slug: slug, Code: code, Version: strings.TrimSpace(req.Version), Title: title,
		Cover: strings.TrimSpace(req.Cover), Preview: strings.TrimSpace(req.Preview),
		Duration: strings.TrimSpace(req.Duration), Site: strings.TrimSpace(req.Site),
		CreatedAt: time.Now().UnixMilli(),
	}
	if len(a.favorites) > 0 {
		favorite.CreatedAt = max(favorite.CreatedAt, a.favorites[0].CreatedAt)
	}
	index := slices.IndexFunc(a.favorites, func(existing Favorite) bool {
		return favoriteURL(existing.URL) == raw
	})
	if index >= 0 {
		favorite.ID = a.favorites[index].ID
	} else {
		favorite.ID = rand.Text()
	}

	next := make([]Favorite, 1, len(a.favorites)+1)
	next[0] = favorite
	for i, existing := range a.favorites {
		if i != index {
			next = append(next, existing)
		}
	}
	next = next[:min(len(next), maxFavorites)]
	if err := a.saveFavorites(next); err != nil {
		return Favorite{}, nil, err
	}
	return favorite, slices.Clone(next), nil
}

func (a *App) DeleteFavorite(id string) ([]Favorite, error) {
	a.favoritesMu.Lock()
	defer a.favoritesMu.Unlock()

	index := slices.IndexFunc(a.favorites, func(favorite Favorite) bool {
		return favorite.ID == id
	})
	if index < 0 {
		return nil, apperr.New(apperr.CodeNotFound, "影片收藏不存在")
	}
	next := slices.Delete(slices.Clone(a.favorites), index, index+1)
	if err := a.saveFavorites(next); err != nil {
		return nil, err
	}
	return slices.Clone(next), nil
}

func (a *App) saveFavorites(favorites []Favorite) error {
	if err := writeStateList(a.favoritesPath(), favorites); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "保存影片收藏失败", err)
	}
	a.favorites = favorites
	return nil
}
