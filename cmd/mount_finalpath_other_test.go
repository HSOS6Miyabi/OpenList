//go:build !windows

package cmd

import "testing"

func TestWindowsPathNormalizationStubs(t *testing.T) {
	inputs := []string{
		`C:\mnt`,
		`\\?\Volume{01234567-89ab-cdef}\mnt`,
		`\\localhost\C$\mnt`,
		`\\server\share\mnt`,
	}
	for _, in := range inputs {
		if got := normalizeWindowsVolumeGUIDPath(in); got != in {
			t.Errorf("normalizeWindowsVolumeGUIDPath(%q) = %q; want unchanged", in, got)
		}
		if got := normalizeWindowsVolumeGUIDPathResolved(in, true); got != in {
			t.Errorf("normalizeWindowsVolumeGUIDPathResolved(%q) = %q; want unchanged", in, got)
		}
		if got := normalizeWindowsLocalAdminShare(in); got != in {
			t.Errorf("normalizeWindowsLocalAdminShare(%q) = %q; want unchanged", in, got)
		}
		if got := normalizeWindowsFinalPath(in); got != in {
			t.Errorf("normalizeWindowsFinalPath(%q) = %q; want unchanged", in, got)
		}
		if got := normalizeWindowsUNCAuthority(in); got != in {
			t.Errorf("normalizeWindowsUNCAuthority(%q) = %q; want unchanged", in, got)
		}
	}
	if _, err := resolveExistingFinalPath(`C:\mnt`); err == nil {
		t.Fatal("resolveExistingFinalPath stub returned nil error")
	}
}
