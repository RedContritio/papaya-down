package platform

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestFreeBytes(t *testing.T) {
	dir := t.TempDir()
	if got := FreeBytes(dir); got < 0 {
		t.Errorf("FreeBytes(%q) = %d, want nonnegative free space", dir, got)
	}
	for _, path := range []string{filepath.Join(dir, "missing"), dir + "\x00"} {
		if got := FreeBytes(path); got != -1 {
			t.Errorf("FreeBytes(%q) = %d, want -1", path, got)
		}
	}
}

func TestListDir(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Zebra", "apple", "Banana", ".hidden"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "document")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	got, err := ListDir(" ./apple/.. ")
	if err != nil {
		t.Fatal(err)
	}
	want := DirListing{
		Path: dir, Parent: filepath.Dir(dir),
		Entries: []DirEntry{
			{Name: "apple", Path: filepath.Join(dir, "apple")},
			{Name: "Banana", Path: filepath.Join(dir, "Banana")},
			{Name: "Zebra", Path: filepath.Join(dir, "Zebra")},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ListDir = %#v, want %#v", got, want)
	}
	empty, err := ListDir(filepath.Join(dir, "apple"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := json.Marshal(empty.Entries)
	if err != nil || string(entries) != "[]" {
		t.Errorf("empty directory entries = %s, %v, want []", entries, err)
	}
	if _, err := ListDir(file); err == nil {
		t.Error("ListDir(file) succeeded")
	}
	if _, err := ListDir(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ListDir(missing) error = %v, want os.ErrNotExist", err)
	}
}

func TestListDirSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := t.TempDir()
	file := filepath.Join(target, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"directory-link": target,
		"file-link":      file,
		"dangling-link":  filepath.Join(target, "missing"),
		"loop":           filepath.Join(dir, "loop"),
	} {
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlinks unavailable: %v", err)
			}
			t.Fatal(err)
		}
	}
	got, err := ListDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []DirEntry{{Name: "directory-link", Path: filepath.Join(dir, "directory-link")}}
	if !reflect.DeepEqual(got.Entries, want) {
		t.Errorf("Entries = %#v, want %#v", got.Entries, want)
	}
}

func TestListDirHomeAndRoot(t *testing.T) {
	home := t.TempDir()
	homeEnv := "HOME"
	if runtime.GOOS == "windows" {
		homeEnv = "USERPROFILE"
	}
	t.Setenv(homeEnv, home)
	for _, raw := range []string{"", "~", "~/."} {
		got, err := ListDir(raw)
		if err != nil || got.Path != home {
			t.Errorf("ListDir(%q) = %#v, %v, want path %q", raw, got, err, home)
		}
	}
	t.Setenv(homeEnv, "")
	root, err := filepath.Abs("/")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ListDir("")
	if err != nil || got.Path != root || got.Parent != "" || got.Entries == nil {
		t.Errorf("ListDir without home = %#v, %v, want root %q with no parent", got, err, root)
	}
}

func TestDefaultConfigPath(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_CONFIG", "")
	assert := func(explicit, want string) {
		t.Helper()
		if got := DefaultConfigPath(explicit); got != want {
			t.Errorf("DefaultConfigPath(%q) = %q, want %q", explicit, got, want)
		}
	}
	assert("", "config.yaml")
	t.Setenv("PAPAYA_DOWN_CONFIG", "env.yaml")
	assert("", "env.yaml")
	assert("explicit.yaml", "explicit.yaml")
}

func TestDefaultStateDir(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_STATE_DIR", "")
	config := filepath.Join("settings", "config.yaml")
	assert := func(path, want string) {
		t.Helper()
		if got := DefaultStateDir(path); got != want {
			t.Errorf("DefaultStateDir(%q) = %q, want %q", path, got, want)
		}
	}
	assert("", ".")
	assert("config.yaml", ".")
	assert(config, "settings")
	state := t.TempDir()
	t.Setenv("PAPAYA_DOWN_STATE_DIR", state)
	assert(config, state)
}

func TestRevealPathMissing(t *testing.T) {
	got, err := RevealPath(filepath.Join(t.TempDir(), "missing"))
	if got != "" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("RevealPath(missing) = %q, %v, want empty path and os.ErrNotExist", got, err)
	}
}
