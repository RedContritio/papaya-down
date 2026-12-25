// Package diag 是客户端诊断日志：一行一个 JSON，超过上限时截断一半。
package diag

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Logger 负责追加与读取诊断记录。
type Logger struct {
	mu   sync.Mutex
	path string
	max  int64
}

// New 创建诊断日志；max <= 0 时用 4 MiB。
func New(path string, max int64) *Logger {
	if max <= 0 {
		max = 4 << 20
	}
	return &Logger{path: path, max: max}
}

// Path 返回日志文件路径。
func (l *Logger) Path() string { return l.path }

// Append 追加一条记录。
func (l *Logger) Append(rec map[string]any) error {
	if l == nil || l.path == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return fmt.Errorf("创建诊断目录失败: %w", err)
	}
	if st, err := os.Stat(l.path); err == nil && st.Size() > l.max {
		if err := l.trimLocked(); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("打开诊断日志失败: %w", err)
	}
	defer f.Close()
	if _, ok := rec["_ts"]; !ok {
		rec["_ts"] = time.Now().Format(time.RFC3339)
	}
	if _, ok := rec["_unix_ms"]; !ok {
		rec["_unix_ms"] = time.Now().UnixMilli()
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("序列化诊断记录失败: %w", err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("写入诊断日志失败: %w", err)
	}
	return nil
}

func (l *Logger) trimLocked() error {
	b, err := os.ReadFile(l.path)
	if err != nil {
		return fmt.Errorf("读取诊断日志失败: %w", err)
	}
	keep := int(l.max / 2)
	if keep > len(b) {
		keep = len(b)
	}
	tail := b[len(b)-keep:]
	// 从第一个换行后开始，避免半行 JSON。
	first := bytes.IndexByte(tail, '\n')
	if first < 0 {
		tail = nil
	} else {
		tail = tail[first+1 : bytes.LastIndexByte(tail, '\n')+1]
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, tail, 0o600); err != nil {
		return fmt.Errorf("截断诊断日志失败: %w", err)
	}
	return os.Rename(tmp, l.path)
}

// Last 读取最后 n 条记录。
func (l *Logger) Last(n int) ([]map[string]any, error) {
	if l == nil || l.path == "" {
		return nil, nil
	}
	if n <= 0 {
		n = 200
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("打开诊断日志失败: %w", err)
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读取诊断日志失败: %w", err)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}
