//go:build windows

package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/mount"
	xsys "golang.org/x/sys/windows"
)

func TestVolumeGUIDMountPointOverlap(t *testing.T) {
	root := filepath.VolumeName(t.TempDir())
	if len(root) != 2 || root[1] != ':' {
		t.Skipf("unexpected temp volume root %q", root)
	}
	rootPtr, err := xsys.UTF16PtrFromString(root + `\`)
	if err != nil {
		t.Fatal(err)
	}
	var guidBuf [1024]uint16
	if err := xsys.GetVolumeNameForVolumeMountPoint(rootPtr, &guidBuf[0], uint32(len(guidBuf))); err != nil {
		t.Skipf("volume GUID lookup unavailable: %v", err)
	}
	guid := strings.TrimRight(xsys.UTF16ToString(guidBuf[:]), `\`)
	mountPoint := filepath.Join(t.TempDir(), "mnt")
	guidMount := guid + strings.TrimPrefix(mountPoint, root)
	got := normalizeWindowsVolumeGUIDPath(guidMount)
	if !strings.EqualFold(got, mountPoint) {
		t.Fatalf("normalizeWindowsVolumeGUIDPath(%q) = %q, want %q", guidMount, got, mountPoint)
	}
	eff := mount.EffectiveOptions{
		CacheMode: mount.CacheModeOff,
		CacheDir:  filepath.Join(mountPoint, "cache"),
	}
	caps := mount.Capabilities{RangeReads: true, RandomWrites: true}
	if err := validateMountCacheOverlap(guidMount, eff, caps); err == nil {
		t.Fatal("cache inside volume-GUID mount point path was accepted")
	}
	if err := os.MkdirAll(mountPoint, 0o700); err != nil {
		t.Fatal(err)
	}
	if got2 := normalizeWindowsVolumeGUIDPath(guid + strings.TrimPrefix(mountPoint, root)); !strings.EqualFold(got2, mountPoint) {
		t.Fatalf("existing volume-GUID path normalized to %q, want %q", got2, mountPoint)
	}
}
