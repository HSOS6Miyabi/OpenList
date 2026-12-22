//go:build aix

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
	lk := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &cacheSessionLease{f: f}, nil
}

func (l *cacheSessionLease) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	lk := unix.Flock_t{Type: unix.F_UNLCK}
	_ = unix.FcntlFlock(l.f.Fd(), unix.F_SETLK, &lk)
	err := l.f.Close()
	l.f = nil
	return err
}
