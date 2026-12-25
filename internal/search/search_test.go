package search

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fakeProvider struct {
	id, name, group string
	hits            []Hit
	err             error
}

func (f fakeProvider) ID() string    { return f.id }
func (f fakeProvider) Name() string  { return f.name }
func (f fakeProvider) Group() string { return f.group }
func (f fakeProvider) Search(context.Context, Query) ([]Hit, error) {
	return f.hits, f.err
}

func TestRegistrySearch(t *testing.T) {
	reg := NewRegistry([]Provider{
		fakeProvider{id: "a", name: "A", group: "video", hits: []Hit{{Provider: "a", Title: "one"}}},
		fakeProvider{id: "b", name: "B", group: "shows", err: errors.New("blocked")},
	})
	secs := reg.Search(context.Background(), Query{Text: "x"}, time.Second)
	if len(secs) != 2 {
		t.Fatalf("sections = %d", len(secs))
	}
	if secs[0].Provider != "a" || secs[0].Group != "video" || secs[0].Page != 1 || len(secs[0].Results) != 1 {
		t.Fatalf("first section = %+v", secs[0])
	}
	if secs[1].Provider != "b" || secs[1].Error != "blocked" {
		t.Fatalf("second section = %+v", secs[1])
	}
}

func TestRegistryEmpty(t *testing.T) {
	reg := NewRegistry(nil)
	if secs := reg.Search(context.Background(), Query{}, 0); len(secs) != 0 {
		t.Fatalf("sections = %+v", secs)
	}
}

type fakePagedProvider struct {
	fakeProvider
}

func (f fakePagedProvider) SearchPage(_ context.Context, q Query) (PageResult, error) {
	if q.Sort != "views" || q.Filter != "hd" || q.Lang != "zh-Hans" ||
		q.Text != "demo" || len(q.Languages) != 1 || q.Languages[0] != "en" {
		return PageResult{}, errors.New("unexpected query")
	}
	return PageResult{
		Hits: []Hit{{Title: "result"}}, HasMore: true, TotalPages: 186, Lang: q.Lang,
		ServerFiltered: true, AvailableSorts: []string{"views"}, AvailableFilters: []FilterOption{{ID: "hd", Label: "HD"}},
	}, nil
}

func TestRegistryPagedSearch(t *testing.T) {
	reg := NewRegistry([]Provider{fakePagedProvider{fakeProvider{id: "paged"}}})
	query := Query{
		Page: 5, Sort: "views", Filter: "hd", Lang: "zh-Hans", Text: "demo",
		Languages: []string{"en"},
	}
	section := reg.Search(t.Context(), query, time.Second)[0]
	if section.Error != "" || section.Page != 5 || section.TotalPages != 186 || !section.HasMore ||
		section.Lang != "zh-Hans" || !section.ServerFiltered || len(section.Results) != 1 ||
		len(section.AvailableSorts) != 1 || section.AvailableSorts[0] != "views" ||
		len(section.AvailableFilters) != 1 || section.AvailableFilters[0].ID != "hd" {
		t.Fatalf("section = %+v", section)
	}
}

func TestTagLocalFiltersRE2(t *testing.T) {
	hits := []Hit{
		{Title: "Demo 1080P release", Slug: "demo-1"},
		{Title: "Demo 720p release", Slug: "demo-2"},
		{Title: "Demo uhd release", Slug: "demo-3"},
		{Title: "Demo UHD release", Slug: "demo-4"},
	}
	opts := []FilterOption{
		{ID: "hd", Label: "高清", Match: `(?i)\b(1080p|4k|uhd)\b`},
		{ID: "strict_uhd", Label: "严格UHD", Match: `(?-i)\bUHD\b`},
		{ID: "server_only", Label: "服务端"},
		{ID: "broken", Label: "坏正则", Match: `[unclosed`},
	}
	TagLocalFilters(hits, opts)

	want := [][]string{
		{"hd"},
		nil,
		{"hd"},
		{"hd", "strict_uhd"},
	}
	for i, w := range want {
		if !reflect.DeepEqual(hits[i].MatchedFilters, w) {
			t.Fatalf("hit[%d].MatchedFilters = %v, want %v", i, hits[i].MatchedFilters, w)
		}
	}
}
