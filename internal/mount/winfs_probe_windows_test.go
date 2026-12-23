//go:build windows

package mount

import (
	"os"
	"os/exec"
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
	if !winFSPDriveInUse("C:") {
		t.Fatal("C: reported unused by winFSPDriveInUse")
	}
	unused := ""
	probeErrors := 0
	allPresent := true
	for _, letter := range []string{"Q:", "R:", "S:", "T:", "U:", "V:", "W:", "X:", "Y:", "Z:"} {
		present, err := winFSPDrivePresence(letter)
		if err != nil {
			probeErrors++
			continue
		}
		if !present {
			unused = letter
			allPresent = false
			break
		}
	}
	if unused == "" {
		if probeErrors > 0 {
			t.Fatalf("all candidate drive probes failed (%d errors) without finding an unused letter", probeErrors)
		}
		if allPresent {
			t.Skip("all candidate drive letters are in use")
		}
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
	if err := exec.Command("cmd", "/c", "mklink", "/J", mountPath, targetDir).Run(); err != nil {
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
	if err := waitForWinFSPGone(mountPath, false, "", linkTarget, 300*time.Millisecond); err != nil {
		t.Fatalf("waitForWinFSPGone with replaced junction = %v", err)
	}
	if info, err := os.Stat(mountPath); err != nil || !info.IsDir() {
		t.Fatalf("replacement directory should be left untouched: %v", err)
	}
	if err := os.Remove(mountPath); err != nil {
		t.Fatal(err)
	}
	otherTarget := filepath.Join(root, "target2")
	if err := os.Mkdir(otherTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("cmd", "/c", "mklink", "/J", mountPath, otherTarget).Run(); err != nil {
		t.Fatalf("create replacement junction: %v", err)
	}
	if err := waitForWinFSPGone(mountPath, false, "", linkTarget, 300*time.Millisecond); err != nil {
		t.Fatalf("waitForWinFSPGone with changed junction target = %v", err)
	}
	handle := &winFSPHandle{mountPoint: mountPath, linkTarget: linkTarget}
	if handle.MountPointActive() {
		t.Fatal("replacement junction with different target reported active")
	}
	if _, err := os.Stat(mountPath); err != nil {
		t.Fatalf("replacement junction should be left untouched: %v", err)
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
