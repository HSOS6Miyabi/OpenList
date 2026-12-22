//go:build !windows && !unix

package mount

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// cacheSessionLease is a portable fallback for hosts without flock or
// LockFileEx. A lock file is created exclusively, records its owner PID and
// is removed on release. Stale same-process or provably dead-owner leases can
// be taken over; owner liveness is supplied by fallbackLeaseOwnerAlive.
type cacheSessionLease struct {
	f    *os.File
	path string
}

var fallbackLeaseRegistry = struct {
	sync.Mutex
	held map[string]struct{}
}{held: make(map[string]struct{})}

var fallbackLeaseAcquireMu sync.Mutex

func acquireCacheSessionLease(path string) (*cacheSessionLease, error) {
	fallbackLeaseAcquireMu.Lock()
	defer fallbackLeaseAcquireMu.Unlock()
	key := canonicalFallbackLeasePath(path)
	for attempt := 0; attempt < 3; attempt++ {
		fallbackLeaseRegistry.Lock()
		_, busy := fallbackLeaseRegistry.held[key]
		fallbackLeaseRegistry.Unlock()
		if busy {
			return nil, os.ErrExist
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err == nil {
			_, _ = f.WriteString(strconv.Itoa(os.Getpid()))
			_ = f.Sync()
			fallbackLeaseRegistry.Lock()
			fallbackLeaseRegistry.held[key] = struct{}{}
			fallbackLeaseRegistry.Unlock()
			return &cacheSessionLease{f: f, path: key}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if !fallbackLeaseOwnerDead(path) {
			return nil, os.ErrExist
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return nil, os.ErrExist
}

func fallbackLeaseOwnerDead(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		// The in-process registry was already checked and does not hold this
		// lease, so a same-pid file is a leftover from a crashed/reloaded
		// in-process owner.
		return true
	}
	return !fallbackLeaseOwnerAlive(pid)
}

func canonicalFallbackLeasePath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(resolved, filepath.Base(path))
	}
	return filepath.Clean(path)
}

func (l *cacheSessionLease) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	fallbackLeaseAcquireMu.Lock()
	defer fallbackLeaseAcquireMu.Unlock()
	err := l.f.Close()
	l.f = nil
	fallbackLeaseRegistry.Lock()
	delete(fallbackLeaseRegistry.held, l.path)
	fallbackLeaseRegistry.Unlock()
	removeErr := os.Remove(l.path)
	if err == nil {
		err = removeErr
	}
	return err
}

func (l *cacheSessionLease) releaseRemovesFile() bool { return true }
