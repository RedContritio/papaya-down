// Package urltool 提供 URL、语言前缀与媒体编号相关的纯函数。
package urltool

import (
	"crypto/sha1"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
)

var (
	segmentUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	slugRe        = regexp.MustCompile(`^[A-Za-z0-9._~%-]{3,120}$`)
	codeRe        = regexp.MustCompile(`(?i)^([a-z]+)[-_]?(\d+)`)
	codeLikeRe    = regexp.MustCompile(`(?i)^[a-z]{2,10}[-_ ]?\d{2,6}$`)
	numCodeRe     = regexp.MustCompile(`(?i)^([a-z]+)[-_ ]?(\d+)$`)
	langTagRe     = regexp.MustCompile(`^[a-z]{2}(?:-[A-Za-z]{2,4})?$`)
	hostRe        = regexp.MustCompile(`^(?:[a-z]+:)?//([^/?#]+)`)
	absPathRe     = regexp.MustCompile(`^(?:[a-z]+:)?//[^/]*(/.*)$`)
	schemeRe      = regexp.MustCompile(`^([a-z]+://[^/]+)(/.*)?$`)
	switchRe      = regexp.MustCompile(`(?i)^https?://[^/]+/(.*)$`)
)

// PathParts 取路径段，丢掉 scheme/host/query/fragment。
func PathParts(raw string) []string {
	s := strings.TrimSpace(raw)
	if i := strings.IndexAny(s, "#?"); i >= 0 {
		s = s[:i]
	}
	if m := absPathRe.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// HostOf 取 host，协议相对链接也认。
func HostOf(raw string) string {
	if m := hostRe.FindStringSubmatch(strings.TrimSpace(raw)); m != nil {
		h := m[1]
		if i := strings.LastIndex(h, "@"); i >= 0 {
			h = h[i+1:]
		}
		if i := strings.Index(h, ":"); i >= 0 {
			h = h[:i]
		}
		return h
	}
	return ""
}

// IsHTTP 判断是否 http(s) 链接。
func IsHTTP(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// NormalizeCode 只留字母数字，用于判断两种写法是否同一编号。
func NormalizeCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CodeOf 从 slug 取规范编号：demo101 / demo_101 -> DEMO-101。
func CodeOf(slug string) string {
	code, _ := SplitCode(slug)
	if code == "" {
		return strings.ToUpper(strings.TrimSpace(slug))
	}
	return code
}

func SplitCode(slug string) (code, suffix string) {
	slug = strings.TrimSpace(slug)
	m := codeRe.FindStringSubmatch(slug)
	if m == nil {
		return "", ""
	}
	return strings.ToUpper(m[1]) + "-" + m[2], slug[len(m[0]):]
}

// QueryVariants 给出带/不带分隔符的备选写法。
func QueryVariants(q string) []string {
	q = strings.TrimSpace(q)
	out := []string{q}
	m := numCodeRe.FindStringSubmatch(q)
	if m != nil && len(q) > 3 {
		for _, alt := range []string{m[1] + "-" + m[2], m[1] + m[2]} {
			if alt != q {
				out = append(out, alt)
			}
		}
	}
	return out
}

// LooksLikeSlug 只做语法检查，挡掉模板片段与带括号的伪链接。
func LooksLikeSlug(s string) bool {
	return slugRe.MatchString(strings.TrimSpace(s))
}

// LooksLikeCode 判断是否像标准编号。
func LooksLikeCode(s string) bool {
	return codeLikeRe.MatchString(strings.TrimSpace(s))
}

// SwitchHost 保持路径不变，换到另一个镜像 host。
func SwitchHost(raw, host string) string {
	if m := switchRe.FindStringSubmatch(raw); m != nil {
		return "https://" + host + "/" + m[1]
	}
	return raw
}

// Langs 是语言前缀的双向映射。
type Langs struct {
	Prefixes map[string]string
	ToLang   map[string]string
}

// NewLangs 由 prefixes 构建映射。
func NewLangs(prefixes map[string]string) *Langs {
	l := &Langs{Prefixes: map[string]string{}, ToLang: map[string]string{}}
	for lang, p := range prefixes {
		l.Prefixes[lang] = p
		l.ToLang[p] = lang
	}
	return l
}

// Prefix 返回语言对应的前缀。
func (l *Langs) Prefix(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return ""
	}
	if p, ok := l.Prefixes[lang]; ok {
		return p
	}
	if langTagRe.MatchString(lang) {
		return lang
	}
	return ""
}

// LangAt 找路径里最靠右的语言段（仅在 slug 之前）。
func (l *Langs) LangAt(parts []string) (int, bool) {
	for i := len(parts) - 2; i >= 0; i-- {
		if _, ok := l.ToLang[parts[i]]; ok {
			return i, true
		}
	}
	return -1, false
}

// URLLang 识别链接里的语言。
func (l *Langs) URLLang(raw string) (string, bool) {
	parts := PathParts(raw)
	i, ok := l.LangAt(parts)
	if !ok {
		return "", false
	}
	return l.ToLang[parts[i]], true
}

// URLWithLang 把详情页链接改写成指定语言版本。
func (l *Langs) URLWithLang(raw, lang string) string {
	m := schemeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return raw
	}
	base, p := m[1], m[2]
	if p == "" {
		p = "/"
	}
	parts := PathParts(p)
	if len(parts) == 0 {
		return raw
	}
	prefix := l.Prefix(lang)
	if i, ok := l.LangAt(parts); ok {
		if prefix == "" {
			parts = append(parts[:i], parts[i+1:]...)
		} else if parts[i] != prefix {
			parts[i] = prefix
		}
	} else if prefix != "" {
		pos := len(parts) - 1
		if len(parts) < 2 {
			pos = 0
		}
		parts = append(parts[:pos], append([]string{prefix}, parts[pos:]...)...)
	}
	return base + "/" + strings.Join(parts, "/")
}

// StripLang 去掉语言前缀。
func (l *Langs) StripLang(raw string) string {
	return l.URLWithLang(raw, "")
}

// SegName 把分片序号和原文件名拼成稳定文件名。
func SegName(i int, uri string) string {
	name := "segment"
	if u, err := url.Parse(uri); err == nil && u.Path != "" {
		name = path.Base(strings.ReplaceAll(u.Path, "\\", "/"))
	} else if p := PathParts(uri); len(p) > 0 {
		name = p[len(p)-1]
	}
	if len(name) > 120 {
		name = name[len(name)-120:]
	}
	name = strings.Trim(strings.ReplaceAll(segmentUnsafe.ReplaceAllString(name, "_"), "..", "_"), ".")
	if name == "" {
		name = "segment"
	}
	sum := sha1.Sum([]byte(uri))
	return fmt.Sprintf("%05d_%x_%s", i, sum[:4], name)
}
