//go:build !windows && !unix

package mount

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cacheSessionLease is a portable fallback for hosts without flock or
// LockFileEx. A lock file is created exclusively, records its owner PID and
// is removed on release. Stale same-process or provably dead-owner leases can
// be taken over; owner liveness is supplied by fallbackLeaseOwnerAlive.
type cacheSessionLease struct {
	f    *os.File
	path string
	id   string
}

var fallbackLeaseRegistry = struct {
	sync.Mutex
	held map[string]struct{}
}{held: make(map[string]struct{})}

var fallbackLeaseAcquireMu sync.Mutex

var fallbackLeaseInstanceToken = func() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
}()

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
			id := newFallbackLeaseID()
			record := fallbackLeaseRecord(id)
			if _, werr := f.WriteString(record); werr != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return nil, werr
			}
			if serr := f.Sync(); serr != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return nil, serr
			}
			fallbackLeaseRegistry.Lock()
			fallbackLeaseRegistry.held[key] = struct{}{}
			fallbackLeaseRegistry.Unlock()
			return &cacheSessionLease{f: f, path: key, id: id}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		staleRecord, dead := fallbackLeaseOwnerDead(path)
		if !dead {
			return nil, os.ErrExist
		}
		// Re-read before unlinking: another contender may already have
		// replaced the stale lease with its own live record.
		if current, readErr := os.ReadFile(path); readErr != nil || string(current) != staleRecord {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return nil, os.ErrExist
}

func fallbackLeaseOwnerDead(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	record := string(data)
	fields := strings.Fields(string(data))
	pid, err := strconv.Atoi(strings.TrimSpace(firstFallbackField(fields)))
	if err != nil || len(fields) < 2 {
		// Legacy fallback leases had no owner content. Only reclaim an
		// unparseable file after a grace period so a creator that has opened
		// the file but not yet written its PID is not treated as stale.
		info, statErr := os.Stat(path)
		if statErr != nil || time.Since(info.ModTime()) <= 5*time.Second {
			return record, false
		}
		if err == nil && pid > 0 {
			if pid == os.Getpid() {
				// Registry was already checked and does not hold this record.
				return record, true
			}
			return record, !fallbackLeaseOwnerAlive(pid)
		}
		return record, true
	}
	const fallbackLeaseStaleAge = 5 * time.Minute
	if pid <= 0 {
		// Browser wasm_exec supplies process.pid = -1. Tokenized records are
		// still valid: our own token can be stale, foreign tokens are left to
		// the platform liveness probe plus a heartbeat age limit.
		if fields[1] == fallbackLeaseInstanceToken {
			return record, true
		}
		if !fallbackLeaseOwnerAlive(pid) {
			return record, true
		}
		if age, ok := fallbackLeaseFileAge(path); ok && age > fallbackLeaseStaleAge {
			return record, true
		}
		return record, false
	}
	if pid == os.Getpid() {
		if fields[1] == fallbackLeaseInstanceToken {
			// Registry was already checked: this instance's stale file.
			return record, true
		}
		// Same PID but another instance token (for example wasm workers
		// sharing a PID): consult the heartbeat age when liveness is not
		// definitive on this platform.
		if !fallbackLeaseOwnerAlive(pid) {
			return record, true
		}
		if age, ok := fallbackLeaseFileAge(path); ok && age > fallbackLeaseStaleAge {
			return record, true
		}
		return record, false
	}
	if !fallbackLeaseOwnerAlive(pid) {
		return record, true
	}
	// Heartbeat also updates the payload timestamp, so a live owner with a
	// reused PID stays protected; a dead owner's directory is reclaimable
	// once the lease stops heartbeating even if its old PID is now alive.
	if age, ok := fallbackLeaseFileAge(path); ok && age > fallbackLeaseStaleAge {
		return record, true
	}
	return record, false
}

func fallbackLeaseFileAge(path string) (time.Duration, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	now := time.Now()
	age := now.Sub(info.ModTime())
	if age < 0 {
		if info.ModTime().After(now.Add(5 * time.Minute)) {
			age = 5 * time.Minute
		} else {
			age = 0
		}
	}
	if data, readErr := os.ReadFile(path); readErr == nil {
		fields := strings.Fields(string(data))
		timestampField := ""
		if len(fields) >= 4 {
			timestampField = fields[3]
		} else if len(fields) == 3 {
			timestampField = fields[2]
		}
		if timestampField != "" {
			if ns, parseErr := strconv.ParseInt(timestampField, 10, 64); parseErr == nil {
				payloadAge := now.Sub(time.Unix(0, ns))
				if payloadAge < 0 {
					if time.Unix(0, ns).After(now.Add(5 * time.Minute)) {
						payloadAge = 5 * time.Minute
					} else {
						payloadAge = 0
					}
				}
				if payloadAge < age {
					age = payloadAge
				}
			}
		}
	}
	return age, true
}

func firstFallbackField(fields []string) string {
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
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
	var removeErr error
	if data, readErr := os.ReadFile(l.path); readErr == nil {
		fields := strings.Fields(string(data))
		if !fallbackLeaseRecordOwned(fields, l.id) {
			// A contender already took over this lease path; do not unlink
			// its live record.
			return err
		}
		removeErr = os.Remove(l.path)
	} else if !errors.Is(readErr, os.ErrNotExist) {
		removeErr = readErr
	}
	if err == nil {
		err = removeErr
	}
	return err
}

func (l *cacheSessionLease) releaseRemovesFile() bool { return true }

func newFallbackLeaseID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

func fallbackLeaseRecord(id string) string {
	return fmt.Sprintf("%d %s %s %020d", os.Getpid(), fallbackLeaseInstanceToken, id, time.Now().UnixNano())
}

func fallbackLeaseRecordOwned(fields []string, id string) bool {
	if len(fields) >= 4 {
		return fields[1] == fallbackLeaseInstanceToken && fields[2] == id
	}
	if len(fields) == 3 {
		// Older tokenized record: pid token timestamp.
		return fields[1] == fallbackLeaseInstanceToken
	}
	return false
}

func (l *cacheSessionLease) heartbeat() error {
	fallbackLeaseAcquireMu.Lock()
	defer fallbackLeaseAcquireMu.Unlock()
	if l == nil || l.f == nil {
		return nil
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(data))
	if !fallbackLeaseRecordOwned(fields, l.id) {
		return os.ErrClosed
	}
	record := fallbackLeaseRecord(l.id)
	n, err := l.f.WriteAt([]byte(record), 0)
	if err != nil {
		return err
	}
	if n != len(record) {
		return errors.New("mount: short fallback lease heartbeat write")
	}
	return l.f.Sync()
}
