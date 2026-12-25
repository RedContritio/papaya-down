// Package app 是 papaya-down 的纯 Go 应用内核层，零 HTTP、零 UI、零宿主框架依赖。
// 任意宿主（反向代理网关、独立 TCP Web、桌面壳、CLI、移动端）只需在外部接入薄适配层即可复用全部业务能力。
package app

import (
	"time"

	"github.com/redcontritio/papaya-down/internal/buildinfo"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/ffmpeg"
	"github.com/redcontritio/papaya-down/internal/hls"
	"github.com/redcontritio/papaya-down/internal/profile"
	"github.com/redcontritio/papaya-down/internal/resolve"
	"github.com/redcontritio/papaya-down/internal/search"
	"github.com/redcontritio/papaya-down/internal/task"
)

// HealthView 是健康检查快照。
type HealthView struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Uptime  int64  `json:"uptime"`
}

// GroupView 是分类及下属站点列表。
type GroupView struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Sites []string `json:"sites"`
}

// SiteView 是前端展示的站点摘要。
type SiteView struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Group           string           `json:"group"`
	GroupName       string           `json:"group_name,omitempty"`
	Enabled         bool             `json:"enabled"`
	Priority        int              `json:"priority"`
	SearchStrategy  string           `json:"search_strategy"`
	ResolveStrategy string           `json:"resolve_strategy"`
	SearchModes     []string         `json:"search_modes,omitempty"`
	Hosts           []string         `json:"hosts,omitempty"`
	Base            string           `json:"base,omitempty"`
	Selftest        profile.Selftest `json:"selftest,omitempty"`
}

// BuiltinView 是内置通用策略摘要。
type BuiltinView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// LanguageView 是语言项摘要。
type LanguageView struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Prefix  string `json:"prefix"`
	Enabled bool   `json:"enabled"`
}

// PathsView 是运行时路径快照。
type PathsView struct {
	Config string `json:"config"`
	State  string `json:"state"`
	OutDir string `json:"outdir"`
	Sites  string `json:"sites"`
	Cache  string `json:"cache"`
	Diag   string `json:"diag"`
	FFmpeg string `json:"ffmpeg"`
}

// BootstrapView 是启动初始化快照。
type BootstrapView struct {
	Version    string                `json:"version"`
	Build      buildinfo.Info        `json:"build"`
	Channel    string                `json:"channel,omitempty"`
	HostScript bool                  `json:"host_script,omitempty"`
	LANURLs    []string              `json:"lan_urls,omitempty"`
	Settings   *config.Config        `json:"settings"`
	TokenSet   bool                  `json:"token_set"`
	System     config.SystemInfo     `json:"system"`
	Recommend  config.Recommendation `json:"recommend"`
	Groups     []GroupView           `json:"groups"`
	Bookmarks  []Bookmark            `json:"bookmarks"`
	Favorites  []Favorite            `json:"favorites"`
	History    []SearchHistoryItem   `json:"history"`
	Sites      []SiteView            `json:"sites"`
	SiteErrors []profile.SiteError   `json:"site_errors"`
	Builtins   []BuiltinView         `json:"builtins"`
	Languages  []LanguageView        `json:"languages"`
	FFmpeg     ffmpeg.Description    `json:"ffmpeg"`
	Paths      PathsView             `json:"paths"`
	StartedAt  time.Time             `json:"started_at"`
}

// SettingsPatch 是设置页增量更新请求。
type SettingsPatch struct {
	Download        *config.Download                `json:"download"`
	Media           *config.Media                   `json:"media"`
	Search          *config.Search                  `json:"search"`
	Groups          *[]config.Group                 `json:"groups"`
	Sites           *map[string]config.SiteOverride `json:"sites"`
	Languages       *[]string                       `json:"languages"`
	SelftestMinutes *int                            `json:"selftest_minutes"`
	ResumeOnStart   *bool                           `json:"resume_on_start"`
	Diag            *config.Diag                    `json:"diag"`
	Cache           *config.Cache                   `json:"cache"`
}

// SitesListView 是站点列表响应。
type SitesListView struct {
	Sites      []SiteView          `json:"sites"`
	Groups     []GroupView         `json:"groups"`
	SiteErrors []profile.SiteError `json:"site_errors"`
	Dir        string              `json:"dir,omitempty"`
}

// SitesImportView 是站点导入响应。
type SitesImportView struct {
	Results    []profile.ImportResult `json:"results"`
	Sites      []SiteView             `json:"sites"`
	Groups     []GroupView            `json:"groups"`
	SiteErrors []profile.SiteError    `json:"site_errors"`
}

// SearchReq 是搜索请求。
type SearchReq struct {
	Sort     string `json:"sort,omitempty"`
	Filter   string `json:"filter,omitempty"`
	Lang     string `json:"lang,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Q        string `json:"q"`
	Group    string `json:"group"`
	Page     int    `json:"page"`
	Provider string `json:"provider,omitempty"`
}

// SearchResp 是搜索响应。
type SearchResp struct {
	Query    string           `json:"query"`
	Group    string           `json:"group"`
	Page     int              `json:"page"`
	HasMore  bool             `json:"has_more"`
	Sections []search.Section `json:"sections"`
}

// ResolveReq 是链接解析请求。
type ResolveReq struct {
	URL         string `json:"url"`
	Provider    string `json:"provider"`
	BypassCache bool   `json:"bypass_cache,omitempty"`
}

// StreamProbe 是单条流的清晰度探测状态。
type StreamProbe struct {
	OK       bool          `json:"ok"`
	Error    string        `json:"error,omitempty"`
	Variants []hls.Variant `json:"variants"`
}

// ResolveResp 是链接解析响应。
type ResolveResp struct {
	ResolveID    string                 `json:"resolve_id"`
	Media        resolve.Media          `json:"media"`
	Variants     []hls.Variant          `json:"variants"`
	StreamProbes map[string]StreamProbe `json:"stream_probes,omitempty"`
	OutDir       string                 `json:"outdir"`
}

// ProbeStreamReq 是基于不可变解析快照的单流探测请求（禁止传任意 URL/Header）。
type ProbeStreamReq struct {
	ResolveID string `json:"resolve_id"`
	StreamID  string `json:"stream_id"`
}

// ProbeStreamResp 是单流探测响应。
type ProbeStreamResp struct {
	ResolveID string        `json:"resolve_id"`
	StreamID  string        `json:"stream_id"`
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
	Variants  []hls.Variant `json:"variants"`
}

// TasksListView 是任务列表响应。
type TasksListView struct {
	Tasks    []task.Task `json:"tasks"`
	Stats    task.Stats  `json:"stats"`
	MaxTasks int         `json:"max_tasks"`
	OutDir   string      `json:"outdir"`
}

// StreamSelection 是快照模式下用户选中的单条流及其清晰度。
type StreamSelection struct {
	ID      string `json:"id"`
	Quality string `json:"quality,omitempty"`
}

// CreateTasksReq 是创建任务请求（快照模式 / 剧集模式 / 批量直加模式三者互斥）。
type CreateTasksReq struct {
	ResolveID       string            `json:"resolve_id,omitempty"`
	Streams         []StreamSelection `json:"streams,omitempty"`
	URL             string            `json:"url"`
	URLs            []string          `json:"urls"`
	Provider        string            `json:"provider"`
	Quality         string            `json:"quality"`
	Jobs            int               `json:"jobs"`
	Limit           *int              `json:"limit,omitempty"`
	Episodes        []string          `json:"episodes"`
	ClientRequestID string            `json:"client_request_id,omitempty"`
	Force           bool              `json:"force,omitempty"`
	Paused          bool              `json:"paused,omitempty"`
	MultiStream     string            `json:"multi_stream,omitempty"` // ""|"ask" | "first" | "all"
	AllEpisodes     bool              `json:"all_episodes,omitempty"`
	Referer         string            `json:"referer,omitempty"`
	CheckDisk       *bool             `json:"check_disk,omitempty"`

	Metadata  *bool  `json:"metadata"`
	NFO       *bool  `json:"nfo"`
	Remux     *bool  `json:"remux"`
	Transcode string `json:"transcode"`
	KeepParts *bool  `json:"keep_parts"`
}

// NeedStreamsItem 返回需要用户选流的多流页/剧集快照。
type NeedStreamsItem struct {
	URL       string           `json:"url"`
	Title     string           `json:"title"`
	Provider  string           `json:"provider,omitempty"`
	ResolveID string           `json:"resolve_id"`
	Streams   []resolve.Stream `json:"streams"`
}

// CreateTasksResp 是创建任务响应。
type CreateTasksResp struct {
	Created     []map[string]string `json:"created"`
	Skipped     []map[string]string `json:"skipped,omitempty"`
	Failed      []map[string]string `json:"failed"`
	NeedStreams []NeedStreamsItem   `json:"need_streams,omitempty"`
}

// CacheStatsView 是磁盘缓存占用快照。
type CacheStatsView struct {
	PreviewBytes int64 `json:"preview_bytes"`
	CoverBytes   int64 `json:"cover_bytes"`
	HLSBytes     int64 `json:"hls_bytes"`
	TotalBytes   int64 `json:"total_bytes"`
	Files        int   `json:"files"`
}

// BatchTaskActionReq 是批量任务操作请求。
type BatchTaskActionReq struct {
	Action      string   `json:"action"`
	IDs         []string `json:"ids"`
	DeleteFiles bool     `json:"delete_files,omitempty"`
}

// BatchTaskActionResp 是批量任务操作响应。
type BatchTaskActionResp struct {
	Count  int                 `json:"count"`
	Failed []map[string]string `json:"failed,omitempty"`
}

// DiagView 是诊断日志查询响应。
type DiagView struct {
	Path    string           `json:"path"`
	Count   int              `json:"count"`
	Entries []map[string]any `json:"entries"`
}

// PathCheckView 是目录写入与余量检查响应。
type PathCheckView struct {
	OK         bool   `json:"ok"`
	Path       string `json:"path"`
	Free       int64  `json:"free,omitempty"`
	WillCreate bool   `json:"will_create,omitempty"`
	Error      string `json:"error,omitempty"`
}

type Favorite struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Provider  string `json:"provider,omitempty"`
	Group     string `json:"group,omitempty"`
	Slug      string `json:"slug,omitempty"`
	Code      string `json:"code,omitempty"`
	Version   string `json:"version,omitempty"`
	Title     string `json:"title"`
	Cover     string `json:"cover,omitempty"`
	Preview   string `json:"preview,omitempty"`
	Duration  string `json:"duration,omitempty"`
	Site      string `json:"site,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type AddFavoriteReq struct {
	URL      string `json:"url"`
	Provider string `json:"provider"`
	Group    string `json:"group"`
	Slug     string `json:"slug"`
	Code     string `json:"code"`
	Version  string `json:"version"`
	Title    string `json:"title"`
	Cover    string `json:"cover"`
	Preview  string `json:"preview,omitempty"`
	Duration string `json:"duration,omitempty"`
	Site     string `json:"site"`
}

type SearchHistoryItem struct {
	Kind       string `json:"kind,omitempty"`
	ID         string `json:"id"`
	Query      string `json:"query"`
	Group      string `json:"group,omitempty"`
	SearchedAt int64  `json:"searched_at"`
}

type ProxyTestResult struct {
	OK        bool   `json:"ok"`
	ElapsedMS *int64 `json:"elapsed_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

type QuickAddReq struct {
	Text    string `json:"text"`
	URL     string `json:"url"`
	Quality string `json:"quality"`
}

type QuickAddResp struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	CreateTasksResp
}

type Bookmark struct {
	ID         string  `json:"id"`
	Query      string  `json:"query"`
	Label      string  `json:"label"`
	Kind       string  `json:"kind"`
	Group      string  `json:"group"`
	CreatedAt  int64   `json:"created_at"`
	Score      float64 `json:"score,omitempty"`
	LastUsedAt int64   `json:"last_used_at,omitempty"`
}
