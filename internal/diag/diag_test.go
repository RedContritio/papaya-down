package diag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppendAfterTrimDiscardsPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diag.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 128)), 0o600); err != nil {
		t.Fatal(err)
	}
	log := New(path, 64)
	if err := log.Append(map[string]any{"message": "next"}); err != nil {
		t.Fatal(err)
	}
	entries, err := log.Last(1)
	if err != nil || len(entries) != 1 || entries[0]["message"] != "next" {
		t.Fatalf("entries = %v, %v", entries, err)
	}
}
