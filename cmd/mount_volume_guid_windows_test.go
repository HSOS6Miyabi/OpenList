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
	base := t.TempDir()
	if resolved, err := resolveExistingFinalPath(base); err == nil {
		base = normalizeWindowsFinalPath(resolved)
	}
	mountPoint := filepath.Join(base, "mnt")
	pathPtr, err := xsys.UTF16PtrFromString(mountPoint)
	if err != nil {
		t.Fatal(err)
	}
	var mountBuf [1024]uint16
	if err := xsys.GetVolumePathName(pathPtr, &mountBuf[0], uint32(len(mountBuf))); err != nil {
		t.Skipf("volume mount root lookup unavailable: %v", err)
	}
	mountRoot := xsys.UTF16ToString(mountBuf[:])
	if len(mountPoint) < len(mountRoot) || !strings.EqualFold(mountPoint[:len(mountRoot)], mountRoot) {
		t.Skipf("resolved temp path %q is not under its volume mount root %q", mountPoint, mountRoot)
	}
	rootPtr, err := xsys.UTF16PtrFromString(mountRoot)
	if err != nil {
		t.Fatal(err)
	}
	var guidBuf [1024]uint16
	if err := xsys.GetVolumeNameForVolumeMountPoint(rootPtr, &guidBuf[0], uint32(len(guidBuf))); err != nil {
		t.Skipf("volume GUID lookup unavailable: %v", err)
	}
	guid := strings.TrimRight(xsys.UTF16ToString(guidBuf[:]), `\`)
	guidMount := guid + `\` + strings.TrimLeft(mountPoint[len(mountRoot):], `\`)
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
	if got3 := normalizeWindowsVolumeGUIDPath(guidMount); !strings.EqualFold(got3, guidMount) {
		t.Fatalf("existing volume-GUID path normalized to %q, want %q", got3, guidMount)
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
