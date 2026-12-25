package app

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/redcontritio/papaya-down/internal/apperr"
	"github.com/redcontritio/papaya-down/internal/config"
	"github.com/redcontritio/papaya-down/internal/profile"
)

const maxSiteImportBytes = 8 << 20 // 8 MiB

// SitesList 返回所有站点、分类与校验错误。
func (a *App) SitesList() SitesListView {
	return SitesListView{
		Sites:      a.siteViews(),
		Groups:     a.groups(),
		SiteErrors: siteErrors(a.catalog()),
		Dir:        a.SitesDir(),
	}
}

// ImportSitePath 从服务端本地绝对路径导入站点包（.yaml/.yml/.zip），供原生文件选择器与 CLI 使用。
func (a *App) ImportSitePath(path string, overwrite bool) (SitesImportView, error) {
	if a.opts.Sites == nil {
		return SitesImportView{}, apperr.New(apperr.CodeInternal, "站点目录未初始化")
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "缺少 path")
	}
	if !filepath.IsAbs(path) {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "需要绝对路径")
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".yaml" && ext != ".yml" && ext != ".zip" {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "只支持 .yaml / .yml / .zip")
	}
	st, err := os.Stat(path)
	if err != nil {
		return SitesImportView{}, apperr.Wrap(apperr.CodeInvalidInput, "读取失败", err)
	}
	if st.IsDir() {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "这是一个目录")
	}
	if !st.Mode().IsRegular() {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "仅支持普通文件")
	}
	if st.Size() > maxSiteImportBytes {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "文件超过 8 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return SitesImportView{}, apperr.Wrap(apperr.CodeInvalidInput, "应用无权读取该文件或读取失败", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSiteImportBytes+1))
	if err != nil {
		return SitesImportView{}, apperr.Wrap(apperr.CodeInvalidInput, "读取文件失败", err)
	}
	return a.ImportSiteBytes(filepath.Base(path), b, overwrite)
}

// ImportSiteBytes 直接从文件内容导入站点包（.yaml/.yml/.zip），供跨平台浏览器上传与内嵌调用使用。
func (a *App) ImportSiteBytes(filename string, data []byte, overwrite bool) (SitesImportView, error) {
	if a.opts.Sites == nil {
		return SitesImportView{}, apperr.New(apperr.CodeInternal, "站点目录未初始化")
	}
	if len(data) == 0 {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "上传内容为空")
	}
	if len(data) > maxSiteImportBytes {
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, "文件超过 8 MiB")
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	var (
		results []profile.ImportResult
		err     error
	)
	switch ext {
	case ".zip":
		results, err = a.opts.Sites.ImportZIP(data, overwrite)
		if err != nil && results == nil {
			return SitesImportView{}, apperr.Wrap(apperr.CodeInvalidInput, "无法读取 ZIP 站点包", err)
		}
		err = nil
	case ".yaml", ".yml", "":
		res, ierr := a.opts.Sites.ImportYAML(data, overwrite)
		results = []profile.ImportResult{res}
		err = ierr
	default:
		return SitesImportView{}, apperr.New(apperr.CodeInvalidInput, fmt.Sprintf("不支持的文件类型 %s，只支持 .yaml / .yml / .zip", ext))
	}
	if err != nil {
		return SitesImportView{}, apperr.Wrap(apperr.CodeInvalidInput, "导入站点失败", err)
	}
	a.afterSiteChange(results)
	list := a.SitesList()
	return SitesImportView{
		Results:    results,
		Sites:      list.Sites,
		Groups:     list.Groups,
		SiteErrors: list.SiteErrors,
	}, nil
}

// ExportSites 将当前全部站点包打包为 zip 字节流。
func (a *App) ExportSites() ([]byte, error) {
	if a.opts.Sites == nil {
		return nil, apperr.New(apperr.CodeInternal, "站点目录未初始化")
	}
	blob, err := a.opts.Sites.ExportZip()
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeIO, "导出站点失败", err)
	}
	return blob, nil
}

// UpdateSite 更新单个站点的启用状态与优先级。
func (a *App) UpdateSite(id string, enabled *bool, priority *int) (SitesListView, error) {
	if a.opts.Sites == nil {
		return SitesListView{}, apperr.New(apperr.CodeInternal, "站点目录未初始化")
	}
	if _, ok := a.catalog().Site(id); !ok {
		return SitesListView{}, apperr.New(apperr.CodeNotFound, "站点不存在: "+id)
	}
	a.cfgMu.Lock()
	next := cloneConfig(a.opts.Config)
	ov, _ := next.SiteOverride(id)
	if enabled != nil {
		b := *enabled
		ov.Enabled = &b
	}
	if priority != nil {
		ov.Priority = *priority
	}
	next.SetSiteOverride(id, ov)
	next.Normalize()
	if a.opts.ConfigPath != "" {
		if err := next.Save(a.opts.ConfigPath); err != nil {
			a.cfgMu.Unlock()
			return SitesListView{}, apperr.Wrap(apperr.CodeIO, "保存配置失败", err)
		}
	}
	*a.opts.Config = next
	a.cfgMu.Unlock()
	return a.SitesList(), nil
}

// DeleteSite 删除一个站点包并清理其配置覆盖。
func (a *App) DeleteSite(id string) (SitesListView, error) {
	if a.opts.Sites == nil {
		return SitesListView{}, apperr.New(apperr.CodeInternal, "站点目录未初始化")
	}
	if err := a.opts.Sites.Delete(id); err != nil {
		return SitesListView{}, apperr.Wrap(apperr.CodeNotFound, "删除站点失败", err)
	}
	a.cfgMu.Lock()
	next := cloneConfig(a.opts.Config)
	next.RemoveSiteOverride(id)
	if a.opts.ConfigPath != "" {
		if err := next.Save(a.opts.ConfigPath); err != nil {
			a.cfgMu.Unlock()
			return SitesListView{}, apperr.Wrap(apperr.CodeIO, "保存配置失败", err)
		}
	}
	*a.opts.Config = next
	a.cfgMu.Unlock()
	return a.SitesList(), nil
}

func (a *App) afterSiteChange(results []profile.ImportResult) {
	cat := a.catalog()
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	next := cloneConfig(a.opts.Config)
	changed := false
	for _, res := range results {
		if res.Error != "" || res.ID == "" {
			continue
		}
		site, ok := cat.Site(res.ID)
		if !ok {
			continue
		}
		before := len(next.Groups)
		next.EnsureGroup(site.Group)
		if len(next.Groups) != before {
			changed = true
		}
		if _, ok := next.SiteOverride(site.ID); !ok {
			yes := true
			next.SetSiteOverride(site.ID, config.SiteOverride{Enabled: &yes, Priority: 50})
			changed = true
		}
	}
	if !changed {
		return
	}
	next.Normalize()
	if a.opts.ConfigPath != "" {
		if err := next.Save(a.opts.ConfigPath); err != nil {
			log.Printf("保存配置失败: %v", err)
			return
		}
	}
	*a.opts.Config = next
}

func (a *App) catalog() *profile.Catalog {
	if a.opts.Sites == nil {
		return &profile.Catalog{}
	}
	return a.opts.Sites.Catalog()
}

func siteErrors(cat *profile.Catalog) []profile.SiteError {
	if cat == nil {
		return nil
	}
	return cat.Errors
}

func (a *App) groups() []GroupView {
	cat := a.catalog()
	cfg := a.configSnapshot()
	order := make([]string, 0, len(cfg.Groups)+len(cat.Sites))
	seen := make(map[string]bool, len(cfg.Groups)+len(cat.Sites))
	for _, g := range cfg.Groups {
		if g.ID == "" || seen[g.ID] {
			continue
		}
		seen[g.ID] = true
		order = append(order, g.ID)
	}
	for _, site := range cat.Sites {
		if site.Group == "" || seen[site.Group] {
			continue
		}
		seen[site.Group] = true
		order = append(order, site.Group)
	}
	out := make([]GroupView, 0, len(order))
	for _, id := range order {
		ids := make([]string, 0, 4)
		siteGroupName := ""
		for _, site := range cat.Sites {
			if site.Group == id {
				ids = append(ids, site.ID)
				if siteGroupName == "" && strings.TrimSpace(site.GroupName) != "" {
					siteGroupName = strings.TrimSpace(site.GroupName)
				}
			}
		}
		name := cfg.GroupName(id)
		if (name == "" || name == id) && siteGroupName != "" {
			name = siteGroupName
		}
		out = append(out, GroupView{ID: id, Name: name, Sites: ids})
	}
	return out
}

func siteSearchModes(paths map[string]string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := map[string]bool{}
	order := []string{"cast", "genre", "studio", "director"}
	for k, v := range paths {
		if strings.TrimSpace(v) == "" {
			continue
		}
		norm := normalizeBookmarkKind(k)
		seen[norm] = true
	}
	var out []string
	for _, mode := range order {
		if seen[mode] {
			out = append(out, mode)
		}
	}
	return out
}

func (a *App) siteViews() []SiteView {
	cat := a.catalog()
	cfg := a.configSnapshot()
	out := make([]SiteView, 0, len(cat.Sites))
	for _, site := range cat.Sites {
		enabled, priority := cfg.EffectiveSite(site.ID)
		out = append(out, SiteView{
			ID: site.ID, Name: site.Name, Group: site.Group, GroupName: site.GroupName,
			Enabled: enabled, Priority: priority,
			SearchStrategy: site.Search.Strategy, ResolveStrategy: site.Resolve.Strategy,
			SearchModes: siteSearchModes(site.Search.Paths),
			Hosts: site.Search.Hosts, Base: site.Search.Base, Selftest: site.Selftest,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (a *App) enabledSites() []profile.Site {
	cat := a.catalog()
	cfg := a.configSnapshot()
	type ranked struct {
		site     profile.Site
		priority int
	}
	items := make([]ranked, 0, len(cat.Sites))
	for _, site := range cat.Sites {
		enabled, priority := cfg.EffectiveSite(site.ID)
		if !enabled {
			continue
		}
		items = append(items, ranked{site: site, priority: priority})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].priority != items[j].priority {
			return items[i].priority < items[j].priority
		}
		return items[i].site.ID < items[j].site.ID
	})
	out := make([]profile.Site, 0, len(items))
	for _, it := range items {
		out = append(out, it.site)
	}
	return out
}

func (a *App) languages() []LanguageView {
	cfg := a.configSnapshot()
	order := map[string]bool{}
	for _, l := range cfg.Languages {
		order[l] = true
	}
	cat := a.catalog()
	choices := cat.LanguageChoices()
	out := make([]LanguageView, 0, len(choices))
	for _, id := range choices {
		p := cat.Languages.Prefixes[id]
		out = append(out, LanguageView{ID: id, Name: cat.LangName(id), Prefix: p, Enabled: order[id]})
	}
	return out
}
