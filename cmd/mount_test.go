package cmd

import (
	"testing"
	"time"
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
