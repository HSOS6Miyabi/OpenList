package mount

import (
	"strings"
	"testing"
)

func TestWinFSPVolumeLabelBoundaries(t *testing.T) {
	cases := map[string]string{
		"":                                    "",
		"   ":                                 "",
		"OpenList":                            "OpenList",
		strings.Repeat("a", 31):               strings.Repeat("a", 31),
		strings.Repeat("a", 35):               strings.Repeat("a", 31),
		"  " + strings.Repeat("a", 30) + "  ": strings.Repeat("a", 30),
	}
	for in, want := range cases {
		if got := WinFSPVolumeLabel(in); got != want {
			t.Errorf("WinFSPVolumeLabel(%q) = %q, want %q", in, got, want)
		}
	}
	// An astral-plane rune consumes two UTF-16 units.
	emoji := strings.Repeat("😀", 16)
	if got := WinFSPVolumeLabel(emoji); got != strings.Repeat("😀", 15) {
		t.Errorf("UTF-16 boundary label = %q", got)
	}
}

func TestResolveVolumeNameUsesMountLabel(t *testing.T) {
	opts := DefaultOptions()
	opts.VolumeName = strings.Repeat("v", 35)
	opts.Explicit = map[string]bool{"volname": true}
	got, err := opts.Resolve(optionsTestCloudCaps)
	if err != nil {
		t.Fatal(err)
	}
	if got.VolumeName != strings.Repeat("v", 31) {
		t.Fatalf("effective VolumeName = %q, want 31-unit WinFsp label", got.VolumeName)
	}
}
