package urltool

import (
	"strings"
	"testing"
)

func TestPathAndHost(t *testing.T) {
	got := PathParts("https://media.example/cn/search/demo-101?page=2#x")
	want := []string{"cn", "search", "demo-101"}
	if len(got) != len(want) {
		t.Fatalf("parts = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("parts = %v, want %v", got, want)
		}
	}
	if h := HostOf("//media.example/a/b"); h != "media.example" {
		t.Fatalf("host = %q", h)
	}
	if h := HostOf("https://user@media.example:443/x"); h != "media.example" {
		t.Fatalf("host = %q", h)
	}
}

func TestCodeHelpers(t *testing.T) {
	cases := map[string]string{
		"demo-101-hd": "DEMO-101",
		"demo101":     "DEMO-101",
		"DEMO_101":    "DEMO-101",
	}
	for in, want := range cases {
		if got := CodeOf(in); got != want {
			t.Fatalf("CodeOf(%q) = %q, want %q", in, got, want)
		}
	}
	if NormalizeCode("DEMO-101") != "demo101" {
		t.Fatalf("normalize failed")
	}
	if !LooksLikeCode("demo101") || LooksLikeCode("hello") {
		t.Fatalf("LooksLikeCode wrong")
	}
	if !LooksLikeSlug("demo-101-hd") || LooksLikeSlug("itemUrl(item)") {
		t.Fatalf("LooksLikeSlug wrong")
	}
	got := QueryVariants("demo101")
	if len(got) != 2 || got[0] != "demo101" || got[1] != "demo-101" {
		t.Fatalf("variants = %v", got)
	}
}

func TestLangRewrite(t *testing.T) {
	l := NewLangs(map[string]string{
		"zh-Hant": "", "zh-Hans": "cn", "ja": "ja", "en": "en",
	})
	in := "https://media.example/cn/demo-101"
	if got := l.URLWithLang(in, "ja"); got != "https://media.example/ja/demo-101" {
		t.Fatalf("to ja = %q", got)
	}
	if got := l.URLWithLang(in, "zh-Hant"); got != "https://media.example/demo-101" {
		t.Fatalf("to zh-Hant = %q", got)
	}
	if got := l.StripLang(in); got != "https://media.example/demo-101" {
		t.Fatalf("strip = %q", got)
	}
	if got := l.URLWithLang("https://media.example/demo-101", "zh-Hans"); got != "https://media.example/cn/demo-101" {
		t.Fatalf("insert = %q", got)
	}
	if lang, ok := l.URLLang(in); !ok || lang != "zh-Hans" {
		t.Fatalf("url lang = %q %v", lang, ok)
	}
}

func TestSegName(t *testing.T) {
	const uri = "https://cdn.example/video7.jpeg?token=1"
	got := SegName(7, uri)
	if !strings.HasPrefix(got, "00007_") || !strings.HasSuffix(got, "_video7.jpeg") || got != SegName(7, uri) {
		t.Fatalf("seg name = %q", got)
	}
	if SegName(7, "?id=1") == SegName(7, "?id=2") || SegName(7, uri) == SegName(8, uri) {
		t.Fatal("segment names collide")
	}
	for _, raw := range []string{`https://host/..\..\vid..ts`, "https://host/%2F..%5Cbad%3A.ts", "//host/", "../..", "https://host/bad%zz\\..\\file.ts"} {
		if name := SegName(7, raw); strings.ContainsAny(name, `/\:`) || strings.Contains(name, "..") {
			t.Errorf("SegName(%q) = %q", raw, name)
		}
	}
}
