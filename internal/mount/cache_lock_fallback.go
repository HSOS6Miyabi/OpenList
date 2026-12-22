//go:build !windows && !unix

package mount

import (
	"os"
)

// cacheSessionLease is a portable fallback for hosts without flock or
// LockFileEx. A lock file is created exclusively and removed on release.
type cacheSessionLease struct {
	f    *os.File
	path string
}

func acquireCacheSessionLease(path string) (*cacheSessionLease, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return &cacheSessionLease{f: f, path: path}, nil
}

func (l *cacheSessionLease) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	_ = os.Remove(l.path)
	return err
}
