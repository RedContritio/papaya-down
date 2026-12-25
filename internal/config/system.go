package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// SystemInfo 是设置页「性能」分组要显示的本机信息。
type SystemInfo struct {
	CPUCores int     `json:"cpu_cores"`
	MemGB    float64 `json:"mem_gb"`
	Platform string  `json:"platform"`
}

// System 采集 CPU 核数与内存。
func System() SystemInfo {
	info := SystemInfo{CPUCores: runtime.NumCPU(), Platform: runtime.GOOS}
	info.MemGB = memoryGB()
	return info
}

func memoryGB() float64 {
	switch runtime.GOOS {
	case "linux":
		b, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0
		}
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(line, "MemTotal:") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return 0
			}
			kb, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				return 0
			}
			return round1(kb / 1024 / 1024)
		}
	case "darwin":
		out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
		if err != nil {
			return 0
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		if err != nil {
			return 0
		}
		return round1(n / 1024 / 1024 / 1024)
	}
	return 0
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

// Recommendation 是按当前机器规格算出的一组并发建议。
// 它不落盘：设置页点「应用推荐」时把 jobs/max_tasks 写进 config 即可。
type Recommendation struct {
	Jobs     int     `json:"jobs"`
	MaxTasks int     `json:"max_tasks"`
	CPUCores int     `json:"cpu_cores"`
	MemGB    float64 `json:"mem_gb"`
	Reason   string  `json:"reason"`
}

// Recommend 按核数与内存给一组并发值。
func Recommend() Recommendation {
	info := System()
	cores, mem := info.CPUCores, info.MemGB
	if mem <= 0 {
		mem = 4
	}
	var jobs, tasks int
	var reason string
	switch {
	case cores <= 2 || mem < 2:
		jobs = clamp(maxInt(2, minInt(6, cores)), 1, 64)
		tasks = 1
		reason = "低配：少线程、单任务，优先保证 NAS 响应"
	case cores >= 8 && mem >= 8:
		jobs = clamp(maxInt(8, minInt(32, cores*4)), 1, 64)
		tasks = 3
		reason = "高配：线程拉满、可并行三个任务"
	default:
		jobs = clamp(maxInt(4, minInt(16, cores*2)), 1, 64)
		tasks = 2
		reason = "主流：按核数两倍线程、两个任务"
	}
	if mem < 4 && tasks > 1 {
		tasks = 1
		reason += "；内存偏小，任务数降到 1"
	}
	return Recommendation{
		Jobs:     jobs,
		MaxTasks: tasks,
		CPUCores: cores,
		MemGB:    info.MemGB,
		Reason:   reason,
	}
}

// ExpandPath 展开 ~ / ~/ / ~\ 并转成绝对路径。
func ExpandPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || (len(p) > 1 && p[0] == '~' && (p[1] == '/' || p[1] == '\\')) {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
