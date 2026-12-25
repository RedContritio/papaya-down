// Package config 负责 config.yaml 的模型、默认值、加载与落盘。
//
// 设计原则：
//   - config.yaml 只管全局设置与站点覆盖；站点定义在 sites/*.yaml。
//   - 缺失字段保留默认值；写盘走临时文件 + rename。
//   - 二进制不内置任何站点。
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/redcontritio/papaya-down/internal/profile"
	"gopkg.in/yaml.v3"
)

// Version 是配置结构版本，schema 变更时递增。
const Version = 1

// Server 是 HTTP 外壳配置。
type Server struct {
	Host     string `yaml:"host" json:"host"`
	Port     int    `yaml:"port" json:"port"`
	Socket   string `yaml:"socket" json:"socket"`
	BasePath string `yaml:"base_path" json:"base_path"`
	Token    string `yaml:"token" json:"token"`
	NoOpen   bool   `yaml:"no_open" json:"no_open"`
	Verbose  bool   `yaml:"verbose" json:"verbose"`
}

// Download 是下载默认值。
type Download struct {
	Proxy            string `yaml:"proxy,omitempty" json:"proxy"`
	MinFreeGB        int    `yaml:"min_free_gb" json:"min_free_gb"`
	AllowDeleteFiles bool   `yaml:"allow_delete_files" json:"allow_delete_files"`
	OutDir           string `yaml:"outdir" json:"outdir"`
	Jobs             int    `yaml:"jobs" json:"jobs"`
	MaxTasks         int    `yaml:"max_tasks" json:"max_tasks"`
	Quality          string  `yaml:"quality" json:"quality"`
	SpeedLimitKB     float64 `yaml:"speed_limit_kb" json:"speed_limit_kb"`
	Limit            int     `yaml:"limit" json:"limit"`
}

// KBToBytesPerSec 把上层 KB/s（1 KB = 1024 B，支持小数）换算为底层 uint64 B/s。
// 非法值或 <=0 返回 0（不限速）；极小正数向上取到至少 1 B/s，超大值饱和到 MaxUint64。
func KBToBytesPerSec(kb float64) uint64 {
	if math.IsNaN(kb) || math.IsInf(kb, 0) || kb <= 0 {
		return 0
	}
	bps := math.Round(kb * 1024)
	if bps < 1 {
		return 1
	}
	if bps >= 0x1p64 {
		return math.MaxUint64
	}
	return uint64(bps)
}

// SpeedLimitBytesPerSec 返回当前下载配置对应的底层限速（字节/秒，0 表示不限）。
func (d Download) SpeedLimitBytesPerSec() uint64 {
	return KBToBytesPerSec(d.SpeedLimitKB)
}

// Media 决定下载完成后怎么封装、要不要元数据。
type Media struct {
	Layout    string `yaml:"layout" json:"layout"`
	Remux     bool   `yaml:"remux" json:"remux"`
	Metadata  bool   `yaml:"metadata" json:"metadata"`
	NFO       bool   `yaml:"nfo" json:"nfo"`
	Transcode string `yaml:"transcode" json:"transcode"`
	KeepParts bool   `yaml:"keep_parts" json:"keep_parts"`
}

// Group 是搜索页的一个 tab；顺序即声明顺序。
type Group struct {
	ID   string `yaml:"id" json:"id"`
	Name string `yaml:"name" json:"name"`
}

// SiteOverride 覆盖站点文件里的默认开关与顺序。
// Enabled 为 nil 表示“站点默认启用”。
type SiteOverride struct {
	Enabled  *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Priority int   `yaml:"priority,omitempty" json:"priority,omitempty"`
}

// DefaultHLSCacheMaxGB 是共享 HLS 播放分片缓存的默认最大容量（GB）。
const (
	DefaultHLSCacheMaxGB = 10
	MaxHLSCacheMaxGB     = 200
)

// Cache 是页面/封面/试看片/HLS 分片缓存的策略。
type Cache struct {
	Dir             string `yaml:"dir" json:"dir"`
	PageTTLMinutes  int    `yaml:"page_ttl_minutes" json:"page_ttl_minutes"`
	CoverTTLMinutes int    `yaml:"cover_ttl_minutes" json:"cover_ttl_minutes"`
	PreviewTTLDays  int    `yaml:"preview_ttl_days" json:"preview_ttl_days"`
	HLSMaxGB        int    `yaml:"hls_max_gb" json:"hls_max_gb"`
	HLSTTLDays      int    `yaml:"hls_ttl_days" json:"hls_ttl_days"`
}

// Diag 是客户端诊断日志配置。
type Diag struct {
	Enabled  bool `yaml:"enabled" json:"enabled"`
	MaxBytes int  `yaml:"max_bytes" json:"max_bytes"`
}

// ResolveConfig 是全局默认流解析配置（供无站点包通用嗅探及站点包继承兜底）。
type ResolveConfig struct {
	Streams profile.StreamPolicy `yaml:"streams" json:"streams"`
}

// UnmarshalYAML 对全局 resolve 节点做严格校验（拒绝未知字段与 null）。
func (r *ResolveConfig) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" || node.Kind != yaml.MappingNode {
		return fmt.Errorf("resolve 必须是非空对象")
	}
	var out ResolveConfig
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := strings.TrimSpace(node.Content[i].Value)
		if seen[key] {
			return fmt.Errorf("resolve 存在重复字段 %q", key)
		}
		seen[key] = true
		vNode := node.Content[i+1]
		if vNode == nil || vNode.Tag == "!!null" {
			return fmt.Errorf("resolve.%s 不能为 null", key)
		}
		switch key {
		case "streams":
			if err := out.Streams.UnmarshalYAML(vNode); err != nil {
				return fmt.Errorf("resolve.%w", err)
			}
		default:
			return fmt.Errorf("resolve 不支持字段 %q", key)
		}
	}
	*r = out
	return nil
}

// DefaultBackupMaxEntries 是配置备份 ZIP 的默认最大条目数。
const DefaultBackupMaxEntries = 65536

// Backup 是配置备份导入/导出的保护配置。
type Backup struct {
	MaxEntries int `yaml:"max_entries" json:"max_entries"`
}

// DefaultSearchPrefetchPages 是搜索翻页默认前后各预取的页数。
const (
	DefaultSearchPrefetchPages = 1
	MaxSearchPrefetchPages     = 3
)

// Search 是搜索交互相关配置。
type Search struct {
	PrefetchPages int `yaml:"prefetch_pages" json:"prefetch_pages"`
}

// Config 是 config.yaml 的完整模型。
type Config struct {
	Version         int                     `yaml:"version" json:"version"`
	Server          Server                  `yaml:"server" json:"server"`
	Download        Download                `yaml:"download" json:"download"`
	Media           Media                   `yaml:"media" json:"media"`
	Search          Search                  `yaml:"search" json:"search"`
	Resolve         ResolveConfig           `yaml:"resolve" json:"resolve"`
	Groups          []Group                 `yaml:"groups" json:"groups"`
	Sites           map[string]SiteOverride `yaml:"sites" json:"sites"`
	Languages       []string                `yaml:"languages" json:"languages"`
	SelftestMinutes int                     `yaml:"selftest_minutes" json:"selftest_minutes"`
	ResumeOnStart   bool                    `yaml:"resume_on_start" json:"resume_on_start"`
	Diag            Diag                    `yaml:"diag" json:"diag"`
	Cache           Cache                   `yaml:"cache" json:"cache"`
	Backup          Backup                  `yaml:"backup" json:"backup"`
}

// 可选的目录布局、下载清晰度与转码档位。
var (
	Layouts    = []string{"flat", "emby_code", "emby_cast"}
	Qualities  = []string{"2160p", "1080p", "720p", "480p", "360p", "auto"}
	Transcodes = []string{"off", "hevc_qsv", "h264_qsv", "hevc_sw", "h264_sw"}
)

// Default 返回一份完整默认配置；不含任何站点。
func Default() *Config {
	return &Config{
		Version: Version,
		Server: Server{
			Host: "127.0.0.1",
			Port: 7272,
		},
		Download: Download{
			OutDir:   "downloads",
			Jobs:     16,
			MaxTasks: 2,
			Quality:  "1080p",
		},
		Media: Media{
			Layout:    "flat",
			Remux:     true,
			Metadata:  true,
			NFO:       true,
			Transcode: "off",
		},
		Search: Search{
			PrefetchPages: DefaultSearchPrefetchPages,
		},
		Resolve: ResolveConfig{
			Streams: profile.DefaultStreamPolicy(),
		},
		Groups:          nil,
		Sites:           nil,
		Languages:       []string{"zh-Hans", "zh-Hant", "ja", "en"},
		SelftestMinutes: 1440,
		ResumeOnStart:   true,
		Diag:            Diag{Enabled: true, MaxBytes: 4 << 20},
		Cache: Cache{
			PageTTLMinutes:  360,
			CoverTTLMinutes: 60,
			PreviewTTLDays:  30,
			HLSMaxGB:        DefaultHLSCacheMaxGB,
			HLSTTLDays:      3,
		},
		Backup:          Backup{MaxEntries: DefaultBackupMaxEntries},
	}
}

// ResolvePath 决定配置文件位置：显式参数 > $PAPAYA_DOWN_CONFIG > ./config.yaml。
func ResolvePath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if p := os.Getenv("PAPAYA_DOWN_CONFIG"); p != "" {
		return p
	}
	return "config.yaml"
}

// StateDir 是任务、自检、诊断、站点包这些运行时文件的落盘目录。
func StateDir(configPath string) string {
	if d := os.Getenv("PAPAYA_DOWN_STATE_DIR"); d != "" {
		return d
	}
	dir := filepath.Dir(configPath)
	if dir == "" {
		return "."
	}
	return dir
}

// Load 读取配置；文件不存在时返回默认值，不报错。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		cfg := Default()
		cfg.Normalize()
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取配置失败: %w", err)
	}
	return ParseBytes(b)
}

// ParseBytes 从 YAML 字节解析并严格校验配置。
func ParseBytes(b []byte) (*Config, error) {
	cfg := Default()
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			if strings.TrimSpace(root.Content[i].Value) == "resolve" && root.Content[i+1].Tag == "!!null" {
				return nil, fmt.Errorf("解析配置失败: resolve 不能为 null")
			}
		}
	}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	if err := cfg.Resolve.Streams.Validate("resolve.streams"); err != nil {
		return nil, fmt.Errorf("配置校验失败: %w", err)
	}
	cfg.Normalize()
	return cfg, nil
}

// Save 原子写入配置。
func (c *Config) Save(path string) error {
	c.Normalize()
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建配置目录失败: %w", err)
		}
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	body := append([]byte("# papaya-down 配置文件；站点定义在 sites/*.yaml，这里只放全局设置与覆盖。\n"), b...)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return fmt.Errorf("创建临时配置失败: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return fmt.Errorf("写入配置失败: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("设置配置权限失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭配置失败: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("替换配置失败: %w", err)
	}
	return nil
}

// Normalize 把越界或拼错的值收敛到合法范围。
func (c *Config) Normalize() {
	if c.Version == 0 {
		c.Version = Version
	}
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		c.Server.Port = 7272
	}
	if c.Server.Host == "" {
		c.Server.Host = "127.0.0.1"
	}
	c.Server.BasePath = strings.TrimSuffix(c.Server.BasePath, "/")
	if c.Server.Socket != "" {
		c.Server.Socket = filepath.Clean(c.Server.Socket)
	}
	if strings.TrimSpace(c.Download.OutDir) == "" {
		c.Download.OutDir = "downloads"
	}
	c.Download.Proxy = strings.TrimSpace(c.Download.Proxy)
	c.Download.MinFreeGB = clamp(c.Download.MinFreeGB, 0, 10000)
	c.Download.Jobs = clamp(c.Download.Jobs, 1, 64)
	c.Download.MaxTasks = clamp(c.Download.MaxTasks, 1, 8)
	if math.IsNaN(c.Download.SpeedLimitKB) || math.IsInf(c.Download.SpeedLimitKB, 0) || c.Download.SpeedLimitKB <= 0 {
		c.Download.SpeedLimitKB = 0
	}
	c.Download.Limit = maxInt(c.Download.Limit, 0)
	if !contains(Qualities, c.Download.Quality) {
		c.Download.Quality = "1080p"
	}
	c.Media.Layout = NormalizeLayout(c.Media.Layout)
	if !contains(Transcodes, c.Media.Transcode) {
		c.Media.Transcode = "off"
	}
	c.Search.PrefetchPages = clamp(c.Search.PrefetchPages, 0, MaxSearchPrefetchPages)
	c.Groups = normalizeGroups(c.Groups)
	c.Sites = normalizeSiteOverrides(c.Sites)
	c.Cache.Dir = strings.TrimSpace(c.Cache.Dir)
	c.Cache.PageTTLMinutes = maxInt(c.Cache.PageTTLMinutes, 0)
	c.Cache.CoverTTLMinutes = maxInt(c.Cache.CoverTTLMinutes, 0)
	c.Cache.PreviewTTLDays = maxInt(c.Cache.PreviewTTLDays, 0)
	c.Cache.HLSMaxGB = clamp(c.Cache.HLSMaxGB, 0, MaxHLSCacheMaxGB)
	c.Cache.HLSTTLDays = maxInt(c.Cache.HLSTTLDays, 0)
	defStreams := profile.DefaultStreamPolicy()
	if c.Resolve.Streams.Match == nil {
		c.Resolve.Streams.Match = defStreams.Match
	}
	if c.Resolve.Streams.Include == nil {
		c.Resolve.Streams.Include = defStreams.Include
	}
	if c.Resolve.Streams.Exclude == nil {
		c.Resolve.Streams.Exclude = defStreams.Exclude
	}
	if c.Resolve.Streams.Prefer == nil {
		c.Resolve.Streams.Prefer = defStreams.Prefer
	}
	if c.Resolve.Streams.IgnoreQueryParams == nil {
		c.Resolve.Streams.IgnoreQueryParams = defStreams.IgnoreQueryParams
	}
	if c.Resolve.Streams.Select == nil || (*c.Resolve.Streams.Select != profile.SelectFirst && *c.Resolve.Streams.Select != profile.SelectAll) {
		c.Resolve.Streams.Select = defStreams.Select
	}
	if c.Resolve.Streams.MaxCandidates == nil || *c.Resolve.Streams.MaxCandidates < 1 || *c.Resolve.Streams.MaxCandidates > profile.MaxCandidatesHardLimit {
		c.Resolve.Streams.MaxCandidates = defStreams.MaxCandidates
	}
	if len(c.Languages) == 0 {
		c.Languages = []string{"zh-Hans", "zh-Hant", "ja", "en"}
	}
	c.SelftestMinutes = maxInt(c.SelftestMinutes, 0)
	if c.Diag.MaxBytes <= 0 {
		c.Diag.MaxBytes = 4 << 20
	}
	if c.Backup.MaxEntries <= 0 {
		c.Backup.MaxEntries = DefaultBackupMaxEntries
	}
}

func NormalizeLayout(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if contains(Layouts, s) {
		return s
	}
	return "flat"
}

// OutDirAbs 返回展开 ~ 后的绝对下载目录。
func (c *Config) OutDirAbs() string {
	p := strings.TrimSpace(c.Download.OutDir)
	if p == "" {
		p = "downloads"
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// SiteOverride 按 id 取覆盖项。
func (c *Config) SiteOverride(id string) (SiteOverride, bool) {
	v, ok := c.Sites[id]
	return v, ok
}

// EffectiveSite 返回站点最终的启用状态与优先级。
// 没有覆盖项时默认启用、优先级 50。
func (c *Config) EffectiveSite(id string) (enabled bool, priority int) {
	enabled, priority = true, 50
	v, ok := c.Sites[id]
	if !ok {
		return enabled, priority
	}
	if v.Enabled != nil {
		enabled = *v.Enabled
	}
	if v.Priority > 0 {
		priority = v.Priority
	}
	return enabled, priority
}

// SetSiteOverride 写入/更新一个站点的覆盖项。
func (c *Config) SetSiteOverride(id string, ov SiteOverride) {
	if c.Sites == nil {
		c.Sites = map[string]SiteOverride{}
	}
	c.Sites[id] = ov
}

// RemoveSiteOverride 删除覆盖项。
func (c *Config) RemoveSiteOverride(id string) {
	delete(c.Sites, id)
}

// GroupName 返回 group 的展示名；未声明的 group 用 id。
func (c *Config) GroupName(id string) string {
	for _, g := range c.Groups {
		if g.ID == id {
			if strings.TrimSpace(g.Name) != "" {
				return g.Name
			}
			return g.ID
		}
	}
	return id
}

// EnsureGroup 在 group 不存在时补一条 name=id 的声明。
func (c *Config) EnsureGroup(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	for _, g := range c.Groups {
		if g.ID == id {
			return
		}
	}
	c.Groups = append(c.Groups, Group{ID: id, Name: id})
}

// CacheDir 返回缓存根目录：cache.dir 优先，否则 <state>/cache。
func (c *Config) CacheDir(stateDir string) string {
	if d := strings.TrimSpace(c.Cache.Dir); d != "" {
		return ExpandPath(d)
	}
	return filepath.Join(stateDir, "cache")
}

// SitesDir 返回站点包目录：$PAPAYA_DOWN_SITES 优先，否则 <state>/sites。
func SitesDir(stateDir string) string {
	if d := strings.TrimSpace(os.Getenv("PAPAYA_DOWN_SITES")); d != "" {
		return ExpandPath(d)
	}
	return filepath.Join(stateDir, "sites")
}

func normalizeGroups(in []Group) []Group {
	seen := make(map[string]bool, len(in))
	out := make([]Group, 0, len(in))
	for _, g := range in {
		g.ID = strings.TrimSpace(g.ID)
		g.Name = strings.TrimSpace(g.Name)
		if g.ID == "" || seen[g.ID] {
			continue
		}
		if g.Name == "" {
			g.Name = g.ID
		}
		seen[g.ID] = true
		out = append(out, g)
	}
	return out
}

func normalizeSiteOverrides(in map[string]SiteOverride) map[string]SiteOverride {
	out := make(map[string]SiteOverride, len(in))
	for id, ov := range in {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if ov.Priority == 0 {
			ov.Priority = 50
		}
		out[id] = ov
	}
	return out
}

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
