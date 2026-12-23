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
	if !strings.EqualFold(got, guidMount) {
		t.Fatalf("volume-GUID path normalized to %q, want unchanged %q", got, guidMount)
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
	if got2 := normalizeWindowsVolumeGUIDPath(mountPoint); !strings.EqualFold(got2, guidMount) {
		t.Fatalf("drive path normalized to %q, want volume identity %q", got2, guidMount)
	}
}

func TestFQDNAdminShareAlias(t *testing.T) {
	var buf [256]uint16
	size := uint32(len(buf))
	if err := xsys.GetComputerNameEx(xsys.ComputerNameDnsFullyQualified, &buf[0], &size); err != nil || size == 0 {
		t.Skipf("FQDN unavailable: %v", err)
	}
	fqdn := xsys.UTF16ToString(buf[:])
	if fqdn == "" {
		t.Skip("empty FQDN")
	}
	if got := normalizeWindowsLocalAdminShare(`\\` + fqdn + `\D$\dir\sub`); got != `D:\dir\sub` {
		t.Fatalf("FQDN admin-share alias normalized to %q", got)
	}
}
