//go:build windows

package mount

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unsafe"

	"github.com/winfsp/go-winfsp"
	"github.com/winfsp/go-winfsp/gofs"
	xsys "golang.org/x/sys/windows"
)

func platformNotSupportedError() error { return xsys.STATUS_NOT_SUPPORTED }

const (
	// winFSPFileSystemName is the filesystem type shown by Windows (for
	// example the "File system" column of Get-CimInstance Win32_LogicalDisk).
	winFSPFileSystemName = "OpenList"
	// winFSPNetworkProvider is the server component of the UNC namespace used
	// in network mode: volumes are reachable as \\OpenList\<share>.
	winFSPNetworkProvider = "OpenList"

	// winFSPReadyTimeout bounds how long mountWinFSP waits for the freshly
	// mounted root to answer a request.
	winFSPReadyTimeout = 5 * time.Second
	// winFSPUnmountTimeout bounds how long Unmount waits for the mount point
	// (drive letter or directory junction) to disappear again.
	winFSPUnmountTimeout = 3 * time.Second
)

var (
	_ gofs.FileSystem = (*gofsAdapter)(nil)
	// File mirrors gofs.File; this assertion catches drift between the
	// portable interface and the File type go-winfsp requires.
	_ gofs.File = (File)(nil)
	_ Unmounter = (*winFSPHandle)(nil)
	_ interface {
		Stat(name string) (os.FileInfo, error)
		Mkdir(name string, perm os.FileMode) error
		Remove(name string) error
		Rename(source, target string) error
	} = (*gofsAdapter)(nil)
)

// gofsAdapter bridges *VFS to gofs.FileSystem.
//
// VFS.OpenFile returns the portable File interface (it cannot name gofs.File
// without importing the Windows-only package), so the adapter converts the
// return value. Every *VFS value returned by OpenFile is a *vfsFile, whose
// method set is identical to gofs.File, so the assertion cannot fail for a
// value produced by VFS; it is checked anyway to turn a future mismatch into
// a descriptive error instead of a panic inside go-winfsp.
type gofsAdapter struct {
	v *VFS
}

func (a *gofsAdapter) Stat(name string) (os.FileInfo, error) { return a.v.Stat(name) }

func (a *gofsAdapter) Mkdir(name string, perm os.FileMode) error { return a.v.Mkdir(name, perm) }

func (a *gofsAdapter) Remove(name string) error { return a.v.Remove(name) }

func (a *gofsAdapter) Rename(source, target string) error { return a.v.Rename(source, target) }

func (a *gofsAdapter) OpenFile(name string, flag int, perm os.FileMode) (gofs.File, error) {
	f, err := a.v.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, fmt.Errorf("mount: VFS returned a nil file for %q", name)
	}
	gf, ok := f.(gofs.File)
	if !ok {
		_ = f.Close()
		return nil, fmt.Errorf("mount: internal error: VFS file for %q does not implement gofs.File", name)
	}
	return gf, nil
}

// winFSPHandle is a live WinFsp volume served by a VFS.
type winFSPHandle struct {
	fs          *winfsp.FileSystem
	mountPoint  string
	isDrive     bool
	driveTarget string
	linkTarget  string

	teardownOnce sync.Once
	waitMu       sync.Mutex
	unmounted    bool
	unmountErr   error
}

// MountPointActive reports whether this handle's own mount is still present.
// Drive letters compare the current DOS device target with the target captured
// at mount time so a different volume reusing the letter is not mistaken for
// this mount. Directory junctions fall back to Lstat presence.
func (h *winFSPHandle) MountPointActive() bool {
	if h == nil {
		return false
	}
	if h.isDrive {
		current, err := winFSPDriveDeviceResult(h.mountPoint)
		if err != nil {
			if errors.Is(err, xsys.ERROR_FILE_NOT_FOUND) || errors.Is(err, xsys.ERROR_PATH_NOT_FOUND) {
				return false
			}
			// Transient query errors should not tear down a healthy mount.
			return true
		}
		if current == "" {
			return false
		}
		if h.driveTarget != "" {
			return current == h.driveTarget
		}
		return true
	}
	if h.linkTarget != "" {
		current, err := os.Readlink(h.mountPoint)
		if err == nil {
			return current == h.linkTarget
		}
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, xsys.ERROR_NOT_A_REPARSE_POINT) {
			return false
		}
		return true
	}
	_, err := os.Lstat(h.mountPoint)
	if err == nil {
		return true
	}
	return !errors.Is(err, os.ErrNotExist)
}

// Unmount stops the WinFsp dispatcher and releases the mount point (drive
// letter or directory junction). It is idempotent and safe to call from
// multiple goroutines.
//
// go-winfsp's Unmount method has no return value and ignores WinFsp errors, so
// after calling it we verify that the mount point is actually gone. That turns
// a half-successful unmount into an actionable error instead of silently
// leaving a stale drive letter behind.
func (h *winFSPHandle) Unmount() error {
	if h == nil {
		return nil
	}
	h.teardownOnce.Do(func() {
		if h.fs == nil {
			return
		}
		h.fs.Unmount()
		h.fs = nil
	})
	h.waitMu.Lock()
	defer h.waitMu.Unlock()
	if h.unmounted {
		return nil
	}
	if err := waitForWinFSPGone(h.mountPoint, h.isDrive, h.driveTarget, h.linkTarget, winFSPUnmountTimeout); err != nil {
		h.unmountErr = err
		return err
	}
	h.unmounted = true
	h.unmountErr = nil
	return h.unmountErr
}

// mountWinFSP exposes vfs through WinFsp and returns a handle that unmounts
// the volume.
//
// Mount point rules (verified against WinFsp 2.1):
//   - A drive letter must be written exactly as "X:" when handed to WinFsp.
//     "X:\" is not recognized as a drive and makes FspFileSystemSetMountPoint
//     crash the process, so "X:\", "X:/" and lower-case letters are normalized
//     to the upper-case "X:" form. A drive letter that is already assigned is
//     rejected up front because WinFsp would shadow it and its removal does
//     not restore the original mapping.
//   - A directory mount point must not exist yet: WinFsp creates a temporary
//     junction there and removes it on unmount.
//   - Network mode (a non-empty VolumePrefix) only works on a drive letter.
//     WinFsp cannot create a junction to a network volume; mounting at a
//     directory fails with STATUS_NETWORK_ACCESS_DENIED. The volume is also
//     reachable as \\OpenList\<share> while it is mounted.
func mountWinFSP(fs *VFS, settings MountSettings) (*winFSPHandle, error) {
	if fs == nil {
		return nil, errors.New("mount: WinFsp mount requires a non-nil VFS")
	}

	mountPoint, isDrive, err := validateWinFSPMountSettings(settings)
	if err != nil {
		return nil, err
	}

	volumeLabel := WinFSPVolumeLabel(settings.VolumeName)
	prefix := ""
	if settings.NetworkMode {
		prefix = winFSPNetworkPrefix(volumeLabel, mountPoint)
	}

	// Load the WinFsp DLL explicitly so a missing installation produces an
	// error that names the real cause instead of an opaque mount failure.
	if err := winfsp.LoadWinFSP(); err != nil {
		return nil, fmt.Errorf("mount: WinFsp could not be loaded: %w; WinFsp is required for native mounts (install it from https://winfsp.dev and make sure the WinFsp.Launcher service is running)", err)
	}

	attribMode := gofs.AttribReadOnlyWindows
	if settings.ReadOnly {
		// The VFS also enforces read-only opens; forcing the attribute makes
		// Windows tools display and treat every file as read-only as well.
		attribMode = gofs.AttribReadOnlyAlways
	}
	behaviour, err := gofs.NewOptions(
		&gofsAdapter{v: fs},
		// VFS resolves paths case-insensitively and preserves the remote
		// spelling; tell WinFsp/gofs about both properties.
		gofs.WithCaseInsensitive(true),
		gofs.WithAttribReadOnlyTransMode(attribMode),
		// VFS's os.FileInfo implements FileID, which keeps IndexNumber stable
		// across open handles.
		gofs.WithProvideFileID(true),
	)
	if err != nil {
		return nil, fmt.Errorf("mount: initialize WinFsp filesystem adapter: %w", err)
	}

	opts := []winfsp.Option{winfsp.FileSystemName(winFSPFileSystemName)}
	if prefix != "" {
		opts = append(opts, winfsp.VolumePrefix(prefix))
	}
	if settings.Debug {
		opts = append(opts, winfsp.Debug(true))
	}

	fspFS, err := winfsp.Mount(behaviour, mountPoint, opts...)
	if err != nil {
		return nil, winFSPMountFailure(err, mountPoint, prefix, settings.NetworkMode)
	}

	h := &winFSPHandle{fs: fspFS, mountPoint: mountPoint, isDrive: isDrive}
	// gofs has no constructor option for an initial volume label. Its
	// BehaviourSetVolumeLabel implementation only writes the in-memory label,
	// so call it once with the freshly created FileSystemRef. This is what
	// Windows reports as VolumeName / DriveInfo.VolumeLabel.
	if label := volumeLabel; label != "" {
		if setter, ok := behaviour.(winfsp.BehaviourSetVolumeLabel); ok {
			if err := setter.SetVolumeLabel(&fspFS.FileSystemRef, label, &winfsp.FSP_FSCTL_VOLUME_INFO{}); err != nil {
				labelErr := fmt.Errorf("mount: set WinFsp volume label %q: %w", label, err)
				if unmountErr := h.Unmount(); unmountErr != nil {
					return nil, errors.Join(labelErr, unmountErr)
				}
				return nil, labelErr
			}
		}
	}
	if err := waitForWinFSPReady(mountPoint, winFSPReadyTimeout); err != nil {
		readyErr := fmt.Errorf("mount: WinFsp mounted %q but it did not become accessible: %w", mountPoint, err)
		if unmountErr := h.Unmount(); unmountErr != nil {
			return nil, errors.Join(readyErr, unmountErr)
		}
		return nil, readyErr
	}
	if h.isDrive {
		if target, err := winFSPDriveDeviceResult(mountPoint); err == nil {
			h.driveTarget = target
		}
	} else if target, err := os.Readlink(mountPoint); err == nil {
		h.linkTarget = target
	}
	return h, nil
}

// ValidateMountSettings performs the mount-point/network-mode/occupancy
// preflight without loading WinFsp. It is used for dry-run validation and
// again by mountWinFSP before actually mounting.
func ValidateMountSettings(settings MountSettings) error {
	_, _, err := validateWinFSPMountSettings(settings)
	return err
}

func validateWinFSPMountSettings(settings MountSettings) (string, bool, error) {
	mountPoint, isDrive, err := normalizeWinFSPMountPoint(settings.MountPoint)
	if err != nil {
		return "", false, err
	}
	if settings.NetworkMode && !isDrive {
		return "", false, fmt.Errorf("mount: WinFsp network mode needs a drive-letter mount point such as X:, got %q; use a free drive letter or pass --network-mode=false to mount at a directory", settings.MountPoint)
	}
	if isDrive {
		if winFSPDriveInUse(mountPoint) {
			return "", false, fmt.Errorf("mount: drive letter %s is already in use; choose a free drive letter (WinFsp would otherwise shadow the existing drive and not restore it on unmount)", mountPoint)
		}
	} else {
		if _, statErr := os.Lstat(mountPoint); statErr == nil {
			return "", false, fmt.Errorf("mount: directory mount point %q already exists; WinFsp creates a temporary junction at the mount point, so it must not exist yet", mountPoint)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return "", false, fmt.Errorf("mount: inspect mount point %q: %w", mountPoint, statErr)
		}
		parent := filepath.Dir(mountPoint)
		parentInfo, perr := os.Stat(parent)
		if perr != nil {
			return "", false, fmt.Errorf("mount: parent directory of mount point %q: %w", mountPoint, perr)
		}
		if !parentInfo.IsDir() {
			return "", false, fmt.Errorf("mount: parent %q of mount point %q is not a directory", parent, mountPoint)
		}
	}
	return mountPoint, isDrive, nil
}

// normalizeWinFSPMountPoint converts user input to the exact form WinFsp
// expects. It reports whether the result is a drive letter.
func normalizeWinFSPMountPoint(raw string) (mountPoint string, isDrive bool, err error) {
	s := trimPathWhitespace(raw)
	if s == "" {
		return "", false, errors.New("mount: mount point is empty; pass a free drive letter such as X: or a directory path")
	}
	for _, prefix := range []string{`//?/`, `//./`, `\\.\`} {
		if strings.HasPrefix(s, prefix) {
			s = `\\?\` + strings.ReplaceAll(strings.TrimPrefix(s, prefix), `/`, `\`)
			break
		}
	}
	// Accept the \\?\X: spelling of a drive. Extended volume/GUID paths must
	// retain their prefix; stripping it would make them look relative to the
	// current directory.
	if strings.HasPrefix(s, `\\?\`) {
		rest := strings.TrimPrefix(s, `\\?\`)
		if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
			return "", false, fmt.Errorf("mount: %q is a UNC path; WinFsp mounts require a free drive letter (for example X:) or a local directory path (network volumes are additionally reachable at \\\\%s\\<share>)", raw, winFSPNetworkProvider)
		}
		if len(rest) >= 2 && rest[1] == ':' && isASCIIAlpha(rest[0]) {
			s = rest
		} else {
			cleaned := filepath.Clean(s)
			if cleaned == "." || cleaned == `\\?\` {
				return "", false, fmt.Errorf("mount: %q is not a usable directory mount point", raw)
			}
			return cleaned, false, nil
		}
	}

	if len(s) >= 2 && s[1] == ':' && isASCIIAlpha(s[0]) {
		rest := strings.TrimSpace(s[2:])
		if rest == "" || strings.Trim(rest, `\/`) == "" {
			return strings.ToUpper(s[:2]), true, nil
		}
		// A path such as D:\dir or X:relative is a directory mount point on
		// that drive, not a bare drive-letter mount. Fall through to the
		// directory normalization below.
	}
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`) {
		return "", false, fmt.Errorf("mount: %q is a UNC path; WinFsp mounts require a free drive letter (for example X:) or a local directory path (network volumes are additionally reachable at \\\\%s\\<share>)", raw, winFSPNetworkProvider)
	}

	cleaned := filepath.Clean(s)
	if cleaned == "." || cleaned == string(filepath.Separator) {
		return "", false, fmt.Errorf("mount: %q is not a usable directory mount point", raw)
	}
	if !filepath.IsAbs(cleaned) {
		abs, absErr := filepath.Abs(cleaned)
		if absErr != nil {
			return "", false, fmt.Errorf("mount: resolve mount point %q: %w", raw, absErr)
		}
		cleaned = abs
	}
	return cleaned, false, nil
}

// NormalizeMountPoint returns the mount point form that WinFsp will actually
// act on, for callers that need to compare it against cache/staging paths.
func NormalizeMountPoint(raw string) (string, bool, error) {
	return normalizeWinFSPMountPoint(raw)
}

func isASCIIAlpha(b byte) bool {
	return ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}

// winFSPNetworkPrefix derives the VolumePrefix for network mode.
//
// Every WinFsp network volume needs a unique prefix: with a fixed prefix such
// as \OpenList\<volume>, a second mount using the default volume name fails
// inside FspFileSystemCreate with "The file exists." The mount point's drive
// letter is unique on the system, so the share name includes it:
//
//	\OpenList\<sanitized volume name>-<drive letter>
//
// The label shown by Windows still comes from settings.VolumeName; only the
// UNC share component (\\OpenList\OpenList-T by default) carries the suffix.
func winFSPNetworkPrefix(volumeName, driveLetter string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(volumeName) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte('-')
		default:
			b.WriteByte('-')
		}
	}
	share := strings.Trim(b.String(), "-._")
	if share == "" {
		share = winFSPNetworkProvider
	}
	const maxShareRunes = 48
	if rs := []rune(share); len(rs) > maxShareRunes {
		share = strings.TrimRight(string(rs[:maxShareRunes]), "-._")
		if share == "" {
			share = winFSPNetworkProvider
		}
	}
	letter := strings.ToUpper(strings.TrimSuffix(driveLetter, ":"))
	if letter == "" {
		letter = "X"
	}
	return `\` + winFSPNetworkProvider + `\` + share + `-` + letter
}

var (
	winFSPKernel32        = syscall.NewLazyDLL("kernel32.dll")
	winFSPQueryDosDeviceW = winFSPKernel32.NewProc("QueryDosDeviceW")
)

// winFSPDriveInUse reports whether a DOS device (drive letter) is currently
// assigned, including drive letters that are not ready (empty CD-ROM drives),
// which is why QueryDosDevice is used instead of os.Stat.
func winFSPDriveInUse(letter string) bool {
	present, err := winFSPDrivePresence(letter)
	if err != nil {
		return true
	}
	return present
}

func winFSPDriveDevice(letter string) string {
	dev, _ := winFSPDriveDeviceResult(letter)
	return dev
}

func winFSPDriveDeviceResult(letter string) (string, error) {
	name, err := syscall.UTF16PtrFromString(letter)
	if err != nil {
		return "", err
	}
	size := 512
	for attempt := 0; attempt < 7; attempt++ {
		buf := make([]uint16, size)
		r1, _, lastErr := winFSPQueryDosDeviceW.Call(
			uintptr(unsafe.Pointer(name)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
		)
		n := int(r1)
		if n == 0 {
			if errors.Is(lastErr, xsys.ERROR_INSUFFICIENT_BUFFER) && size < 32768 {
				size *= 2
				continue
			}
			if lastErr != nil && lastErr != syscall.Errno(0) {
				return "", lastErr
			}
			return "", nil
		}
		if n > len(buf) {
			if size >= 32768 {
				return "", xsys.ERROR_INSUFFICIENT_BUFFER
			}
			size *= 2
			continue
		}
		return syscall.UTF16ToString(buf[:n]), nil
	}
	return "", xsys.ERROR_INSUFFICIENT_BUFFER
}

func winFSPDrivePresence(letter string) (bool, error) {
	dev, err := winFSPDriveDeviceResult(letter)
	if err == nil {
		return dev != "", nil
	}
	if errors.Is(err, xsys.ERROR_FILE_NOT_FOUND) || errors.Is(err, xsys.ERROR_PATH_NOT_FOUND) {
		return false, nil
	}
	return false, err
}

// waitForWinFSPReady waits until the mounted root answers a metadata request.
// WinFsp tells us the dispatcher has been started, but the first request can
// still briefly observe ERROR_PATH_NOT_FOUND on some systems.
func waitForWinFSPReady(mountPoint string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(mountPoint); err == nil {
			return nil
		} else if !time.Now().Before(deadline) {
			return fmt.Errorf("mount point %q did not respond within %s: %w", mountPoint, timeout, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitForWinFSPGone waits until the mount point no longer exists. A drive
// letter is checked with QueryDosDevice instead of os.Stat, and directory
// junctions with Lstat (which does not follow the junction target); otherwise
// a leftover junction whose target vanished would look like success.
func waitForWinFSPGone(mountPoint string, isDrive bool, driveTarget, linkTarget string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if isDrive {
			current, err := winFSPDriveDeviceResult(mountPoint)
			if err != nil {
				if errors.Is(err, xsys.ERROR_FILE_NOT_FOUND) || errors.Is(err, xsys.ERROR_PATH_NOT_FOUND) {
					return nil
				}
				lastErr = err
			} else if current == "" {
				return nil
			} else if driveTarget != "" && current != driveTarget {
				// The letter was reused by another volume; our mount is gone.
				return nil
			}
		} else {
			if linkTarget != "" {
				current, err := os.Readlink(mountPoint)
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, xsys.ERROR_NOT_A_REPARSE_POINT) {
					return nil
				}
				if err == nil && current != linkTarget {
					return nil
				}
				lastErr = err
			} else {
				_, err := os.Lstat(mountPoint)
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				lastErr = err
			}
		}
		if !time.Now().Before(deadline) {
			if lastErr != nil {
				return fmt.Errorf("mount: WinFsp unmount of %q did not release the mount point within %s (last error: %v)", mountPoint, timeout, lastErr)
			}
			return fmt.Errorf("mount: WinFsp unmount of %q did not release the mount point within %s", mountPoint, timeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// MountPointActive reports whether a mounted WinFsp drive or directory
// junction is still present. It is used to detect disappearance of the mount
// point (for example an externally removed mapping/junction) that does not
// deliver an interrupt. Driver-only stops that leave the mount point in place
// still require Ctrl+C; direct network mounts may need WinFsp.Launcher for
// net use /delete to stop them.
func MountPointActive(mountPoint string) bool {
	normalized, isDrive, err := normalizeWinFSPMountPoint(mountPoint)
	if err != nil {
		return false
	}
	if isDrive {
		present, err := winFSPDrivePresence(normalized)
		if err != nil {
			return true
		}
		return present
	}
	_, err = os.Lstat(normalized)
	if err == nil {
		return true
	}
	// Only a missing path counts as unmounted; transient access/IO errors
	// should not terminate a healthy mount after two polls.
	return !errors.Is(err, os.ErrNotExist)
}

// winFSPMountFailure wraps a go-winfsp mount error with a hint that points at
// the usual causes: WinFsp not installed or its launcher service not running,
// the drive letter in use, missing privileges, or invalid mount shape.
func winFSPMountFailure(err error, mountPoint, prefix string, network bool) error {
	msg := strings.ToLower(err.Error())
	hint := "check that the WinFsp.Launcher service is running and that this process is allowed to create the drive letter or junction (WinFsp installed from https://winfsp.dev; an elevated prompt or Developer Mode may be required by policy)"
	switch {
	case strings.Contains(msg, "network access is denied"):
		hint = "WinFsp cannot mount a network volume on a directory; use a free drive letter or disable network mode"
	case strings.Contains(msg, "already exists"), strings.Contains(msg, "file exists"), strings.Contains(msg, "name collision"):
		hint = "the drive letter, mount point or network prefix is already in use; choose another drive letter or volume name (--volname)"
	case strings.Contains(msg, "access is denied"), strings.Contains(msg, "permission"):
		hint = "access denied; check that the WinFsp.Launcher service is running and try an elevated prompt if your policy restricts creating drive letters"
	}
	if network && prefix != "" {
		return fmt.Errorf("mount: WinFsp could not mount the network volume %q at %q: %w (%s)", `\\`+strings.TrimPrefix(prefix, `\`), mountPoint, err, hint)
	}
	return fmt.Errorf("mount: WinFsp could not mount at %q: %w (%s)", mountPoint, err, hint)
}
