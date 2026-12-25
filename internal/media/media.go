// Package media 写下载完成后的元数据：封面、缩略图、metadata.json、movie.nfo。
package media

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/transport"
)

// Fetcher 是元数据需要的传输能力。
type Fetcher interface {
	Get(ctx context.Context, rawurl string, req transport.Request) ([]byte, error)
}

// Options 控制写哪些 sidecar 文件。
type Options struct {
	Metadata       bool
	NFO            bool
	Layout         string
	EmbyCompatible bool
}

// Extra 是下载器提供的成品信息。
type Extra struct {
	VideoFile  string
	Quality    string
	Resolution string
	Duration   float64
	Size       int64
}

// Result 是元数据写入结果。
// Files 包含目录中所有关联 sidecar 文件（含复用）；Created 仅包含本次调用新建的文件。
type Result struct {
	Folder  string         `json:"folder"`
	Files   []string       `json:"files"`
	Created []string       `json:"created,omitempty"`
	Data    map[string]any `json:"data"`
}

// Save 把元数据写进 folder。
func Save(ctx context.Context, fetch Fetcher, m resolve.Media, folder string, opts Options, extra Extra) (Result, error) {
	if !opts.Metadata && !opts.NFO {
		return Result{Folder: folder}, nil
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return Result{}, fmt.Errorf("创建目录失败: %w", err)
	}
	referer := m.EffectiveReferer()
	files := make([]string, 0, 6)
	created := make([]string, 0, 6)
	images := make(map[string]string, 3)
	_ = config.NormalizeLayout(opts.Layout)
	stem := safeStem(extra.VideoFile)
	coverName, fanartName, nfoName := "poster.jpg", "fanart.jpg", "movie.nfo"
	if stem != "" {
		nfoName = stem + ".nfo"
	}

	var data map[string]any
	if opts.Metadata {
		if strings.TrimSpace(m.Cover) != "" {
			posterPath := filepath.Join(folder, coverName)
			fanartPath := filepath.Join(folder, fanartName)
			if err := rejectSymlink(posterPath); err != nil {
				return Result{}, fmt.Errorf("写 %s 失败: %w", coverName, err)
			}
			if err := rejectSymlink(fanartPath); err != nil {
				return Result{}, fmt.Errorf("写 %s 失败: %w", fanartName, err)
			}
			var coverBytes []byte
			posterCreated := false
			if !savedImage(posterPath) {
				if body, err := fetch.Get(ctx, m.Cover, transport.Request{Referer: referer, Tries: 2, Timeout: 60 * time.Second}); err == nil && isImage(body) {
					if err := writeFileAtomicSafe(posterPath, body); err != nil {
						return Result{}, fmt.Errorf("写 %s 失败: %w", coverName, err)
					}
					coverBytes = body
					posterCreated = true
				}
			}
			if savedImage(posterPath) {
				files = append(files, coverName)
				if posterCreated {
					created = append(created, coverName)
				}
				images["cover"] = coverName
				fanartCreated := false
				if !savedImage(fanartPath) {
					if len(coverBytes) == 0 {
						coverBytes, _ = os.ReadFile(posterPath)
					}
					if len(coverBytes) > 0 && isImage(coverBytes) {
						if err := writeFileAtomicSafe(fanartPath, coverBytes); err != nil {
							return Result{}, fmt.Errorf("写 %s 失败: %w", fanartName, err)
						}
						fanartCreated = true
					}
				}
				if savedImage(fanartPath) {
					files = append(files, fanartName)
					if fanartCreated {
						created = append(created, fanartName)
					}
					images["fanart"] = fanartName
				}
			}
		}

		if strings.TrimSpace(m.Thumb) != "" {
			thumbPath := filepath.Join(folder, "thumb.jpg")
			if err := rejectSymlink(thumbPath); err != nil {
				return Result{}, fmt.Errorf("写 thumb.jpg 失败: %w", err)
			}
			thumbCreated := false
			if !savedImage(thumbPath) {
				if body, err := fetch.Get(ctx, m.Thumb, transport.Request{Referer: referer, Tries: 2, Timeout: 60 * time.Second}); err == nil && isImage(body) {
					if err := writeFileAtomicSafe(thumbPath, body); err != nil {
						return Result{}, fmt.Errorf("写 thumb.jpg 失败: %w", err)
					}
					thumbCreated = true
				}
			}
			if savedImage(thumbPath) {
				files = append(files, "thumb.jpg")
				if thumbCreated {
					created = append(created, "thumb.jpg")
				}
				images["thumb"] = "thumb.jpg"
			}
		}

		data = map[string]any{
			"code":          m.Code,
			"title":         m.Title,
			"cast":          append([]string{}, m.Cast...),
			"genres":        append([]string{}, m.Genres...),
			"release_date":  m.ReleaseDate,
			"studio":        m.Studio,
			"director":      m.Director,
			"url":           m.URL,
			"slug":          m.Slug,
			"stream_id":     m.EffectiveAssetID(),
			"video":         extra.VideoFile,
			"quality":       extra.Quality,
			"resolution":    extra.Resolution,
			"duration":      extra.Duration,
			"size_bytes":    extra.Size,
			"downloaded_at": time.Now().Format(time.RFC3339),
			"provider":      m.Provider,
			"site":          m.Site,
		}
		if stream, ok := m.EffectiveStream(); ok && strings.TrimSpace(stream.Key) != "" {
			data["stream_key"] = strings.TrimSpace(stream.Key)
		}
		for key, name := range images {
			data[key] = name
		}
		body, err := json.MarshalIndent(data, "", "  ")
		if err != nil {
			return Result{}, err
		}
		metaName := "metadata.json"
		metaPath := filepath.Join(folder, metaName)
		if err := rejectSymlink(metaPath); err != nil {
			return Result{}, fmt.Errorf("写 %s 失败: %w", metaName, err)
		}
		if stem != "" {
			if existing, err := os.ReadFile(metaPath); err == nil {
				var prev struct {
					Video string `json:"video"`
				}
				if json.Unmarshal(existing, &prev) == nil && prev.Video != "" && prev.Video != extra.VideoFile {
					metaName = stem + ".metadata.json"
					metaPath = filepath.Join(folder, metaName)
				}
			}
		}
		if err := writeFileAtomicSafe(metaPath, body); err != nil {
			return Result{}, fmt.Errorf("写 %s 失败: %w", metaName, err)
		}
		files = append(files, metaName)
		created = append(created, metaName)
	}

	if opts.NFO {
		nfo, err := buildNFO(m, images["cover"], images["fanart"])
		if err != nil {
			return Result{}, err
		}
		if err := writeFileAtomicSafe(filepath.Join(folder, nfoName), nfo); err != nil {
			return Result{}, fmt.Errorf("写 %s 失败: %w", nfoName, err)
		}
		files = append(files, nfoName)
		created = append(created, nfoName)
	}
	return Result{Folder: folder, Files: files, Created: created, Data: data}, nil
}

func safeStem(videoFile string) string {
	stem := strings.TrimSuffix(videoFile, filepath.Ext(videoFile))
	if stem == "" || stem == "." || strings.Contains(stem, "..") || strings.ContainsAny(videoFile, "/\\:\x00") {
		return ""
	}
	return stem
}

func isImage(body []byte) bool {
	return strings.HasPrefix(http.DetectContentType(body), "image/")
}

func savedImage(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var header [512]byte
	n, _ := f.Read(header[:])
	return isImage(header[:n])
}

func rejectSymlink(path string) error {
	st, err := os.Lstat(path)
	if err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("拒绝覆盖符号链接 %s", filepath.Base(path))
	}
	return nil
}

func writeFileAtomicSafe(path string, body []byte) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer os.Remove(tmpName)
	_, err = f.Write(body)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := rejectSymlink(path); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func xmlText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t', r == '\n', r == '\r', r >= 0x20 && r <= 0xD7FF,
			r >= 0xE000 && r <= 0xFFFD, r >= 0x10000 && r <= 0x10FFFF:
			return r
		default:
			return -1
		}
	}, s)
}

func buildNFO(m resolve.Media, poster, fanart string) ([]byte, error) {
	type uniqueID struct {
		Type    string `xml:"type,attr"`
		Default string `xml:"default,attr,omitempty"`
		Value   string `xml:",chardata"`
	}
	type thumbTag struct {
		Aspect string `xml:"aspect,attr,omitempty"`
		Value  string `xml:",chardata"`
	}
	type fanartTag struct {
		Thumb string `xml:"thumb"`
	}
	type actor struct {
		Name string `xml:"name"`
	}
	code := strings.TrimSpace(m.Code)
	year := ""
	if d := strings.TrimSpace(m.ReleaseDate); len(d) >= 4 {
		allDigits := true
		for i := 0; i < 4; i++ {
			if d[i] < '0' || d[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			year = d[:4]
		}
	}
	plot := strings.TrimSpace(m.Title)
	if plot == "" {
		plot = m.URL
	}
	movie := struct {
		XMLName       xml.Name   `xml:"movie"`
		Title         string     `xml:"title"`
		OriginalTitle string     `xml:"originaltitle"`
		SortTitle     string     `xml:"sorttitle"`
		ID            string     `xml:"id"`
		Num           string     `xml:"num,omitempty"`
		UniqueID      uniqueID   `xml:"uniqueid"`
		Year          string     `xml:"year,omitempty"`
		Premiered     string     `xml:"premiered,omitempty"`
		ReleaseDate   string     `xml:"releasedate,omitempty"`
		Studio        string     `xml:"studio"`
		Director      string     `xml:"director,omitempty"`
		Genres        []string   `xml:"genre"`
		Tags          []string   `xml:"tag"`
		Actors        []actor    `xml:"actor"`
		Poster        string     `xml:"poster,omitempty"`
		Thumb         *thumbTag  `xml:"thumb,omitempty"`
		Fanart        *fanartTag `xml:"fanart,omitempty"`
		Plot          string     `xml:"plot"`
		Source        string     `xml:"source"`
	}{
		Title: xmlText(m.Title), OriginalTitle: xmlText(m.Title),
		SortTitle: xmlText(code), ID: xmlText(code), Num: xmlText(code),
		UniqueID:    uniqueID{Type: "papaya-down", Default: "true", Value: xmlText(m.Slug)},
		Year:        year,
		Premiered:   xmlText(m.ReleaseDate),
		ReleaseDate: xmlText(m.ReleaseDate),
		Studio:      xmlText(m.Studio),
		Director:    xmlText(m.Director),
		Poster:      poster,
		Plot:        xmlText(plot),
		Source:      xmlText(m.URL),
	}
	if poster != "" {
		movie.Thumb = &thumbTag{Aspect: "poster", Value: poster}
	}
	if fanart != "" {
		movie.Fanart = &fanartTag{Thumb: fanart}
	}
	if movie.Studio == "" {
		movie.Studio = xmlText(m.Site)
	}
	for _, genre := range m.Genres {
		g := xmlText(genre)
		movie.Genres = append(movie.Genres, g)
		movie.Tags = append(movie.Tags, g)
	}
	for _, name := range m.Cast {
		movie.Actors = append(movie.Actors, actor{Name: xmlText(name)})
	}
	body, err := xml.MarshalIndent(movie, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(body, '\n')...), nil
}
