package main

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/redcontritio/papaya-down/internal/config"
)

func TestListenUnixPreservesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "papaya-down.sock")
	if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ln, err := listenUnix(path, defaultSocketMode); err == nil {
		ln.Close()
		t.Fatal("listenUnix replaced a regular file")
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "existing" {
		t.Fatalf("existing file = %q, %v", body, err)
	}
}

func TestParseSocketMode(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want os.FileMode
	}{
		{"0600", 0o600},
		{"600", 0o600},
		{"0660", 0o660},
		{"0666", 0o666},
		{"0000", 0o000},
		{"0777", 0o777},
		{" 0640 ", 0o640},
	} {
		got, err := parseSocketMode(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("parseSocketMode(%q) = (%#o, %v), want (%#o, nil)", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", " ", "6", "60", "0888", "0680", "1777", "4755", "00600", "-0600", "+0600", "0o600", "abc"} {
		if got, err := parseSocketMode(bad); err == nil {
			t.Errorf("parseSocketMode(%q) = %#o, want error", bad, got)
		}
	}
}

func TestResolveSocketMode(t *testing.T) {
	t.Setenv("PAPAYA_DOWN_SOCKET_MODE", "")
	if got, err := resolveSocketMode("0600", false); err != nil || got != 0o600 {
		t.Fatalf("default resolveSocketMode = (%#o, %v), want (0600, nil)", got, err)
	}
	t.Setenv("PAPAYA_DOWN_SOCKET_MODE", "0660")
	if got, err := resolveSocketMode("0600", false); err != nil || got != 0o660 {
		t.Fatalf("env resolveSocketMode = (%#o, %v), want (0660, nil)", got, err)
	}
	if got, err := resolveSocketMode("0600", true); err != nil || got != 0o600 {
		t.Fatalf("explicit flag override = (%#o, %v), want (0600, nil)", got, err)
	}
	if _, err := resolveSocketMode("", true); err == nil {
		t.Fatal("expected error for explicit empty --socket-mode")
	}
}

func TestListenUnixPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sockdir")
	defaultPath := filepath.Join(dir, "d.sock")
	ln, err := listenUnix(defaultPath, defaultSocketMode)
	if err != nil {
		t.Fatalf("listenUnix default: %v", err)
	}
	defer ln.Close()

	dirStat, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirStat.Mode().Perm(); got != 0o700 {
		t.Fatalf("socket parent dir perm = %#o, want 0700", got)
	}
	sockStat, err := os.Lstat(defaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := sockStat.Mode().Perm(); got != 0o600 {
		t.Fatalf("default socket perm = %#o, want 0600", got)
	}

	groupPath := filepath.Join(dir, "g.sock")
	ln2, err := listenUnix(groupPath, 0o660)
	if err != nil {
		t.Fatalf("listenUnix 0660: %v", err)
	}
	defer ln2.Close()
	sockStat2, err := os.Lstat(groupPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := sockStat2.Mode().Perm(); got != 0o660 {
		t.Fatalf("explicit 0660 socket perm = %#o, want 0660", got)
	}
}

func TestLocalURLIPv6AndToken(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Host = "::1"
	const token = "space & plus+ #?/"
	u, err := url.Parse(localURL(cfg, token))
	if err != nil {
		t.Fatal(err)
	}
	if u.Hostname() != "::1" || u.Query().Get("token") != token {
		t.Fatalf("local URL = %q", u)
	}
}

func TestFilterAndSortLANIPs(t *testing.T) {
	entries := []ifaceIP{
		{ifaceName: "docker0", ip: net.ParseIP("172.17.0.1")},
		{ifaceName: "br-abc123", ip: net.ParseIP("172.18.0.1")},
		{ifaceName: "veth1234", ip: net.ParseIP("169.254.1.2")},
		{ifaceName: "virbr0", ip: net.ParseIP("192.168.122.1")},
		{ifaceName: "cni0", ip: net.ParseIP("10.244.0.1")},
		{ifaceName: "flannel.1", ip: net.ParseIP("10.244.1.0")},
		{ifaceName: "kube-bridge", ip: net.ParseIP("10.96.0.1")},
		{ifaceName: "podman0", ip: net.ParseIP("10.88.0.1")},
		{ifaceName: "lo", ip: net.ParseIP("127.0.0.1")},
		{ifaceName: "eth1", ip: net.ParseIP("169.254.10.20")},
		{ifaceName: "eth0", ip: net.ParseIP("fe80::1")},
		{ifaceName: "tailscale0", ip: net.ParseIP("100.64.0.9")},
		{ifaceName: "eth2", ip: net.ParseIP("172.20.0.5")},
		{ifaceName: "wlan0", ip: net.ParseIP("10.0.0.8")},
		{ifaceName: "enp1s0", ip: net.ParseIP("192.168.10.20")},
		{ifaceName: "enp2s0", ip: net.ParseIP("192.168.10.20")},
		{ifaceName: "enp3s0", ip: net.ParseIP("192.168.1.20")},
	}
	got := filterAndSortLANIPs(entries)
	want := []string{"192.168.1.20", "192.168.10.20", "10.0.0.8", "172.20.0.5", "100.64.0.9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("filterAndSortLANIPs() = %v, want %v", got, want)
	}
}

func TestLANURLs(t *testing.T) {
	ips := []string{"192.168.10.20", "10.0.0.8"}
	if got := lanURLs("127.0.0.1", 7272, ips); got != nil {
		t.Fatalf("loopback lanURLs = %v, want nil", got)
	}
	if got := lanURLs("localhost", 7272, ips); got != nil {
		t.Fatalf("localhost lanURLs = %v, want nil", got)
	}
	if got := lanURLs("::1", 7272, ips); got != nil {
		t.Fatalf("ipv6 loopback lanURLs = %v, want nil", got)
	}
	if got := lanURLs("0.0.0.0", 0, ips); got != nil {
		t.Fatalf("port 0 lanURLs = %v, want nil", got)
	}
	got := lanURLs("0.0.0.0", 7272, ips)
	want := []string{"http://192.168.10.20:7272/", "http://10.0.0.8:7272/"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lanURLs = %v, want %v", got, want)
	}
}
