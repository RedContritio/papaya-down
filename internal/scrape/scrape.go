// Package scrape 是站点无关的页面解析工具：packer 解码、stream id、m3u8 查找、标题提取。
package scrape

import (
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

var castAliasRe = regexp.MustCompile(`^(.+?)\s*[（(]([^()（）]+)[)）]\s*$`)

var detailMarkerRe = regexp.MustCompile(`(?i)(?:标[籤签]|標[籤簽]|系列|レーベル|シリーズ|Labels?|Series|Tags?)\s*[:：]|https?://|<|\{`)

var (
	packerRe      = regexp.MustCompile(`(?s)return p\}\('((?:[^'\\]|\\.)*)',(\d+),(\d+),'([^']*)'\.split\('\|'\)`)
	tokenRe       = regexp.MustCompile(`[0-9a-z]+`)
	uuidRe        = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	titleRe       = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	ogTitle       = regexp.MustCompile(`(?is)property=["']og:title["'][^>]*content=["']([^"']+)`)
	ogImage       = regexp.MustCompile(`(?is)property=["']og:image["'][^>]*content=["']([^"']+)`)
	scriptStyleRe = regexp.MustCompile(`(?is)<(?:script|style)[^>]*>.*?</(?:script|style)>`)
	blockEndRe    = regexp.MustCompile(`(?i)</(?:div|li|tr|p|dd|dl|section|article|table)>|<br\s*/?>`)
	tagRe         = regexp.MustCompile(`(?s)<[^>]+>`)
	spaceRe       = regexp.MustCompile(`\s+`)
	horizSpaceRe  = regexp.MustCompile(`[ \t\r]+`)
)

// 默认的 m3u8 识别模式（支持绝对地址、裸绝对地址、协议相对、根相对路径及 JS 属性赋值）。
var defaultM3U8Patterns = []string{
	`["'](https?://[^"'\s]+?\.m3u8[^"'\s]*)["']`,
	`["'](//[^"'\s]+?\.m3u8[^"'\s]*)["']`,
	`["'](/[^"'\s]+?\.m3u8[^"'\s]*)["']`,
	`(?:source|src|file|url|hls|playlist)\s*[:=]\s*["']([^"']+\.m3u8[^"']*)["']`,
	`(https?://[^\s"'\\<>]+?\.m3u8[^\s"'\\<>]*)`,
}

var (
	defaultM3U8REs = mustCompileAll(defaultM3U8Patterns)
	scriptTagRe    = regexp.MustCompile(`(?i)(?:src|href)=["']([^"']+\.(?:js|json)(?:\?[^"']*)?)["']`)
)

func mustCompileAll(patterns []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		out[i] = regexp.MustCompile(p)
	}
	return out
}

// DefaultM3U8Regexps 返回内置默认 m3u8 识别正则副本。
func DefaultM3U8Regexps() []*regexp.Regexp {
	return append([]*regexp.Regexp(nil), defaultM3U8REs...)
}

// Packer 是解出来的一段脚本。
type Packer struct {
	Payload string
	Words   []string
	Base    int
}

// FindPackers 找出页面里所有 packer 块。
func FindPackers(page string) []Packer {
	matches := packerRe.FindAllStringSubmatch(page, -1)
	out := make([]Packer, 0, len(matches))
	for _, m := range matches {
		base, err := strconv.Atoi(m[2])
		if err != nil || base < 2 || base > 36 {
			continue
		}
		out = append(out, Packer{
			Payload: m[1],
			Base:    base,
			Words:   strings.Split(m[4], "|"),
		})
	}
	return out
}

const (
	MaxPackerBlocks      = 16
	MaxPackerOutputBytes = 2 << 20 // 2 MiB 累计解码上限
)

// DecodePackerAll 按扫描上限与累计字节上限解码页面中全部匹配的 packer 块。
// 返回解码文本列表与是否命中过匹配块。
func DecodePackerAll(page, marker string, maxBlocks, maxTotalBytes int) ([]string, bool) {
	if maxBlocks <= 0 || maxBlocks > MaxPackerBlocks {
		maxBlocks = MaxPackerBlocks
	}
	if maxTotalBytes <= 0 || maxTotalBytes > MaxPackerOutputBytes {
		maxTotalBytes = MaxPackerOutputBytes
	}
	indices := packerRe.FindAllStringSubmatchIndex(page, maxBlocks*2)
	if len(indices) == 0 {
		return nil, false
	}
	var out []string
	matched := false
	remaining := maxTotalBytes
	for i := len(indices) - 1; i >= 0 && len(out) < maxBlocks && remaining > 0; i-- {
		idx := indices[i]
		if len(idx) < 10 {
			continue
		}
		payload := page[idx[2]:idx[3]]
		base, err := strconv.Atoi(page[idx[4]:idx[5]])
		if err != nil || base < 2 || base > 36 {
			continue
		}
		wordsRaw := page[idx[8]:idx[9]]
		if marker != "" {
			if !strings.Contains(wordsRaw, marker) {
				continue
			}
		} else if !strings.Contains(payload, "://") && !strings.Contains(wordsRaw, "://") {
			continue
		}
		matched = true
		p := Packer{Payload: payload, Base: base, Words: strings.Split(wordsRaw, "|")}
		dec := decodeBounded(p, remaining)
		remaining -= len(dec)
		if dec != "" {
			out = append(out, dec)
		}
	}
	return out, matched
}

// DecodePacker 选择并解出最后一个匹配的 packer 块。
func DecodePacker(page, marker string) string {
	blocks, _ := DecodePackerAll(page, marker, 1, MaxPackerOutputBytes)
	if len(blocks) == 0 {
		return ""
	}
	return blocks[0]
}

func decodeBounded(p Packer, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	if n := min(len(p.Payload), maxBytes); n > 0 {
		b.Grow(n)
	}
	payload := p.Payload
	pos := 0
	for _, loc := range tokenRe.FindAllStringIndex(payload, -1) {
		if loc[0] > pos {
			if !writeUnescapedBounded(&b, payload[pos:loc[0]], maxBytes) {
				return b.String()
			}
		}
		tok := payload[loc[0]:loc[1]]
		rep := tok
		if idx, err := strconv.ParseInt(tok, p.Base, 64); err == nil && idx >= 0 && int(idx) < len(p.Words) && p.Words[idx] != "" {
			rep = p.Words[idx]
		}
		if !writeUnescapedBounded(&b, rep, maxBytes) {
			return b.String()
		}
		pos = loc[1]
	}
	if pos < len(payload) {
		writeUnescapedBounded(&b, payload[pos:], maxBytes)
	}
	return b.String()
}

func writeUnescapedBounded(b *strings.Builder, s string, maxBytes int) bool {
	s = strings.ReplaceAll(s, `\'`, `'`)
	left := maxBytes - b.Len()
	if left <= 0 {
		return false
	}
	if len(s) > left {
		b.WriteString(s[:left])
		return false
	}
	b.WriteString(s)
	return true
}

// ExtractedStream 是从单段文本中提取到的原始候选流。
type ExtractedStream struct {
	URL    string
	Label  string
	Source string
}

// ExtractStreams 从文本提取候选流，严格遵守共享匹配预算与捕获组契约：
// 1. 若正则声明命名组 (?P<url>...)，仅使用该组（未参与匹配则丢弃该命中）；
// 2. 否则若有至少 1 个捕获组则取第 1 组；否则取整串；
// 3. 可选读取命名组 (?P<label>...) 作为展示名。
func ExtractStreams(text, baseURL string, patterns []*regexp.Regexp, source string, remainingBudget *int) (out []ExtractedStream, hitLimit bool) {
	if text == "" {
		return nil, false
	}
	if len(patterns) == 0 {
		patterns = defaultM3U8REs
	}
	for _, re := range patterns {
		if re == nil {
			continue
		}
		limit := -1
		if remainingBudget != nil {
			if *remainingBudget <= 0 {
				return out, true
			}
			limit = *remainingBudget
		}
		matches := re.FindAllStringSubmatchIndex(text, limit)
		if remainingBudget != nil {
			*remainingBudget -= len(matches)
			if *remainingBudget <= 0 {
				hitLimit = true
			}
		}
		urlIdx := re.SubexpIndex("url")
		labelIdx := re.SubexpIndex("label")
		numSub := re.NumSubexp()
		for _, m := range matches {
			var rawURL string
			switch {
			case urlIdx >= 0:
				if 2*urlIdx+1 >= len(m) || m[2*urlIdx] < 0 {
					continue
				}
				rawURL = text[m[2*urlIdx]:m[2*urlIdx+1]]
			case numSub >= 1:
				if len(m) < 4 || m[2] < 0 {
					continue
				}
				rawURL = text[m[2]:m[3]]
			default:
				rawURL = text[m[0]:m[1]]
			}
			rawURL = strings.TrimSpace(rawURL)
			if rawURL == "" {
				continue
			}
			resolved := ResolveURL(baseURL, rawURL)
			if resolved == "" || (!strings.HasPrefix(resolved, "http://") && !strings.HasPrefix(resolved, "https://")) {
				continue
			}
			label := ""
			if labelIdx >= 0 && 2*labelIdx+1 < len(m) && m[2*labelIdx] >= 0 {
				label = strings.TrimSpace(text[m[2*labelIdx]:m[2*labelIdx+1]])
			}
			out = append(out, ExtractedStream{URL: resolved, Label: label, Source: source})
		}
		if hitLimit {
			break
		}
	}
	return out, hitLimit
}

// ExtractAssetID 按顺序从 texts 中用预编译正则提取资源 ID（有效 UUID 优先，其次首个非空命中）。
func ExtractAssetID(texts []string, patterns []*regexp.Regexp) string {
	fallback := ""
	for _, src := range texts {
		if src == "" {
			continue
		}
		for _, re := range patterns {
			if re == nil {
				continue
			}
			for _, m := range re.FindAllStringSubmatch(src, 32) {
				capVal := m[0]
				if len(m) > 1 {
					capVal = m[1]
				}
				capVal = normalizeCapturedID(capVal)
				if uuidRe.MatchString(capVal) {
					return capVal
				}
				if fallback == "" && len(capVal) >= 4 {
					fallback = capVal
				}
			}
		}
		if len(patterns) == 0 {
			if m := uuidRe.FindString(src); m != "" {
				return m
			}
		}
	}
	return fallback
}

func normalizeCapturedID(capVal string) string {
	capVal = strings.TrimSpace(capVal)
	if !strings.Contains(capVal, "|") {
		return capVal
	}
	parts := strings.Split(capVal, "|")
	nonEmpty := parts[:0]
	for _, x := range parts {
		if x != "" {
			nonEmpty = append(nonEmpty, x)
		}
	}
	for i, j := 0, len(nonEmpty)-1; i < j; i, j = i+1, j-1 {
		nonEmpty[i], nonEmpty[j] = nonEmpty[j], nonEmpty[i]
	}
	return strings.Join(nonEmpty, "-")
}

// ExtractStreamID 依次尝试站点提供的模式，再退回 UUID。
// 捕获组里出现 "|" 时按倒序拼回（词表被乱序存放的情况）。
func ExtractStreamID(page, decoded string, patterns []string) string {
	fallback := ""
	for _, src := range []string{decoded, page} {
		if src == "" {
			continue
		}
		for _, pat := range patterns {
			re, err := regexp.Compile(pat)
			if err != nil {
				continue
			}
			for _, m := range re.FindAllStringSubmatch(src, -1) {
				cap := m[0]
				if len(m) > 1 {
					cap = m[1]
				}
				if strings.Contains(cap, "|") {
					parts := strings.Split(cap, "|")
					nonEmpty := parts[:0]
					for _, x := range parts {
						if x != "" {
							nonEmpty = append(nonEmpty, x)
						}
					}
					for i, j := 0, len(nonEmpty)-1; i < j; i, j = i+1, j-1 {
						nonEmpty[i], nonEmpty[j] = nonEmpty[j], nonEmpty[i]
					}
					cap = strings.Join(nonEmpty, "-")
				}
				if uuidRe.MatchString(cap) {
					return cap
				}
				if fallback == "" && len(cap) >= 6 {
					fallback = cap
				}
			}
		}
		if m := uuidRe.FindString(src); m != "" {
			return m
		}
	}
	return fallback
}

// FindM3U8 在文本里找第一个 m3u8 地址；patterns 为空时用默认模式。
func FindM3U8(text string, patterns []string, base string) string {
	if len(patterns) == 0 {
		patterns = defaultM3U8Patterns
	}
	for _, pat := range patterns {
		re, err := regexp.Compile(pat)
		if err != nil {
			continue
		}
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			raw := m[0]
			if len(m) > 1 {
				raw = m[1]
			}
			if u := ResolveURL(base, raw); u != "" {
				return u
			}
		}
	}
	return ""
}

// FindScripts 返回页面引用的 js/json 地址（最多 limit 个）。
func FindScripts(page, base string, limit int) []string {
	scanLimit := -1
	if limit > 0 {
		scanLimit = limit * 4
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range scriptTagRe.FindAllStringSubmatch(page, scanLimit) {
		u := ResolveURL(base, m[1])
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// ResolveURL 按 base 解析相对地址。
func ResolveURL(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "//") {
		if b, err := url.Parse(base); err == nil && b.Scheme != "" {
			return b.Scheme + ":" + ref
		}
		return "https:" + ref
	}
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

// PageTitle 取 og:title 或 <title>。
func PageTitle(page string) string {
	if m := ogTitle.FindStringSubmatch(page); m != nil {
		return CleanText(m[1])
	}
	if m := titleRe.FindStringSubmatch(page); m != nil {
		return CleanText(m[1])
	}
	return ""
}

// OGImage 取 og:image。
func OGImage(page string) string {
	if m := ogImage.FindStringSubmatch(page); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// CleanText 去标签、反转义、压空白。
func CleanText(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = spaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// SortedUnique 给 pattern 列表去重并保持顺序。
func SortedUnique(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// DetailInfo 是详情页信息块（按语言标签解析）。
type DetailInfo struct {
	ReleaseDate string
	Code        string
	Title       string
	Cast        string
	Genres      string
	Studio      string
	Director    string
}

// MergeLabels 将站点包自定义的 resolve.labels 覆写合并到通用语言标签表上。
func MergeLabels(base, override map[string]map[string]string) map[string]map[string]string {
	if len(override) == 0 {
		return base
	}
	out := make(map[string]map[string]string, len(base)+len(override))
	for lang, fields := range base {
		cp := make(map[string]string, len(fields))
		for k, v := range fields {
			cp[k] = v
		}
		out[lang] = cp
	}
	for lang, fields := range override {
		cp, ok := out[lang]
		if !ok {
			cp = make(map[string]string, len(fields))
			out[lang] = cp
		}
		for k, v := range fields {
			if strings.TrimSpace(v) != "" {
				cp[k] = strings.TrimSpace(v)
			}
		}
	}
	return out
}

// ParseDetailInfo 按语言顺序尝试解析详情页信息块（额外覆盖站点自定义语言），取命中字段最多的一份。
func ParseDetailInfo(page string, labels map[string]map[string]string, order []string) DetailInfo {
	seen := make(map[string]bool, len(labels))
	langs := make([]string, 0, len(labels))
	for _, lang := range order {
		if len(labels[lang]) > 0 && !seen[lang] {
			seen[lang] = true
			langs = append(langs, lang)
		}
	}
	var extra []string
	for lang, lm := range labels {
		if len(lm) > 0 && !seen[lang] {
			extra = append(extra, lang)
		}
	}
	sort.Strings(extra)
	langs = append(langs, extra...)

	best := DetailInfo{}
	bestScore := -1
	for _, lang := range langs {
		got, score := parseInfoLang(page, labels[lang])
		if score > bestScore {
			best, bestScore = got, score
		}
		if bestScore >= 6 {
			break
		}
	}
	return best
}

func parseInfoLang(page string, lm map[string]string) (DetailInfo, int) {
	startKey := lm["release_date"]
	start := -1
	for _, sep := range []string{":", "："} {
		if startKey != "" {
			if i := strings.Index(page, startKey+sep); i >= 0 {
				start = i
				break
			}
		}
	}
	if start < 0 {
		for _, k := range lm {
			for _, sep := range []string{":", "："} {
				if i := strings.Index(page, k+sep); i >= 0 && (start < 0 || i < start) {
					start = i
				}
			}
		}
	}
	if start < 0 {
		return DetailInfo{}, 0
	}
	end := start + 24000
	if end > len(page) {
		end = len(page)
	}
	seg := page[start:end]
	seg = scriptStyleRe.ReplaceAllString(seg, "")
	seg = spaceRe.ReplaceAllString(seg, " ")
	seg = blockEndRe.ReplaceAllString(seg, "\n")
	seg = tagRe.ReplaceAllString(seg, " ")
	seg = html.UnescapeString(seg)
	seg = strings.ReplaceAll(seg, "：", ":")
	seg = horizSpaceRe.ReplaceAllString(seg, " ")

	keys := make([]string, 0, len(lm))
	seen := map[string]bool{}
	for _, k := range lm {
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return DetailInfo{}, 0
	}
	re := regexp.MustCompile(`(` + joinQuoted(keys) + `):`)
	matches := re.FindAllStringSubmatchIndex(seg, -1)
	raw := map[string]string{}
	for i, m := range matches {
		label := seg[m[2]:m[3]]
		valEnd := len(seg)
		if i+1 < len(matches) {
			valEnd = matches[i+1][0]
		}
		val := seg[m[1]:valEnd]
		if nl := strings.IndexByte(val, '\n'); nl >= 0 {
			val = val[:nl]
		}
		if j := detailMarkerRe.FindStringIndex(val); j != nil {
			val = val[:j[0]]
		}
		val = strings.Trim(strings.TrimSpace(val), ",， ")
		val = spaceRe.ReplaceAllString(val, " ")
		if val != "" {
			raw[label] = val
		}
	}
	capRunes := func(s string, max int) string {
		s = strings.Trim(strings.TrimSpace(s), " ,，")
		if r := []rune(s); len(r) > max {
			return strings.TrimSpace(string(r[:max]))
		}
		return s
	}
	info := DetailInfo{
		ReleaseDate: raw[lm["release_date"]],
		Code:        raw[lm["code"]],
		Title:       raw[lm["title"]],
		Cast:        raw[lm["cast"]],
		Genres:      raw[lm["genres"]],
		Studio:      capRunes(raw[lm["studio"]], 80),
		Director:    capRunes(raw[lm["director"]], 80),
	}
	score := 0
	for _, v := range []string{info.ReleaseDate, info.Code, info.Title, info.Studio, info.Director} {
		if v != "" {
			score++
		}
	}
	if info.Cast != "" {
		score++
	}
	if info.Genres != "" {
		score++
	}
	return info, score
}

func joinQuoted(in []string) string {
	parts := make([]string, 0, len(in))
	for _, s := range in {
		parts = append(parts, regexp.QuoteMeta(s))
	}
	return strings.Join(parts, "|")
}

// SplitList 把逗号/顿号/竖线分隔的列表拆开。
func SplitList(s string) []string {
	parts := regexp.MustCompile(`[,、｜]`).Split(s, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// CleanCast 拆分并清洗人物名（若带括号别名则取括号内主名称并去重）。
func CleanCast(s string) []string {
	names := SplitList(s)
	clean := names[:0]
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if match := castAliasRe.FindStringSubmatch(name); match != nil {
			name = strings.TrimSpace(match[1])
			alias := strings.TrimSpace(match[2])
			if !strings.ContainsAny(alias, ":：") && strings.IndexFunc(alias, unicode.IsLetter) >= 0 {
				name = alias
			}
		}
		if !seen[name] {
			seen[name] = true
			clean = append(clean, name)
		}
	}
	return clean
}

// FindIframes 返回页面里的 iframe 地址（最多 limit 个）。
func FindIframes(page, base string, limit int) []string {
	re := regexp.MustCompile(`(?is)<iframe[^>]+src=["']([^"']+)["']`)
	var out []string
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(page, -1) {
		u := ResolveURL(base, m[1])
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}
