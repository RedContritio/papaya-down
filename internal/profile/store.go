package profile

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ImportResult 是单个站点包的导入结果。
type ImportResult struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	File     string `json:"file,omitempty"`
	Replaced bool   `json:"replaced,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Store 管理站点包目录。
type Store struct {
	opMu sync.Mutex
	mu   sync.RWMutex
	dir  string
	cat  *Catalog
}

// NewStore 创建并加载站点目录；目录不存在时站点集为空。
func NewStore(dir string) (*Store, error) {
	s := &Store{dir: dir}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir 返回站点目录。
func (s *Store) Dir() string { return s.dir }

// Catalog 返回当前站点集快照。
func (s *Store) Catalog() *Catalog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cat
}

// Reload 重新扫描目录。
func (s *Store) Reload() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.reload()
}

func (s *Store) reload() error {
	cat, err := Load(s.dir)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cat = cat
	s.mu.Unlock()
	return nil
}

// ImportYAML 导入一个站点包；overwrite=false 时遇到同 id 返回错误。
func (s *Store) ImportYAML(data []byte, overwrite bool) (ImportResult, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	site, err := ParseSite(data)
	if err != nil {
		return ImportResult{Error: err.Error()}, err
	}
	res, err := s.importSite(site, data, overwrite)
	reloadErr := s.reload()
	if err != nil {
		return res, err
	}
	return res, reloadErr
}

func (s *Store) importSite(site Site, data []byte, overwrite bool) (ImportResult, error) {
	res := ImportResult{ID: site.ID, Name: site.Name, File: site.ID + ".yaml"}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		res.Error = "创建站点目录失败: " + err.Error()
		return res, err
	}
	target := filepath.Join(s.dir, res.File)
	targetInfo, err := os.Lstat(target)
	if err != nil && !os.IsNotExist(err) {
		return res, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return res, err
	}
	var aliases []string
	for _, entry := range entries {
		if entry.IsDir() || !isYAML(entry.Name()) {
			continue
		}
		path := filepath.Join(s.dir, entry.Name())
		atTarget := path == target
		if !atTarget && targetInfo != nil && strings.EqualFold(entry.Name(), res.File) {
			info, err := entry.Info()
			if err != nil {
				return res, err
			}
			atTarget = os.SameFile(info, targetInfo)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			if atTarget {
				return res, err
			}
			continue
		}
		existing, err := ParseSite(body)
		sameID := err == nil && existing.ID == site.ID
		if !atTarget && !sameID {
			continue
		}
		if !overwrite || (err == nil && !sameID) {
			res.Error = "站点已存在"
			return res, fmt.Errorf("站点文件 %s 已存在", entry.Name())
		}
		res.Replaced = true
		if path != target {
			aliases = append(aliases, path)
		}
	}
	tmp, err := os.CreateTemp(s.dir, ".site-*.tmp")
	if err != nil {
		res.Error = "创建临时文件失败: " + err.Error()
		return res, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		res.Error = "写入站点包失败: " + err.Error()
		return res, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		res.Error = "设置权限失败: " + err.Error()
		return res, err
	}
	staged, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		return res, err
	}
	if err := tmp.Close(); err != nil {
		res.Error = "关闭临时文件失败: " + err.Error()
		return res, err
	}
	if err := os.Rename(tmpName, target); err != nil {
		res.Error = "替换站点包失败: " + err.Error()
		return res, err
	}
	for _, path := range aliases {
		if info, err := os.Lstat(path); os.IsNotExist(err) || (err == nil && os.SameFile(info, staged)) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return res, err
		}
	}
	return res, nil
}

const (
	maxZipEntries    = 64
	maxZipEntryBytes = 2 << 20  // 2 MiB per YAML entry
	maxZipTotalBytes = 16 << 20 // 16 MiB cumulative uncompressed budget
)

// ImportZip 导入一个 zip，里面的 .yaml/.yml 逐个处理。
func (s *Store) ImportZip(data []byte, overwrite bool) []ImportResult {
	results, err := s.ImportZIP(data, overwrite)
	if err != nil && results == nil {
		return []ImportResult{{Error: err.Error()}}
	}
	return results
}

func (s *Store) ImportZIP(data []byte, overwrite bool) ([]ImportResult, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("zip 解析失败: %w", err)
	}
	results := make([]ImportResult, 0, min(len(zr.File), maxZipEntries))
	var (
		yamlCount  int
		totalBytes int64
		archiveErr error
	)
	for _, f := range zr.File {
		name := f.Name
		if f.FileInfo().IsDir() || !isYAML(name) || strings.Contains(name, "__MACOSX/") {
			continue
		}
		yamlCount++
		if yamlCount > maxZipEntries {
			results = append(results, ImportResult{File: name, Error: "zip 内站点文件超过上限（最多 64 个）"})
			break
		}
		remaining := int64(maxZipTotalBytes) - totalBytes
		if remaining <= 0 {
			results = append(results, ImportResult{File: name, Error: "zip 解压总大小超过上限（16 MiB）"})
			break
		}
		limit := int64(maxZipEntryBytes)
		if remaining < limit {
			limit = remaining
		}
		b, err := readZipEntry(f, limit)
		if err != nil {
			archiveErr = errors.Join(archiveErr, fmt.Errorf("读取 zip 文件 %s 失败: %w", name, err))
			results = append(results, ImportResult{File: name, Error: err.Error()})
			continue
		}
		if int64(len(b)) > limit {
			results = append(results, ImportResult{File: name, Error: "站点文件解压大小超限"})
			continue
		}
		totalBytes += int64(len(b))
		site, err := ParseSite(b)
		if err != nil {
			results = append(results, ImportResult{File: name, Error: err.Error()})
			continue
		}
		res, err := s.importSite(site, b, overwrite)
		if res.File == "" {
			res.File = name
		}
		if err != nil && res.Error == "" {
			res.Error = err.Error()
		}
		results = append(results, res)
	}
	if err := s.reload(); err != nil {
		results = append(results, ImportResult{Error: err.Error()})
	}
	return results, archiveErr
}

func readZipEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, limit+1))
}

// Delete 按 id 删除站点文件。
func (s *Store) Delete(id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("站点 %s 不存在", id)
		}
		return err
	}
	var matches []string
	var scanErr, removeErr error
	for _, e := range entries {
		if e.IsDir() || !isYAML(e.Name()) {
			continue
		}
		path := filepath.Join(s.dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			scanErr = errors.Join(scanErr, err)
			continue
		}
		site, err := ParseSite(b)
		if err != nil || site.ID != id {
			continue
		}
		matches = append(matches, path)
	}
	for _, path := range matches {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			removeErr = errors.Join(removeErr, err)
		}
	}
	if err := errors.Join(scanErr, removeErr, s.reload()); err != nil {
		return err
	}
	if _, exists := s.Catalog().Site(id); exists {
		return fmt.Errorf("站点 %s 仍然存在", id)
	}
	if len(matches) == 0 {
		return fmt.Errorf("站点 %s 不存在", id)
	}
	return nil
}

// ExportZip 把站点目录打包成 zip。
func (s *Store) ExportZip() ([]byte, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return emptyZip()
		}
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		if e.IsDir() || !isYAML(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		w, err := zw.Create(e.Name())
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ReplaceAll 以全量快照替换站点目录中的所有站点 YAML（先全部校验，再原子写入并清理旧文件）。
func (s *Store) ReplaceAll(rawSites map[string][]byte) error {
	parsed := make(map[string][]byte, len(rawSites))
	for name, body := range rawSites {
		site, err := ParseSite(body)
		if err != nil {
			return fmt.Errorf("站点 %s 校验失败: %w", name, err)
		}
		if _, dup := parsed[site.ID]; dup {
			return fmt.Errorf("站点 ID 重复: %s", site.ID)
		}
		parsed[site.ID] = append([]byte(nil), body...)
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("创建站点目录失败: %w", err)
	}
	keep := make(map[string]struct{}, len(parsed))
	for id, body := range parsed {
		fname := id + ".yaml"
		keep[strings.ToLower(fname)] = struct{}{}
		tmp, err := os.CreateTemp(s.dir, ".site-*.tmp")
		if err != nil {
			return fmt.Errorf("创建临时站点文件失败: %w", err)
		}
		tmpName := tmp.Name()
		if _, err := tmp.Write(body); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return fmt.Errorf("写入站点 %s 失败: %w", fname, err)
		}
		if err := tmp.Chmod(0o644); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return fmt.Errorf("设置站点 %s 权限失败: %w", fname, err)
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpName)
			return fmt.Errorf("关闭站点 %s 失败: %w", fname, err)
		}
		if err := os.Rename(tmpName, filepath.Join(s.dir, fname)); err != nil {
			_ = os.Remove(tmpName)
			return fmt.Errorf("替换站点 %s 失败: %w", fname, err)
		}
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var removeErr error
	for _, e := range entries {
		if e.IsDir() || !isYAML(e.Name()) {
			continue
		}
		if _, ok := keep[strings.ToLower(e.Name())]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil && !os.IsNotExist(err) {
			removeErr = errors.Join(removeErr, err)
		}
	}
	return errors.Join(removeErr, s.reload())
}

func emptyZip() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
