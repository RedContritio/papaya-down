package profile

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// 提取器类型、执行条件与多流选择策略常量。
const (
	ExtractPacker   = "packer"
	ExtractHTML     = "html"
	ExtractScripts  = "scripts"
	ExtractTemplate = "template"

	WhenAlways = "always"
	WhenEmpty  = "empty"

	SelectFirst = "first"
	SelectAll   = "all"

	MaxExtractSteps        = 8
	MaxRulePatterns        = 16
	MaxPatternLen          = 512
	DefaultScriptLimit     = 4
	MaxScriptLimit         = 16
	DefaultMaxCandidates   = 32
	MaxCandidatesHardLimit = 64
)

// ExtractStep 描述 page 策略中的单个内容/候选流提取步骤。
type ExtractStep struct {
	Type   string `yaml:"type" json:"type"`
	Marker string `yaml:"marker,omitempty" json:"marker,omitempty"`
	Limit  *int   `yaml:"limit,omitempty" json:"limit,omitempty"`
	URL    string `yaml:"url,omitempty" json:"url,omitempty"`
	When   string `yaml:"when,omitempty" json:"when,omitempty"`
}

// EffectiveWhen 返回步骤实际生效的执行条件。
func (e ExtractStep) EffectiveWhen() string {
	if e.When != "" {
		return e.When
	}
	switch e.Type {
	case ExtractPacker, ExtractHTML:
		return WhenAlways
	default:
		return WhenEmpty
	}
}

// EffectiveLimit 返回 scripts 步骤的抓取上限。
func (e ExtractStep) EffectiveLimit() int {
	if e.Limit != nil && *e.Limit > 0 {
		return *e.Limit
	}
	return DefaultScriptLimit
}

// UnmarshalYAML 对 extract 步骤做严格父映射节点校验：拒绝 null、浮点截断、未知字段与跨类型字段。
func (e *ExtractStep) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" || node.Kind != yaml.MappingNode {
		return fmt.Errorf("extract 步骤必须是非空对象")
	}
	var step ExtractStep
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode, vNode := node.Content[i], node.Content[i+1]
		key := strings.TrimSpace(kNode.Value)
		if seen[key] {
			return fmt.Errorf("extract 步骤存在重复字段 %q", key)
		}
		seen[key] = true
		if isNullNode(vNode) {
			return fmt.Errorf("extract.%s 不能为 null", key)
		}
		switch key {
		case "type":
			s, err := decodeStrictString(vNode, "extract.type", false)
			if err != nil {
				return err
			}
			step.Type = strings.ToLower(strings.TrimSpace(s))
		case "marker":
			s, err := decodeStrictString(vNode, "extract.marker", true)
			if err != nil {
				return err
			}
			step.Marker = s
		case "limit":
			n, err := decodeStrictInt(vNode, "extract.limit", 1, MaxScriptLimit)
			if err != nil {
				return err
			}
			step.Limit = &n
		case "url":
			s, err := decodeStrictString(vNode, "extract.url", false)
			if err != nil {
				return err
			}
			step.URL = strings.TrimSpace(s)
		case "when":
			s, err := decodeStrictString(vNode, "extract.when", false)
			if err != nil {
				return err
			}
			step.When = strings.ToLower(strings.TrimSpace(s))
		default:
			return fmt.Errorf("extract 步骤不支持字段 %q", key)
		}
	}
	if err := step.validateFields(seen); err != nil {
		return err
	}
	*e = step
	return nil
}

func (e ExtractStep) validateFields(seen map[string]bool) error {
	allowed := map[string]bool{"type": true, "when": true}
	switch e.Type {
	case ExtractPacker:
		allowed["marker"] = true
	case ExtractHTML:
	case ExtractScripts:
		allowed["limit"] = true
	case ExtractTemplate:
		allowed["url"] = true
		if strings.TrimSpace(e.URL) == "" {
			return fmt.Errorf("extract(template) 必须提供非空 url")
		}
	default:
		return fmt.Errorf("extract.type %q 不支持（packer | html | scripts | template）", e.Type)
	}
	for k := range seen {
		if !allowed[k] {
			return fmt.Errorf("extract(%s) 不支持字段 %q", e.Type, k)
		}
	}
	if e.When != "" && e.When != WhenAlways && e.When != WhenEmpty {
		return fmt.Errorf("extract.when %q 不支持（always | empty）", e.When)
	}
	if e.Limit != nil && (*e.Limit < 1 || *e.Limit > MaxScriptLimit) {
		return fmt.Errorf("extract.limit 超出范围（1..%d）", MaxScriptLimit)
	}
	return nil
}

// StreamPolicy 描述流提取正则、白/黑名单、排序权重、去重键参数与多流决策。
// 指针字段严格区分“未声明（nil，继承全局）”与“显式清空（&[]string{}，覆盖全局）”。
type StreamPolicy struct {
	Match             *[]string `yaml:"match,omitempty" json:"match,omitempty"`
	Include           *[]string `yaml:"include,omitempty" json:"include,omitempty"`
	Exclude           *[]string `yaml:"exclude,omitempty" json:"exclude,omitempty"`
	Prefer            *[]string `yaml:"prefer,omitempty" json:"prefer,omitempty"`
	IgnoreQueryParams *[]string `yaml:"ignore_query_params,omitempty" json:"ignore_query_params,omitempty"`
	Select            *string   `yaml:"select,omitempty" json:"select,omitempty"`
	MaxCandidates     *int      `yaml:"max_candidates,omitempty" json:"max_candidates,omitempty"`
}

// DefaultStreamPolicy 返回内置默认流策略（作为 config.yaml 默认值及最终兜底）。
func DefaultStreamPolicy() StreamPolicy {
	empty := func() *[]string { s := []string{}; return &s }
	prefer := []string{`(?i)master\.m3u8`, `(?i)playlist\.m3u8`}
	sel := SelectFirst
	maxCand := DefaultMaxCandidates
	return StreamPolicy{
		Match:             empty(),
		Include:           empty(),
		Exclude:           empty(),
		Prefer:            &prefer,
		IgnoreQueryParams: empty(),
		Select:            &sel,
		MaxCandidates:     &maxCand,
	}
}

// Clone 深拷贝 StreamPolicy。
func (p StreamPolicy) Clone() StreamPolicy {
	cloneSlice := func(in *[]string) *[]string {
		if in == nil {
			return nil
		}
		cp := append([]string{}, (*in)...)
		return &cp
	}
	out := StreamPolicy{
		Match:             cloneSlice(p.Match),
		Include:           cloneSlice(p.Include),
		Exclude:           cloneSlice(p.Exclude),
		Prefer:            cloneSlice(p.Prefer),
		IgnoreQueryParams: cloneSlice(p.IgnoreQueryParams),
	}
	if p.Select != nil {
		s := *p.Select
		out.Select = &s
	}
	if p.MaxCandidates != nil {
		n := *p.MaxCandidates
		out.MaxCandidates = &n
	}
	return out
}

// UnmarshalYAML 对 streams 映射做严格父映射校验。
func (p *StreamPolicy) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" || node.Kind != yaml.MappingNode {
		return fmt.Errorf("streams 必须是非空对象")
	}
	var out StreamPolicy
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode, vNode := node.Content[i], node.Content[i+1]
		key := strings.TrimSpace(kNode.Value)
		if seen[key] {
			return fmt.Errorf("streams 存在重复字段 %q", key)
		}
		seen[key] = true
		if isNullNode(vNode) {
			return fmt.Errorf("streams.%s 不能为 null", key)
		}
		switch key {
		case "match":
			list, err := decodeStrictStringSlice(vNode, "streams.match", MaxRulePatterns, MaxPatternLen)
			if err != nil {
				return err
			}
			out.Match = &list
		case "include":
			list, err := decodeStrictStringSlice(vNode, "streams.include", MaxRulePatterns, MaxPatternLen)
			if err != nil {
				return err
			}
			out.Include = &list
		case "exclude":
			list, err := decodeStrictStringSlice(vNode, "streams.exclude", MaxRulePatterns, MaxPatternLen)
			if err != nil {
				return err
			}
			out.Exclude = &list
		case "prefer":
			list, err := decodeStrictStringSlice(vNode, "streams.prefer", MaxRulePatterns, MaxPatternLen)
			if err != nil {
				return err
			}
			out.Prefer = &list
		case "ignore_query_params":
			list, err := decodeStrictStringSlice(vNode, "streams.ignore_query_params", MaxRulePatterns, 128)
			if err != nil {
				return err
			}
			out.IgnoreQueryParams = &list
		case "select":
			s, err := decodeStrictString(vNode, "streams.select", false)
			if err != nil {
				return err
			}
			s = strings.ToLower(strings.TrimSpace(s))
			if s != SelectFirst && s != SelectAll {
				return fmt.Errorf("streams.select %q 不支持（first | all）", s)
			}
			out.Select = &s
		case "max_candidates":
			n, err := decodeStrictInt(vNode, "streams.max_candidates", 1, MaxCandidatesHardLimit)
			if err != nil {
				return err
			}
			out.MaxCandidates = &n
		default:
			return fmt.Errorf("streams 不支持字段 %q", key)
		}
	}
	*p = out
	return nil
}

// Validate 校验已声明的字段范围与 RE2 正则合法性。
func (p StreamPolicy) Validate(prefix string) error {
	if prefix == "" {
		prefix = "streams"
	}
	if p.Match != nil {
		if _, err := compilePatterns(*p.Match, prefix+".match", false); err != nil {
			return err
		}
	}
	if p.Include != nil {
		if _, err := compilePatterns(*p.Include, prefix+".include", false); err != nil {
			return err
		}
	}
	if p.Exclude != nil {
		if _, err := compilePatterns(*p.Exclude, prefix+".exclude", false); err != nil {
			return err
		}
	}
	if p.Prefer != nil {
		if _, err := compilePatterns(*p.Prefer, prefix+".prefer", false); err != nil {
			return err
		}
	}
	if p.IgnoreQueryParams != nil {
		if len(*p.IgnoreQueryParams) > MaxRulePatterns {
			return fmt.Errorf("%s.ignore_query_params 最多 %d 项", prefix, MaxRulePatterns)
		}
		for i, name := range *p.IgnoreQueryParams {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("%s.ignore_query_params[%d] 不能为空", prefix, i)
			}
		}
	}
	if p.Select != nil && *p.Select != SelectFirst && *p.Select != SelectAll {
		return fmt.Errorf("%s.select %q 不支持（first | all）", prefix, *p.Select)
	}
	if p.MaxCandidates != nil && (*p.MaxCandidates < 1 || *p.MaxCandidates > MaxCandidatesHardLimit) {
		return fmt.Errorf("%s.max_candidates 超出范围（1..%d）", prefix, MaxCandidatesHardLimit)
	}
	return nil
}

// EffectiveStreamPolicy 是合并站点包与全局默认并预编译全部 RE2 正则后的运行时策略。
type EffectiveStreamPolicy struct {
	Match             []string
	Include           []string
	Exclude           []string
	Prefer            []string
	IgnoreQueryParams []string
	Select            string
	MaxCandidates     int

	MatchRE   []*regexp.Regexp
	IncludeRE []*regexp.Regexp
	ExcludeRE []*regexp.Regexp
	PreferRE  []*regexp.Regexp
}

// MergeStreamPolicy 按“站点包显式声明 > 全局配置 > 内置默认”合并并统一编译校验。
func MergeStreamPolicy(global, site StreamPolicy) (EffectiveStreamPolicy, error) {
	def := DefaultStreamPolicy()
	pickSlice := func(s, g, d *[]string) []string {
		if s != nil {
			return append([]string{}, (*s)...)
		}
		if g != nil {
			return append([]string{}, (*g)...)
		}
		if d != nil {
			return append([]string{}, (*d)...)
		}
		return nil
	}
	pickString := func(s, g, d *string) string {
		if s != nil {
			return *s
		}
		if g != nil {
			return *g
		}
		if d != nil {
			return *d
		}
		return ""
	}
	pickInt := func(s, g, d *int) int {
		if s != nil {
			return *s
		}
		if g != nil {
			return *g
		}
		if d != nil {
			return *d
		}
		return 0
	}

	eff := EffectiveStreamPolicy{
		Match:             pickSlice(site.Match, global.Match, def.Match),
		Include:           pickSlice(site.Include, global.Include, def.Include),
		Exclude:           pickSlice(site.Exclude, global.Exclude, def.Exclude),
		Prefer:            pickSlice(site.Prefer, global.Prefer, def.Prefer),
		IgnoreQueryParams: pickSlice(site.IgnoreQueryParams, global.IgnoreQueryParams, def.IgnoreQueryParams),
		Select:            strings.ToLower(strings.TrimSpace(pickString(site.Select, global.Select, def.Select))),
		MaxCandidates:     pickInt(site.MaxCandidates, global.MaxCandidates, def.MaxCandidates),
	}
	if eff.Select != SelectFirst && eff.Select != SelectAll {
		return EffectiveStreamPolicy{}, fmt.Errorf("streams.select %q 不支持（first | all）", eff.Select)
	}
	if eff.MaxCandidates < 1 || eff.MaxCandidates > MaxCandidatesHardLimit {
		return EffectiveStreamPolicy{}, fmt.Errorf("streams.max_candidates 超出范围（1..%d）", MaxCandidatesHardLimit)
	}
	var err error
	if eff.MatchRE, err = compilePatterns(eff.Match, "streams.match", false); err != nil {
		return EffectiveStreamPolicy{}, err
	}
	if eff.IncludeRE, err = compilePatterns(eff.Include, "streams.include", false); err != nil {
		return EffectiveStreamPolicy{}, err
	}
	if eff.ExcludeRE, err = compilePatterns(eff.Exclude, "streams.exclude", false); err != nil {
		return EffectiveStreamPolicy{}, err
	}
	if eff.PreferRE, err = compilePatterns(eff.Prefer, "streams.prefer", false); err != nil {
		return EffectiveStreamPolicy{}, err
	}
	return eff, nil
}

// UnmarshalYAML 对 resolve 映射做严格父映射校验（拒绝旧字段、null、空 extract: []）。
func (r *ResolveSpec) UnmarshalYAML(node *yaml.Node) error {
	if node == nil || node.Tag == "!!null" || node.Kind != yaml.MappingNode {
		return fmt.Errorf("resolve 必须是非空对象")
	}
	var out ResolveSpec
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode, vNode := node.Content[i], node.Content[i+1]
		key := strings.TrimSpace(kNode.Value)
		if seen[key] {
			return fmt.Errorf("resolve 存在重复字段 %q", key)
		}
		seen[key] = true
		if isNullNode(vNode) {
			return fmt.Errorf("resolve.%s 不能为 null", key)
		}
		switch key {
		case "strategy":
			s, err := decodeStrictString(vNode, "resolve.strategy", false)
			if err != nil {
				return err
			}
			out.Strategy = strings.ToLower(strings.TrimSpace(s))
		case "page_marker":
			s, err := decodeStrictString(vNode, "resolve.page_marker", true)
			if err != nil {
				return err
			}
			out.PageMarker = s
		case "referer":
			s, err := decodeStrictString(vNode, "resolve.referer", true)
			if err != nil {
				return err
			}
			out.Referer = strings.TrimSpace(s)
		case "asset_id_patterns":
			list, err := decodeStrictStringSlice(vNode, "resolve.asset_id_patterns", MaxRulePatterns, MaxPatternLen)
			if err != nil {
				return err
			}
			out.AssetIDPatterns = &list
		case "extract":
			if vNode.Kind != yaml.SequenceNode {
				return fmt.Errorf("resolve.extract 必须是列表")
			}
			if len(vNode.Content) == 0 {
				return fmt.Errorf("resolve.extract 不能为空列表（省略以使用默认值）")
			}
			if len(vNode.Content) > MaxExtractSteps {
				return fmt.Errorf("resolve.extract 最多 %d 步", MaxExtractSteps)
			}
			steps := make([]ExtractStep, len(vNode.Content))
			for idx, item := range vNode.Content {
				if err := steps[idx].UnmarshalYAML(item); err != nil {
					return fmt.Errorf("resolve.extract[%d]: %w", idx, err)
				}
			}
			out.Extract = &steps
		case "streams":
			if err := out.Streams.UnmarshalYAML(vNode); err != nil {
				return fmt.Errorf("resolve.%w", err)
			}
		case "assets":
			if vNode.Kind != yaml.MappingNode {
				return fmt.Errorf("resolve.assets 必须是对象")
			}
			if err := decodeStrictMapping(vNode, &out.Assets, "resolve.assets", map[string]bool{
				"cover": true, "thumb": true, "preview": true,
				"card_thumb_pattern": true, "card_preview_pattern": true,
			}); err != nil {
				return err
			}
		case "labels":
			if vNode.Kind != yaml.MappingNode {
				return fmt.Errorf("resolve.labels 必须是对象")
			}
			var labels map[string]map[string]string
			if err := vNode.Decode(&labels); err != nil {
				return fmt.Errorf("resolve.labels 解析失败: %w", err)
			}
			out.Labels = labels
		default:
			return fmt.Errorf("resolve 不支持字段 %q", key)
		}
	}
	*r = out
	return nil
}

// EffectiveExtract 返回 page 策略实际执行的 extract 步骤列表。
func (r ResolveSpec) EffectiveExtract() []ExtractStep {
	if r.Extract != nil && len(*r.Extract) > 0 {
		return append([]ExtractStep{}, (*r.Extract)...)
	}
	lim := DefaultScriptLimit
	return []ExtractStep{
		{Type: ExtractHTML, When: WhenAlways},
		{Type: ExtractScripts, Limit: &lim, When: WhenEmpty},
	}
}

// EffectiveAssetIDPatterns 返回解析器的资源 ID 提取正则列表。
func (r ResolveSpec) EffectiveAssetIDPatterns() []string {
	if r.AssetIDPatterns == nil {
		return nil
	}
	return append([]string{}, (*r.AssetIDPatterns)...)
}

func compilePatterns(list []string, field string, requireGroup bool) ([]*regexp.Regexp, error) {
	if len(list) > MaxRulePatterns {
		return nil, fmt.Errorf("%s 最多 %d 条规则", field, MaxRulePatterns)
	}
	out := make([]*regexp.Regexp, 0, len(list))
	for i, pat := range list {
		if strings.TrimSpace(pat) == "" {
			return nil, fmt.Errorf("%s[%d] 不能为空", field, i)
		}
		if len(pat) > MaxPatternLen {
			return nil, fmt.Errorf("%s[%d] 超过最大长度 %d 字节", field, i, MaxPatternLen)
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("%s[%d] 正则语法错误: %w", field, i, err)
		}
		if requireGroup && re.NumSubexp() < 1 {
			return nil, fmt.Errorf("%s[%d] 必须包含至少 1 个捕获组", field, i)
		}
		out = append(out, re)
	}
	return out, nil
}

func isNullNode(n *yaml.Node) bool {
	if n == nil {
		return true
	}
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		return isNullNode(n.Alias)
	}
	return n.Tag == "!!null" || (n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null")
}

func decodeStrictString(n *yaml.Node, field string, allowEmpty bool) (string, error) {
	if isNullNode(n) || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		return "", fmt.Errorf("%s 必须是字符串", field)
	}
	if !allowEmpty && strings.TrimSpace(n.Value) == "" {
		return "", fmt.Errorf("%s 不能为空", field)
	}
	return n.Value, nil
}

func decodeStrictInt(n *yaml.Node, field string, minVal, maxVal int) (int, error) {
	if isNullNode(n) || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" {
		return 0, fmt.Errorf("%s 必须是整数", field)
	}
	v, err := strconv.ParseInt(strings.TrimSpace(n.Value), 0, 64)
	if err != nil {
		return 0, fmt.Errorf("%s 整数解析失败: %w", field, err)
	}
	if v < int64(minVal) || v > int64(maxVal) {
		return 0, fmt.Errorf("%s 须在 %d..%d 之间", field, minVal, maxVal)
	}
	return int(v), nil
}

func decodeStrictStringSlice(n *yaml.Node, field string, maxLen, maxItemBytes int) ([]string, error) {
	if isNullNode(n) || n.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s 必须是字符串列表", field)
	}
	if len(n.Content) > maxLen {
		return nil, fmt.Errorf("%s 最多 %d 项", field, maxLen)
	}
	out := make([]string, 0, len(n.Content))
	for i, elem := range n.Content {
		s, err := decodeStrictString(elem, fmt.Sprintf("%s[%d]", field, i), false)
		if err != nil {
			return nil, err
		}
		if maxItemBytes > 0 && len(s) > maxItemBytes {
			return nil, fmt.Errorf("%s[%d] 超过最大长度 %d 字节", field, i, maxItemBytes)
		}
		out = append(out, s)
	}
	return out, nil
}

func decodeStrictMapping(n *yaml.Node, dst any, field string, allowed map[string]bool) error {
	seen := make(map[string]bool, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := strings.TrimSpace(n.Content[i].Value)
		if seen[key] {
			return fmt.Errorf("%s 存在重复字段 %q", field, key)
		}
		seen[key] = true
		if !allowed[key] {
			return fmt.Errorf("%s 不支持字段 %q", field, key)
		}
		if isNullNode(n.Content[i+1]) {
			return fmt.Errorf("%s.%s 不能为 null", field, key)
		}
	}
	return n.Decode(dst)
}
