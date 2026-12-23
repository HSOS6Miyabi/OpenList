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
	// Fast path: the reaper probes live siblings often. Check whether this
	// inode is already held before opening, so a probe does not park an extra
	// fd on the live primary. Closing any fd for the inode would drop the
	// process's F_SETLK lock, hence the post-open extras below.
	var pathStat unix.Stat_t
	if err := unix.Stat(path, &pathStat); err == nil {
		pathKey := aixLeaseIdentity{dev: pathStat.Dev, ino: pathStat.Ino}
		aixLeaseRegistry.Lock()
		_, busy := aixLeaseRegistry.held[pathKey]
		aixLeaseRegistry.Unlock()
		if busy {
			return nil, os.ErrExist
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	for {
		err = unix.Fstat(int(f.Fd()), &st)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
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
	// Hold the registry lock across unlock, primary close, delete and extras
	// close. Closing any fd for the inode drops all process F_SETLK locks, so
	// no new acquirer may lock the same inode before extras are closed.
	aixLeaseRegistry.Lock()
	lk := unix.Flock_t{Type: unix.F_UNLCK}
	_ = unix.FcntlFlock(l.f.Fd(), unix.F_SETLK, &lk)
	err := l.f.Close()
	l.f = nil
	// F_SETLK locks are process-scoped; the in-process registry is what keeps
	// a second newRangeCache in the same process from reaping a live session.
	entry := aixLeaseRegistry.held[l.key]
	delete(aixLeaseRegistry.held, l.key)
	if entry != nil {
		for _, extra := range entry.extras {
			_ = extra.Close()
		}
		entry.extras = nil
	}
	aixLeaseRegistry.Unlock()
	return err
}

func (l *cacheSessionLease) releaseRemovesFile() bool { return false }

func (l *cacheSessionLease) heartbeat() error { return nil }

func (l *cacheSessionLease) pathStillOwned() (bool, error) { return true, nil }
