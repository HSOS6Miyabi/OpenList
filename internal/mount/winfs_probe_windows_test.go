//go:build windows

package mount

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWinFSPDriveProbeAvailableAndUnused(t *testing.T) {
	device, err := winFSPDriveDeviceResult("C:")
	if err != nil {
		t.Skipf("C: drive probe unavailable in this environment: %v", err)
	}
	if device == "" {
		t.Fatal("C: probe returned empty target without error")
	}
	present, err := winFSPDrivePresence("C:")
	if err != nil || !present {
		t.Fatalf("C: presence = %v, %v; want true, nil", present, err)
	}
	unused := ""
	for _, letter := range []string{"Q:", "R:", "S:", "T:", "U:", "V:", "W:", "X:", "Y:", "Z:"} {
		present, err := winFSPDrivePresence(letter)
		if err == nil && !present {
			unused = letter
			break
		}
	}
	if unused == "" {
		t.Skip("no unused drive letter available to probe")
	}
	if winFSPDriveInUse(unused) {
		t.Fatalf("unused drive %s reported in use", unused)
	}
}

func TestWaitForWinFSPGoneTreatsReplacedJunctionAsGone(t *testing.T) {
	root := t.TempDir()
	targetDir := filepath.Join(root, "target")
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mountPath := filepath.Join(root, "mnt")
	if err := os.Symlink(targetDir, mountPath); err != nil {
		t.Skipf("directory symlink/junction creation unavailable: %v", err)
	}
	linkTarget, err := os.Readlink(mountPath)
	if err != nil {
		t.Skipf("Readlink unavailable for junction: %v", err)
	}
	if err := os.Remove(mountPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mountPath, 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := waitForWinFSPGone(mountPath, false, "", linkTarget, 300*time.Millisecond); err != nil {
		t.Fatalf("waitForWinFSPGone with replaced junction = %v", err)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("waitForWinFSPGone took %s; replacement should be recognized immediately", time.Since(start))
	}
	if info, err := os.Stat(mountPath); err != nil || !info.IsDir() {
		t.Fatalf("replacement directory should be left untouched: %v", err)
	}
}

func TestMountPointActiveDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "mnt")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !MountPointActive(dir) {
		t.Fatal("existing directory mount point reported inactive")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if MountPointActive(dir) {
		t.Fatal("removed directory mount point still reported active")
	}
}
