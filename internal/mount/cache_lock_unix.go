//go:build unix && !aix

package mount

import (
	"os"

	"golang.org/x/sys/unix"
)

type cacheSessionLease struct {
	f *os.File
}

func acquireCacheSessionLease(path string) (*cacheSessionLease, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &cacheSessionLease{f: f}, nil
}

func (l *cacheSessionLease) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	return err
}

func (l *cacheSessionLease) releaseRemovesFile() bool { return false }

func (l *cacheSessionLease) heartbeat() error { return nil }

func (l *cacheSessionLease) pathStillOwned() (bool, error) { return true, nil }
