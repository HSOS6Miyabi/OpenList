//go:build aix

package mount

import (
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

type cacheSessionLease struct {
	f    *os.File
	path string
}

var aixLeaseRegistry = struct {
	sync.Mutex
	held map[string]struct{}
}{held: make(map[string]struct{})}

func acquireCacheSessionLease(path string) (*cacheSessionLease, error) {
	key := canonicalAIXLeasePath(path)
	aixLeaseRegistry.Lock()
	if _, busy := aixLeaseRegistry.held[key]; busy {
		aixLeaseRegistry.Unlock()
		return nil, os.ErrExist
	}
	aixLeaseRegistry.held[key] = struct{}{}
	aixLeaseRegistry.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		aixLeaseRegistry.Lock()
		delete(aixLeaseRegistry.held, key)
		aixLeaseRegistry.Unlock()
		return nil, err
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); err != nil {
		_ = f.Close()
		aixLeaseRegistry.Lock()
		delete(aixLeaseRegistry.held, key)
		aixLeaseRegistry.Unlock()
		return nil, err
	}
	return &cacheSessionLease{f: f, path: key}, nil
}

func canonicalAIXLeasePath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(resolved, filepath.Base(path))
	}
	return filepath.Clean(path)
}

func (l *cacheSessionLease) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	lk := unix.Flock_t{Type: unix.F_UNLCK}
	_ = unix.FcntlFlock(l.f.Fd(), unix.F_SETLK, &lk)
	err := l.f.Close()
	l.f = nil
	// F_SETLK locks are process-scoped; the in-process registry is what keeps
	// a second newRangeCache in the same process from reaping a live session.
	aixLeaseRegistry.Lock()
	delete(aixLeaseRegistry.held, l.path)
	aixLeaseRegistry.Unlock()
	return err
}
