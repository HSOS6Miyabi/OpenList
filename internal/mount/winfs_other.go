//go:build !windows

package mount

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func platformNotSupportedError() error { return errors.New("operation not supported on this platform") }

// ValidateMountSettings performs the platform-independent part of mount-point
// validation on non-Windows hosts (dry-run is still allowed there). It mirrors
// the Windows shape/network-mode checks; only drive-occupancy probing is
// Windows-specific.
func ValidateMountSettings(settings MountSettings) error {
	s := strings.TrimSpace(settings.MountPoint)
	if s == "" {
		return errors.New("mount: mount point is empty; pass a free drive letter such as X: or a directory path")
	}
	if strings.HasPrefix(s, `\\?\`) {
		rest := strings.TrimPrefix(s, `\\?\`)
		if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
			return fmt.Errorf("mount: %q is a UNC path; WinFsp mounts require a free drive letter (for example X:) or a local directory path", settings.MountPoint)
		}
	} else if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`) {
		return fmt.Errorf("mount: %q is a UNC path; WinFsp mounts require a free drive letter (for example X:) or a local directory path", settings.MountPoint)
	}
	driveCandidate := s
	if strings.HasPrefix(driveCandidate, `\\?\`) {
		driveCandidate = strings.TrimPrefix(driveCandidate, `\\?\`)
	}
	isDrive := len(driveCandidate) >= 2 && driveCandidate[1] == ':' &&
		((driveCandidate[0] >= 'a' && driveCandidate[0] <= 'z') || (driveCandidate[0] >= 'A' && driveCandidate[0] <= 'Z')) &&
		strings.Trim(driveCandidate[2:], `\/`) == ""
	if settings.NetworkMode && !isDrive {
		return fmt.Errorf("mount: WinFsp network mode needs a drive-letter mount point such as X:, got %q; use a free drive letter or pass --network-mode=false to mount at a directory", settings.MountPoint)
	}
	if isDrive {
		return nil
	}
	cleaned := filepath.Clean(s)
	if cleaned == "." || cleaned == string(filepath.Separator) {
		return fmt.Errorf("mount: %q is not a usable directory mount point", settings.MountPoint)
	}
	if !filepath.IsAbs(cleaned) {
		abs, err := filepath.Abs(cleaned)
		if err != nil {
			return fmt.Errorf("mount: resolve mount point %q: %w", settings.MountPoint, err)
		}
		cleaned = abs
	}
	if _, err := os.Lstat(cleaned); err == nil {
		return fmt.Errorf("mount: directory mount point %q already exists; WinFsp creates a temporary junction at the mount point, so it must not exist yet", cleaned)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("mount: inspect mount point %q: %w", cleaned, err)
	}
	parent := filepath.Dir(cleaned)
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return fmt.Errorf("mount: parent directory of mount point %q: %w", cleaned, err)
	}
	if !parentInfo.IsDir() {
		return fmt.Errorf("mount: parent %q of mount point %q is not a directory", parent, cleaned)
	}
	return nil
}

// errWinFSPUnsupported is returned by the non-Windows stub. WinFsp is a
// Windows-only filesystem framework, so mounting is unavailable elsewhere.
var errWinFSPUnsupported = errors.New("WinFsp mounts are only supported on Windows")

// NormalizeMountPoint is a pass-through for non-Windows dry-run/overlap use.
func NormalizeMountPoint(raw string) (string, bool, error) {
	return trimPathWhitespace(raw), false, nil
}

// winFSPHandle is the non-Windows placeholder for a mounted WinFsp volume.
type winFSPHandle struct{}

var _ Unmounter = (*winFSPHandle)(nil)

// mountWinFSP always fails on non-Windows systems.
func mountWinFSP(_ *VFS, _ MountSettings) (*winFSPHandle, error) {
	return nil, errWinFSPUnsupported
}

// Unmount implements Unmounter for the non-Windows placeholder.
func (*winFSPHandle) Unmount() error {
	return errWinFSPUnsupported
}

// MountPointActive is only meaningful on Windows, where WinFsp is available.
func MountPointActive(string) bool { return false }
