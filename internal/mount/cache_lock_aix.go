//go:build aix

package mount

import (
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

type cacheSessionLease struct {
	f   *os.File
	key aixLeaseIdentity
}

type aixLeaseIdentity struct {
	dev uint64
	ino uint64
}

type aixLeaseEntry struct {
	f      *os.File
	extras []*os.File
}

var aixLeaseRegistry = struct {
	sync.Mutex
	held map[aixLeaseIdentity]*aixLeaseEntry
}{held: make(map[aixLeaseIdentity]*aixLeaseEntry)}

func acquireCacheSessionLease(path string) (*cacheSessionLease, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, err
	}
	key := aixLeaseIdentity{dev: st.Dev, ino: st.Ino}
	aixLeaseRegistry.Lock()
	if entry := aixLeaseRegistry.held[key]; entry != nil {
		// F_SETLK is process-scoped and closing any fd for this inode drops
		// the process's existing lock. Keep this duplicate fd open so release
		// can close it only after the primary lease is unlocked.
		entry.extras = append(entry.extras, f)
		aixLeaseRegistry.Unlock()
		return nil, os.ErrExist
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); err != nil {
		aixLeaseRegistry.Lock()
		_ = f.Close()
		aixLeaseRegistry.Unlock()
		return nil, err
	}
	aixLeaseRegistry.held[key] = &aixLeaseEntry{f: f}
	aixLeaseRegistry.Unlock()
	return &cacheSessionLease{f: f, key: key}, nil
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
	entry := aixLeaseRegistry.held[l.key]
	delete(aixLeaseRegistry.held, l.key)
	aixLeaseRegistry.Unlock()
	if entry != nil {
		for _, extra := range entry.extras {
			_ = extra.Close()
		}
		entry.extras = nil
	}
	return err
}
