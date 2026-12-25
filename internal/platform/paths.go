package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type DirListing struct {
	Path    string     `json:"path"`
	Parent  string     `json:"parent,omitempty"`
	Entries []DirEntry `json:"entries"`
}

func DefaultConfigPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if path := os.Getenv("PAPAYA_DOWN_CONFIG"); path != "" {
		return path
	}
	return "config.yaml"
}

func DefaultStateDir(configPath string) string {
	if dir := os.Getenv("PAPAYA_DOWN_STATE_DIR"); dir != "" {
		return dir
	}
	return filepath.Dir(configPath)
}

// ExpandPath 展开 ~ / ~/ / ~\ 主目录简写；若无法解析主目录则返回错误，避免误建字面量 ~ 目录。
func ExpandPath(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "~" || (len(path) > 1 && path[0] == '~' && (path[1] == '/' || path[1] == '\\')) {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", fmt.Errorf("无法解析主目录 ~: %w", err)
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func ListDir(raw string) (DirListing, error) {
	path, err := ExpandPath(raw)
	if err != nil {
		return DirListing{}, err
	}
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil {
			if st, err := os.Stat(home); err == nil && st.IsDir() {
				path = home
			}
		}
		if path == "" {
			path = "/"
		}
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return DirListing{}, err
	}
	items, err := os.ReadDir(path)
	if err != nil {
		return DirListing{}, err
	}
	list := DirListing{Path: path, Entries: []DirEntry{}}
	if parent := filepath.Dir(path); parent != path {
		list.Parent = parent
	}
	for _, item := range items {
		name := item.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		entryPath := filepath.Join(path, name)
		if !item.IsDir() {
			if item.Type()&os.ModeSymlink == 0 {
				continue
			}
			info, err := os.Stat(entryPath)
			if err != nil || !info.IsDir() {
				continue
			}
		}
		list.Entries = append(list.Entries, DirEntry{Name: name, Path: entryPath})
	}
	sort.SliceStable(list.Entries, func(i, j int) bool {
		return strings.ToLower(list.Entries[i].Name) < strings.ToLower(list.Entries[j].Name)
	})
	return list, nil
}
