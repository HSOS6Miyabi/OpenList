//go:build windows

package mount

import (
	"os"

	xsys "golang.org/x/sys/windows"
)

type cacheSessionLease struct {
	f *os.File
}

func acquireCacheSessionLease(path string) (*cacheSessionLease, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var ol xsys.Overlapped
	if err := xsys.LockFileEx(xsys.Handle(f.Fd()), xsys.LOCKFILE_EXCLUSIVE_LOCK|xsys.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &cacheSessionLease{f: f}, nil
}

func (l *cacheSessionLease) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	var ol xsys.Overlapped
	_ = xsys.UnlockFileEx(xsys.Handle(l.f.Fd()), 0, 1, 0, &ol)
	err := l.f.Close()
	l.f = nil
	return err
}

func (l *cacheSessionLease) releaseRemovesFile() bool { return false }

func (l *cacheSessionLease) heartbeat() error { return nil }

func (l *cacheSessionLease) pathStillOwned() (bool, error) { return true, nil }
