package media

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/transport"
)

type imageFetcher struct {
	bodies map[string][]byte
	calls  []string
}

func (f *imageFetcher) Get(_ context.Context, url string, _ transport.Request) ([]byte, error) {
	f.calls = append(f.calls, url)
	body, ok := f.bodies[url]
	if !ok {
		return nil, fmt.Errorf("unexpected image request: %s", url)
	}
	return body, nil
}

func readSavedFile(t *testing.T, folder, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(folder, name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestSaveMetadataAndNFO(t *testing.T) {
	item := resolve.Media{
		Code: "TEST-001", Title: `A & B < C > D "quoted"`, Slug: "test-001",
		URL:   "https://media.example.invalid/watch?a=1&b=2",
		Cover: "https://media.example.invalid/cover", Thumb: "https://media.example.invalid/thumb",
		Provider: "fixture", Site: "Fixture Site", Studio: "Studio & Co.", Director: "Director A", ReleaseDate: "2025-02-03",
		Cast: []string{"Actor A", "Actor B"}, Genres: []string{"Genre A", "Genre B"}, Meta: map[string]any{"stream_id": "stream-1"},
	}
	item.Title += "\x01"
	cover := []byte("\xff\xd8\xffcover")
	thumb := []byte("\xff\xd8\xffthumb")
	fetcher := &imageFetcher{bodies: map[string][]byte{item.Cover: cover, item.Thumb: thumb}}
	folder := filepath.Join(t.TempDir(), "metadata")
	extra := Extra{VideoFile: "test-001_720p.mp4", Quality: "720p", Resolution: "1280x720", Duration: 3.5, Size: 1024}

	res, err := Save(context.Background(), fetcher, item, folder, Options{Metadata: true, NFO: true}, extra)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"poster.jpg", "fanart.jpg", "thumb.jpg", "metadata.json", "test-001_720p.nfo"}; res.Folder != folder || !reflect.DeepEqual(res.Files, want) {
		t.Errorf("saved folder and files = %q, %v; want %q, %v", res.Folder, res.Files, folder, want)
	}
	if want := []string{item.Cover, item.Thumb}; !reflect.DeepEqual(fetcher.calls, want) {
		t.Errorf("image requests = %v, want %v", fetcher.calls, want)
	}
	for name, want := range map[string][]byte{"poster.jpg": cover, "fanart.jpg": cover, "thumb.jpg": thumb} {
		if got := readSavedFile(t, folder, name); !bytes.Equal(got, want) {
			t.Errorf("%s differs from fetched bytes", name)
		}
		if st, err := os.Stat(filepath.Join(folder, name)); err != nil || st.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %v (%v), want 0644", name, st.Mode().Perm(), err)
		}
	}

	var data map[string]any
	if err := json.Unmarshal(readSavedFile(t, folder, "metadata.json"), &data); err != nil {
		t.Fatal(err)
	}
	stamp, _ := data["downloaded_at"].(string)
	if _, err := time.Parse(time.RFC3339, stamp); err != nil {
		t.Errorf("downloaded_at = %q: %v", stamp, err)
	}
	wantData := map[string]any{
		"code": item.Code, "title": item.Title,
		"cast": []any{"Actor A", "Actor B"}, "genres": []any{"Genre A", "Genre B"},
		"release_date": item.ReleaseDate, "studio": item.Studio, "director": item.Director,
		"url": item.URL, "slug": item.Slug, "stream_id": "stream-1",
		"cover": "poster.jpg", "fanart": "fanart.jpg", "thumb": "thumb.jpg", "video": extra.VideoFile,
		"quality": extra.Quality, "resolution": extra.Resolution, "duration": extra.Duration,
		"size_bytes": float64(extra.Size), "downloaded_at": stamp, "provider": item.Provider, "site": item.Site,
	}
	if !reflect.DeepEqual(data, wantData) {
		t.Errorf("metadata = %#v, want %#v", data, wantData)
	}

	var movie struct {
		XMLName       xml.Name `xml:"movie"`
		Title         string   `xml:"title"`
		OriginalTitle string   `xml:"originaltitle"`
		SortTitle     string   `xml:"sorttitle"`
		ID            string   `xml:"id"`
		Num           string   `xml:"num"`
		UniqueID      struct {
			Type    string `xml:"type,attr"`
			Default string `xml:"default,attr"`
			Value   string `xml:",chardata"`
		} `xml:"uniqueid"`
		Year        string   `xml:"year"`
		Studio      string   `xml:"studio"`
		Premiered   string   `xml:"premiered"`
		ReleaseDate string   `xml:"releasedate"`
		Director    string   `xml:"director"`
		Genres      []string `xml:"genre"`
		Tags        []string `xml:"tag"`
		Actors      []struct {
			Name string `xml:"name"`
		} `xml:"actor"`
		Poster string `xml:"poster"`
		Thumb  struct {
			Aspect string `xml:"aspect,attr"`
			Value  string `xml:",chardata"`
		} `xml:"thumb"`
		Fanart struct {
			Thumb string `xml:"thumb"`
		} `xml:"fanart"`
		Plot   string `xml:"plot"`
		Source string `xml:"source"`
	}
	nfo := readSavedFile(t, folder, "test-001_720p.nfo")
	if err := xml.Unmarshal(nfo, &movie); err != nil {
		t.Fatalf("invalid test-001_720p.nfo: %v", err)
	}
	title := item.Title[:len(item.Title)-1]
	if movie.Title != title || movie.OriginalTitle != title || movie.SortTitle != item.Code ||
		movie.ID != item.Code || movie.Num != item.Code ||
		movie.UniqueID.Type != "papaya-down" || movie.UniqueID.Default != "true" || movie.UniqueID.Value != item.Slug ||
		movie.Year != "2025" || movie.Studio != item.Studio || movie.Premiered != item.ReleaseDate || movie.ReleaseDate != item.ReleaseDate ||
		movie.Director != item.Director || !reflect.DeepEqual(movie.Genres, item.Genres) || !reflect.DeepEqual(movie.Tags, item.Genres) ||
		len(movie.Actors) != 2 || movie.Actors[0].Name != item.Cast[0] || movie.Actors[1].Name != item.Cast[1] ||
		movie.Poster != "poster.jpg" || movie.Thumb.Aspect != "poster" || movie.Thumb.Value != "poster.jpg" ||
		movie.Fanart.Thumb != "fanart.jpg" || movie.Plot != title || movie.Source != item.URL {
		t.Errorf("nfo decoded to %+v", movie)
	}
	for _, escaped := range []string{"&amp;", "&lt;", "&gt;", "&#34;"} {
		if !bytes.Contains(nfo, []byte(escaped)) {
			t.Errorf("nfo lacks %s", escaped)
		}
	}
}

func TestSaveReusesExistingCover(t *testing.T) {
	folder := t.TempDir()
	coverURL := "https://media.example.invalid/cover"
	const existing = "\xff\xd8\xffexisting cover"
	if err := os.WriteFile(filepath.Join(folder, "poster.jpg"), []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	fetcher := &imageFetcher{bodies: map[string][]byte{coverURL: bytes.Repeat([]byte{1}, 512)}}
	res, err := Save(context.Background(), fetcher, resolve.Media{Cover: coverURL}, folder, Options{Metadata: true}, Extra{})
	if err != nil {
		t.Fatal(err)
	}
	if len(fetcher.calls) != 0 {
		t.Errorf("unexpected image requests: %v", fetcher.calls)
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg"} {
		if got := readSavedFile(t, folder, name); string(got) != existing {
			t.Errorf("%s = %q, want preserved cover", name, got)
		}
	}
	if want := []string{"poster.jpg", "fanart.jpg", "metadata.json"}; !reflect.DeepEqual(res.Files, want) {
		t.Errorf("saved files = %v, want %v", res.Files, want)
	}
	if wantCreated := []string{"fanart.jpg", "metadata.json"}; !reflect.DeepEqual(res.Created, wantCreated) {
		t.Errorf("created files = %v, want %v", res.Created, wantCreated)
	}
}

func TestSaveRejectsHTMLCover(t *testing.T) {
	folder := t.TempDir()
	item := resolve.Media{Cover: "https://media.example.invalid/cover", Thumb: "https://media.example.invalid/thumb"}
	html := append([]byte("<html>Access denied</html>"), bytes.Repeat([]byte(" "), 1024)...)
	fetcher := &imageFetcher{bodies: map[string][]byte{item.Cover: html, item.Thumb: []byte("rate limited")}}
	res, err := Save(context.Background(), fetcher, item, folder, Options{Metadata: true}, Extra{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cover", "fanart", "thumb"} {
		if _, ok := res.Data[key]; ok {
			t.Errorf("metadata includes rejected %s", key)
		}
	}
	for _, name := range []string{"poster.jpg", "fanart.jpg", "thumb.jpg"} {
		if _, err := os.Stat(filepath.Join(folder, name)); !os.IsNotExist(err) {
			t.Errorf("%s: stat error = %v", name, err)
		}
	}
}

func TestSaveLayoutSidecars(t *testing.T) {
	for _, tc := range []struct {
		name, layout, video, nfo string
		emby                     bool
	}{
		{"flat", "flat", "demo-101_720p.mp4", "demo-101_720p.nfo", false},
		{"code", "emby_code", "DEMO-101.mp4", "DEMO-101.nfo", false},
		{"cast", " EMBY_CAST ", "DEMO-101_123abc.mp4", "DEMO-101_123abc.nfo", false},
		{"compatibility flag", "", "DEMO-101.mp4", "DEMO-101.nfo", true},
		{"missing video", "emby_code", "", "movie.nfo", false},
		{"slash traversal", "emby_code", "../escape.mp4", "movie.nfo", false},
		{"backslash traversal", "emby_cast", `..\escape.mp4`, "movie.nfo", false},
		{"interior double dot", "emby_code", "DEMO..101.mp4", "movie.nfo", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folder := filepath.Join(t.TempDir(), "movie")
			item := resolve.Media{Cover: "cover-url"}
			cover := []byte("\xff\xd8\xffcover")
			fetcher := &imageFetcher{bodies: map[string][]byte{item.Cover: cover}}
			opts := Options{Metadata: true, NFO: true, Layout: tc.layout, EmbyCompatible: tc.emby}
			res, err := Save(context.Background(), fetcher, item, folder, opts, Extra{VideoFile: tc.video})
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"poster.jpg", "fanart.jpg", "metadata.json", tc.nfo}; !reflect.DeepEqual(res.Files, want) {
				t.Fatalf("files = %v, want %v", res.Files, want)
			}
			if got := readSavedFile(t, folder, "poster.jpg"); !bytes.Equal(got, cover) {
				t.Errorf("poster.jpg = %q, want %q", got, cover)
			}
			if got := readSavedFile(t, folder, "fanart.jpg"); !bytes.Equal(got, cover) {
				t.Errorf("fanart.jpg = %q, want %q", got, cover)
			}
			var movie struct {
				Poster string `xml:"poster"`
				Thumb  string `xml:"thumb"`
				Fanart struct {
					Thumb string `xml:"thumb"`
				} `xml:"fanart"`
			}
			if err := xml.Unmarshal(readSavedFile(t, folder, tc.nfo), &movie); err != nil ||
				movie.Poster != "poster.jpg" || movie.Thumb != "poster.jpg" || movie.Fanart.Thumb != "fanart.jpg" {
				t.Errorf("NFO images = %+v (%v)", movie, err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(folder), "escape.nfo")); !os.IsNotExist(err) {
				t.Errorf("outside NFO stat: %v", err)
			}
		})
	}
}

func TestSaveCollisionUsesStemMetadataJSON(t *testing.T) {
	folder := t.TempDir()
	fetcher := &imageFetcher{bodies: map[string][]byte{}}
	first, err := Save(context.Background(), fetcher, resolve.Media{Slug: "demo-1", Title: "First"}, folder, Options{Metadata: true, NFO: true}, Extra{VideoFile: "demo-1.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Save(context.Background(), fetcher, resolve.Media{Slug: "demo-1", Title: "Second"}, folder, Options{Metadata: true, NFO: true}, Extra{VideoFile: "demo-1_alt.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first.Files, []string{"metadata.json", "demo-1.nfo"}) {
		t.Fatalf("first files = %v", first.Files)
	}
	if !reflect.DeepEqual(second.Files, []string{"demo-1_alt.metadata.json", "demo-1_alt.nfo"}) {
		t.Fatalf("second files = %v", second.Files)
	}
}

func TestSaveNFOOnlyWithoutMetadata(t *testing.T) {
	folder := t.TempDir()
	fetcher := &imageFetcher{bodies: map[string][]byte{"https://media.example.invalid/cover": []byte("\xff\xd8\xffcover")}}
	item := resolve.Media{Code: "DEMO-2", Slug: "demo-2", Title: "Only NFO", Cover: "https://media.example.invalid/cover"}
	res, err := Save(context.Background(), fetcher, item, folder, Options{Metadata: false, NFO: true}, Extra{VideoFile: "DEMO-2.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fetcher.calls) != 0 {
		t.Fatalf("NFO-only should not fetch cover: %v", fetcher.calls)
	}
	if !reflect.DeepEqual(res.Files, []string{"DEMO-2.nfo"}) || !reflect.DeepEqual(res.Created, []string{"DEMO-2.nfo"}) {
		t.Fatalf("files=%v created=%v", res.Files, res.Created)
	}
	for _, unexpected := range []string{"poster.jpg", "metadata.json"} {
		if _, err := os.Stat(filepath.Join(folder, unexpected)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s exists: %v", unexpected, err)
		}
	}
}

func TestSaveRefusesSymlinkTargets(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.txt")
	const sentinel = "do-not-overwrite"
	if err := os.WriteFile(outside, []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("metadata symlink", func(t *testing.T) {
		folder := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(folder, "metadata.json")); err != nil {
			t.Fatal(err)
		}
		fetcher := &imageFetcher{bodies: map[string][]byte{}}
		_, err := Save(context.Background(), fetcher, resolve.Media{Slug: "demo", Title: "Demo"}, folder, Options{Metadata: true}, Extra{VideoFile: "demo.mp4"})
		if err == nil {
			t.Fatalf("expected error refusing symlink metadata.json, got nil")
		}
		if got, _ := os.ReadFile(outside); string(got) != sentinel {
			t.Fatalf("outside target modified: %q", got)
		}
	})

	t.Run("nfo symlink", func(t *testing.T) {
		folder := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(folder, "demo.nfo")); err != nil {
			t.Fatal(err)
		}
		fetcher := &imageFetcher{bodies: map[string][]byte{}}
		_, err := Save(context.Background(), fetcher, resolve.Media{Slug: "demo", Title: "Demo"}, folder, Options{NFO: true}, Extra{VideoFile: "demo.mp4"})
		if err == nil {
			t.Fatalf("expected error refusing symlink demo.nfo, got nil")
		}
		if got, _ := os.ReadFile(outside); string(got) != sentinel {
			t.Fatalf("outside target modified: %q", got)
		}
	})

	t.Run("poster symlink", func(t *testing.T) {
		folder := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(folder, "poster.jpg")); err != nil {
			t.Fatal(err)
		}
		coverURL := "https://media.example.invalid/cover"
		fetcher := &imageFetcher{bodies: map[string][]byte{coverURL: []byte("\xff\xd8\xffcover")}}
		_, err := Save(context.Background(), fetcher, resolve.Media{Slug: "demo", Title: "Demo", Cover: coverURL}, folder, Options{Metadata: true}, Extra{VideoFile: "demo.mp4"})
		if err == nil {
			t.Fatalf("expected error refusing symlink poster.jpg, got nil")
		}
		if got, _ := os.ReadFile(outside); string(got) != sentinel {
			t.Fatalf("outside target modified: %q", got)
		}
	})
}

func TestSaveEmptyCodeDoesNotFabricateNFONum(t *testing.T) {
	folder := t.TempDir()
	fetcher := &imageFetcher{bodies: map[string][]byte{}}
	item := resolve.Media{
		Code:  "",
		Slug:  "vod-123-ep1",
		Title: "Episode 1",
		URL:   "https://media.example.invalid/vod-123-ep1",
		Selected: &resolve.Stream{
			ID:  "s1",
			Key: "stream-key-abc",
			URL: "https://cdn.example.invalid/v.m3u8",
		},
	}
	res, err := Save(context.Background(), fetcher, item, folder, Options{Metadata: true, NFO: true}, Extra{VideoFile: "vod-123-ep1.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if gotKey, _ := res.Data["stream_key"].(string); gotKey != "stream-key-abc" {
		t.Fatalf("metadata stream_key = %q, want %q", gotKey, "stream-key-abc")
	}
	nfo := readSavedFile(t, folder, "vod-123-ep1.nfo")
	if bytes.Contains(nfo, []byte("<num>")) || bytes.Contains(nfo, []byte("VOD-123")) {
		t.Fatalf("NFO should not fabricate <num> from slug when Code is empty, got:\n%s", string(nfo))
	}
}
