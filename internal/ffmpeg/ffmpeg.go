// Package ffmpeg 封装转封装/转码参数、编码器探测与进度解析。
package ffmpeg

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 转码档位。音频一律 copy，只换视频编码器。
const (
	ModeOff     = "off"
	ModeHEVCQSV = "hevc_qsv"
	ModeH264QSV = "h264_qsv"
	ModeHEVCSW  = "hevc_sw"
	ModeH264SW  = "h264_sw"
)

// Mode 是一个转码档位的定义。
type Mode struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Args     []string `json:"-"`
	Hardware bool     `json:"hardware"`
}

// Modes 的顺序就是设置页的展示顺序。
var Modes = []Mode{
	{ID: ModeOff, Label: "不转码（只转封装）"},
	{ID: ModeHEVCQSV, Label: "HEVC 硬编（QSV）", Hardware: true,
		Args: []string{"-c:v", "hevc_qsv", "-preset", "medium", "-global_quality", "26", "-tag:v", "hvc1"}},
	{ID: ModeH264QSV, Label: "H.264 硬编（QSV）", Hardware: true,
		Args: []string{"-c:v", "h264_qsv", "-preset", "medium", "-global_quality", "23"}},
	{ID: ModeHEVCSW, Label: "HEVC 软编（x265）",
		Args: []string{"-c:v", "libx265", "-preset", "veryfast", "-crf", "26", "-tag:v", "hvc1"}},
	{ID: ModeH264SW, Label: "H.264 软编（x264）",
		Args: []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "20"}},
}

// NormalizeMode 把未知值收成 off。
func NormalizeMode(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	for _, x := range Modes {
		if x.ID == m {
			return m
		}
	}
	return ModeOff
}

// IsTranscode 判断是否要重新编码。
func IsTranscode(mode string) bool { return NormalizeMode(mode) != ModeOff }

var (
	pathMu       sync.RWMutex
	overridePath string
	searchDirs   []string
)

// SetOverridePath 设置显式指定的 ffmpeg 路径（对应 --ffmpeg），优先级最高。
func SetOverridePath(path string) {
	pathMu.Lock()
	overridePath = strings.TrimSpace(path)
	pathMu.Unlock()
}

// SetSearchDirs 设置额外查找目录（例如 <state>/bin 与程序同级目录）。
// 第一个非空目录同时作为外壳按需安装 FFmpeg 时的默认落盘目录。
func SetSearchDirs(dirs ...string) {
	var clean []string
	seen := make(map[string]struct{}, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		clean = append(clean, d)
	}
	pathMu.Lock()
	searchDirs = clean
	pathMu.Unlock()
}

// InstallDir 返回建议外壳安装 FFmpeg 的默认目录（通常为 <state>/bin）。
func InstallDir() string {
	pathMu.RLock()
	defer pathMu.RUnlock()
	if len(searchDirs) == 0 {
		return ""
	}
	return searchDirs[0]
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

func isRunnableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS != "windows" && st.Mode()&0o111 == 0 {
		return false
	}
	return true
}

func resolveCandidate(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if isRunnableFile(raw) {
		return raw, true
	}
	if p, err := exec.LookPath(raw); err == nil {
		return p, true
	}
	return "", false
}

// Path 按优先级找可用的 ffmpeg：
// 1) --ffmpeg 显式路径  2) PAPAYA_DOWN_FFMPEG  3) 额外目录（<state>/bin、程序同目录）  4) PATH 与系统常见路径。
func Path() (string, bool) {
	pathMu.RLock()
	ov := overridePath
	dirs := append([]string(nil), searchDirs...)
	pathMu.RUnlock()

	if p, ok := resolveCandidate(ov); ok {
		return p, true
	}
	if p, ok := resolveCandidate(os.Getenv("PAPAYA_DOWN_FFMPEG")); ok {
		return p, true
	}
	bin := binaryName()
	for _, dir := range dirs {
		cand := filepath.Join(dir, bin)
		if isRunnableFile(cand) {
			return cand, true
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p, true
	}
	if runtime.GOOS != "windows" {
		for _, c := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/usr/bin/ffmpeg"} {
			if isRunnableFile(c) {
				return c, true
			}
		}
	}
	return "", false
}

// BuildArgs 拼 ffmpeg 参数，单遍输出标准 MP4（不启用二次全文件搬移的 +faststart，减少机械盘 I/O 放大）。
// 不限制 probesize/analyzeduration，避免首关键帧 >32KiB 时漏探 AAC 音轨。
func BuildArgs(out, mode string, fromStdin bool, source string, progress bool) []string {
	mode = NormalizeMode(mode)
	args := []string{"-y", "-hide_banner", "-loglevel", "error"}
	if progress {
		args = append(args, "-progress", "pipe:2", "-nostats")
	}
	if fromStdin {
		args = append(args, "-f", "mpegts", "-i", "pipe:0")
	} else {
		args = append(args, "-i", source)
	}
	isTS := fromStdin || strings.HasSuffix(strings.ToLower(source), ".ts")
	prof := modeArgs(mode)
	if prof != nil {
		args = append(args, prof...)
		args = append(args, "-c:a", "copy")
		if isTS {
			args = append(args, "-bsf:a", "aac_adtstoasc")
		}
		if mode == ModeHEVCSW || mode == ModeH264SW {
			// 软编只给两个核，别把 NAS 跑满。
			args = append(args, "-threads", "2")
		}
	} else {
		args = append(args, "-c", "copy")
		if isTS {
			args = append(args, "-bsf:a", "aac_adtstoasc")
		}
	}
	return append(args, "-max_muxing_queue_size", "2048", out)
}

func modeArgs(mode string) []string {
	for _, m := range Modes {
		if m.ID == mode {
			return m.Args
		}
	}
	return nil
}

// Result 是一次编码探测的结果。
type Result struct {
	OK      bool    `json:"ok"`
	FPS     float64 `json:"fps"`
	Speed   float64 `json:"speed"`
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error,omitempty"`
}

// Probe 真跑一遍编码来探测档位；比查 -encoders 可信（能暴露权限/驱动问题）。
func Probe(ctx context.Context, mode string, seconds float64) Result {
	mode = NormalizeMode(mode)
	if mode == ModeOff {
		return Result{OK: true}
	}
	ff, ok := Path()
	if !ok {
		return Result{Error: "没有找到 ffmpeg"}
	}
	if seconds <= 0 {
		seconds = 2
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi",
		"-i", fmt.Sprintf("testsrc2=size=1920x1080:rate=30"), "-t", fmt.Sprintf("%.3f", seconds)}
	args = append(args, modeArgs(mode)...)
	args = append(args, "-an", "-f", "null", "-")

	cctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, ff, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start).Seconds()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if lines := strings.Split(msg, "\n"); len(lines) > 0 {
			msg = lines[len(lines)-1]
		}
		if msg == "" {
			msg = err.Error()
		}
		return Result{Error: truncate(msg, 200), Seconds: elapsed}
	}
	return Result{OK: true, FPS: seconds * 30 / elapsed, Speed: seconds / elapsed, Seconds: elapsed}
}

// ProbeAll 探测除 off 以外的全部档位。
func ProbeAll(ctx context.Context, seconds float64) map[string]Result {
	out := make(map[string]Result, len(Modes))
	for _, m := range Modes {
		if m.ID == ModeOff {
			continue
		}
		out[m.ID] = Probe(ctx, m.ID, seconds)
	}
	return out
}

// Encoders 列出这个 ffmpeg 里的编码器名。
func Encoders(ctx context.Context) []string {
	ff, ok := Path()
	if !ok {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, ff, "-hide_banner", "-encoders").Output()
	if err != nil {
		return nil
	}
	re := regexp.MustCompile(`(?m)^\s*[VAS][\w.]{5}\s+(\S+)`)
	var names []string
	for _, m := range re.FindAllStringSubmatch(string(out), -1) {
		if m[1] == "=" {
			continue
		}
		names = append(names, m[1])
	}
	return names
}

// Description 是给设置页/诊断用的 ffmpeg 快照。
type Description struct {
	Path       string   `json:"path"`
	Found      bool     `json:"found"`
	OS         string   `json:"os"`
	Arch       string   `json:"arch"`
	InstallDir string   `json:"install_dir,omitempty"`
	Modes      []Mode   `json:"modes"`
	Encoders   []string `json:"encoders"`
}

// Describe 汇总 ffmpeg 能力。
func Describe(ctx context.Context) Description {
	p, ok := Path()
	d := Description{
		Path:       p,
		Found:      ok,
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		InstallDir: InstallDir(),
		Modes:      Modes,
	}
	if ok {
		d.Encoders = Encoders(ctx)
	}
	return d
}

// ParseProgressLine 解析 -progress 的 key=value 行。
func ParseProgressLine(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	i := strings.Index(line, "=")
	if i <= 0 {
		return "", "", false
	}
	key, value = line[:i], line[i+1:]
	switch key {
	case "out_time_us", "out_time_ms", "progress", "speed":
		return key, value, true
	}
	return "", "", false
}

// ProgressSeconds 把 out_time_us / out_time_ms 换算成秒。
// 注意：ffmpeg 的 out_time_ms 历史上也是微秒，两个键都按微秒处理。
func ProgressSeconds(key, value string) (float64, bool) {
	if key != "out_time_us" && key != "out_time_ms" {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v / 1e6, true
}

// HumanBytes 把字节数变成可读文本。
func HumanBytes(n int64) string {
	f := float64(n)
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	for i, u := range units {
		if f < 1024 || i == len(units)-1 {
			if u == "B" {
				return fmt.Sprintf("%d B", int64(f))
			}
			return fmt.Sprintf("%.2f %s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprintf("%d B", n)
}

// HumanDuration 把秒变成 h:mm:ss 或 m:ss。
func HumanDuration(sec float64) string {
	if sec < 0 {
		return "?"
	}
	s := int(sec)
	h, rem := s/3600, s%3600
	m, ss := rem/60, rem%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, ss)
	}
	return fmt.Sprintf("%d:%02d", m, ss)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
