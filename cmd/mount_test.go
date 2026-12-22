package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/mount"
)

func TestParseMountSize(t *testing.T) {
	good := map[string]int64{
		"0":      0,
		"off":    0,
		"512":    512 << 10,
		"512B":   512,
		"1K":     1024,
		"1Ki":    1024,
		"1.5Mi":  1572864,
		"2G":     2 << 30,
		"3GiB":   3 << 30,
		"1.5TiB": 1649267441664,
		"1E":     1 << 60,
	}
	for input, want := range good {
		got, err := parseMountSize(input)
		if err != nil || got != want {
			t.Errorf("parseMountSize(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, input := range []string{"", "-1", "abc", "1XB", "10QQ", "NaNM", "Mi", "1.2.3Gi", "1..5M", "NaNMi", "InfG", "8E", "8.0E", "8Ei", "8192P"} {
		if got, err := parseMountSize(input); err == nil {
			t.Errorf("parseMountSize(%q) = %d, want error", input, got)
		}
	}
}

func TestParseMountDuration(t *testing.T) {
	good := map[string]time.Duration{
		"0":        0,
		"off":      0,
		"500ms":    500 * time.Millisecond,
		"30s":      30 * time.Second,
		"1.5m":     90 * time.Second,
		"2h":       2 * time.Hour,
		"1d":       24 * time.Hour,
		"1w":       7 * 24 * time.Hour,
		"1d12h30m": 36*time.Hour + 30*time.Minute,
	}
	for input, want := range good {
		got, err := parseMountDuration(input)
		if err != nil || got != want {
			t.Errorf("parseMountDuration(%q) = %s, %v; want %s", input, got, err, want)
		}
	}
	for _, input := range []string{"", "1", "day", "1x", "1d2", "m", "106751d23h47m16.854775808s"} {
		if got, err := parseMountDuration(input); err == nil {
			t.Errorf("parseMountDuration(%q) = %s, want error", input, got)
		}
	}
}

func TestValidateMountCacheDir(t *testing.T) {
	dir := t.TempDir()
	if err := validateMountCacheDir(dir); err != nil {
		t.Fatalf("existing directory rejected: %v", err)
	}
	if err := validateMountCacheDir(filepath.Join(dir, "missing", "cache")); err != nil {
		t.Fatalf("missing cache path with directory parent rejected: %v", err)
	}
	file := filepath.Join(dir, "cache-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateMountCacheDir(file); err == nil {
		t.Fatal("existing cache file was accepted")
	}
	if err := validateMountCacheDir(filepath.Join(file, "cache")); err == nil {
		t.Fatal("cache path under a non-directory ancestor was accepted")
	}
}

func TestMountOptionsValidatedBeforeRemoteAccess(t *testing.T) {
	o := mount.DefaultOptions()
	o.Explicit = map[string]bool{"vfs-read-chunk-size": true, "vfs-read-chunk-size-limit": true}
	o.ReadChunkSize = 2 << 20
	o.ReadChunkSizeLimit = 1 << 20
	if err := o.Validate(); err == nil {
		t.Fatal("invalid chunk-size/chunk-limit combination passed Validate")
	}
}
