// Package profile 加载站点包（sites/*.yaml）与语言表。
//
// 二进制不内置任何站点：站点只来自运行目录（$PAPAYA_DOWN_SITES 或 <state>/sites）。
// 语言表是通用数据，仍然 embed。
package profile

import (
	"bytes"
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed profiles/languages.yaml
var embedded embed.FS

// 搜索/解析策略名。
const (
	SearchNone   = "none"
	SearchHTML   = "html"
	SearchMaccms = "maccms"

	ResolvePage   = "page"
	ResolveMaccms = "maccms"
	ResolveDirect = "direct"
)

var (
	idRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	groupRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	hostRe  = regexp.MustCompile(`^(?:[a-z]+:)?//([^/?#]+)`)
)

// Card 描述搜索结果卡片的切分与字段提取。
type Card struct {
	Split    string `yaml:"split,omitempty" json:"split,omitempty"`
	Title    string `yaml:"title,omitempty" json:"title,omitempty"`
	Link     string `yaml:"link,omitempty" json:"link,omitempty"`
	Cover    string `yaml:"cover,omitempty" json:"cover,omitempty"`
	Preview  string `yaml:"preview,omitempty" json:"preview,omitempty"`
	Duration string `yaml:"duration,omitempty" json:"duration,omitempty"`
}

// FilterSpec 描述站点包声明的筛选选项（兼容旧版纯字符串写法）。
type FilterSpec struct {
	Label string `yaml:"label,omitempty" json:"label,omitempty"`
	Value string `yaml:"value,omitempty" json:"value,omitempty"`
	Match string `yaml:"match,omitempty" json:"match,omitempty"`
}

// UnmarshalYAML 同时兼容 `id: query-value` 简写与 `{label, value, match}` 对象写法。
func (f *FilterSpec) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		var s string
		if err := value.Decode(&s); err != nil {
			return err
		}
		f.Value = strings.TrimSpace(s)
		return nil
	}
	type rawFilter FilterSpec
	var rf rawFilter
	if err := value.Decode(&rf); err != nil {
		return err
	}
	*f = FilterSpec(rf)
	f.Label = strings.TrimSpace(f.Label)
	f.Value = strings.TrimSpace(f.Value)
	f.Match = strings.TrimSpace(f.Match)
	return nil
}

// SearchSpec 是搜索源的配置。
type SearchSpec struct {
	Strategy    string                `yaml:"strategy" json:"strategy"` // none | html | maccms
	Hosts       []string              `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	Base        string                `yaml:"base,omitempty" json:"base,omitempty"`
	Path        string                `yaml:"path,omitempty" json:"path,omitempty"`
	Paths       map[string]string     `yaml:"paths,omitempty" json:"paths,omitempty"`
	QueryParam  string                `yaml:"query_param,omitempty" json:"query_param,omitempty"`
	SortParam   string                `yaml:"sort_param,omitempty" json:"sort_param,omitempty"`
	Sorts       map[string]string     `yaml:"sorts,omitempty" json:"sorts,omitempty"`
	SortOrder   []string              `yaml:"-" json:"sort_order,omitempty"`
	FilterParam string                `yaml:"filter_param,omitempty" json:"filter_param,omitempty"`
	Filters     map[string]FilterSpec `yaml:"filters,omitempty" json:"filters,omitempty"`
	FilterOrder []string              `yaml:"-" json:"filter_order,omitempty"`
	Languages   []string              `yaml:"languages,omitempty" json:"languages,omitempty"`
	PageMarker  string                `yaml:"page_marker,omitempty" json:"page_marker,omitempty"`
	Card        Card                  `yaml:"card,omitempty" json:"card,omitempty"`
}

// UnmarshalYAML 在解析 SearchSpec 时保留 sorts 与 filters 在 YAML 中的声明顺序。
func (s *SearchSpec) UnmarshalYAML(value *yaml.Node) error {
	type rawSearchSpec SearchSpec
	var raw rawSearchSpec
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*s = SearchSpec(raw)
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			switch value.Content[i].Value {
			case "sorts":
				s.SortOrder = yamlMappingKeys(value.Content[i+1])
			case "filters":
				s.FilterOrder = yamlMappingKeys(value.Content[i+1])
			}
		}
	}
	return nil
}

func yamlMappingKeys(node *yaml.Node) []string {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return nil
	}
	keys := make([]string, 0, len(node.Content)/2)
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i].Value
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys
}

// Assets 是解析器用到的封面/缩略图/试看片模板。
type Assets struct {
	Cover              string `yaml:"cover,omitempty" json:"cover,omitempty"`
	Thumb              string `yaml:"thumb,omitempty" json:"thumb,omitempty"`
	Preview            string `yaml:"preview,omitempty" json:"preview,omitempty"`
	CardThumbPattern   string `yaml:"card_thumb_pattern,omitempty" json:"card_thumb_pattern,omitempty"`
	CardPreviewPattern string `yaml:"card_preview_pattern,omitempty" json:"card_preview_pattern,omitempty"`
}

// ResolveSpec 是解析器的声明式配置。
type ResolveSpec struct {
	Strategy        string                       `yaml:"strategy" json:"strategy"` // page（默认）| maccms
	PageMarker      string                       `yaml:"page_marker,omitempty" json:"page_marker,omitempty"`
	Referer         string                       `yaml:"referer,omitempty" json:"referer,omitempty"`
	AssetIDPatterns *[]string                    `yaml:"asset_id_patterns,omitempty" json:"asset_id_patterns,omitempty"`
	Extract         *[]ExtractStep               `yaml:"extract,omitempty" json:"extract,omitempty"`
	Streams         StreamPolicy                 `yaml:"streams,omitempty" json:"streams,omitempty"`
	Assets          Assets                       `yaml:"assets,omitempty" json:"assets,omitempty"`
	Labels          map[string]map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
}

// Selftest 是站点自检配置。
type Selftest struct {
	Query  string `yaml:"query,omitempty" json:"query,omitempty"`
	Expect string `yaml:"expect,omitempty" json:"expect,omitempty"`
}

// Site 是一个站点包。
type Site struct {
	ID          string      `yaml:"id" json:"id"`
	Name        string      `yaml:"name" json:"name"`
	Group       string      `yaml:"group" json:"group"`
	GroupName   string      `yaml:"group_name,omitempty" json:"group_name,omitempty"`
	ExtractCode *bool       `yaml:"extract_code,omitempty" json:"extract_code,omitempty"`
	Search      SearchSpec  `yaml:"search" json:"search"`
	Resolve     ResolveSpec `yaml:"resolve" json:"resolve"`
	Selftest    Selftest    `yaml:"selftest,omitempty" json:"selftest,omitempty"`
}

// ShouldExtractCode 返回该站点是否提取并展示语义编号（优先遵循站点包 extract_code 显式配置；
// 未配置时 maccms 默认 false，其余策略默认 true）。
func (s Site) ShouldExtractCode() bool {
	if s.ExtractCode != nil {
		return *s.ExtractCode
	}
	if strings.EqualFold(strings.TrimSpace(s.Resolve.Strategy), "maccms") ||
		strings.EqualFold(strings.TrimSpace(s.Search.Strategy), "maccms") {
		return false
	}
	return true
}

// SiteError 是加载/校验失败的站点文件。
type SiteError struct {
	File  string `json:"file"`
	ID    string `json:"id,omitempty"`
	Error string `json:"error"`
}

// Languages 是语言前缀、展示名与详情页标签表。
type Languages struct {
	Prefixes     map[string]string            `yaml:"prefixes" json:"prefixes"`
	DefaultOrder []string                     `yaml:"default_order" json:"default_order"`
	Names        map[string]string            `yaml:"names" json:"names"`
	Labels       map[string]map[string]string `yaml:"labels" json:"labels"`
}

type languageFile struct {
	Languages Languages `yaml:"languages"`
}

// Catalog 是加载完成的站点与语言集合。
type Catalog struct {
	Languages Languages
	Sites     []Site
	Errors    []SiteError

	byID         map[string]int
	prefixToLang map[string]string
}

// ResolveDir 决定站点目录：$PAPAYA_DOWN_SITES > ./sites > ""。
func ResolveDir() string {
	if d := strings.TrimSpace(os.Getenv("PAPAYA_DOWN_SITES")); d != "" {
		return d
	}
	if st, err := os.Stat("sites"); err == nil && st.IsDir() {
		return "sites"
	}
	return ""
}

// Load 读取语言表与 dir 下的站点包；目录不存在时返回空站点集。
func Load(dir string) (*Catalog, error) {
	cat := &Catalog{
		byID:         map[string]int{},
		prefixToLang: map[string]string{},
	}
	if err := cat.loadLanguages(); err != nil {
		return nil, err
	}
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			if err := cat.loadSitesDir(dir); err != nil {
				return nil, err
			}
		} else if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("访问站点目录 %s 失败: %w", dir, err)
		}
	}
	cat.finish()
	return cat, nil
}

func (c *Catalog) loadLanguages() error {
	b, err := embedded.ReadFile("profiles/languages.yaml")
	if err != nil {
		return fmt.Errorf("读取语言表失败: %w", err)
	}
	var lf languageFile
	if err := yaml.Unmarshal(b, &lf); err != nil {
		return fmt.Errorf("解析语言表失败: %w", err)
	}
	c.Languages = lf.Languages
	return nil
}

func (c *Catalog) loadSitesDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("读取站点目录失败: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if e.IsDir() || !isYAML(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			c.Errors = append(c.Errors, SiteError{File: e.Name(), Error: err.Error()})
			continue
		}
		s, err := ParseSite(b)
		if err != nil {
			c.Errors = append(c.Errors, SiteError{File: e.Name(), Error: err.Error()})
			continue
		}
		if _, dup := c.byID[s.ID]; dup {
			c.Errors = append(c.Errors, SiteError{File: e.Name(), ID: s.ID, Error: "站点 id 重复"})
			continue
		}
		c.byID[s.ID] = len(c.Sites)
		c.Sites = append(c.Sites, s)
	}
	return nil
}

func isYAML(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".yaml") || strings.HasSuffix(n, ".yml")
}

// ParseSite 严格解析并校验一个站点 YAML（拒绝未知字段、旧字段、null 节点与非法正则）。
func ParseSite(data []byte) (Site, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Site{}, fmt.Errorf("YAML 解析失败: %w", err)
	}
	if err := checkTopLevelNulls(&doc, map[string]bool{"resolve": true, "search": true, "extract_code": true}); err != nil {
		return Site{}, err
	}
	var s Site
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil && err != io.EOF {
		return Site{}, fmt.Errorf("YAML 解析失败: %w", err)
	}
	s.Normalize()
	if err := s.Validate(); err != nil {
		return Site{}, err
	}
	return s, nil
}

func checkTopLevelNulls(doc *yaml.Node, nonNullKeys map[string]bool) error {
	if doc == nil || len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := strings.TrimSpace(root.Content[i].Value)
		if nonNullKeys[key] && isNullNode(root.Content[i+1]) {
			return fmt.Errorf("%s 不能为 null", key)
		}
	}
	return nil
}

// Normalize 填默认值。
func (s *Site) Normalize() {
	s.ID = strings.TrimSpace(strings.ToLower(s.ID))
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		s.Name = s.ID
	}
	s.Group = strings.TrimSpace(strings.ToLower(s.Group))
	if s.Group == "" {
		s.Group = "default"
	}
	s.Search.Strategy = strings.ToLower(strings.TrimSpace(s.Search.Strategy))
	if s.Search.Strategy == "" {
		s.Search.Strategy = SearchNone
	}
	s.Search.Base = strings.TrimSpace(strings.TrimSuffix(s.Search.Base, "/"))
	s.Search.Hosts = dedupeHosts(s.Search.Hosts)
	if s.Search.Base != "" {
		h := hostOf(s.Search.Base)
		if h != "" {
			found := false
			for _, x := range s.Search.Hosts {
				if strings.EqualFold(x, h) {
					found = true
					break
				}
			}
			if !found {
				s.Search.Hosts = append(s.Search.Hosts, h)
			}
		}
	}
	s.Resolve.Strategy = strings.ToLower(strings.TrimSpace(s.Resolve.Strategy))
	if s.Resolve.Strategy == "" {
		s.Resolve.Strategy = ResolvePage
	}
	if s.Resolve.Referer == "" {
		if strings.HasPrefix(strings.ToLower(s.Search.Base), "http://") {
			s.Resolve.Referer = "http://{host}/"
		} else {
			s.Resolve.Referer = "https://{host}/"
		}
	}
}

// Validate 校验站点包；错误信息面向站点包作者。
func (s Site) Validate() error {
	if !idRe.MatchString(s.ID) {
		return fmt.Errorf("id %q 不合法：只允许小写字母、数字、-、_，且不超过 64 字符", s.ID)
	}
	if !groupRe.MatchString(s.Group) {
		return fmt.Errorf("group %q 不合法：只允许小写字母、数字、-、_", s.Group)
	}
	switch s.Search.Strategy {
	case SearchNone, SearchHTML, SearchMaccms:
	default:
		return fmt.Errorf("search.strategy %q 不支持（none | html | maccms）", s.Search.Strategy)
	}
	switch s.Resolve.Strategy {
	case ResolvePage, ResolveMaccms:
	case ResolveDirect:
		return fmt.Errorf("resolve.strategy 不能是 direct：直链是内置解析器，不需要站点包")
	default:
		return fmt.Errorf("resolve.strategy %q 不支持（page | maccms）", s.Resolve.Strategy)
	}
	if s.Resolve.Strategy == ResolveMaccms && s.Resolve.Extract != nil {
		return fmt.Errorf("maccms 解析策略不支持 resolve.extract")
	}
	if s.Resolve.Extract != nil {
		if len(*s.Resolve.Extract) == 0 {
			return fmt.Errorf("resolve.extract 不能为空列表")
		}
		if len(*s.Resolve.Extract) > MaxExtractSteps {
			return fmt.Errorf("resolve.extract 最多 %d 步", MaxExtractSteps)
		}
		for i, step := range *s.Resolve.Extract {
			if err := step.validateFields(nil); err != nil {
				return fmt.Errorf("resolve.extract[%d]: %w", i, err)
			}
		}
	}
	if s.Resolve.AssetIDPatterns != nil {
		if _, err := compilePatterns(*s.Resolve.AssetIDPatterns, "resolve.asset_id_patterns", true); err != nil {
			return err
		}
	}
	if err := s.Resolve.Streams.Validate("resolve.streams"); err != nil {
		return err
	}
	for _, field := range []struct {
		name    string
		pattern string
	}{
		{"link", s.Search.Card.Link},
		{"title", s.Search.Card.Title},
		{"cover", s.Search.Card.Cover},
		{"preview", s.Search.Card.Preview},
		{"duration", s.Search.Card.Duration},
	} {
		if field.pattern == "" {
			continue
		}
		if _, err := regexp.Compile(field.pattern); err != nil {
			return fmt.Errorf("search.card.%s: 正则语法错误: %w", field.name, err)
		}
	}
	if len(s.Search.Filters) > 0 {
		keys := make([]string, 0, len(s.Search.Filters))
		for k := range s.Search.Filters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			match := strings.TrimSpace(s.Search.Filters[k].Match)
			if match == "" {
				continue
			}
			if _, err := regexp.Compile(match); err != nil {
				return fmt.Errorf("search.filters.%s.match: 正则语法错误: %w", k, err)
			}
			if _, err := regexp.Compile("(?i:" + match + ")"); err != nil {
				return fmt.Errorf("search.filters.%s.match: 正则语法错误: %w", k, err)
			}
		}
	}
	if s.Search.Strategy != SearchNone {
		if len(s.Search.Hosts) == 0 {
			return fmt.Errorf("search 需要 hosts 或 base")
		}
		if s.Search.Strategy == SearchHTML {
			if s.Search.Path == "" && s.Search.QueryParam == "" {
				return fmt.Errorf("html 搜索需要 path 或 query_param")
			}
			if s.Search.Card.Split == "" || s.Search.Card.Link == "" {
				return fmt.Errorf("html 搜索需要 card.split 与 card.link")
			}
		}
		if s.Search.Strategy == SearchMaccms && s.Search.Base == "" {
			return fmt.Errorf("maccms 搜索需要 base")
		}
	}
	if s.Resolve.Strategy == ResolveMaccms && s.Search.Base == "" && len(s.Search.Hosts) == 0 {
		return fmt.Errorf("maccms 解析需要 base 或 hosts")
	}
	return nil
}

// Site 按 id 取站点。
func (c *Catalog) Site(id string) (Site, bool) {
	i, ok := c.byID[id]
	if !ok {
		return Site{}, false
	}
	return c.Sites[i], true
}

// All 返回全部站点。
func (c *Catalog) All() []Site {
	return append([]Site(nil), c.Sites...)
}

// SiteForHost 按 host 找站点（支持子域）。
func (c *Catalog) SiteForHost(host string) (Site, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return Site{}, false
	}
	for _, s := range c.Sites {
		for _, h := range s.Search.Hosts {
			h = strings.ToLower(h)
			if host == h || strings.HasSuffix(host, "."+h) {
				return s, true
			}
		}
	}
	return Site{}, false
}

// SiteForURL 按链接找站点。
func (c *Catalog) SiteForURL(raw string) (Site, bool) {
	return c.SiteForHost(hostOf(raw))
}

// DefaultHost 返回站点的首选 host。
func (c *Catalog) DefaultHost(s Site) string {
	if len(s.Search.Hosts) > 0 {
		return s.Search.Hosts[0]
	}
	return hostOf(s.Search.Base)
}

// Render 填充 {host} {prefix} {query} {slug} {stream_id} 这类占位符；未知占位符原样保留。
func (c *Catalog) Render(tpl string, kv map[string]string) string {
	if tpl == "" {
		return ""
	}
	return placeholderRe.ReplaceAllStringFunc(tpl, func(m string) string {
		key := m[1 : len(m)-1]
		if v, ok := kv[key]; ok {
			return v
		}
		return m
	})
}

var placeholderRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func (c *Catalog) finish() {
	c.prefixToLang = map[string]string{}
	for lang, p := range c.Languages.Prefixes {
		c.prefixToLang[p] = lang
	}
}

// LangPrefix 返回语言对应的 URL 前缀；未知但形如语言标签的原样返回。
func (c *Catalog) LangPrefix(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return ""
	}
	if p, ok := c.Languages.Prefixes[lang]; ok {
		return p
	}
	if langTagRe.MatchString(lang) {
		return lang
	}
	return ""
}

var langTagRe = regexp.MustCompile(`^[a-z]{2}(?:-[A-Za-z]{2,4})?$`)

// LangAt 在路径段里找语言段（只在 slug 之前找最右一个）。
func (c *Catalog) LangAt(parts []string) (int, bool) {
	for i := len(parts) - 2; i >= 0; i-- {
		if _, ok := c.prefixToLang[parts[i]]; ok {
			return i, true
		}
	}
	return -1, false
}

// PrefixLang 把前缀翻译成语言标签。
func (c *Catalog) PrefixLang(prefix string) (string, bool) {
	l, ok := c.prefixToLang[prefix]
	return l, ok
}

// DefaultLanguages 是语言优先顺序。
func (c *Catalog) DefaultLanguages() []string {
	if len(c.Languages.DefaultOrder) > 0 {
		return append([]string(nil), c.Languages.DefaultOrder...)
	}
	return []string{"zh-Hans", "zh-Hant", "ja", "en"}
}

// LanguageChoices 给设置页：默认顺序在前，其余按键名排序。
func (c *Catalog) LanguageChoices() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(c.Languages.Prefixes))
	for _, l := range c.DefaultLanguages() {
		if _, ok := c.Languages.Prefixes[l]; ok && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	var rest []string
	for l := range c.Languages.Prefixes {
		if !seen[l] {
			rest = append(rest, l)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// LangName 返回语言的展示名。
func (c *Catalog) LangName(lang string) string {
	if n, ok := c.Languages.Names[lang]; ok {
		return n
	}
	return lang
}

// LangLabels 返回某语言的详情页标签表。
func (c *Catalog) LangLabels(lang string) map[string]string {
	if m, ok := c.Languages.Labels[lang]; ok {
		return m
	}
	return nil
}

// LangLabelOrder 是解析详情页时尝试语言的顺序。
func (c *Catalog) LangLabelOrder() []string {
	seen := make(map[string]bool, len(c.Languages.Labels))
	out := make([]string, 0, len(c.Languages.Labels))
	for _, l := range c.DefaultLanguages() {
		if _, ok := c.Languages.Labels[l]; ok && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	var rest []string
	for l := range c.Languages.Labels {
		if !seen[l] {
			rest = append(rest, l)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func hostOf(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	} else if strings.HasPrefix(s, "//") {
		s = s[2:]
	} else {
		return ""
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.Index(s, ":"); i >= 0 {
		s = s[:i]
	}
	return s
}

func dedupeHosts(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, h := range in {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// ErrNoSites 在没有任何站点时给 API 一个稳定错误。
var ErrNoSites = fmt.Errorf("还没有配置站点")

// HostOfURL 暴露给策略层用。
func HostOfURL(raw string) string { return hostOf(raw) }
