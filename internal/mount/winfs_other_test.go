//go:build !windows

package mount

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateMountSettingsNonWindowsParity(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "new-mount")
	if err := ValidateMountSettings(MountSettings{MountPoint: target}); err != nil {
		t.Fatalf("valid directory target rejected: %v", err)
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: target, NetworkMode: true}); err == nil {
		t.Fatal("network mode with a directory target was accepted")
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: "X:", NetworkMode: true}); err != nil {
		t.Fatalf("drive letter in network mode rejected: %v", err)
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: `\\?\X:`, NetworkMode: true}); err != nil {
		t.Fatalf("extended drive spelling rejected: %v", err)
	}
	existing := filepath.Join(dir, "existing")
	if err := os.Mkdir(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: existing}); err == nil {
		t.Fatal("existing directory mount point was accepted")
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: filepath.Join(dir, "missing", "mount")}); err == nil {
		t.Fatal("missing parent directory was accepted")
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: `\\server\share`, NetworkMode: true}); err == nil {
		t.Fatal("UNC mount point was accepted")
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: `\\?\UNC\server\share`, NetworkMode: true}); err == nil {
		t.Fatal("extended UNC mount point was accepted")
	}
	for _, mp := range []string{`\\?\UNC\server\share`, `\\?\unc\server\share`} {
		if err := ValidateMountSettings(MountSettings{MountPoint: mp}); err == nil {
			t.Fatalf("extended UNC mount point %q accepted with network mode off", mp)
		}
	}
}
