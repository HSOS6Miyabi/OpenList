//go:build windows

package mount

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestWinFSPEndToEnd mounts a real VFS through WinFsp. It is opt-in because
// it needs a free drive letter and the WinFsp kernel driver/launcher installed;
// set OPENLIST_WINFSP_E2E=1 to run it.
func TestWinFSPEndToEnd(t *testing.T) {
	if os.Getenv("OPENLIST_WINFSP_E2E") != "1" {
		t.Skip("set OPENLIST_WINFSP_E2E=1 to run the real WinFsp mount test")
	}
	free := firstFreeDriveLetter(t)
	drive := free + ":"
	driveRoot := drive + `\`

	big := make([]byte, 3<<20+123)
	for i := range big {
		big[i] = byte((i*31 + i/251) % 251)
	}
	backend := newMemBackend(Capabilities{Driver: "test-cloud", Name: "Test Cloud", RangeReads: true, RandomWrites: true})
	backend.files["hello.txt"] = []byte("hello from WinFsp")
	backend.files["big.bin"] = big
	backend.files["existing.txt"] = []byte("original contents")
	backend.dirs["folder"] = true
	backend.files["folder/nested.txt"] = []byte("nested value")
	backend.dirsTime["folder"] = time.Unix(1700000000, 0)
	backend.dirs["empty"] = true

	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 64 << 10
	eff.ReadChunkSizeLimit = 1 << 20
	eff.ReadAhead = 128 << 10
	eff.CacheMaxSize = 32 << 20
	eff.CacheMaxAge = time.Hour
	eff.NetworkMode = true
	eff.VolumeName = "OpenListTest"
	v, err := NewVFS(backend, eff)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	h, err := MountFS(v, MountSettings{MountPoint: drive, NetworkMode: true, VolumeName: eff.VolumeName})
	if err != nil {
		t.Fatalf("mount: %v", err)
	}
	mounted := true
	defer func() {
		if mounted {
			if err := h.Unmount(); err != nil {
				t.Errorf("unmount: %v", err)
			}
		}
	}()

	// Network mode must be visible to Windows as a remote drive, and the
	// default volume name must not conflict with other mounts.
	if got := windows.GetDriveType(windows.StringToUTF16Ptr(driveRoot)); got != windows.DRIVE_REMOTE {
		t.Fatalf("drive type = %d, want DRIVE_REMOTE(%d)", got, windows.DRIVE_REMOTE)
	}

	entries, err := os.ReadDir(driveRoot)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if got, want := names, []string{"big.bin", "empty", "existing.txt", "folder", "hello.txt"}; !slicesEqual(got, want) {
		t.Fatalf("root entries = %v, want %v", got, want)
	}
	if got, err := os.ReadDir(filepath.Join(driveRoot, "empty")); err != nil || len(got) != 0 {
		t.Fatalf("ReadDir(empty) = %v, %v; want empty, nil", got, err)
	}
	if data, err := os.ReadFile(filepath.Join(driveRoot, "hello.txt")); err != nil || string(data) != "hello from WinFsp" {
		t.Fatalf("read hello: %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(driveRoot, "folder", "nested.txt")); err != nil || string(data) != "nested value" {
		t.Fatalf("read nested: %q, %v", data, err)
	}
	// FILE_OPEN_IF with read access is exposed by gofs as O_RDONLY|O_CREATE:
	// creating through that flag must still create an empty backend file.
	lockFile, err := os.OpenFile(filepath.Join(driveRoot, "created-readonly.txt"), os.O_RDONLY|os.O_CREATE, 0o666)
	if err != nil {
		t.Fatalf("O_RDONLY|O_CREATE through WinFsp: %v", err)
	}
	if st, err := lockFile.Stat(); err != nil || st.Size() != 0 {
		t.Fatalf("O_RDONLY|O_CREATE stat = %v, %v", st, err)
	}
	_ = lockFile.Close()
	createdReadOnly := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		backend.mu.Lock()
		_, createdReadOnly = backend.files["created-readonly.txt"]
		backend.mu.Unlock()
		if createdReadOnly {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !createdReadOnly {
		t.Fatal("O_RDONLY|O_CREATE through WinFsp did not create backend file")
	}
	// Random access at unaligned offsets exercises the disk cache and its
	// read-ahead far more aggressively than a single sequential read.
	f, err := os.Open(filepath.Join(driveRoot, "big.bin"))
	if err != nil {
		t.Fatalf("open big: %v", err)
	}
	for _, pos := range []int64{0, 1, 65535, 1 << 20, int64(len(big)) - 17} {
		buf := make([]byte, 64<<10)
		n, err := f.ReadAt(buf, pos)
		wantN := len(buf)
		if int64(wantN) > int64(len(big))-pos {
			wantN = len(big) - int(pos)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("ReadAt(%d): %v", pos, err)
		}
		if n != wantN || !bytes.Equal(buf[:n], big[pos:pos+int64(n)]) {
			t.Fatalf("ReadAt(%d) mismatch: n=%d want=%d", pos, n, wantN)
		}
		if n < len(buf) && !errors.Is(err, io.EOF) {
			t.Fatalf("short ReadAt(%d) should return EOF, got %v", pos, err)
		}
	}
	// A whole-file read goes through WinFsp in smaller chunks. ReadAt does
	// not move the file pointer; seek explicitly so this also exercises Seek.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(f); err != nil || !bytes.Equal(data, big) {
		t.Fatalf("whole-file read: %d bytes, %v", len(data), err)
	}
	_ = f.Close()

	// Writes, replacement, directories, rename and delete through the mounted
	// namespace must reach the backend.
	if err := os.WriteFile(filepath.Join(driveRoot, "written.txt"), []byte("created through WinFsp"), 0o666); err != nil {
		t.Fatalf("create file: %v", err)
	}
	// A new file must be readable immediately after its creating handle is
	// closed, even if WinFsp delivers the upload-triggering Close callback
	// slightly later.
	if data, err := os.ReadFile(filepath.Join(driveRoot, "written.txt")); err != nil || string(data) != "created through WinFsp" {
		t.Fatalf("immediate read of newly created file = %q, %v", data, err)
	}
	created := waitForBackendFile(t, backend, "written.txt", "created through WinFsp")
	if string(created) != "created through WinFsp" {
		t.Fatalf("backend after create = %q", created)
	}
	if err := os.WriteFile(filepath.Join(driveRoot, "existing.txt"), []byte("replaced"), 0o666); err != nil {
		t.Fatalf("replace file: %v", err)
	}
	replaced := string(waitForBackendFile(t, backend, "existing.txt", "replaced"))
	if replaced != "replaced" {
		t.Fatalf("backend after replace = %q", replaced)
	}
	if err := os.Mkdir(filepath.Join(driveRoot, "made-dir"), 0o777); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Rename(filepath.Join(driveRoot, "written.txt"), filepath.Join(driveRoot, "made-dir", "moved.txt")); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(driveRoot, "made-dir", "moved.txt")); err != nil || string(data) != "created through WinFsp" {
		t.Fatalf("read moved file: %q, %v", data, err)
	}
	if err := os.Remove(filepath.Join(driveRoot, "made-dir", "moved.txt")); err != nil {
		t.Fatalf("remove file: %v", err)
	}

	// Replacing a large file through an open read-write handle must preserve
	// untouched bytes and upload the final content on close.
	wf, err := os.OpenFile(filepath.Join(driveRoot, "big.bin"), os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open big for write: %v", err)
	}
	if _, err := wf.WriteAt([]byte("PATCH"), 1<<20); err != nil {
		t.Fatalf("write into existing file: %v", err)
	}
	if err := wf.Close(); err != nil {
		t.Fatalf("close modified file: %v", err)
	}
	expected := append([]byte(nil), big...)
	copy(expected[1<<20:], "PATCH")
	updated := waitForBackendFile(t, backend, "big.bin", string(expected))
	if !bytes.Equal(updated, expected) {
		t.Fatalf("modified upload mismatch: len=%d want=%d", len(updated), len(expected))
	}

	if err := h.Unmount(); err != nil {
		t.Fatalf("unmount: %v", err)
	}
	mounted = false
	if winFSPDriveInUse(drive) {
		t.Fatalf("drive %s is still assigned after unmount", drive)
	}

	// A second mount in local-disk mode on the same letter must work too and
	// be reported as a fixed disk.
	eff.NetworkMode = false
	v2, err := NewVFS(backend, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v2.Close()
	h2, err := MountFS(v2, MountSettings{MountPoint: driveRoot, NetworkMode: false, VolumeName: "OpenListLocalTest"})
	if err != nil {
		t.Fatalf("local-mode mount with trailing slash: %v", err)
	}
	defer func() {
		if err := h2.Unmount(); err != nil {
			t.Errorf("unmount local mode: %v", err)
		}
	}()
	if got := windows.GetDriveType(windows.StringToUTF16Ptr(driveRoot)); got != windows.DRIVE_FIXED {
		t.Fatalf("local drive type = %d, want DRIVE_FIXED(%d)", got, windows.DRIVE_FIXED)
	}
	if data, err := os.ReadFile(filepath.Join(driveRoot, "made-dir", "moved.txt")); !os.IsNotExist(err) {
		t.Fatalf("removed file still readable: %q, %v", data, err)
	}
}

// waitForBackendFile tolerates the small window between CloseHandle returning
// in the caller and WinFsp dispatching the final IRP_MJ_CLOSE callback to the
// in-process filesystem, where staged uploads are committed.
func waitForBackendFile(t *testing.T, backend *memBackend, rel string, want string) []byte {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		backend.mu.Lock()
		data := append([]byte(nil), backend.files[rel]...)
		backend.mu.Unlock()
		if string(data) == want {
			return data
		}
		if time.Now().After(deadline) {
			t.Fatalf("backend file %q = %q, want %q (keys may not include it yet)", rel, data, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func firstFreeDriveLetter(t *testing.T) string {
	t.Helper()
	for c := byte('Z'); c >= 'M'; c-- {
		drive := string([]byte{c}) + ":"
		if !winFSPDriveInUse(drive) {
			return string([]byte{c})
		}
	}
	t.Fatal("no free drive letter between M: and Z:")
	return ""
}

// TestWinFSPDirectoryReadOnly covers local directory mount points (no drive
// letter) and the read-only flag. Directory mount points are created by WinFsp
// as a temporary junction and must not already exist.
func TestWinFSPDirectoryReadOnly(t *testing.T) {
	if os.Getenv("OPENLIST_WINFSP_E2E") != "1" {
		t.Skip("set OPENLIST_WINFSP_E2E=1 to run the real WinFsp mount test")
	}
	backend := newMemBackend(Capabilities{Driver: "test-cloud", Name: "Test Cloud", RangeReads: true, RandomWrites: true})
	backend.files["readme.txt"] = []byte("read-only mount")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadOnly = true
	eff.NetworkMode = false
	v, err := NewVFS(backend, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	mountPoint := filepath.Join(t.TempDir(), "mnt")
	h, err := MountFS(v, MountSettings{MountPoint: mountPoint, NetworkMode: false, ReadOnly: true, VolumeName: "OpenListRO"})
	if err != nil {
		t.Fatalf("directory mount: %v", err)
	}
	defer func() {
		if err := h.Unmount(); err != nil {
			t.Errorf("unmount directory: %v", err)
		}
	}()
	if data, err := os.ReadFile(filepath.Join(mountPoint, "readme.txt")); err != nil || string(data) != "read-only mount" {
		t.Fatalf("read-only directory read: %q, %v", data, err)
	}
	if err := os.WriteFile(filepath.Join(mountPoint, "new.txt"), []byte("nope"), 0o666); err == nil {
		t.Fatal("write to read-only directory mount unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(mountPoint, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("new file exists on read-only mount: %v", err)
	}
	if err := os.Remove(filepath.Join(mountPoint, "readme.txt")); err == nil {
		t.Fatal("remove on read-only directory mount unexpectedly succeeded")
	}
	if err := h.Unmount(); err != nil {
		t.Fatalf("unmount directory: %v", err)
	}
	if _, err := os.Lstat(mountPoint); !os.IsNotExist(err) {
		t.Fatalf("temporary junction still exists after unmount: %v", err)
	}
}

func TestWinFSPExtendedDirectoryMount(t *testing.T) {
	if os.Getenv("OPENLIST_WINFSP_E2E") != "1" {
		t.Skip("set OPENLIST_WINFSP_E2E=1 to run the real WinFsp mount test")
	}
	backend := newMemBackend(Capabilities{Driver: "test-cloud", Name: "Test Cloud", RangeReads: true, RandomWrites: true})
	backend.files["readme.txt"] = []byte("extended mount")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadOnly = true
	eff.NetworkMode = false
	v, err := NewVFS(backend, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	mountPoint := `\\?\` + filepath.Join(t.TempDir(), "mnt")
	h, err := MountFS(v, MountSettings{MountPoint: mountPoint, NetworkMode: false, ReadOnly: true, VolumeName: "OpenListExt"})
	if err != nil {
		t.Fatalf("extended directory mount: %v", err)
	}
	defer func() {
		if err := h.Unmount(); err != nil {
			t.Errorf("unmount extended directory: %v", err)
		}
	}()
	if data, err := os.ReadFile(mountPoint + `\readme.txt`); err != nil || string(data) != "extended mount" {
		t.Fatalf("extended directory read: %q, %v", data, err)
	}
	if err := h.Unmount(); err != nil {
		t.Fatalf("unmount extended directory: %v", err)
	}
	if _, err := os.Lstat(mountPoint); !os.IsNotExist(err) {
		t.Fatalf("extended junction still exists after unmount: %v", err)
	}
}

func TestWinFSPExtendedTrailingSpaceMountTargetsTrimmedPath(t *testing.T) {
	if os.Getenv("OPENLIST_WINFSP_E2E") != "1" {
		t.Skip("set OPENLIST_WINFSP_E2E=1 to run the real WinFsp mount test")
	}
	backend := newMemBackend(Capabilities{Driver: "test-cloud", Name: "Test Cloud", RangeReads: true, RandomWrites: true})
	backend.files["readme.txt"] = []byte("trimmed mount")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadOnly = true
	eff.NetworkMode = false
	v, err := NewVFS(backend, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	base := t.TempDir()
	literalMount := filepath.Join(base, "mnt ")
	trimmedMount := filepath.Join(base, "mnt")
	h, err := MountFS(v, MountSettings{MountPoint: `\\?\` + literalMount, NetworkMode: false, ReadOnly: true, VolumeName: "OpenListExtSpace"})
	if err != nil {
		t.Fatalf("extended trailing-space directory mount: %v", err)
	}
	defer func() {
		if err := h.Unmount(); err != nil {
			t.Errorf("unmount extended trailing-space directory: %v", err)
		}
	}()
	if _, err := os.Lstat(trimmedMount); err != nil {
		t.Fatalf("WinFsp endpoint did not create trimmed target %q: %v", trimmedMount, err)
	}
	if _, err := os.Lstat(`\\?\` + literalMount); !os.IsNotExist(err) {
		t.Fatalf("literal trailing-space path unexpectedly exists: %v", err)
	}
	if data, err := os.ReadFile(trimmedMount + `\readme.txt`); err != nil || string(data) != "trimmed mount" {
		t.Fatalf("trimmed endpoint read: %q, %v", data, err)
	}
	if err := h.Unmount(); err != nil {
		t.Fatalf("unmount extended trailing-space directory: %v", err)
	}
	if _, err := os.Lstat(trimmedMount); !os.IsNotExist(err) {
		t.Fatalf("trimmed target still exists after unmount: %v", err)
	}
	if _, err := os.Lstat(`\\?\` + literalMount); !os.IsNotExist(err) {
		t.Fatalf("literal trailing-space path still exists after unmount: %v", err)
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNormalizeWinFSPMountPoint(t *testing.T) {
	tests := []struct {
		raw       string
		want      string
		wantDrive bool
		wantErr   bool
	}{
		{raw: "x:", want: "X:", wantDrive: true},
		{raw: `X:\`, want: "X:", wantDrive: true},
		{raw: `X:/`, want: "X:", wantDrive: true},
		{raw: `\\?\X:\`, want: "X:", wantDrive: true},
		{raw: `//?/X:/`, want: "X:", wantDrive: true},
		{raw: `//./X:/`, want: "X:", wantDrive: true},
		{raw: `\\.\X:\`, want: "X:", wantDrive: true},
		{raw: `\\?\X: `, want: "X:", wantDrive: true},
		{raw: `//?/X:/ `, want: "X:", wantDrive: true},
		{raw: `C:\mount\dir`},
		{raw: `\\?\C:\mount\dir`},
		{raw: `//?/C:/mount/dir`, want: `C:\mount\dir`},
		{raw: `//./C:/mount/dir`, want: `C:\mount\dir`},
		{raw: `\\.\C:\mount\dir`, want: `C:\mount\dir`},
		{raw: `\\?\C:\mount\dir `, want: `C:\mount\dir `},
		{raw: `//?/C:/mount/dir `, want: `C:\mount\dir `},
		{raw: `//./C:/mount/dir `, want: `C:\mount\dir `},
		{raw: `\\.\C:\mount\dir `, want: `C:\mount\dir `},
		{raw: `\\?\Volume{12345678-1234-1234-1234-123456789abc}\mnt`, want: `\\?\Volume{12345678-1234-1234-1234-123456789abc}\mnt`},
		{raw: `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\mnt`, want: `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy1\mnt`},
		{raw: `\\server\share`, wantErr: true},
		{raw: `//server/share`, wantErr: true},
		{raw: `\\?\UNC\server\share`, wantErr: true},
		{raw: `//?/UNC/server/share`, wantErr: true},
		{raw: "", wantErr: true},
	}
	for _, tt := range tests {
		got, drive, err := normalizeWinFSPMountPoint(tt.raw)
		if (err != nil) != tt.wantErr {
			t.Errorf("normalizeWinFSPMountPoint(%q) err=%v wantErr=%v", tt.raw, err, tt.wantErr)
			continue
		}
		if err != nil {
			continue
		}
		if drive != tt.wantDrive {
			t.Errorf("normalizeWinFSPMountPoint(%q) drive=%v want=%v", tt.raw, drive, tt.wantDrive)
		}
		if tt.want != "" && got != tt.want {
			t.Errorf("normalizeWinFSPMountPoint(%q)=%q want %q", tt.raw, got, tt.want)
		}
		if tt.want == "" && !filepath.IsAbs(got) {
			t.Errorf("normalizeWinFSPMountPoint(%q)=%q, want absolute directory path", tt.raw, got)
		}
	}
}

func TestValidateMountSettingsPreflight(t *testing.T) {
	dir := t.TempDir()
	freeTarget := filepath.Join(dir, "new-mount")
	if err := ValidateMountSettings(MountSettings{MountPoint: freeTarget}); err != nil {
		t.Fatalf("free directory target rejected: %v", err)
	}
	if err := ValidateMountSettings(MountSettings{MountPoint: freeTarget, NetworkMode: true}); err == nil {
		t.Fatal("network mode at a directory mount point was accepted")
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
	if err := ValidateMountSettings(MountSettings{MountPoint: ""}); err == nil {
		t.Fatal("empty mount point was accepted")
	}
}
