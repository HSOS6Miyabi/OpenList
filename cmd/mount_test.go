package cmd

import (
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/mount"
)

func TestParseMountSize(t *testing.T) {
	good := map[string]int64{
		"0":                      0,
		"+0":                     0,
		"+1K":                    1024,
		"off":                    0,
		"512":                    512 << 10,
		"512B":                   512,
		"1K":                     1024,
		"1Ki":                    1024,
		"1.K":                    1024,
		".5K":                    512,
		"1.5Mi":                  1572864,
		"2G":                     2 << 30,
		"3GiB":                   3 << 30,
		"1.5TiB":                 1649267441664,
		"1E":                     1 << 60,
		"9007199254740993b":      9007199254740993,
		"9223372036854775807b":   math.MaxInt64,
		"9007199254740993.5b":    9007199254740994,
		"9223372036854775806.5b": math.MaxInt64,
		"9223372036854775807.0b": math.MaxInt64,
		"9223372036854775807.4b": math.MaxInt64,
	}
	for input, want := range good {
		got, err := parseMountSize(input)
		if err != nil || got != want {
			t.Errorf("parseMountSize(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, input := range []string{"", "-1", "abc", "1XB", "10QQ", "NaNM", "Mi", "1.2.3Gi", "1..5M", "NaNMi", "InfG", "8E", "8.0E", "8Ei", "8192P", "0.4B", "0.5B", "0.9B", "0.01B", "0.0001K", "9223372036854775808b", "9223372036854775807.5b"} {
		if got, err := parseMountSize(input); err == nil {
			t.Errorf("parseMountSize(%q) = %d, want error", input, got)
		}
	}
}

func TestParseMountDuration(t *testing.T) {
	good := map[string]time.Duration{
		"0":                          0,
		"off":                        0,
		"+0":                         0,
		"-0":                         0,
		"500ms":                      500 * time.Millisecond,
		"1µs":                        time.Microsecond,
		"1μs":                        time.Microsecond,
		"30s":                        30 * time.Second,
		"1.5m":                       90 * time.Second,
		"1.s":                        time.Second,
		".5s":                        500 * time.Millisecond,
		"2h":                         2 * time.Hour,
		"1d":                         24 * time.Hour,
		"1w":                         7 * 24 * time.Hour,
		"1M":                         30 * 24 * time.Hour,
		"1m":                         time.Minute,
		"1y":                         365 * 24 * time.Hour,
		"1Y":                         365 * 24 * time.Hour,
		"-1M":                        -(30 * 24 * time.Hour),
		"1M1m":                       30*24*time.Hour + time.Minute,
		"1y2M":                       365*24*time.Hour + 60*24*time.Hour,
		"1Ms":                        time.Millisecond,
		"1d12h30m":                   36*time.Hour + 30*time.Minute,
		"9007199254740993ns":         9007199254740993 * time.Nanosecond,
		"9223372036854775807ns":      time.Duration(math.MaxInt64),
		"9007199254740993ns0.5ns":    9007199254740993 * time.Nanosecond,
		"1ns9007199254740993ns0.5ns": 9007199254740994 * time.Nanosecond,
		"9223372036854775807ns0.5ns": time.Duration(math.MaxInt64),
		"-9223372036854775808ns":     time.Duration(math.MinInt64),
		"-1ns":                       -time.Nanosecond,
		"-1.5s":                      -1500 * time.Millisecond,
		"+1s":                        time.Second,
		"+0s":                        0,
	}
	for input, want := range good {
		got, err := parseMountDuration(input)
		if err != nil || got != want {
			t.Errorf("parseMountDuration(%q) = %s, %v; want %s", input, got, err, want)
		}
	}
	for _, input := range []string{"", "1", "day", "1x", "1d2", "m", "106751d23h47m16.854775808s", "0.4ns", "0.9ns", "-0.5ns", "9223372036854775808ns", "-+1s", "-+0s", "--1s", "+-1s"} {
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
	if err := validateMountCacheDir("  " + dir + "  "); err != nil {
		t.Fatalf("cache directory with surrounding whitespace rejected: %v", err)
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

func TestValidateMountCacheDirSymlinks(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real-cache")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(dir, "cache-link")
	if err := os.Symlink(realDir, dirLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := validateMountCacheDir(dirLink); err != nil {
		t.Fatalf("symlink to directory rejected: %v", err)
	}
	dangling := filepath.Join(dir, "dangling-link")
	if err := os.Symlink(filepath.Join(dir, "missing-target"), dangling); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := validateMountCacheDir(dangling); err == nil {
		t.Fatal("dangling cache symlink was accepted")
	}
	realFile := filepath.Join(dir, "real-file")
	if err := os.WriteFile(realFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(dir, "file-link")
	if err := os.Symlink(realFile, fileLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := validateMountCacheDir(fileLink); err == nil {
		t.Fatal("symlink to a file was accepted as cache directory")
	}
}

func TestValidateMountCacheDirMissingVolumeRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("volume-root absence is Windows-specific")
	}
	missing := ""
	for drive := 'Z'; drive >= 'A'; drive-- {
		if drive == 'C' {
			continue
		}
		root := string(drive) + `:\`
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			missing = root
			break
		}
	}
	if missing == "" {
		t.Skip("no absent drive letter available")
	}
	err := validateMountCacheDir(filepath.Join(missing, "cache"))
	if err == nil {
		t.Fatalf("cache path under missing volume root %q was accepted", missing)
	}
	if !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing volume root error = %v; want root %q does not exist", err, missing)
	}
}

func TestMountCacheDirNeeded(t *testing.T) {
	cases := []struct {
		mode          mount.CacheMode
		readOnly      bool
		streamingOnly bool
		rangeReads    bool
		want          bool
	}{
		{mount.CacheModeOff, true, false, true, false},
		{mount.CacheModeOff, false, false, true, true},
		{mount.CacheModeFull, true, false, true, true},
		{mount.CacheModeMinimal, true, false, true, false},
		{mount.CacheModeMinimal, false, false, true, true},
		{mount.CacheModeMinimal, true, false, false, true},
		{mount.CacheModeMinimal, true, true, true, true},
		{mount.CacheModeWrites, true, false, true, false},
		{mount.CacheModeWrites, false, false, true, true},
		{mount.CacheModeWrites, true, true, true, true},
		{mount.CacheModeAuto, true, false, true, false},
		{mount.CacheModeAuto, false, false, true, true},
	}
	for _, tc := range cases {
		if got := mountCacheDirNeeded(tc.mode, tc.readOnly, tc.streamingOnly, tc.rangeReads); got != tc.want {
			t.Errorf("mountCacheDirNeeded(%q, readOnly=%v, streamingOnly=%v, rangeReads=%v) = %v, want %v", tc.mode, tc.readOnly, tc.streamingOnly, tc.rangeReads, got, tc.want)
		}
	}
	early := []struct {
		mode mount.CacheMode
		want bool
	}{
		{mount.CacheModeAuto, false},
		{mount.CacheModeOff, false},
		{mount.CacheModeMinimal, false},
		{mount.CacheModeWrites, false},
		{mount.CacheModeFull, true},
	}
	for _, tc := range early {
		if got := mountCacheDirNeededEarly(tc.mode); got != tc.want {
			t.Errorf("mountCacheDirNeededEarly(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestValidateMountWriteStaging(t *testing.T) {
	dir := t.TempDir()
	if err := validateMountWriteStaging(dir); err != nil {
		t.Fatalf("missing staging child rejected: %v", err)
	}
	if err := validateMountWriteStaging(filepath.Join(dir, "missing", "cache")); err != nil {
		t.Fatalf("missing cache root with creatable staging rejected: %v", err)
	}
	stage := filepath.Join(dir, "openlist-vfs-writes")
	if err := os.WriteFile(stage, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := validateMountWriteStaging(dir)
	if err == nil || !strings.Contains(err.Error(), "write staging") {
		t.Fatalf("file-shaped staging child error = %v, want write staging rejection", err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateMountWriteStaging(dir); err != nil {
		t.Fatalf("existing staging directory rejected: %v", err)
	}
}

func TestValidateMountCacheOverlap(t *testing.T) {
	root := t.TempDir()
	mountPoint := filepath.Join(root, "mnt")
	caps := mount.Capabilities{RangeReads: true, RandomWrites: true}
	eff := mount.EffectiveOptions{
		CacheMode:   mount.CacheModeOff,
		CacheDir:    mountPoint,
		NetworkMode: false,
	}
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
		t.Fatal("cache dir equal to mount point accepted")
	}
	eff.CacheDir = filepath.Join(mountPoint, "cache")
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
		t.Fatal("cache dir inside mount point accepted")
	}
	eff.CacheDir = filepath.Join(root, "cache")
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err != nil {
		t.Fatalf("sibling cache dir rejected: %v", err)
	}
	eff.CacheDir = mountPoint
	eff.NetworkMode = true
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err != nil {
		t.Fatalf("network mode should not reject local-looking cache path: %v", err)
	}
	eff.NetworkMode = false
	eff.CacheMode = mount.CacheModeFull
	eff.ReadOnly = true
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
		t.Fatal("read-only full cache dir inside mount point accepted")
	}
	eff.CacheMode = mount.CacheModeOff
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err != nil {
		t.Fatalf("read-only off unused cache path rejected: %v", err)
	}
	eff.ReadOnly = false
	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err == nil {
		eff.CacheDir = filepath.Join(link, "mnt", "cache")
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("cache path through symlinked parent overlapping mount point accepted")
		}
	}
	outsideCache := filepath.Join(root, "outside-cache")
	if err := os.MkdirAll(filepath.Join(mountPoint, "cache"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideCache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(mountPoint, "cache"), filepath.Join(outsideCache, "openlist-vfs-writes")); err != nil {
		t.Logf("staging symlink overlap assertion skipped: %v", err)
	} else {
		stagingEff := eff
		stagingEff.CacheDir = outsideCache
		if err := validateMountCacheOverlap(mountPoint, stagingEff, caps); err == nil {
			t.Fatal("staging symlink into mount point accepted")
		}
	}
	freshCache := filepath.Join(root, "fresh-cache")
	eff.CacheDir = freshCache
	if err := validateMountCacheOverlap(mountPoint, eff, caps); err != nil {
		t.Fatalf("absent staging with safe cache dir rejected: %v", err)
	}
	if runtime.GOOS == "windows" {
		eff.CacheDir = filepath.Join(mountPoint, "cache")
		if err := validateMountCacheOverlap(`\\?\`+mountPoint, eff, caps); err == nil {
			t.Fatal("extended-length mount point overlap accepted")
		}
		eff.CacheDir = `\\?\` + filepath.Join(mountPoint, "cache")
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("extended-length cache path overlap accepted")
		}
		eff.CacheDir = mountPoint + "."
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("trailing-dot alias overlap accepted")
		}
		eff.CacheDir = filepath.Join(mountPoint+".", "cache")
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("trailing-dot ancestor overlap accepted")
		}
		eff.CacheDir = mountPoint + " "
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("trailing-space alias overlap accepted")
		}
		eff.CacheDir = mountPoint + ` \cache`
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("trailing-space ancestor overlap accepted")
		}
		eff.CacheDir = `\\?\` + filepath.Join(mountPoint+".", "cache")
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err != nil {
			mp, _ := canonicalLocalPath(mountPoint)
			ct, cerr := canonicalLocalPath(eff.CacheDir)
			t.Fatalf("extended path with literal trailing-dot component rejected: %v (mount=%q cache=%q canonicalErr=%v)", err, mp, ct, cerr)
		}
		extVol := filepath.VolumeName(root)
		if len(extVol) == 2 && extVol[1] == ':' {
			uncDir := `\\?\UNC\localhost\` + strings.ToUpper(extVol[:1]) + `$\` + strings.TrimPrefix(root, extVol+`\`)
			eff.CacheDir = uncDir + `\mnt\cache`
			if err := validateMountCacheOverlap(`\\?\`+mountPoint+".", eff, caps); err == nil {
				t.Fatal("extended UNC cache inside trimmed WinFsp target accepted")
			}
			eff.CacheDir = uncDir + `\mnt.\cache`
			if err := validateMountCacheOverlap(`\\?\`+mountPoint+".", eff, caps); err != nil {
				t.Fatalf("extended UNC literal sibling of trimmed mount target rejected: %v", err)
			}
		}
		eff.CacheDir = filepath.Join(mountPoint, "cache")
		if err := validateMountCacheOverlap(`\\?\`+mountPoint+" ", eff, caps); err == nil {
			t.Fatal("cache inside trimmed WinFsp target of extended trailing-space mount accepted")
		}
		eff.CacheDir = `\\?\` + mountPoint + ` \cache`
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err != nil {
			t.Fatalf("literal trailing-space extended cache sibling rejected: %v", err)
		}
		eff.CacheDir = `\\.\` + mountPoint + ` \cache`
		if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
			t.Fatal("device-prefix trailing-space cache normalized inside mount target was accepted")
		}
		literalSpaced := `\\?\` + mountPoint + " "
		if err := os.Mkdir(literalSpaced, 0o700); err == nil {
			if got := normalizeConvertedExtendedComponents(`\\?\Volume{00000000-0000-0000-0000-000000000000}\work\mnt \cache`); got != `\\?\Volume{00000000-0000-0000-0000-000000000000}\work\mnt\cache` {
				t.Fatalf("converted extended component normalization = %q", got)
			}
			_ = os.Remove(literalSpaced)
		} else if !os.IsExist(err) {
			t.Fatal(err)
		}
		vol := filepath.VolumeName(mountPoint)
		if len(vol) == 2 && vol[1] == ':' {
			adminRoot := `\\localhost\` + strings.ToUpper(vol[:1]) + `$\` + strings.TrimPrefix(mountPoint, vol+`\`)
			if _, statErr := os.Stat(adminRoot); statErr == nil {
				eff.CacheDir = adminRoot + `\cache`
				if err := validateMountCacheOverlap(mountPoint, eff, caps); err == nil {
					t.Fatal("local admin-share UNC alias overlap accepted")
				}
			}
		}
	}
}

func TestNormalizeWindowsFinalPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows path normalization")
	}
	cases := map[string]string{
		`\\?\C:\dir\file`:                  `C:\dir\file`,
		`\\.\D:\dir`:                       `D:\dir`,
		`\\?\UNC\server\share\dir`:         `\\server\share\dir`,
		`\\?\unc\server\share\dir`:         `\\server\share\dir`,
		`\\?\Volume{01234567-89ab-cdef}\x`: `\\?\Volume{01234567-89ab-cdef}\x`,
		`\\?\GLOBALROOT\Device\Harddisk`:   `\\?\GLOBALROOT\Device\Harddisk`,
	}
	for in, want := range cases {
		if got := normalizeWindowsFinalPath(in); got != want {
			t.Errorf("normalizeWindowsFinalPath(%q) = %q, want %q", in, got, want)
		}
	}
	if got := normalizeWindowsLocalAdminShare(`\\localhost\D$\dir\file`); got != `D:\dir\file` {
		t.Errorf("normalizeWindowsLocalAdminShare admin share = %q", got)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			ip, _, perr := net.ParseCIDR(addr.String())
			if perr != nil || ip == nil {
				continue
			}
			if got := normalizeWindowsLocalAdminShare(`\\` + ip.String() + `\D$\dir`); got != `D:\dir` {
				t.Errorf("normalizeWindowsLocalAdminShare(%s) = %q", ip, got)
			}
		}
	}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, aerr := iface.Addrs()
			if aerr != nil {
				continue
			}
			for _, addr := range addrs {
				ip, _, perr := net.ParseCIDR(addr.String())
				if perr != nil || ip == nil || !ip.IsLinkLocalUnicast() {
					continue
				}
				scoped := `\\[` + ip.String() + `%` + strconv.Itoa(iface.Index) + `]\D$\dir`
				if got := normalizeWindowsLocalAdminShare(scoped); got != `D:\dir` {
					t.Errorf("normalizeWindowsLocalAdminShare(%s) = %q", scoped, got)
				}
				unbracketed := `\\` + ip.String() + `%` + strconv.Itoa(iface.Index) + `\D$\dir`
				if got := normalizeWindowsLocalAdminShare(unbracketed); got != `D:\dir` {
					t.Errorf("normalizeWindowsLocalAdminShare(%s) = %q", unbracketed, got)
				}
				paddedScope := `0000` + strconv.Itoa(iface.Index)
				if got := normalizeWindowsLocalAdminShare(`\\[` + ip.String() + `%` + paddedScope + `]\D$\dir`); got != `D:\dir` {
					t.Errorf("padded bracketed scope normalized to %q", got)
				}
				if got := normalizeWindowsLocalAdminShare(`\\` + ip.String() + `%` + paddedScope + `\D$\dir`); got != `D:\dir` {
					t.Errorf("padded unbracketed scope normalized to %q", got)
				}
			}
		}
	}
	if got := normalizeWindowsUNCAuthority(`\\[fe80::1%00016]\D$\x`); got != `\\[fe80::1%16]\D$\x` {
		t.Errorf("normalizeWindowsUNCAuthority padded scope = %q", got)
	}
	if got := normalizeWindowsUNCAuthority(`\\[fe80:0:0:0:31bf:9005:1879:4b3e%00016]\D$\x`); got != `\\[fe80::31bf:9005:1879:4b3e%16]\D$\x` {
		t.Errorf("normalizeWindowsUNCAuthority expanded IPv6 = %q", got)
	}
	if got := normalizeWindowsUNCAuthority(`\\[0000:0000:0000:0000:0000:0000:0000:0001]\D$\x`); got != `\\[::1]\D$\x` {
		t.Errorf("normalizeWindowsUNCAuthority expanded loopback = %q", got)
	}
	if got := normalizeWindowsUNCAuthority(`\\[fe80::192.168.1.1%16]\x`); got != `\\[fe80::c0a8:101%16]\x` {
		t.Errorf("normalizeWindowsUNCAuthority IPv4-embedded = %q", got)
	}
	if got := normalizeWindowsLocalAdminShare(`\\[0000:0000:0000:0000:0000:0000:0000:0001]\D$\dir`); got != `D:\dir` {
		t.Errorf("expanded loopback admin share normalized to %q", got)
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
