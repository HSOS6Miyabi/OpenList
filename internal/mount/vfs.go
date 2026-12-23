package mount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	stdpath "path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	olnet "github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
	log "github.com/sirupsen/logrus"
)

// invalidOperationError carries both os.ErrInvalid and syscall.EINVAL so
// portable callers can use errors.Is while WinFsp converts it to
// STATUS_INVALID_PARAMETER instead of STATUS_INTERNAL_ERROR.
type invalidOperationError string

func (e invalidOperationError) Error() string { return string(e) }
func (e invalidOperationError) Unwrap() []error {
	return []error{os.ErrInvalid, syscall.EINVAL}
}

func invalidOperation(format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if msg == "" {
		msg = os.ErrInvalid.Error()
	}
	return invalidOperationError(msg)
}

// File mirrors gofs.File. Keeping the interface in the portable package
// lets VFS and its tests run on every platform; winfs_windows.go adapts it to
// the WinFsp-specific return type.
type File interface {
	io.ReadWriteCloser
	io.ReaderAt
	io.WriterAt
	io.Seeker
	Readdir(count int) ([]os.FileInfo, error)
	Stat() (os.FileInfo, error)
	Sync() error
	Truncate(size int64) error
	// Optional gofs.FileWriteEx extensions for atomic append and constrained
	// (within-existing-size) writes. They are part of File because every File
	// produced by this package is a *vfsFile and implements them.
	Append(p []byte) (int, error)
	ConstrainedWriteAt(p []byte, off int64) (int, error)
}

var _ File = (*vfsFile)(nil)

type attrCacheEntry struct {
	entry        Entry
	expires      time.Time
	activeRename bool
}

type dirCacheEntry struct {
	entries      []Entry
	expires      time.Time
	exact        map[string]int
	folded       map[string][]int
	activeRename bool
}

// VFS is the in-process filesystem exposed to WinFsp. It provides:
//   - metadata (directory and attribute) caching with single-flight loads;
//   - direct or disk-backed random access with coalesced block fetches;
//   - case-insensitive path lookup preserving the remote spelling;
//   - whole-file staged writes uploaded atomically at Sync/Close.
type VFS struct {
	backend Backend
	opts    EffectiveOptions
	ctx     context.Context
	cancel  context.CancelFunc

	metaMu sync.RWMutex
	attrs  map[string]attrCacheEntry
	dirs   map[string]dirCacheEntry
	// lastMetaSweep rate-limits opportunistic eviction of expired metadata so
	// long-lived mounts do not retain every path ever visited.
	lastMetaSweep      time.Time
	lastFileEpochPrune time.Time
	// metaEpoch increases on every metadata mutation. Loads capture it before
	// contacting the backend and refuse to repopulate the caches if a
	// concurrent Remove/Rename/upload completed in the meantime.
	metaEpoch uint64
	// cacheKeys tracks paths seen by the disk range cache so directory
	// removal/rename can invalidate every cached child, not just the
	// directory's own (unused) key.
	cacheKeyMu          sync.Mutex
	cacheKeys           map[string]struct{}
	cacheKeyPruneAt     int
	unknownIdentPruneAt int
	cacheKeyActive      map[string]int
	unknownRangeIdent   map[string]unknownRangeIdentity
	// namespaceEpoch changes on namespace mutations (mkdir/remove/rename);
	// fileEpoch changes per path when an upload replaces file content. They
	// let a write-open that materializes outside the session lock detect
	// concurrent changes without retrying for unrelated uploads.
	namespaceEpoch uint64
	fileEpoch      map[string]uint64

	statGroup singleflight.Group[lookupResult]
	dirGroup  singleflight.Group[dirListResult]

	rangeCache *rangeCache

	writeMu                       sync.RWMutex
	writes                        map[string]*writeSession
	opening                       map[string]*pendingWriteOpen
	aliasCleanup                  map[string]struct{}
	aliasCleanupWG                sync.WaitGroup
	writeView                     atomic.Pointer[writeSessionView]
	sessionEpoch                  atomic.Uint64
	readMu                        sync.Mutex
	readHandles                   map[*vfsFile]struct{}
	renameMu                      sync.Mutex
	testHookBeforeRenameLock      func()
	testHookBeforeWriteSession    func()
	testHookBeforeOpeningWait     func()
	testHookBeforeWriteRevalidate func()
	testRemoveStagingFile         func(string) error
	renameSeq                     atomic.Uint64
	renameActive                  atomic.Bool
	renameState                   atomic.Pointer[renameState]
	renameTarget                  atomic.Pointer[renameTarget]
	renameAliases                 []renameAlias
	// lifeMu excludes VFS.Close from in-flight file mutations (Write/Truncate)
	// without making ordinary writes wait for rename/remove backend I/O.
	lifeMu sync.RWMutex

	closeOnce               sync.Once
	closed                  atomic.Bool
	closeRetryMu            sync.Mutex
	closePendingStaging     []string
	closeCacheRetry         bool
	lastPendingStagingRetry time.Time
	closeFlushMu            sync.Mutex
	closePendingFlush       map[*writeSession]error
	closeBackendAttempted   bool
	closeBackendErr         error
	testCloseFlushTimeout   time.Duration
	discardedWrites         map[*writeSession]struct{}
}

// NewVFS builds a portable filesystem over backend. opts must be the result
// of Options.Resolve (or equivalent validated settings).
func NewVFS(backend Backend, opts EffectiveOptions) (*VFS, error) {
	if backend == nil {
		return nil, errors.New("mount: nil backend")
	}
	ctx, cancel := context.WithCancel(context.Background())
	v := &VFS{
		backend:        backend,
		opts:           opts,
		ctx:            ctx,
		cancel:         cancel,
		attrs:          make(map[string]attrCacheEntry),
		dirs:           make(map[string]dirCacheEntry),
		cacheKeys:      make(map[string]struct{}),
		cacheKeyActive: make(map[string]int),
		fileEpoch:      make(map[string]uint64),
		writes:         make(map[string]*writeSession),
		opening:        make(map[string]*pendingWriteOpen),
		readHandles:    make(map[*vfsFile]struct{}),
	}
	v.publishWriteViewLocked()
	v.renameState.Store(&renameState{})
	useReadCache := opts.CacheMode == CacheModeFull
	if !useReadCache && (opts.CacheMode == CacheModeMinimal || opts.CacheMode == CacheModeWrites) {
		// These modes bypass the read cache on backends with normal range
		// reads. A streaming-only backend cannot serve random reads cheaply
		// (or reliably), so fall back to the same block cache as full mode.
		caps := backend.Capabilities()
		useReadCache = caps.StreamingOnly || !caps.RangeReads
	}
	if useReadCache {
		block := opts.ReadChunkSize
		if block <= 0 {
			block = 4 << 20
		}
		cacheDir := opts.CacheDir
		if cacheDir == "" {
			cacheDir = os.TempDir()
		}
		rc, err := newRangeCache(cacheDir, block, opts.CacheMaxSize, opts.CacheMaxAge)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("mount: initialize VFS cache: %w", err)
		}
		v.rangeCache = rc
		v.cacheKeyPruneAt = 64
	}
	return v, nil
}

func (v *VFS) readOnly() bool {
	return v.opts.ReadOnly || v.backend.Capabilities().ReadOnly
}

func (v *VFS) mapClosedError(err error) error {
	if err != nil && v.closed.Load() &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrClosed)) {
		return os.ErrClosed
	}
	return err
}

// Close cancels in-flight backend requests, releases the disk cache and
// closes the backend. Shutdown is once-only; transient cache/staging cleanup
// failures are retried by later calls, so the returned error can become nil.
func (v *VFS) Close() error {
	ranOnce := false
	v.closeOnce.Do(func() {
		ranOnce = true
		v.closed.Store(true)
		// Cancel in-flight handle-triggered uploads before waiting for
		// lifeMu/writeMu; Close's own flushes deliberately use a fresh
		// non-canceled bounded context below.
		v.cancel()
		v.lifeMu.Lock()
		defer v.lifeMu.Unlock()
		// Forced unmount should not discard a dirty staging file. Try to commit
		// active write sessions before canceling the backend context.
		v.writeMu.Lock()
		flushCtx, cancelFlush := context.WithTimeout(context.WithoutCancel(v.ctx), v.closeFlushTimeout())
		defer cancelFlush()
		for _, s := range v.writes {
			err := s.syncContext(flushCtx)
			if err != nil {
				if flushCtx.Err() != nil && !errors.Is(err, flushCtx.Err()) {
					err = errors.Join(err, flushCtx.Err())
				}
				log.Errorf("mount: flushing %s during close failed: %v", s.rel, err)
				s.mu.Lock()
				if s.f != nil {
					_ = s.f.Close()
					s.f = nil
				}
				s.mu.Unlock()
				v.closeFlushMu.Lock()
				if v.closePendingFlush == nil {
					v.closePendingFlush = make(map[*writeSession]error)
				}
				v.closePendingFlush[s] = err
				v.closeFlushMu.Unlock()
				log.Errorf("mount: staged data for %s retained at %s for Close retry", s.rel, s.path)
				continue
			}
			s.mu.Lock()
			if s.f != nil {
				_ = s.f.Close()
				s.f = nil
			}
			if rmErr := v.removeStagingFile(s.path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				log.Warnf("mount: remove staging file %s during close: %v", s.path, rmErr)
				v.closeRetryMu.Lock()
				v.closePendingStaging = append(v.closePendingStaging, s.path)
				v.closeRetryMu.Unlock()
			}
			s.mu.Unlock()
		}
		for s := range v.discardedWrites {
			s.mu.Lock()
			if s.f != nil {
				_ = s.f.Close()
				s.f = nil
			}
			path := s.path
			s.mu.Unlock()
			if path != "" {
				v.cleanupStagingPath(path)
			}
			delete(v.discardedWrites, s)
		}
		v.writes = make(map[string]*writeSession)
		v.publishWriteViewLocked()
		v.writeMu.Unlock()
		// Wait for post-commit alias-backup cleanup that releases writeMu
		// early, so the backend is not closed underneath it.
		v.aliasCleanupWG.Wait()
		v.cancel()
		if v.rangeCache != nil {
			if err := v.rangeCache.Close(); err != nil {
				v.closeRetryMu.Lock()
				v.closeCacheRetry = true
				v.closeRetryMu.Unlock()
			}
		}
		v.closeFlushMu.Lock()
		if len(v.closePendingFlush) == 0 {
			v.closeBackendErr = v.backend.Close()
			v.closeBackendAttempted = true
		}
		v.closeFlushMu.Unlock()
	})
	flushErr := v.retryClosePendingFlush(ranOnce)
	v.closeRetryMu.Lock()
	retryErr := v.retryCloseCleanupLocked()
	v.closeRetryMu.Unlock()
	if flushErr != nil {
		return errors.Join(flushErr, retryErr)
	}
	return retryErr
}

func (v *VFS) retryClosePendingFlush(deferPending bool) error {
	v.lifeMu.Lock()
	defer v.lifeMu.Unlock()
	v.closeFlushMu.Lock()
	defer v.closeFlushMu.Unlock()
	if len(v.closePendingFlush) == 0 {
		if !v.closeBackendAttempted {
			v.closeBackendErr = v.backend.Close()
			v.closeBackendAttempted = true
		}
		return v.closeBackendErr
	}
	if deferPending {
		// The initial Close pass already spent its shared flush budget.
		// Report those failures and leave retries to the next Close call
		// so a single Close remains bounded by one timeout.
		var errs []error
		for s, err := range v.closePendingFlush {
			errs = append(errs, fmt.Errorf("flush staged %s: %w", s.rel, err))
		}
		return errors.Join(errs...)
	}
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	flushCtx, cancelFlush := context.WithTimeout(context.WithoutCancel(v.ctx), v.closeFlushTimeout())
	defer cancelFlush()
	var errs []error
	for s := range v.closePendingFlush {
		s.mu.Lock()
		if s.f == nil && s.dirty && s.path != "" {
			f, openErr := os.OpenFile(s.path, os.O_RDWR, 0o600)
			if openErr == nil {
				s.f = f
			} else {
				s.mu.Unlock()
				reopenErr := fmt.Errorf("reopen staging %s: %w", s.path, openErr)
				v.closePendingFlush[s] = reopenErr
				errs = append(errs, reopenErr)
				continue
			}
		}
		s.mu.Unlock()
		err := s.syncContext(flushCtx)
		if err != nil {
			if flushCtx.Err() != nil && !errors.Is(err, flushCtx.Err()) {
				err = errors.Join(err, flushCtx.Err())
			}
			s.mu.Lock()
			if s.f != nil {
				_ = s.f.Close()
				s.f = nil
			}
			s.mu.Unlock()
			v.closePendingFlush[s] = err
			errs = append(errs, fmt.Errorf("flush staged %s: %w", s.rel, err))
			continue
		}
		s.mu.Lock()
		stillDirty := s.dirty
		if s.f != nil {
			_ = s.f.Close()
			s.f = nil
		}
		s.mu.Unlock()
		if stillDirty {
			changeErr := errors.New("staging data changed during Close retry; upload incomplete")
			v.closePendingFlush[s] = changeErr
			errs = append(errs, fmt.Errorf("flush staged %s: %w", s.rel, changeErr))
			continue
		}
		delete(v.closePendingFlush, s)
		v.cleanupStagingPath(s.path)
	}
	if len(v.closePendingFlush) == 0 && !v.closeBackendAttempted {
		v.closeBackendErr = v.backend.Close()
		v.closeBackendAttempted = true
		if v.closeBackendErr != nil {
			errs = append(errs, v.closeBackendErr)
		}
	}
	if len(errs) == 0 && len(v.closePendingFlush) > 0 {
		for _, err := range v.closePendingFlush {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (v *VFS) closeFlushTimeout() time.Duration {
	if v.testCloseFlushTimeout > 0 {
		return v.testCloseFlushTimeout
	}
	return 30 * time.Second
}

func (v *VFS) retryCloseCleanupLocked() error {
	var errs []error
	kept := v.closePendingStaging[:0]
	for _, path := range v.closePendingStaging {
		if err := v.removeStagingFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			kept = append(kept, path)
			errs = append(errs, fmt.Errorf("mount: remove staging file %s: %w", path, err))
		}
	}
	v.closePendingStaging = kept
	if v.closeCacheRetry && v.rangeCache != nil {
		if err := v.rangeCache.Close(); err != nil {
			errs = append(errs, err)
		} else {
			v.closeCacheRetry = false
		}
	}
	return errors.Join(errs...)
}

func (v *VFS) removeStagingFile(path string) error {
	if hook := v.testRemoveStagingFile; hook != nil {
		return hook(path)
	}
	return os.Remove(path)
}

func (v *VFS) cleanupStagingPath(path string) {
	if path == "" {
		return
	}
	if err := v.removeStagingFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warnf("mount: remove staging file %s: %v", path, err)
		v.closeRetryMu.Lock()
		found := false
		for _, pending := range v.closePendingStaging {
			if pending == path {
				found = true
				break
			}
		}
		if !found {
			v.closePendingStaging = append(v.closePendingStaging, path)
		}
		v.closeRetryMu.Unlock()
		return
	}
	v.drainPendingStaging()
}

func (v *VFS) drainPendingStaging() {
	v.closeRetryMu.Lock()
	defer v.closeRetryMu.Unlock()
	if len(v.closePendingStaging) == 0 {
		return
	}
	now := time.Now()
	if !v.lastPendingStagingRetry.IsZero() && now.Sub(v.lastPendingStagingRetry) < 5*time.Second {
		return
	}
	v.lastPendingStagingRetry = now
	kept := v.closePendingStaging[:0]
	for _, path := range v.closePendingStaging {
		if err := v.removeStagingFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			kept = append(kept, path)
		}
	}
	v.closePendingStaging = kept
}

func cleanRel(name string) (string, error) {
	s := strings.ReplaceAll(name, "\\", "/")
	for _, part := range strings.Split(s, "/") {
		if part == ".." {
			return "", invalidOperation("path %q escapes the mount root", name)
		}
	}
	clean := stdpath.Clean("/" + strings.TrimLeft(s, "/"))
	if clean == "/" {
		return ".", nil
	}
	return strings.TrimPrefix(clean, "/"), nil
}

func relFromParts(dir, name string) string {
	if dir == "." || dir == "" {
		return name
	}
	return stdpath.Join(dir, name)
}

// canonicalNewRel resolves the parent (case-insensitively) for a path that
// does not exist yet and joins the caller's requested leaf spelling.
func (v *VFS) canonicalNewRel(ctx context.Context, rel string) (string, error) {
	parent := stdpath.Dir(rel)
	base := stdpath.Base(rel)
	if parent == "." || parent == "/" {
		return base, nil
	}
	parentActual, pe, err := v.lookup(ctx, parent)
	if err != nil {
		return "", err
	}
	if !pe.IsDir {
		return "", invalidOperation("parent of %q is not a directory", rel)
	}
	return relFromParts(parentActual, base), nil
}

// resolvePostRenameActual resolves the backend's canonical spelling of a just
// renamed target using a backend-only parent listing. The write overlay must
// be bypassed here: source sessions still carry old basenames and EqualFold
// overlay replacement would otherwise report the old spelling even after a
// case-sensitive rename changed it.
func (v *VFS) resolvePostRenameActual(ctx context.Context, rel string) string {
	parent := stdpath.Dir(rel)
	base := stdpath.Base(rel)
	if parent == "/" || parent == "." {
		parent = "."
	}
	resolveStat := func() (string, bool) {
		e, err := v.backend.Stat(ctx, rel)
		if err != nil || e.Name == "" || !strings.EqualFold(e.Name, base) {
			return "", false
		}
		return relFromParts(parent, e.Name), true
	}
	entries, err := v.backend.List(ctx, parent)
	if err == nil {
		var folded *Entry
		for i := range entries {
			if entries[i].Name == base {
				return relFromParts(parent, entries[i].Name)
			}
			if folded == nil && strings.EqualFold(entries[i].Name, base) {
				candidate := entries[i]
				folded = &candidate
			}
		}
		if folded != nil {
			// A folded listing hit may be stale (old spelling on an
			// eventually-consistent backend) or may reflect the backend's
			// retained canonical spelling. First Stat the listed spelling:
			// if it still exists, the listing's stored spelling wins even if
			// Stat(newRel) merely echoes the requested case. If it vanished,
			// the listing was stale and Stat(newRel) resolves the new name.
			foldedActual := relFromParts(parent, folded.Name)
			var foldedEntry Entry
			var ferr error
			for attempt := 0; attempt < 2; attempt++ {
				foldedEntry, ferr = v.backend.Stat(ctx, foldedActual)
				if ferr == nil || errors.Is(ferr, os.ErrNotExist) {
					break
				}
			}
			if ferr == nil && foldedEntry.Name != "" && strings.EqualFold(foldedEntry.Name, base) {
				// A fresh exact listing for the requested spelling wins; this
				// handles case-changing backends whose first listing was stale.
				if fresh, rerr := v.backend.List(ctx, parent); rerr == nil {
					for i := range fresh {
						if fresh[i].Name == base {
							return relFromParts(parent, fresh[i].Name)
						}
					}
				}
				return relFromParts(parent, foldedEntry.Name)
			}
			if ferr != nil && !errors.Is(ferr, os.ErrNotExist) {
				if fresh, rerr := v.backend.List(ctx, parent); rerr == nil {
					for i := range fresh {
						if fresh[i].Name == base {
							return relFromParts(parent, fresh[i].Name)
						}
					}
				}
				return foldedActual
			}
			if actual, ok := resolveStat(); ok {
				return actual
			}
			return rel
		}
	}
	if actual, ok := resolveStat(); ok {
		return actual
	}
	return rel
}

func (v *VFS) clearMeta() {
	v.metaMu.Lock()
	v.metaEpoch++
	v.namespaceEpoch++
	clear(v.attrs)
	clear(v.dirs)
	v.metaMu.Unlock()
}

func (v *VFS) afterMutation(rel string) {
	v.invalidateSubtree(rel)
}

func (v *VFS) rememberEntry(rel string, e Entry) {
	v.rememberEntryAt(rel, e, v.metaEpochValue())
}

func (v *VFS) metaEpochValue() uint64 {
	v.metaMu.RLock()
	defer v.metaMu.RUnlock()
	return v.metaEpoch
}

type writeOpenToken struct {
	namespace uint64
	file      uint64
}

type pendingWriteOpen struct {
	done chan struct{}
}

func (v *VFS) writeOpenNamespaceEpoch() uint64 {
	v.metaMu.RLock()
	defer v.metaMu.RUnlock()
	return v.namespaceEpoch
}

func (v *VFS) writeOpenToken(rel string) writeOpenToken {
	v.metaMu.RLock()
	defer v.metaMu.RUnlock()
	return writeOpenToken{namespace: v.namespaceEpoch, file: v.fileEpoch[rel]}
}

func (v *VFS) writeOpenTokenCurrent(rel string, token writeOpenToken) bool {
	v.metaMu.RLock()
	defer v.metaMu.RUnlock()
	return v.namespaceEpoch == token.namespace && v.fileEpoch[rel] == token.file
}

func (v *VFS) rememberEntryAt(rel string, e Entry, epoch uint64) {
	if v.opts.AttrTimeout > 0 {
		v.metaMu.Lock()
		if v.metaEpoch == epoch {
			activeRename := false
			if state := v.renameState.Load(); state != nil {
				activeRename = state.active && state.moving
			}
			now := time.Now()
			v.attrs[rel] = attrCacheEntry{entry: e, expires: now.Add(v.opts.AttrTimeout), activeRename: activeRename}
			v.sweepExpiredMetaLocked(now)
		}
		v.metaMu.Unlock()
	}
}

func (v *VFS) sweepExpiredMetaLocked(now time.Time) {
	const attrThreshold = 1024
	const dirThreshold = 256
	const sweepInterval = 30 * time.Second
	const maxAttrs = 4096
	const maxDirs = 1024
	for len(v.attrs) > maxAttrs {
		victim := ""
		scanned := 0
		for rel := range v.attrs {
			victim = rel
			scanned++
			if !v.attrs[rel].activeRename || now.After(v.attrs[rel].expires) {
				break
			}
			if scanned >= 64 {
				break
			}
		}
		if victim != "" {
			delete(v.attrs, victim)
		}
	}
	for len(v.dirs) > maxDirs {
		victim := ""
		scanned := 0
		for rel := range v.dirs {
			victim = rel
			scanned++
			if !v.dirs[rel].activeRename || now.After(v.dirs[rel].expires) {
				break
			}
			if scanned >= 64 {
				break
			}
		}
		if victim != "" {
			delete(v.dirs, victim)
		}
	}
	if len(v.attrs) < attrThreshold && len(v.dirs) < dirThreshold {
		return
	}
	if !v.lastMetaSweep.IsZero() && now.Sub(v.lastMetaSweep) < sweepInterval {
		return
	}
	for rel, a := range v.attrs {
		if now.After(a.expires) {
			delete(v.attrs, rel)
		}
	}
	for rel, d := range v.dirs {
		if now.After(d.expires) {
			delete(v.dirs, rel)
		}
	}
	v.lastMetaSweep = now
}

func (v *VFS) cachedAttr(rel string) (Entry, bool) {
	e, ok, _ := v.cachedAttrObserved(rel)
	return e, ok
}

func (v *VFS) cachedAttrObserved(rel string) (Entry, bool, bool) {
	if v.opts.AttrTimeout <= 0 {
		return Entry{}, false, false
	}
	v.metaMu.RLock()
	a, ok := v.attrs[rel]
	v.metaMu.RUnlock()
	if !ok || time.Now().After(a.expires) {
		return Entry{}, false, false
	}
	return a.entry, true, a.activeRename
}

func (v *VFS) attrExpiry(rel string) time.Time {
	v.metaMu.RLock()
	a, ok := v.attrs[rel]
	v.metaMu.RUnlock()
	if !ok {
		return time.Time{}
	}
	return a.expires
}

func (v *VFS) cachedDir(rel string) ([]Entry, bool) {
	entries, ok, _ := v.cachedDirObserved(rel)
	return entries, ok
}

func (v *VFS) cachedDirObserved(rel string) ([]Entry, bool, bool) {
	if v.opts.DirCacheTime <= 0 {
		return nil, false, false
	}
	v.metaMu.RLock()
	d, ok := v.dirs[rel]
	v.metaMu.RUnlock()
	if !ok || time.Now().After(d.expires) {
		return nil, false, false
	}
	return d.entries, true, d.activeRename
}

// cachedDirCandidate resolves one leaf from a live parent directory cache
// without a linear scan. It preserves exact-case preference and falls back to
// EqualFold groups for Unicode case variants.
func (v *VFS) cachedDirCandidate(rel, base string) (Entry, bool) {
	e, ok, _ := v.cachedDirCandidateObserved(rel, base)
	return e, ok
}

func (v *VFS) cachedDirCandidateObserved(rel, base string) (Entry, bool, bool) {
	if v.opts.DirCacheTime <= 0 {
		return Entry{}, false, false
	}
	v.metaMu.RLock()
	d, ok := v.dirs[rel]
	if !ok || time.Now().After(d.expires) {
		v.metaMu.RUnlock()
		return Entry{}, false, false
	}
	if i, ok := d.exact[base]; ok {
		e := d.entries[i]
		v.metaMu.RUnlock()
		return e, true, d.activeRename
	}
	for _, i := range d.folded[strings.ToLower(base)] {
		if e := d.entries[i]; strings.EqualFold(e.Name, base) {
			v.metaMu.RUnlock()
			return e, true, d.activeRename
		}
	}
	v.metaMu.RUnlock()
	return Entry{}, false, false
}

func (v *VFS) hasActiveWriteSessions() bool {
	snap := v.writeSnapshot()
	return snap != nil && len(snap.byRel) > 0
}

func (v *VFS) hasActiveWriteSessionsInDir(dir string) bool {
	snap := v.writeSnapshot()
	if snap == nil {
		return false
	}
	if dir == "/" {
		dir = "."
	}
	if len(snap.byDir[dir]) > 0 {
		return true
	}
	return false
}

type writeDirSession struct {
	rel string
	s   *writeSession
}

type writeSessionView struct {
	byRel map[string]*writeSession
	byDir map[string][]writeDirSession
}

// publishWriteViewLocked replaces the immutable read-side view of writes,
// including a parent-directory index so directory overlay does not scan all
// sessions. The caller must hold writeMu (or be initializing the VFS).
func (v *VFS) publishWriteViewLocked() {
	snapshot := &writeSessionView{
		byRel: make(map[string]*writeSession, len(v.writes)),
		byDir: make(map[string][]writeDirSession, len(v.writes)),
	}
	for rel, s := range v.writes {
		snapshot.byRel[rel] = s
		parent := stdpath.Dir(rel)
		snapshot.byDir[parent] = append(snapshot.byDir[parent], writeDirSession{rel: rel, s: s})
	}
	v.writeView.Store(snapshot)
	v.sessionEpoch.Add(1)
}

func (v *VFS) writeSnapshot() *writeSessionView {
	return v.writeView.Load()
}

func (v *VFS) storeDir(rel string, entries []Entry, epoch uint64) {
	now := time.Now()
	if v.opts.DirCacheTime > 0 {
		expires := now.Add(v.opts.DirCacheTime)
		// Store a copy so callers cannot mutate cached metadata.
		cp := append([]Entry(nil), entries...)
		v.metaMu.Lock()
		if v.metaEpoch != epoch {
			v.metaMu.Unlock()
			return
		}
		exact := make(map[string]int, len(cp))
		folded := make(map[string][]int, len(cp))
		for i, e := range cp {
			exact[e.Name] = i
			key := strings.ToLower(e.Name)
			folded[key] = append(folded[key], i)
		}
		activeRename := false
		if state := v.renameState.Load(); state != nil {
			activeRename = state.active && state.moving
		}
		v.dirs[rel] = dirCacheEntry{entries: cp, expires: expires, exact: exact, folded: folded, activeRename: activeRename}
		if v.opts.AttrTimeout > 0 {
			for _, e := range entries {
				if e.IsDir {
					// Directory size is not meaningful; keep zero.
					e.Size = 0
				}
				v.attrs[relFromParts(rel, e.Name)] = attrCacheEntry{entry: e, expires: now.Add(v.opts.AttrTimeout), activeRename: activeRename}
			}
		}
		v.sweepExpiredMetaLocked(now)
		v.metaMu.Unlock()
	}
}

// clearRenameMoveCacheFlags retires the moving-phase provenance bit from
// cached metadata once a rename finishes. Entries for the renamed paths are
// invalidated separately; unrelated paths must not stay marked fresh forever.
func (v *VFS) clearRenameMoveCacheFlags() {
	v.metaMu.Lock()
	for key, a := range v.attrs {
		if a.activeRename {
			a.activeRename = false
			v.attrs[key] = a
		}
	}
	for key, d := range v.dirs {
		if d.activeRename {
			d.activeRename = false
			v.dirs[key] = d
		}
	}
	v.metaMu.Unlock()
}

// lookupFlightKey scopes single-flight groups by metadata epoch so an open
// started after a namespace mutation cannot join a pre-mutation flight and
// receive stale metadata.
func lookupFlightKey(epoch uint64, rel string) string {
	return strconv.FormatUint(epoch, 10) + "\x00" + rel
}

func (v *VFS) listDir(ctx context.Context, rel string) ([]Entry, error) {
	entries, _, _, err := v.listDirSourced(ctx, rel)
	return entries, err
}

// listDirSourced also reports whether the directory entries came from the
// metadata cache (rather than a fresh backend listing), and the rename
// sequence observed when the listing was materialized.
func (v *VFS) listDirSourced(ctx context.Context, rel string) ([]Entry, bool, uint64, error) {
	if v.closed.Load() {
		return nil, false, 0, os.ErrClosed
	}
	var last []Entry
	lastCached := false
	var lastSeq uint64
	for attempt := 0; attempt < 3; attempt++ {
		epoch := v.metaEpochValue()
		if entries, ok, activeRename := v.cachedDirObserved(rel); ok {
			out := v.overlayActiveWrites(rel, entries)
			if v.metaEpochValue() == epoch {
				return out, !activeRename, v.renameSeq.Load(), nil
			}
			last = out
			lastCached = !activeRename
			lastSeq = v.renameSeq.Load()
			continue
		}
		res, err, _ := v.dirGroup.Do(lookupFlightKey(epoch, rel), func() (dirListResult, error) {
			if entries, ok, activeRename := v.cachedDirObserved(rel); ok {
				return dirListResult{entries: entries, cached: !activeRename, seq: v.renameSeq.Load()}, nil
			}
			listEpoch := v.metaEpochValue()
			entries, err := v.backend.List(ctx, rel)
			if err != nil {
				return dirListResult{}, mapBackendError(err)
			}
			v.storeDir(rel, entries, listEpoch)
			return dirListResult{entries: entries, cached: false, seq: v.renameSeq.Load()}, nil
		})
		if err != nil {
			return nil, false, 0, v.mapClosedError(err)
		}
		out := v.overlayActiveWrites(rel, res.entries)
		if v.metaEpochValue() == epoch {
			return out, res.cached, res.seq, nil
		}
		last = out
		lastCached = res.cached
		lastSeq = res.seq
	}
	return last, lastCached, lastSeq, nil
}

// sessionEntry returns the live metadata of a staged writable file. Pending
// writes must be visible even before WinFsp dispatches the final Close callback
// that uploads them to the backend.
func (v *VFS) sessionEntry(rel string) (Entry, bool) {
	snap := v.writeSnapshot()
	if snap == nil {
		return Entry{}, false
	}
	s := snap.byRel[rel]
	if s == nil {
		return Entry{}, false
	}
	s.mu.Lock()
	var st os.FileInfo
	var err error
	if s.f != nil {
		st, err = s.f.Stat()
	}
	s.mu.Unlock()
	if err != nil || st == nil {
		return Entry{}, false
	}
	return Entry{Name: stdpath.Base(rel), Size: st.Size(), ModTime: st.ModTime()}, true
}

// overlayActiveWrites merges staged files into a directory listing. The
// backend listing may be shared from the metadata cache, so the overlay always
// allocates a fresh slice.
func (v *VFS) overlayActiveWrites(rel string, entries []Entry) []Entry {
	snap := v.writeSnapshot()
	if snap == nil {
		return entries
	}
	children := snap.byDir[rel]
	if len(children) == 0 {
		return entries
	}
	out := append([]Entry(nil), entries...)
	exact := make(map[string]int, len(out))
	folded := make(map[string][]int, len(out))
	addIndex := func(i int) {
		name := out[i].Name
		if _, exists := exact[name]; !exists {
			exact[name] = i
		}
		key := foldNameKey(name)
		folded[key] = append(folded[key], i)
	}
	for i := range out {
		addIndex(i)
	}
	changed := false
	for _, child := range children {
		p, s := child.rel, child.s
		s.mu.Lock()
		var st os.FileInfo
		var err error
		if s.f != nil {
			st, err = s.f.Stat()
		}
		s.mu.Unlock()
		if err != nil || st == nil {
			continue
		}
		e := Entry{Name: stdpath.Base(p), Size: st.Size(), ModTime: st.ModTime()}
		if idx, ok := exact[e.Name]; ok {
			oldName := out[idx].Name
			out[idx] = e
			delete(exact, oldName)
			exact[e.Name] = idx
			changed = true
			continue
		}
		matched := -1
		foldKey := foldNameKey(e.Name)
		for _, idx := range folded[foldKey] {
			if strings.EqualFold(out[idx].Name, e.Name) {
				matched = idx
				break
			}
		}
		if matched >= 0 {
			oldName := out[matched].Name
			out[matched] = e
			delete(exact, oldName)
			exact[e.Name] = matched
			if foldNameKey(oldName) != foldKey {
				folded[foldKey] = append(folded[foldKey], matched)
			}
			changed = true
			continue
		}
		out = append(out, e)
		addIndex(len(out) - 1)
		changed = true
	}
	if changed {
		keys := make([]string, len(out))
		order := make([]int, len(out))
		for i := range out {
			keys[i] = strings.ToLower(out[i].Name)
			order[i] = i
		}
		sort.Slice(order, func(i, j int) bool {
			a, b := order[i], order[j]
			if keys[a] != keys[b] {
				return keys[a] < keys[b]
			}
			return a < b
		})
		sorted := make([]Entry, len(out))
		for i, idx := range order {
			sorted[i] = out[idx]
		}
		out = sorted
	}
	return out
}

// foldNameKey returns a canonical key for Unicode simple case folding: the
// smallest rune in each rune's unicode.SimpleFold cycle. Names for which
// strings.EqualFold reports true always map to the same key (unlike
// strings.ToLower, which differs for long-s and final sigma).
func foldNameKey(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		min := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < min {
				min = f
			}
		}
		b.WriteRune(min)
	}
	return b.String()
}

type lookupResult struct {
	actual string
	entry  Entry
	cached bool
	seq    uint64
}

type dirListResult struct {
	entries []Entry
	cached  bool
	seq     uint64
}

// lookup resolves rel case-insensitively and returns the remote spelling.
func (v *VFS) lookup(ctx context.Context, rel string) (string, Entry, error) {
	actual, e, _, _, err := v.lookupSourced(ctx, rel)
	return actual, e, err
}

// lookupSourced also reports whether the returned metadata came from the
// metadata cache (rather than a fresh session/backend observation), and the
// rename sequence observed when the result was materialized.
func (v *VFS) lookupSourced(ctx context.Context, rel string) (string, Entry, bool, uint64, error) {
	if v.closed.Load() {
		return "", Entry{}, false, 0, os.ErrClosed
	}
	if rel == "." {
		if e, ok, activeRename := v.cachedAttrObserved("."); ok {
			e.Name = ""
			e.Size = 0
			e.IsDir = true
			return ".", e, !activeRename, v.renameSeq.Load(), nil
		}
		epoch := v.metaEpochValue()
		res, err, _ := v.statGroup.Do(lookupFlightKey(epoch, "."), func() (lookupResult, error) {
			e, err := v.backend.Stat(ctx, ".")
			if err != nil {
				return lookupResult{}, mapBackendError(err)
			}
			e.Name = ""
			e.Size = 0
			e.IsDir = true
			v.rememberEntryAt(".", e, epoch)
			return lookupResult{actual: ".", entry: e, seq: v.renameSeq.Load()}, nil
		})
		if err != nil {
			return "", Entry{}, false, 0, v.mapClosedError(err)
		}
		return ".", res.entry, res.cached, res.seq, nil
	}
	if e, ok := v.sessionEntry(rel); ok {
		return rel, e, false, v.renameSeq.Load(), nil
	}
	if e, ok, activeRename := v.cachedAttrObserved(rel); ok {
		return rel, e, !activeRename, v.renameSeq.Load(), nil
	}
	flightEpoch := v.metaEpochValue()
	res, err, _ := v.statGroup.Do(lookupFlightKey(flightEpoch, rel), func() (lookupResult, error) {
		resultAt := func(actual string, entry Entry, cached bool, seq uint64) lookupResult {
			return lookupResult{actual: actual, entry: entry, cached: cached, seq: seq}
		}
		result := func(actual string, entry Entry, cached bool) lookupResult {
			return resultAt(actual, entry, cached, v.renameSeq.Load())
		}
		if e, ok := v.sessionEntry(rel); ok {
			return result(rel, e, false), nil
		}
		if e, ok, activeRename := v.cachedAttrObserved(rel); ok {
			return result(rel, e, !activeRename), nil
		}
		epoch := v.metaEpochValue()
		parent := stdpath.Dir(rel)
		if parent == "." || parent == "/" {
			parent = "."
		}
		base := stdpath.Base(rel)
		parentActual := "."
		parentKnown := true
		if parent != "." {
			pa, pe, perr := v.lookup(ctx, parent)
			switch {
			case perr == nil && pe.IsDir:
				parentActual = pa
			case perr == nil:
				return lookupResult{}, os.ErrNotExist
			case errors.Is(perr, os.ErrNotExist):
				parentKnown = false
			default:
				return lookupResult{}, perr
			}
		}

		// Resolve the leaf through the canonical parent listing. This is the
		// only reliable source of the real spelling on case-insensitive
		// backends: backend.Stat may accept a differently-cased alias and
		// return the requested spelling instead of the stored one. Canonical
		// keys are essential because write sessions, metadata caches and
		// range-cache blocks are all keyed by path.
		var listErr error
		if parentKnown {
			if !v.hasActiveWriteSessionsInDir(parentActual) {
				if candidate, ok, activeRename := v.cachedDirCandidateObserved(parentActual, base); ok {
					if candidate.IsDir {
						candidate.Size = 0
					}
					actual := relFromParts(parentActual, candidate.Name)
					v.rememberEntryAt(actual, candidate, epoch)
					return result(actual, candidate, !activeRename), nil
				}
			}
			entries, listCached, listSeq, derr := v.listDirSourced(ctx, parentActual)
			if derr == nil {
				var folded *Entry
				for _, candidate := range entries {
					if candidate.Name != base {
						if folded == nil && strings.EqualFold(candidate.Name, base) {
							c := candidate
							folded = &c
						}
						continue
					}
					if candidate.IsDir {
						candidate.Size = 0
					}
					actual := relFromParts(parentActual, candidate.Name)
					v.rememberEntryAt(actual, candidate, epoch)
					return resultAt(actual, candidate, listCached, listSeq), nil
				}
				if folded != nil {
					if folded.IsDir {
						folded.Size = 0
					}
					actual := relFromParts(parentActual, folded.Name)
					v.rememberEntryAt(actual, *folded, epoch)
					return resultAt(actual, *folded, listCached, listSeq), nil
				}
			} else {
				listErr = derr
			}
		}

		// Fallback for drivers that can stat an object not returned by their
		// parent listing (or whose listing failed). Use the entry's own name
		// when it carries a different spelling.
		statSeq := v.renameSeq.Load()
		e, serr := v.backend.Stat(ctx, rel)
		if serr == nil {
			if e.IsDir {
				e.Size = 0
			}
			actual := rel
			if parentKnown && e.Name != "" && e.Name != base && strings.EqualFold(e.Name, base) {
				actual = relFromParts(parentActual, e.Name)
			}
			v.rememberEntryAt(actual, e, epoch)
			return resultAt(actual, e, false, statSeq), nil
		}
		if !errors.Is(serr, os.ErrNotExist) {
			return lookupResult{}, mapBackendError(serr)
		}
		if listErr != nil && !errors.Is(listErr, os.ErrNotExist) {
			return lookupResult{}, mapBackendError(listErr)
		}
		return lookupResult{}, os.ErrNotExist
	})
	if err != nil {
		return "", Entry{}, false, 0, v.mapClosedError(err)
	}
	return res.actual, res.entry, res.cached, res.seq, nil
}

type fileInfo struct {
	entry    Entry
	readOnly bool
	path     string
}

func (f *fileInfo) Name() string { return f.entry.Name }
func (f *fileInfo) Size() int64 {
	if f.entry.IsDir {
		return 0
	}
	return f.entry.Size
}
func (f *fileInfo) Mode() os.FileMode {
	if f.entry.IsDir {
		if f.readOnly {
			return os.ModeDir | 0555
		}
		return os.ModeDir | 0777
	}
	if f.readOnly {
		return 0444
	}
	return 0666
}
func (f *fileInfo) ModTime() time.Time { return f.entry.ModTime }
func (f *fileInfo) IsDir() bool        { return f.entry.IsDir }
func (f *fileInfo) Sys() any           { return nil }

func fileIDHash(s string) uint64 {
	// FNV-1a without allocating a hash.Hash64 for every directory entry.
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	return h
}

func (f *fileInfo) FileID() uint64 {
	if f.entry.ID != "" {
		return fileIDHash(f.entry.ID)
	}
	return fileIDHash(f.path)
}

var _ os.FileInfo = (*fileInfo)(nil)

func (v *VFS) infoFor(rel string, e Entry) os.FileInfo {
	return &fileInfo{entry: e, readOnly: v.readOnly(), path: rel}
}

// Stat implements gofs.FileSystem.
func (v *VFS) Stat(name string) (os.FileInfo, error) {
	rel, err := cleanRel(name)
	if err != nil {
		return nil, err
	}
	actual, e, err := v.lookup(v.ctx, rel)
	if err != nil {
		return nil, err
	}
	return v.infoFor(actual, e), nil
}

type writeSession struct {
	v         *VFS
	rel       string
	f         *os.File
	path      string
	refs      atomic.Int32
	dirty     bool
	discarded bool
	writeSeq  uint64
	syncedSeq uint64
	mu        sync.Mutex
	flushMu   sync.Mutex
}

// sync uploads the current staging file snapshot to the backend. It owns
// flushMu so concurrent Sync/Close calls do not interleave, but only holds
// s.mu while taking a snapshot or updating flags; network I/O runs without
// s.mu so metadata lookups and directory listings do not stall behind an
// upload. Callers must hold writeMu (shared or exclusive) so the session
// cannot be renamed or discarded while its path is being uploaded.
func (s *writeSession) sync() error {
	ctx := context.Background()
	if s.v != nil {
		ctx = s.v.ctx
	}
	return s.syncContext(ctx)
}

func (s *writeSession) syncContext(ctx context.Context) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	if s.discarded {
		s.mu.Unlock()
		return nil
	}
	if s.f == nil {
		s.mu.Unlock()
		if !s.dirty {
			// A clean session retired by VFS.Close or a retry has no staging
			// file left; syncing it again is an already-flushed no-op.
			return nil
		}
		return os.ErrClosed
	}
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	f := s.f
	rel := s.rel
	seq := s.writeSeq
	s.mu.Unlock()
	if err := f.Sync(); err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	reader := io.NewSectionReader(f, 0, size)
	if err := s.v.backend.Create(ctx, rel, reader, size, time.Now(), true); err != nil {
		return mapBackendError(err)
	}
	s.mu.Lock()
	if seq > s.syncedSeq {
		s.syncedSeq = seq
	}
	if s.writeSeq == seq {
		s.dirty = false
	}
	s.mu.Unlock()
	s.v.afterMutationWrite(rel, size)
	return nil
}

func (v *VFS) afterMutationWrite(rel string, size int64) {
	v.metaMu.Lock()
	v.metaEpoch++
	v.fileEpoch[rel]++
	// Update the cached entry in place with a temporary-style object: it is
	// enough for the next Stat to see the new size and Open to get a fresh
	// handle. Directory caches are invalidated so listings reload.
	if a, ok := v.attrs[rel]; ok {
		a.entry.Size = size
		a.entry.ModTime = time.Now()
		a.expires = time.Now().Add(v.opts.AttrTimeout)
		v.attrs[rel] = a
	}
	parent := stdpath.Dir(rel)
	if parent == "/" {
		parent = "."
	}
	delete(v.dirs, parent)
	delete(v.attrs, parent)
	delete(v.attrs, ".")
	if len(v.fileEpoch) > 4096 {
		// File epochs exist only to detect opens racing an upload. Bound the
		// map on very long-lived mounts; bumping namespaceEpoch makes any
		// in-flight write open retry against the cleared map.
		clear(v.fileEpoch)
		v.namespaceEpoch++
		v.lastFileEpochPrune = time.Now()
	}
	v.metaMu.Unlock()
	v.invalidateRangeCachePath(rel)
}

func (v *VFS) invalidateRangeCachePath(rel string) {
	v.cacheKeyMu.Lock()
	if v.cacheKeyActive[rel] == 0 {
		delete(v.cacheKeys, rel)
	}
	v.cacheKeyMu.Unlock()
	if v.rangeCache != nil {
		v.rangeCache.Invalidate(rel)
	}
}

func (v *VFS) trimUnknownRangeCache(rel string, size int64) {
	if v.rangeCache != nil {
		v.rangeCache.TrimBlocksToSize(rel, size)
	}
}

var errWriteOpenStale = errors.New("mount: file changed while opening for write")

type writeOpenRequest struct {
	rel         string
	entry       Entry
	materialize bool
	namespace   uint64
	exclusive   bool
	create      bool
}

// acquireWrite returns the staging session for rel, creating and (when
// materialize is true) filling a new one when none exists. Materialization can
// perform a large backend read, so it runs outside writeMu: unrelated metadata
// queries/reads and even writes to other paths proceed concurrently. A per-path
// opening marker coalesces concurrent writers, and namespace/file version
// tokens detect a Remove/Rename/upload of this path while it is being filled.
func (v *VFS) acquireWrite(req writeOpenRequest) (*writeSession, error) {
	rel := req.rel
	const maxAttempts = 6
	for attempt := 0; attempt < maxAttempts; attempt++ {
		v.writeMu.Lock()
		if v.aliasCleanupReservedLocked(rel) {
			v.writeMu.Unlock()
			return nil, os.ErrNotExist
		}
		if s := v.writes[rel]; s != nil {
			if v.writeOpenToken(rel).namespace != req.namespace {
				v.writeMu.Unlock()
				return nil, errWriteOpenStale
			}
			if req.exclusive {
				v.writeMu.Unlock()
				return nil, os.ErrExist
			}
			s.refs.Add(1)
			v.writeMu.Unlock()
			return s, nil
		}
		if p := v.opening[rel]; p != nil {
			done := p.done
			v.writeMu.Unlock()
			if hook := v.testHookBeforeOpeningWait; hook != nil {
				hook()
			}
			select {
			case <-done:
				continue
			case <-v.ctx.Done():
				if v.closed.Load() {
					return nil, os.ErrClosed
				}
				return nil, v.ctx.Err()
			}
		}
		p := &pendingWriteOpen{done: make(chan struct{})}
		v.opening[rel] = p
		token := v.writeOpenToken(rel)
		if token.namespace != req.namespace {
			delete(v.opening, rel)
			close(p.done)
			v.writeMu.Unlock()
			return nil, errWriteOpenStale
		}
		v.writeMu.Unlock()

		abandon := func() {
			v.writeMu.Lock()
			if v.opening[rel] == p {
				delete(v.opening, rel)
			}
			close(p.done)
			v.writeMu.Unlock()
		}
		// Revalidate the leaf after reserving the opener. OpenFile's lookup
		// happened before the reservation, and another writer may have
		// uploaded a different size in between.
		if _, exists := v.sessionEntry(rel); exists {
			abandon()
			return nil, errWriteOpenStale
		}
		if hook := v.testHookBeforeWriteRevalidate; hook != nil {
			hook()
		}
		actual, fresh, lookupErr := v.lookup(v.ctx, rel)
		_, sessionExists := v.sessionEntry(rel)
		var entry Entry
		missing := false
		switch {
		case sessionExists:
			abandon()
			return nil, errWriteOpenStale
		case lookupErr != nil && errors.Is(lookupErr, os.ErrNotExist):
			if !req.create {
				// The file existed at OpenFile's lookup but was removed while
				// we waited for the opener reservation. Retry the whole open
				// so O_CREATE/O_EXCL flags are evaluated against fresh state.
				abandon()
				return nil, errWriteOpenStale
			}
			entry = req.entry
			missing = true
		case lookupErr != nil:
			abandon()
			if v.closed.Load() {
				return nil, os.ErrClosed
			}
			return nil, lookupErr
		case fresh.IsDir:
			abandon()
			// A directory appeared where OpenFile expected a file (or a
			// missing path). Retry the whole open so directory/O_EXCL rules
			// are evaluated by openFileRel again.
			return nil, errWriteOpenStale
		case actual != rel:
			abandon()
			return nil, errWriteOpenStale
		case req.create && req.exclusive:
			// The file appeared after OpenFile saw it missing.
			abandon()
			return nil, os.ErrExist
		default:
			entry = fresh
		}
		if nowToken := v.writeOpenToken(rel); nowToken != token {
			abandon()
			return nil, errWriteOpenStale
		} else {
			token = nowToken
		}
		if hook := v.testHookBeforeWriteSession; hook != nil {
			hook()
		}

		s, err := v.createWriteSession(rel, entry, req.materialize, missing)

		v.writeMu.Lock()
		if v.opening[rel] == p {
			delete(v.opening, rel)
		}
		if err == nil {
			switch {
			case v.closed.Load():
				v.discardSessionLocked(s)
				s = nil
				err = os.ErrClosed
			case !v.writeOpenTokenCurrent(rel, token):
				v.discardSessionLocked(s)
				s = nil
				err = errWriteOpenStale
			default:
				if existing := v.writes[rel]; existing != nil {
					v.discardSessionLocked(s)
					s = nil
					if req.exclusive {
						err = os.ErrExist
					} else {
						existing.refs.Add(1)
					}
					close(p.done)
					v.writeMu.Unlock()
					if err == nil {
						return existing, nil
					}
					return nil, err
				}
				v.writes[rel] = s
				v.publishWriteViewLocked()
			}
		} else if v.closed.Load() {
			// A concurrent Close canceled the backend context while
			// materializing; report closure rather than context.Canceled.
			err = os.ErrClosed
		}
		close(p.done)
		v.writeMu.Unlock()
		if err == nil {
			return s, nil
		}
		if errors.Is(err, errWriteOpenStale) {
			// Let OpenFile redo its existence/flag checks against the new
			// namespace state; this may now find a session installed by a
			// concurrent rename or another writer.
			return nil, err
		}
		return nil, err
	}
	return nil, errors.New("mount: file kept changing while opening for write")
}

func (v *VFS) createWriteSession(rel string, e Entry, materialize, dirty bool) (*writeSession, error) {
	base := v.opts.CacheDir
	if base == "" {
		base = os.TempDir()
	}
	writeDir := stdpath.Join(base, "openlist-vfs-writes")
	if err := os.MkdirAll(writeDir, 0o700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(rel))
	// CreateTemp uses O_EXCL with a random suffix, so every live session has
	// a unique staging pathname even when a renamed path is reopened in the
	// same clock tick or another VFS shares the cache directory.
	f, err := os.CreateTemp(writeDir, hex.EncodeToString(sum[:])+"-*.tmp")
	if err != nil {
		return nil, err
	}
	tmpPath := f.Name()
	cleanup := func(err error) (*writeSession, error) {
		_ = f.Close()
		v.cleanupStagingPath(tmpPath)
		return nil, err
	}
	if materialize {
		if err := v.materialize(rel, e, f); err != nil {
			return cleanup(err)
		}
	}
	s := &writeSession{v: v, rel: rel, f: f, path: tmpPath, dirty: dirty, writeSeq: 1}
	s.refs.Store(1)
	return s, nil
}

func (v *VFS) materialize(rel string, e Entry, dst *os.File) error {
	size := e.Size
	if size < 0 {
		return v.materializeUnknownSize(rel, dst)
	}
	if size == 0 {
		return nil
	}
	buf := make([]byte, 1<<20)
	var off int64
	for off < size {
		n := int(min(int64(len(buf)), size-off))
		got, err := v.readAt(v.ctx, rel, e, off, buf[:n], nil)
		if got > 0 {
			if _, werr := dst.WriteAt(buf[:got], off); werr != nil {
				return werr
			}
			off += int64(got)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if got == 0 {
			if err == nil {
				return io.ErrUnexpectedEOF
			}
			break
		}
	}
	if off != size {
		return fmt.Errorf("mount: short cache materialization for %s: got %d of %d bytes", rel, off, size)
	}
	_, err := dst.Seek(0, io.SeekStart)
	return err
}

// materializeUnknownSize copies a source whose metadata reports size -1 until
// the backend reaches EOF. Using the normal fixed-size loop would leave the
// staging file empty and let a partial overwrite silently drop the old tail.
func (v *VFS) materializeUnknownSize(rel string, dst *os.File) error {
	_, err := v.scanUnknownSize(rel, func(off int64, p []byte) error {
		_, werr := dst.WriteAt(p, off)
		return werr
	})
	if err != nil {
		return err
	}
	_, err = dst.Seek(0, io.SeekStart)
	return err
}

func isRangeNotSatisfiable(err error) bool {
	var statusErr olnet.HttpStatusCodeError
	if errors.As(err, &statusErr) {
		return statusErr == http.StatusRequestedRangeNotSatisfiable
	}
	return err != nil && httpStatusFromErrorText(err.Error()) == http.StatusRequestedRangeNotSatisfiable
}

// scanUnknownSize reads an unknown-size object to backend EOF, optionally
// invoking write for each chunk, and returns the number of bytes observed.
func (v *VFS) scanUnknownSize(rel string, write func(off int64, p []byte) error) (int64, error) {
	buf := make([]byte, unknownScanBufferSize(v.opts.ReadChunkSize, v.opts.ReadAhead))
	var off int64
	for {
		rc, err := v.backend.OpenRange(v.ctx, rel, off, int64(len(buf)))
		if err != nil {
			if errors.Is(err, io.EOF) || isRangeNotSatisfiable(err) {
				break
			}
			return 0, v.mapClosedError(err)
		}
		n, rerr := io.ReadFull(rc, buf)
		cerr := rc.Close()
		if n > 0 {
			if write != nil {
				if werr := write(off, buf[:n]); werr != nil {
					return 0, v.mapClosedError(werr)
				}
			}
			off += int64(n)
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
				return 0, v.mapClosedError(rerr)
			}
			if cerr != nil {
				return 0, v.mapClosedError(cerr)
			}
			break
		}
		if cerr != nil {
			return 0, v.mapClosedError(cerr)
		}
		if n == 0 {
			break
		}
	}
	return off, nil
}

func unknownScanBufferSize(chunk, ahead int64) int64 {
	const (
		initial = int64(1 << 20)
		maxSize = int64(32 << 20)
	)
	size := initial
	if chunk > size {
		if chunk >= maxSize {
			return maxSize
		}
		size = chunk
	}
	if ahead > 0 {
		if ahead >= maxSize-size {
			return maxSize
		}
		size += ahead
	}
	return size
}

type directReadBuf struct {
	mu   sync.Mutex
	off  int64
	data []byte
}

func (v *VFS) rangeRead(ctx context.Context, rel string, size, off int64, p []byte, direct *directReadBuf, unknownSize bool) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if size >= 0 {
		if off >= size {
			return 0, io.EOF
		}
		if int64(len(p)) > size-off {
			p = p[:size-off]
		}
	}
	if v.rangeCache != nil {
		fetch := func(fctx context.Context, fo, fl int64) (io.ReadCloser, error) {
			rc, ferr := v.backend.OpenRange(fctx, rel, fo, fl)
			if ferr != nil && isRangeNotSatisfiable(ferr) {
				return io.NopCloser(strings.NewReader("")), nil
			}
			return rc, ferr
		}
		readAhead := v.opts.ReadAhead
		if unknownSize {
			// With no known EOF, block-level read-ahead would repeatedly fetch
			// blocks past the final short block and never cache them.
			readAhead = 0
		}
		readAhead = effectiveReadAhead(v.opts.ReadChunkSize, readAhead, v.opts.ReadChunkSizeLimit)
		hash := rangeCacheKeyHash(rel)
		v.beginRangeCacheRead(rel)
		n, err := v.rangeCache.ReadAtHash(v.ctx, hash, size, off, p, fetch, readAhead)
		v.endRangeCacheReadHash(rel, hash)
		if err != nil && errors.Is(err, io.EOF) && n == len(p) {
			err = nil
		}
		return n, err
	}
	if direct == nil {
		// Materializing an existing file in a non-full cache mode needs no
		// persistent buffer; fetch just the requested region.
		return v.fetchDirect(rel, size, off, p, nil)
	}
	direct.mu.Lock()
	defer direct.mu.Unlock()
	if direct.data != nil && off >= direct.off && off+int64(len(p)) <= direct.off+int64(len(direct.data)) {
		n := copy(p, direct.data[off-direct.off:])
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	window := int64(len(p))
	if v.opts.ReadChunkSize > window {
		window = v.opts.ReadChunkSize
	}
	if v.opts.ReadAhead > 0 {
		window += v.opts.ReadAhead
	}
	if limit := v.opts.ReadChunkSizeLimit; limit > 0 && window > limit {
		window = limit
	}
	if buffer := v.opts.BufferSize; buffer > 0 {
		if window > buffer {
			window = buffer
		}
	} else if chunk := v.opts.ReadChunkSize; chunk > 0 && window > chunk {
		// --buffer-size=0 means "use the read chunk size" for the direct
		// window (rather than leaving the read-ahead added below unbounded).
		window = chunk
	}
	if int64(len(p)) > window {
		window = int64(len(p))
	}
	if size >= 0 && window > size-off {
		window = size - off
	}
	if window > math.MaxInt32 {
		window = math.MaxInt32
	}
	buf := make([]byte, int(window))
	n, err := v.fetchDirect(rel, size, off, buf, nil)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if n == 0 {
		return 0, err
	}
	direct.off = off
	direct.data = buf[:n]
	got := copy(p, direct.data)
	if got < len(p) {
		return got, io.EOF
	}
	return got, nil
}

// effectiveReadAhead keeps the block plus read-ahead window within the
// configured limit. The range-cache block size itself is fixed at
// ReadChunkSize; this limit bounds the total in-flight read-ahead window.
func effectiveReadAhead(chunkSize, readAhead, limit int64) int64 {
	if limit > 0 {
		if maxAhead := limit - chunkSize; maxAhead < readAhead {
			readAhead = maxAhead
		}
	}
	if readAhead < 0 {
		return 0
	}
	return readAhead
}

func (v *VFS) fetchDirect(rel string, size, off int64, p []byte, direct *directReadBuf) (int, error) {
	length := int64(len(p))
	if size >= 0 && length > size-off {
		length = size - off
	}
	rc, err := v.backend.OpenRange(v.ctx, rel, off, length)
	if err != nil {
		if isRangeNotSatisfiable(err) {
			return 0, io.EOF
		}
		return 0, mapBackendError(err)
	}
	defer rc.Close()
	n, err := io.ReadFull(rc, p[:length])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return n, err
	}
	if int64(n) < int64(len(p)) {
		// Caller may have had p truncated to available bytes above.
		return n, io.EOF
	}
	return n, nil
}

// beginRangeCacheRead pins rel in cacheKeys for the duration of a range read
// so concurrent pruning cannot drop its subtree invalidation coverage before
// blocks are admitted. It also periodically drops paths whose range-cache key
// state is gone and that have no active read.
func (v *VFS) beginRangeCacheRead(rel string) {
	if v.rangeCache == nil {
		return
	}
	v.cacheKeyMu.Lock()
	v.cacheKeys[rel] = struct{}{}
	v.cacheKeyActive[rel]++
	v.pruneRangeCacheKeysLocked(rel)
	v.cacheKeyMu.Unlock()
}

// endRangeCacheRead releases the active-read pin. If the key state survived
// the read it remains tracked for later subtree invalidation; otherwise the
// path is dropped (a future read will re-add it).
func (v *VFS) endRangeCacheRead(rel string) {
	v.endRangeCacheReadHash(rel, rangeCacheKeyHash(rel))
}

func (v *VFS) endRangeCacheReadHash(rel, hash string) {
	if v.rangeCache == nil {
		return
	}
	v.cacheKeyMu.Lock()
	if n := v.cacheKeyActive[rel]; n <= 1 {
		delete(v.cacheKeyActive, rel)
		if v.rangeCache.HasKeyHash(hash) {
			v.cacheKeys[rel] = struct{}{}
		} else {
			delete(v.cacheKeys, rel)
		}
	} else {
		v.cacheKeyActive[rel] = n - 1
	}
	v.pruneRangeCacheKeysLocked(rel)
	v.cacheKeyMu.Unlock()
}

func (v *VFS) pruneRangeCacheKeysLocked(keep string) {
	if v.cacheKeyPruneAt < 64 {
		v.cacheKeyPruneAt = 64
	}
	if len(v.cacheKeys) >= v.cacheKeyPruneAt {
		for key := range v.cacheKeys {
			if key == keep || v.cacheKeyActive[key] > 0 {
				continue
			}
			if !v.rangeCache.HasKey(key) {
				delete(v.cacheKeys, key)
			}
		}
		v.cacheKeyPruneAt = len(v.cacheKeys) * 2
		if v.cacheKeyPruneAt < 64 {
			v.cacheKeyPruneAt = 64
		}
	}
	if v.unknownIdentPruneAt < 64 {
		v.unknownIdentPruneAt = 64
	}
	if v.rangeCache != nil && len(v.unknownRangeIdent) >= v.unknownIdentPruneAt {
		for key := range v.unknownRangeIdent {
			if key == keep || v.cacheKeyActive[key] > 0 {
				continue
			}
			if !v.rangeCache.HasKeyHash(rangeCacheKeyHash(key)) {
				delete(v.unknownRangeIdent, key)
			}
		}
		v.unknownIdentPruneAt = len(v.unknownRangeIdent) * 2
		if v.unknownIdentPruneAt < 64 {
			v.unknownIdentPruneAt = 64
		}
	}
}

type unknownRangeIdentity struct {
	id      string
	name    string
	modTime int64
	isDir   bool
}

// noteUnknownRangeIdentity invalidates unknown-size cache blocks only when
// the observed object identity at rel actually changed. Opening another
// handle for the same object can then keep reusing cached blocks.
func (v *VFS) noteUnknownRangeIdentity(rel string, e Entry) {
	if v.rangeCache == nil {
		return
	}
	ident := unknownRangeIdentity{id: e.ID, name: e.Name, modTime: e.ModTime.UnixNano(), isDir: e.IsDir}
	v.cacheKeyMu.Lock()
	if v.unknownRangeIdent == nil {
		v.unknownRangeIdent = make(map[string]unknownRangeIdentity)
	}
	old, seen := v.unknownRangeIdent[rel]
	changed := seen && old != ident
	v.unknownRangeIdent[rel] = ident
	if changed {
		if v.cacheKeyActive[rel] == 0 {
			delete(v.cacheKeys, rel)
		}
		v.rangeCache.Invalidate(rel)
	}
	v.pruneRangeCacheKeysLocked(rel)
	v.cacheKeyMu.Unlock()
}

func (v *VFS) readAt(ctx context.Context, rel string, e Entry, off int64, p []byte, direct *directReadBuf) (int, error) {
	if off < 0 {
		return 0, invalidOperation("mount: negative read offset %d", off)
	}
	size := e.Size
	unknownSize := size < 0
	if size < 0 {
		size = math.MaxInt64
	}
	return v.rangeRead(ctx, rel, size, off, p, direct, unknownSize)
}

type vfsFile struct {
	v       *VFS
	rel     string
	entry   Entry
	info    os.FileInfo
	dir     bool
	dirEnts []os.FileInfo
	dirPos  int
	dirRead bool
	dirDone bool

	mu     sync.Mutex
	off    int64
	closed bool

	allowRead            bool
	allowWrite           bool
	appendMode           bool
	session              *writeSession
	direct               directReadBuf
	metaEpoch            uint64
	metaRefreshDeadline  time.Time
	renameGen            uint64
	renameObservedCached bool
	sizeDiscovered       bool
	discoveredID         string
	discoveredName       string
	discoveredModTime    time.Time
	sizeDiscoveredAt     time.Time
	sizeRevalidateDelay  time.Duration
}

func (f *vfsFile) failClosed() error {
	if f.closed || f.v.closed.Load() {
		return os.ErrClosed
	}
	return nil
}

func (v *VFS) OpenFile(name string, flag int, perm os.FileMode) (File, error) {
	if v.closed.Load() {
		return nil, os.ErrClosed
	}
	rel, err := cleanRel(name)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 6; attempt++ {
		f, err := v.openFileRel(rel, flag, perm)
		if v.closed.Load() {
			if f != nil {
				_ = f.Close()
			}
			if err == nil || errors.Is(err, errWriteOpenStale) ||
				errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrClosed) {
				return nil, os.ErrClosed
			}
			return nil, err
		}
		if errors.Is(err, errWriteOpenStale) {
			continue
		}
		return f, err
	}
	if v.closed.Load() {
		return nil, os.ErrClosed
	}
	return nil, errors.New("mount: file kept changing while opening")
}

func (v *VFS) openFileRel(rel string, flag int, perm os.FileMode) (File, error) {
	if v.closed.Load() {
		return nil, os.ErrClosed
	}
	accessMode := flag & (os.O_WRONLY | os.O_RDWR)
	if accessMode == (os.O_WRONLY | os.O_RDWR) {
		return nil, invalidOperation("invalid access mode %#x", accessMode)
	}
	openNamespace := v.writeOpenNamespaceEpoch()
	lookupEpoch := v.metaEpochValue()
	preSeq := v.renameSeq.Load()
	preSeqActive := v.renameActive.Load()
	if state := v.renameState.Load(); state != nil {
		preSeq = state.seq
		preSeqActive = state.active
	}
	wasRenameActive := preSeqActive
	actual, e, cacheHit, observedAtSeq, err := v.lookupSourced(v.ctx, rel)
	observedSeq := v.renameSeq.Load()
	observedInFlight := wasRenameActive || v.renameActive.Load() || observedSeq != preSeq
	observedCached := err == nil && cacheHit
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	exists := err == nil
	if !exists && errors.Is(err, os.ErrNotExist) && flag&os.O_CREATE != 0 {
		actual, err = v.canonicalNewRel(v.ctx, rel)
		if err != nil {
			return nil, err
		}
	}
	if exists && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 {
		return nil, os.ErrExist
	}
	if !exists && flag&os.O_CREATE == 0 {
		return nil, os.ErrNotExist
	}
	creating := !exists && flag&os.O_CREATE != 0
	allowRead := accessMode != os.O_WRONLY
	allowWrite := accessMode == os.O_WRONLY || accessMode == os.O_RDWR
	if exists && e.IsDir {
		entries, derr := v.listDir(v.ctx, actual)
		if derr != nil {
			return nil, derr
		}
		infos := make([]os.FileInfo, 0, len(entries))
		for _, child := range entries {
			childRel := relFromParts(actual, child.Name)
			infos = append(infos, v.infoFor(childRel, child))
		}
		sort.Slice(infos, func(i, j int) bool { return strings.ToLower(infos[i].Name()) < strings.ToLower(infos[j].Name()) })
		return v.trackFileHandle(&vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), dir: true, dirEnts: infos, allowRead: allowRead}, lookupEpoch, preSeq, observedSeq, observedAtSeq, observedInFlight, observedCached, preSeqActive), nil
	}
	needsSession := allowWrite || creating || flag&os.O_TRUNC != 0
	if needsSession && v.readOnly() {
		return nil, os.ErrPermission
	}
	if !exists {
		e = Entry{Name: stdpath.Base(actual), ModTime: time.Now()}
	}
	if needsSession {
		s, aerr := v.acquireWrite(writeOpenRequest{
			rel:         actual,
			entry:       e,
			materialize: flag&os.O_TRUNC == 0,
			namespace:   openNamespace,
			exclusive:   creating && flag&os.O_EXCL != 0,
			create:      creating,
		})
		if aerr != nil {
			return nil, aerr
		}
		if flag&os.O_TRUNC != 0 {
			v.lifeMu.RLock()
			s.mu.Lock()
			var err error
			if s.f == nil {
				err = os.ErrClosed
			} else {
				err = s.f.Truncate(0)
			}
			if err != nil {
				s.mu.Unlock()
				v.lifeMu.RUnlock()
				v.releaseWrite(s, false)
				return nil, err
			}
			s.dirty = true
			s.writeSeq++
			s.mu.Unlock()
			v.lifeMu.RUnlock()
		}
		info := v.infoFor(actual, e)
		if !exists {
			info = &fileInfo{entry: Entry{Name: e.Name, ModTime: e.ModTime}, readOnly: false, path: actual}
		}
		return v.trackFileHandle(&vfsFile{v: v, rel: actual, entry: e, info: info, allowRead: allowRead, allowWrite: allowWrite, appendMode: flag&os.O_APPEND != 0, session: s}, lookupEpoch, preSeq, observedSeq, observedAtSeq, observedInFlight, observedCached, preSeqActive), nil
	}
	info := v.infoFor(actual, e)
	var activeSession *writeSession
	if _, ok := v.sessionEntry(actual); ok {
		activeSession = v.retainWriteSession(actual)
	}
	if s := activeSession; s != nil {
		s.mu.Lock()
		var st os.FileInfo
		serr := os.ErrClosed
		if s.f != nil {
			st, serr = s.f.Stat()
		}
		s.mu.Unlock()
		if serr == nil {
			live := Entry{Name: stdpath.Base(actual), Size: st.Size(), ModTime: st.ModTime()}
			return v.trackFileHandle(&vfsFile{v: v, rel: actual, entry: live, info: v.infoFor(actual, live), allowRead: allowRead, allowWrite: false, session: s}, lookupEpoch, preSeq, observedSeq, observedAtSeq, observedInFlight, observedCached, preSeqActive), nil
		}
		_ = v.releaseWrite(s, false)
	}
	finalEpoch := v.metaEpochValue()
	deadline := v.attrExpiry(actual)
	if finalEpoch != lookupEpoch {
		// A mutation overlapped the open lookup; require the first read to
		// refresh instead of trusting a possibly old entry for a full TTL.
		deadline = time.Time{}
	}
	if e.Size < 0 {
		if !cacheHit && finalEpoch == lookupEpoch {
			// Only a fresh observation at the current epoch may publish the
			// unknown-size identity; a stale cached open must not roll it back.
			v.noteUnknownRangeIdentity(actual, e)
		} else {
			// Cached unknown-size metadata may be newer than the identity
			// recorded by an older OpenFile; reconcile it so stale blocks are
			// invalidated instead of being served forever.
			v.noteUnknownRangeIdentity(actual, e)
		}
	}
	return v.trackFileHandle(&vfsFile{v: v, rel: actual, entry: e, info: info, allowRead: allowRead, allowWrite: false,
		metaEpoch: finalEpoch, metaRefreshDeadline: deadline}, lookupEpoch, preSeq, observedSeq, observedAtSeq, observedInFlight, observedCached, preSeqActive), nil
}

func (v *VFS) lookupEntry(rel string) (Entry, error) {
	_, e, err := v.lookup(v.ctx, rel)
	return e, err
}

func (v *VFS) retainWriteSession(rel string) *writeSession {
	snap := v.writeSnapshot()
	if snap == nil {
		return nil
	}
	s := snap.byRel[rel]
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.discarded || s.f == nil {
		return nil
	}
	s.refs.Add(1)
	return s
}

type renameAlias struct {
	oldRel string
	newRel string
	seq    uint64
}

type renameState struct {
	seq    uint64
	active bool
	moving bool
}

const maxRenameAliasHistory = 4096

func (v *VFS) recordRenameAliasLocked(oldRel, newRel string, seq uint64) {
	if len(v.renameAliases) >= maxRenameAliasHistory {
		drop := len(v.renameAliases) - maxRenameAliasHistory + 1
		copy(v.renameAliases, v.renameAliases[drop:])
		v.renameAliases = v.renameAliases[:len(v.renameAliases)-drop]
	}
	v.renameAliases = append(v.renameAliases, renameAlias{oldRel: oldRel, newRel: newRel, seq: seq})
}

type renameTarget struct {
	oldActual string
	newRel    string
}

func sameObservedEntry(a, b Entry) bool {
	if a.IsDir != b.IsDir {
		return false
	}
	if a.ID != "" && b.ID != "" {
		return a.ID == b.ID
	}
	return a.Name == b.Name && a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

func sameObservedShape(a, b Entry) bool {
	return a.IsDir == b.IsDir && a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

func sameCachedObservation(a, b Entry) bool {
	if a.ID != "" && b.ID != "" && a.ID != b.ID {
		return false
	}
	return a.IsDir == b.IsDir && a.Name == b.Name && a.Size == b.Size && a.ModTime.Equal(b.ModTime)
}

func (f *vfsFile) rebindPathLocked(newRel string) {
	f.rel = newRel
	// Preserve observed size/ID/ModTime so a transient metadata failure after
	// the rename cannot turn the handle into an empty file; refresh will update
	// them when metadata becomes available again.
	f.entry.Name = stdpath.Base(newRel)
	f.entry.IsDir = f.dir
	if f.dir {
		f.entry.Size = 0
	}
	if f.sizeDiscovered {
		f.discoveredName = f.entry.Name
	}
	f.info = f.v.infoFor(newRel, f.entry)
	f.metaEpoch = 0
	f.metaRefreshDeadline = time.Time{}
	f.direct = directReadBuf{}
}

func (v *VFS) trackFileHandle(f *vfsFile, lookupEpoch, preSeq, observedSeq, observedAtSeq uint64, observedInFlight, observedCached, preSeqActive bool) *vfsFile {
	f.renameGen = observedSeq
	f.renameObservedCached = observedCached
	v.readMu.Lock()
	if v.readHandles == nil {
		v.readHandles = make(map[*vfsFile]struct{})
	}
	v.readHandles[f] = struct{}{}
	v.readMu.Unlock()
	if f.session != nil {
		return f
	}
	if !observedInFlight {
		if v.metaEpochValue() == lookupEpoch && v.renameSeq.Load() == observedSeq {
			return f
		}
	} else if rt := v.renameTarget.Load(); rt != nil {
		f.mu.Lock()
		rel := f.rel
		f.mu.Unlock()
		affected := rel == rt.oldActual || strings.HasPrefix(rel, rt.oldActual+"/")
		if !affected && v.metaEpochValue() == lookupEpoch && v.renameSeq.Load() == observedSeq {
			return f
		}
	}
	// Register first, then revalidate. If a rename started after lookup and
	// scanned handles before our registration, the alias chain below catches
	// us; if it scans later, it will rebind this registered handle itself.
	v.renameMu.Lock()
	defer v.renameMu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return f
	}
	_, current, lerr := v.lookup(v.ctx, f.rel)
	if lerr == nil {
		// A cached observation from before an in-flight rename belongs to the
		// old object even if a recreated occupant has identical metadata. A
		// fresh lookup matching the current object is the new occupant.
		oldView := observedCached || !sameObservedEntry(current, f.entry)
		lower, allowSame := observedAtSeq, false
		if oldView && observedInFlight {
			// Replays must start at the pre-lookup sequence so a rename that
			// completed during the lookup is not skipped.
			lower, allowSame = preSeq, preSeqActive
		}
		if newRel, ok := v.resolveRenameAliasesLocked(f.rel, lower, allowSame); ok {
			rebind := true
			if observedInFlight && !observedCached &&
				observedAtSeq == preSeq && preSeqActive {
				// A fresh observation overlapping the active rename is
				// ambiguous when the old path disappeared. Only follow the
				// same-sequence alias if the move target still looks like the
				// observed object rather than a recreated occupant.
				if _, target, terr := v.lookup(v.ctx, newRel); terr != nil || !sameObservedShape(target, f.entry) {
					rebind = false
				}
			}
			if rebind {
				f.rebindPathLocked(newRel)
			}
		}
	} else if errors.Is(lerr, os.ErrNotExist) {
		// The observed path disappeared. If any rename overlapped this lookup,
		// replay from before the lookup so all chained renames are followed.
		lateObservation := observedInFlight && observedAtSeq == observedSeq && observedAtSeq != preSeq
		lower, allowSame := observedAtSeq, false
		if observedInFlight && (observedCached || observedAtSeq == preSeq || lateObservation) {
			lower = preSeq
			allowSame = preSeqActive || lateObservation
		}
		if newRel, ok := v.resolveRenameAliasesLocked(f.rel, lower, allowSame); ok {
			rebind := true
			if observedInFlight && !observedCached &&
				((observedAtSeq == preSeq && preSeqActive) || lateObservation) {
				if _, target, terr := v.lookup(v.ctx, newRel); terr != nil || !sameObservedShape(target, f.entry) {
					rebind = false
				}
			}
			if rebind {
				f.rebindPathLocked(newRel)
			}
		}
	}
	return f
}

func (v *VFS) resolveRenameAliasesLocked(rel string, lookupGen uint64, allowSameSeq bool) (string, bool) {
	changed := false
	for step := 0; step < 32; step++ {
		bestIdx := -1
		for i, alias := range v.renameAliases {
			if alias.seq < lookupGen || (alias.seq == lookupGen && !allowSameSeq) {
				continue
			}
			if rel == alias.oldRel || strings.HasPrefix(rel, alias.oldRel+"/") {
				// Replay the earliest applicable rename, not the longest path:
				// a later rename of a recreated subpath belongs to the new
				// occupant, while earlier renames moved the observed object.
				if bestIdx == -1 || alias.seq < v.renameAliases[bestIdx].seq {
					bestIdx = i
				}
			}
		}
		if bestIdx == -1 {
			break
		}
		best := v.renameAliases[bestIdx]
		rel = best.newRel + strings.TrimPrefix(rel, best.oldRel)
		changed = true
		lookupGen = best.seq + 1
		allowSameSeq = true
	}
	return rel, changed
}

func (v *VFS) untrackFileHandle(f *vfsFile) {
	v.readMu.Lock()
	delete(v.readHandles, f)
	v.readMu.Unlock()
}

// rebindReadHandles makes open read handles follow a completed rename. It is
// called after writeMu is released so a reader waiting on writeMu.RLock while
// holding f.mu cannot deadlock with the rename.
func (v *VFS) rebindReadHandles(oldActual, newActual string, renameGen uint64) {
	prefix := oldActual + "/"
	v.readMu.Lock()
	defer v.readMu.Unlock()
	for f := range v.readHandles {
		f.mu.Lock()
		if !f.closed && (f.rel == oldActual || strings.HasPrefix(f.rel, prefix)) {
			rebind := f.renameGen < renameGen
			if f.renameGen == renameGen {
				// Cached pre-rename metadata belongs to the old object even
				// when a recreated occupant has matching metadata. A fresh
				// lookup that found the new occupant stays on the old path;
				// only a now-missing path implies it saw the moved object.
				if f.renameObservedCached {
					rebind = true
				} else if _, _, err := v.lookup(v.ctx, f.rel); err != nil && errors.Is(err, os.ErrNotExist) {
					rebind = true
				}
			}
			if rebind {
				f.rebindPathLocked(newActual + strings.TrimPrefix(f.rel, oldActual))
			}
		}
		f.mu.Unlock()
	}
}

type keyedWriteSession struct {
	key string
	s   *writeSession
}

// sessionsUnderLocked returns active staging sessions at rel and below it.
// The caller must hold v.writeMu.
func (v *VFS) sessionsUnderLocked(rel string) []keyedWriteSession {
	prefix := rel + "/"
	var out []keyedWriteSession
	for key, s := range v.writes {
		if key == rel || strings.HasPrefix(key, prefix) {
			out = append(out, keyedWriteSession{key: key, s: s})
		}
	}
	return out
}

// discardSessionLocked drops a staging file and makes its still-open handles
// inert: later Close calls must not upload it and resurrect a removed or
// rename-overwritten path. The caller must hold v.writeMu.
func (v *VFS) discardSessionLocked(s *writeSession) {
	s.mu.Lock()
	if s.f != nil {
		_ = s.f.Close()
		s.f = nil
	}
	if s.path != "" {
		v.cleanupStagingPath(s.path)
	}
	s.dirty = false
	s.discarded = true
	s.mu.Unlock()
	for key, current := range v.writes {
		if current == s {
			delete(v.writes, key)
		}
	}
}

// discardRenameTargetSessionLocked detaches a destination session whose file
// was overwritten by Rename. Open handles keep reading/writing the old staging
// file until their last reference closes, but the session is removed from the
// write map and will never upload or resurrect the old destination.
func (v *VFS) discardRenameTargetSessionLocked(s *writeSession) {
	s.mu.Lock()
	s.discarded = true
	s.dirty = false
	if s.refs.Load() <= 0 {
		if s.f != nil {
			_ = s.f.Close()
			s.f = nil
		}
		path := s.path
		s.mu.Unlock()
		if path != "" {
			v.cleanupStagingPath(path)
		}
	} else {
		if v.discardedWrites == nil {
			v.discardedWrites = make(map[*writeSession]struct{})
		}
		v.discardedWrites[s] = struct{}{}
		s.mu.Unlock()
	}
	for key, current := range v.writes {
		if current == s {
			delete(v.writes, key)
		}
	}
}

func (v *VFS) releaseWrite(s *writeSession, upload bool) error {
	var upErr error
	var attemptSeq uint64
	if upload {
		// Hold only a shared lock during the backend upload so reads and
		// metadata operations on other paths do not wait for network I/O.
		// Rename/Remove/Close take the exclusive lock and therefore still
		// serialize against this upload.
		v.writeMu.RLock()
		s.mu.Lock()
		attemptSeq = s.writeSeq
		s.mu.Unlock()
		upErr = s.sync()
		v.writeMu.RUnlock()
	}
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty && s.f == nil && !s.discarded {
		// VFS.Close retired an already-clean session and closed its staging
		// file; a late handle Close is a successful no-op, not an upload error.
		upErr = nil
	}
	if upload && upErr != nil && s.syncedSeq >= attemptSeq {
		// Another flush (for example a rename, VFS.Close, or a concurrent
		// Sync) persisted the version this attempt was uploading.
		upErr = nil
	}
	remaining := s.refs.Add(-1)
	if s.discarded {
		if remaining <= 0 {
			delete(v.discardedWrites, s)
			if s.f != nil {
				_ = s.f.Close()
				s.f = nil
			}
			if s.path != "" {
				v.cleanupStagingPath(s.path)
			}
		}
		return upErr
	}
	if remaining <= 0 {
		if s.dirty {
			// Keep the staging file and session (with zero active handles) so
			// that a later open/Sync can retry the upload. Windows' gofs Close
			// ignores the error returned here, so dropping the only copy would
			// silently lose writes. This also applies when upload is false
			// (a failed O_TRUNC or late reader attach): dirty data must never
			// be removed just because that path did not attempt an upload.
			if upload {
				flushErr := upErr
				if flushErr == nil {
					flushErr = errors.New("staging data changed during flush; upload incomplete")
				}
				log.Errorf("mount: upload of %s failed; staged data retained at %s for retry: %v", s.rel, s.path, flushErr)
				return flushErr
			}
			return nil
		}
		if s.f != nil {
			_ = s.f.Close()
			s.f = nil
		}
		v.cleanupStagingPath(s.path)
		if v.writes[s.rel] == s {
			delete(v.writes, s.rel)
			v.publishWriteViewLocked()
		}
	}
	return upErr
}

func (f *vfsFile) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	if f.dir {
		return 0, invalidOperation("mount: read on directory")
	}
	if !f.allowRead {
		return 0, os.ErrPermission
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := f.readAtLocked(p, f.off)
	if n > 0 {
		f.off += int64(n)
	}
	if errors.Is(err, io.EOF) && n > 0 {
		// os.File.Read returns data without EOF until the next call when it
		// exactly filled the buffer. For partial reads EOF is valid.
		return n, nil
	}
	return n, err
}

func (f *vfsFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	if f.dir {
		return 0, invalidOperation("mount: read on directory")
	}
	if !f.allowRead {
		return 0, os.ErrPermission
	}
	if off < 0 {
		return 0, invalidOperation("mount: negative read offset %d", off)
	}
	n, err := f.readAtLocked(p, off)
	if err == nil && f.session == nil && f.entry.Size >= 0 && n < len(p) && int64(len(p)) > f.entry.Size-off {
		err = io.EOF
	}
	return n, err
}

func (f *vfsFile) readAtLocked(p []byte, off int64) (int, error) {
	if f.session == nil {
		if !f.allowRead {
			return 0, os.ErrPermission
		}
		f.refreshReadMetadataLocked()
	}
	if f.session != nil {
		f.session.mu.Lock()
		defer f.session.mu.Unlock()
		if f.session.f == nil {
			return 0, os.ErrClosed
		}
		n, err := f.session.f.ReadAt(p, off)
		if err != nil {
			return n, f.v.mapClosedError(err)
		}
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	readEntry := f.entry
	if f.sizeDiscovered && readEntry.Size >= 0 {
		// The backend still reports unknown size; keep reads on the
		// unknown-size cache path so terminal-block revalidation and
		// same-identity growth detection remain active.
		readEntry.Size = -1
	}
	n, err := f.v.readAt(f.v.ctx, f.rel, readEntry, off, p, &f.direct)
	err = f.v.mapClosedError(err)
	readEnd := off + int64(n)
	if f.sizeDiscovered && ((n > 0 && readEnd > f.entry.Size) || (errors.Is(err, io.EOF) && (readEnd < f.entry.Size || n == 0))) {
		// A read crossed the previously discovered end, or reached EOF before
		// it: the object grew/shrank or was replaced in place. Drop the stale
		// length; Stat rescans. An ordinary data-bearing EOF exactly at the
		// discovered end keeps the length so EOF/Stat cycles do not rescan the
		// object; a zero-byte EOF probe still allows a following Stat to rescan
		// and detect in-place truncation.
		f.sizeDiscovered = false
		f.entry.Size = -1
		f.direct = directReadBuf{}
		f.info = f.v.infoFor(f.rel, f.entry)
		f.metaRefreshDeadline = time.Time{}
	}
	return n, err
}

// refreshReadMetadataLocked keeps a long-lived read handle coherent with
// uploads made through other handles. Without this, the handle would keep its
// original size forever and the direct-read window could serve overwritten
// bytes. The metadata cache makes this cheap once the TTL is active.
func (f *vfsFile) refreshReadMetadataLocked() {
	if f.session != nil || f.dir {
		return
	}
	if f.v.opts.AttrTimeout > 0 && time.Now().Before(f.metaRefreshDeadline) &&
		f.v.metaEpochValue() == f.metaEpoch {
		// Common cached-read fast path: metadata is still within its TTL and
		// no mutation happened since the last lookup. Still attach if another
		// handle opened a write session for this path.
		sessionEpoch := f.v.sessionEpoch.Load()
		if _, active := f.v.sessionEntry(f.rel); !active {
			// The epoch may have advanced and a session finished while we
			// checked the session table; only take the fast path if both are
			// still consistent after the session probe.
			if time.Now().Before(f.metaRefreshDeadline) && f.v.metaEpochValue() == f.metaEpoch &&
				f.v.sessionEpoch.Load() == sessionEpoch {
				return
			}
		}
	}
	epochBefore := f.v.metaEpochValue()
	actual, e, cacheHit, _, err := f.v.lookupSourced(f.v.ctx, f.rel)
	if err != nil || e.IsDir {
		return
	}
	identityChanged := actual != f.rel || e.ID != f.entry.ID || e.Name != f.entry.Name ||
		!e.ModTime.Equal(f.entry.ModTime)
	if e.Size >= 0 {
		// Backend now reports a known size; any previously discovered
		// unknown-size identity must not be reused if metadata becomes
		// unknown again for a different object.
		f.sizeDiscovered = false
	} else if f.sizeDiscovered && f.entry.Size >= 0 {
		// Keep a size discovered by statLocked only while the observed
		// identity is unchanged; a new object (growth/replacement) must be
		// rescanned instead of pinning the old length forever.
		if e.ID == f.discoveredID && e.Name == f.discoveredName && e.ModTime.Equal(f.discoveredModTime) {
			e.Size = f.entry.Size
		} else {
			f.sizeDiscovered = false
		}
	}
	// If another handle is staging writes for this path, read through its
	// session so the reader sees in-progress data instead of pairing a live
	// size with stale backend bytes.
	var s *writeSession
	if _, ok := f.v.sessionEntry(actual); ok {
		s = f.v.retainWriteSession(actual)
	}
	if s != nil {
		s.mu.Lock()
		var st os.FileInfo
		var serr error
		if s.f != nil {
			st, serr = s.f.Stat()
		} else {
			serr = os.ErrClosed
		}
		s.mu.Unlock()
		if serr == nil {
			live := Entry{Name: stdpath.Base(s.rel), Size: st.Size(), ModTime: st.ModTime()}
			f.rel = actual
			f.entry = live
			f.info = f.v.infoFor(actual, live)
			f.session = s
			f.sizeDiscovered = false
			f.direct = directReadBuf{}
			f.metaEpoch = f.v.metaEpochValue()
			f.metaRefreshDeadline = time.Time{}
			return
		}
		_ = f.v.releaseWrite(s, false)
	}
	epochAfter := f.v.metaEpochValue()
	changed := actual != f.rel || e.Size != f.entry.Size || e.ID != f.entry.ID ||
		!e.ModTime.Equal(f.entry.ModTime) || epochBefore != epochAfter || epochAfter != f.metaEpoch
	f.rel = actual
	f.entry = e
	f.info = f.v.infoFor(actual, e)
	f.metaEpoch = epochAfter
	if epochBefore == epochAfter {
		f.metaRefreshDeadline = f.v.attrExpiry(actual)
	} else {
		// The lookup snapshot and current epoch differ; force another refresh
		// on the next read rather than trusting old metadata for a full TTL.
		f.metaRefreshDeadline = time.Time{}
	}
	if changed {
		f.direct = directReadBuf{}
	}
	if identityChanged && e.Size >= 0 {
		// Known-size identity changes may keep the same declared size, so
		// stale blocks must be invalidated explicitly too.
		f.v.invalidateRangeCachePath(actual)
	}
	if e.Size < 0 {
		if !cacheHit {
			// Unknown-size cache blocks are keyed by MaxInt64; record the
			// freshest observed identity and invalidate only when it changed.
			f.v.noteUnknownRangeIdentity(actual, e)
		} else {
			f.v.noteUnknownRangeIdentity(actual, e)
		}
	}
}

func (f *vfsFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.v.lifeMu.RLock()
	defer f.v.lifeMu.RUnlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	if f.dir {
		return 0, invalidOperation("mount: write on directory")
	}
	if !f.allowWrite || f.session == nil {
		return 0, os.ErrPermission
	}
	n, usedOff, err := f.writeAtSession(p, f.off, f.appendMode)
	if n > 0 {
		f.off = usedOff + int64(n)
	}
	return n, err
}

// writeAtSession performs an optional append offset lookup and the write
// under one session lock, so concurrent appenders cannot compute the same
// end-of-file offset. It returns the offset actually used.
func (f *vfsFile) writeAtSession(p []byte, off int64, appendMode bool) (int, int64, error) {
	if !appendMode && off < 0 {
		return 0, off, invalidOperation("mount: negative write offset %d", off)
	}
	f.session.mu.Lock()
	defer f.session.mu.Unlock()
	if f.session.f == nil {
		return 0, off, os.ErrClosed
	}
	if appendMode {
		st, err := f.session.f.Stat()
		if err != nil {
			return 0, off, err
		}
		off = st.Size()
	}
	n, err := f.session.f.WriteAt(p, off)
	if n > 0 {
		f.session.dirty = true
		f.session.writeSeq++
	}
	return n, off, err
}

func (f *vfsFile) WriteAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.v.lifeMu.RLock()
	defer f.v.lifeMu.RUnlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	if f.dir {
		return 0, invalidOperation("mount: write on directory")
	}
	if !f.allowWrite || f.session == nil {
		return 0, os.ErrPermission
	}
	n, _, err := f.writeAtSession(p, off, false)
	return n, err
}

// Append and ConstrainedWriteAt implement gofs.FileWriteEx. This avoids
// gofs's fallback implementations, which perform Stat and WriteAt in separate
// critical sections and therefore race under concurrent writes.
func (f *vfsFile) Append(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.v.lifeMu.RLock()
	defer f.v.lifeMu.RUnlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	if f.dir {
		return 0, invalidOperation("mount: append on directory")
	}
	if !f.allowWrite || f.session == nil {
		return 0, os.ErrPermission
	}
	n, usedOff, err := f.writeAtSession(p, 0, true)
	if n > 0 {
		f.off = usedOff + int64(n)
	}
	return n, err
}

func (f *vfsFile) ConstrainedWriteAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.v.lifeMu.RLock()
	defer f.v.lifeMu.RUnlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	if f.dir {
		return 0, invalidOperation("mount: write on directory")
	}
	if !f.allowWrite || f.session == nil {
		return 0, os.ErrPermission
	}
	if off < 0 {
		return 0, invalidOperation("mount: negative constrained write offset %d", off)
	}
	f.session.mu.Lock()
	defer f.session.mu.Unlock()
	if f.session.f == nil {
		return 0, os.ErrClosed
	}
	st, err := f.session.f.Stat()
	if err != nil {
		return 0, err
	}
	size := st.Size()
	if off >= size {
		return 0, nil
	}
	if end := off + int64(len(p)); end > size {
		p = p[:size-off]
	}
	n, err := f.session.f.WriteAt(p, off)
	if n > 0 {
		f.session.dirty = true
		f.session.writeSeq++
	}
	return n, err
}

func (f *vfsFile) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failClosed(); err != nil {
		return 0, err
	}
	var base int64
	switch whence {
	case io.SeekStart:
		base = 0
	case io.SeekCurrent:
		base = f.off
	case io.SeekEnd:
		st, err := f.statLocked()
		if err != nil {
			return 0, err
		}
		base = st.Size()
	default:
		return 0, invalidOperation("mount: invalid seek whence %d", whence)
	}
	next := base + offset
	if next < 0 {
		return 0, invalidOperation("mount: negative seek position %d", next)
	}
	f.off = next
	return next, nil
}

func (f *vfsFile) Readdir(count int) ([]os.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failClosed(); err != nil {
		return nil, err
	}
	if !f.dir {
		return nil, invalidOperation("mount: readdir on regular file")
	}
	if f.dirDone {
		return nil, io.EOF
	}
	if !f.dirRead {
		f.dirRead = true
		if len(f.dirEnts) == 0 {
			f.dirDone = true
			return []os.FileInfo{}, nil
		}
	}
	if f.dirPos >= len(f.dirEnts) {
		f.dirDone = true
		return nil, io.EOF
	}
	n := len(f.dirEnts) - f.dirPos
	if count > 0 && count < n {
		n = count
	}
	out := append([]os.FileInfo(nil), f.dirEnts[f.dirPos:f.dirPos+n]...)
	f.dirPos += n
	if count > 0 && f.dirPos >= len(f.dirEnts) {
		// os.File.Readdir returns entries with a nil error; the following
		// call returns io.EOF. Keep that convention.
	}
	return out, nil
}

func (f *vfsFile) Stat() (os.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failClosed(); err != nil {
		return nil, err
	}
	return f.statLocked()
}

func (f *vfsFile) statLocked() (os.FileInfo, error) {
	if f.dir {
		if actual, e, err := f.v.lookup(f.v.ctx, f.rel); err == nil && e.IsDir {
			e.Size = 0
			f.rel = actual
			f.entry = e
			f.info = f.v.infoFor(actual, e)
			f.metaEpoch = f.v.metaEpochValue()
			f.metaRefreshDeadline = f.v.attrExpiry(actual)
		}
		return f.info, nil
	}
	if f.session != nil {
		return f.sessionStatLocked()
	}
	f.refreshReadMetadataLocked()
	if f.session != nil {
		return f.sessionStatLocked()
	}
	rescanSize := f.entry.Size < 0
	revalidateDelay := f.sizeRevalidateDelay
	if revalidateDelay < rangeCacheUnknownEOFRevalidate {
		revalidateDelay = rangeCacheUnknownEOFRevalidate
	}
	if f.sizeDiscovered && time.Since(f.sizeDiscoveredAt) >= revalidateDelay {
		// Revalidate a stat-discovered length periodically; backend metadata
		// still reports unknown, so only a fresh scan sees in-place growth or
		// truncation with unchanged identity.
		rescanSize = true
	}
	if rescanSize {
		scanStarted := time.Now()
		size, err := f.v.scanUnknownSize(f.rel, nil)
		if err != nil {
			return nil, f.v.mapClosedError(err)
		}
		f.sizeDiscovered = true
		f.discoveredID = f.entry.ID
		f.discoveredName = f.entry.Name
		f.discoveredModTime = f.entry.ModTime
		f.entry.Size = size
		f.sizeDiscoveredAt = time.Now()
		f.direct = directReadBuf{}
		f.sizeRevalidateDelay = 2 * time.Since(scanStarted)
		if f.sizeRevalidateDelay < rangeCacheUnknownEOFRevalidate {
			f.sizeRevalidateDelay = rangeCacheUnknownEOFRevalidate
		}
		if f.sizeRevalidateDelay > 5*time.Minute {
			f.sizeRevalidateDelay = 5 * time.Minute
		}
		f.info = f.v.infoFor(f.rel, f.entry)
		if f.v.rangeCache != nil && f.v.rangeCache.HasKeyHash(rangeCacheKeyHash(f.rel)) {
			// Every explicit scan revalidates existing cache coverage: drop
			// blocks incompatible with the scanned size and force one
			// revalidation of compatible blocks to catch same-size rewrites.
			f.v.trimUnknownRangeCache(f.rel, size)
		}
		if f.v.opts.AttrTimeout > 0 {
			f.metaRefreshDeadline = time.Now().Add(f.v.opts.AttrTimeout)
		}
	}
	return f.info, nil
}

func (f *vfsFile) sessionStatLocked() (os.FileInfo, error) {
	f.session.mu.Lock()
	defer f.session.mu.Unlock()
	if f.session.f == nil {
		return nil, os.ErrClosed
	}
	st, err := f.session.f.Stat()
	if err != nil {
		return nil, err
	}
	e := f.entry
	e.Size = st.Size()
	e.ModTime = st.ModTime()
	e.IsDir = false
	// A rename may have rebound the session to a new name/path while this
	// handle is still open; report the live session identity.
	e.Name = stdpath.Base(f.session.rel)
	return &fileInfo{entry: e, readOnly: f.v.readOnly(), path: f.session.rel}, nil
}

func (f *vfsFile) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failClosed(); err != nil {
		if f.v.closed.Load() {
			return err
		}
		if !errors.Is(err, os.ErrClosed) {
			return err
		}
	}
	if f.session == nil {
		return nil
	}
	if f.closed {
		// A handle closed after a successful upload has already released its
		// staging file; Sync on it is a no-op. A dirty session whose staging
		// file is still open (failed Close) falls through and retries.
		f.session.mu.Lock()
		stagingClosed := f.session.f == nil && !f.session.dirty
		f.session.mu.Unlock()
		if stagingClosed {
			return nil
		}
	}
	// Serialize flushes with rename/remove (exclusive writeMu) while allowing
	// unrelated reads and concurrent uploads (shared RLock). Otherwise Sync
	// could upload to the old path between the backend move and rebind.
	f.v.writeMu.RLock()
	err := f.session.sync()
	f.v.writeMu.RUnlock()
	if err == nil && f.closed {
		f.v.retireClosedSession(f.session)
	}
	return err
}

// retireClosedSession removes a clean zero-ref session after a successful
// Sync retry on an already closed handle, closing its staging file and
// removing it from the write overlay.
func (v *VFS) retireClosedSession(s *writeSession) {
	v.writeMu.Lock()
	v.retireZeroRefSessionLocked(s)
	v.writeMu.Unlock()
}

// retireZeroRefSessionLocked removes a clean session with no active handles
// after an upload (handle Close retry or Rename sync). Caller must hold
// writeMu.
func (v *VFS) retireZeroRefSessionLocked(s *writeSession) {
	s.mu.Lock()
	if s.refs.Load() != 0 || s.dirty || s.discarded || s.f == nil {
		s.mu.Unlock()
		return
	}
	staging := s.f
	stagingPath := s.path
	s.f = nil
	if v.writes[s.rel] == s {
		delete(v.writes, s.rel)
		v.publishWriteViewLocked()
	}
	s.mu.Unlock()
	_ = staging.Close()
	if stagingPath != "" {
		v.cleanupStagingPath(stagingPath)
	}
}

func (f *vfsFile) Truncate(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.v.lifeMu.RLock()
	defer f.v.lifeMu.RUnlock()
	if err := f.failClosed(); err != nil {
		return err
	}
	if f.dir {
		return invalidOperation("mount: truncate on directory")
	}
	if !f.allowWrite || f.session == nil {
		return os.ErrPermission
	}
	if size < 0 {
		return invalidOperation("mount: negative truncate size %d", size)
	}
	f.session.mu.Lock()
	defer f.session.mu.Unlock()
	if f.session.f == nil {
		return os.ErrClosed
	}
	if err := f.session.f.Truncate(size); err != nil {
		return err
	}
	f.session.dirty = true
	f.session.writeSeq++
	return nil
}

func (f *vfsFile) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	s := f.session
	f.mu.Unlock()
	f.v.untrackFileHandle(f)
	if s == nil {
		return nil
	}
	err := f.v.releaseWrite(s, true)
	if err != nil {
		log.Errorf("mount: upload of %s failed: %v", f.rel, err)
	}
	return err
}

// Mkdir implements gofs.FileSystem.
func (v *VFS) Mkdir(name string, perm os.FileMode) error {
	if v.closed.Load() {
		return os.ErrClosed
	}
	rel, err := cleanRel(name)
	if err != nil {
		return err
	}
	if rel == "." {
		return os.ErrExist
	}
	if hook := v.testHookBeforeRenameLock; hook != nil {
		hook()
	}
	// Serialize with rename so cached parent metadata cannot be used after
	// the backend move but before the old subtree is invalidated.
	v.renameMu.Lock()
	defer v.renameMu.Unlock()
	// Also serialize with write-session reservation/creation so a concurrent
	// O_CREATE write cannot install a regular-file session for this path.
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	if v.closed.Load() {
		return os.ErrClosed
	}
	if _, _, err := v.lookup(v.ctx, rel); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if v.readOnly() {
		return os.ErrPermission
	}
	rel, err = v.canonicalNewRel(v.ctx, rel)
	if err != nil {
		return err
	}
	if err := v.backend.MakeDir(v.ctx, rel); err != nil {
		return mapBackendError(err)
	}
	// Only the new directory's subtree and its parent listing changed; keep
	// unrelated metadata/attr caches warm instead of clearing everything.
	v.invalidateSubtree(rel)
	return nil
}

// Remove implements gofs.FileSystem.
func (v *VFS) Remove(name string) error {
	if v.closed.Load() {
		return os.ErrClosed
	}
	rel, err := cleanRel(name)
	if err != nil {
		return err
	}
	if v.readOnly() {
		return os.ErrPermission
	}
	if rel == "." {
		return os.ErrPermission
	}
	v.renameMu.Lock()
	defer v.renameMu.Unlock()
	actual, _, err := v.lookup(v.ctx, rel)
	if err != nil {
		return err
	}
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	if v.closed.Load() {
		return os.ErrClosed
	}
	sessions := v.sessionsUnderLocked(actual)
	removeErr := mapBackendError(v.backend.Remove(v.ctx, actual))
	if removeErr != nil {
		// A file that only exists in a staging session (new file, or an
		// existing file already uploaded then edited again after Remove was
		// requested) can legitimately be absent in the backend. Any matching
		// session is discarded below, so that is success rather than ENOENT.
		if len(sessions) == 0 || !errors.Is(removeErr, os.ErrNotExist) {
			return removeErr
		}
	}
	for _, session := range sessions {
		v.discardSessionLocked(session.s)
	}
	v.afterMutation(actual)
	if len(sessions) > 0 {
		v.publishWriteViewLocked()
	}
	return nil
}

// Rename implements gofs.FileSystem.
func (v *VFS) Rename(source, target string) error {
	if v.closed.Load() {
		return os.ErrClosed
	}
	oldRel, err := cleanRel(source)
	if err != nil {
		return err
	}
	newRel, err := cleanRel(target)
	if err != nil {
		return err
	}
	if v.readOnly() {
		return os.ErrPermission
	}
	v.renameMu.Lock()
	defer v.renameMu.Unlock()
	renameGen := v.renameSeq.Add(1)
	v.renameActive.Store(true)
	v.renameState.Store(&renameState{seq: renameGen, active: true})
	defer func() {
		v.renameTarget.Store(nil)
		v.renameState.Store(&renameState{seq: renameGen, active: false})
		v.renameActive.Store(false)
		v.clearRenameMoveCacheFlags()
	}()
	if oldRel == "." || newRel == "." {
		return os.ErrPermission
	}
	oldActual, oldEntry, err := v.lookup(v.ctx, oldRel)
	if err != nil {
		return err
	}
	newRel, err = v.canonicalNewRel(v.ctx, newRel)
	if err != nil {
		return err
	}
	if oldEntry.IsDir && strings.HasPrefix(newRel, oldActual+"/") {
		return invalidOperation("cannot move directory %q inside itself (%q)", oldActual, newRel)
	}
	targetActual := newRel
	targetExists := false
	if ta, _, lookupErr := v.lookup(v.ctx, newRel); lookupErr == nil {
		targetActual = ta
		targetExists = true
	}
	v.renameTarget.Store(&renameTarget{oldActual: oldActual, newRel: newRel})

	// Serialize renames with writes through the same sessions. Dirty source
	// sessions are uploaded first so the backend actually contains the bytes
	// being moved; afterwards their keys are rebound to the target so a later
	// close cannot recreate the old path. Any staging session that belonged to
	// an existing destination is discarded once the rename replaces it.
	v.writeMu.Lock()
	if v.closed.Load() {
		v.writeMu.Unlock()
		return os.ErrClosed
	}
	sourceSessions := v.sessionsUnderLocked(oldActual)
	retiredSource := make(map[*writeSession]bool)
	for _, session := range sourceSessions {
		if err := session.s.sync(); err != nil {
			v.writeMu.Unlock()
			return mapBackendError(err)
		}
		if session.s.refs.Load() == 0 && !session.s.dirty {
			v.retireZeroRefSessionLocked(session.s)
			retiredSource[session.s] = true
		}
	}
	targetSessions := v.sessionsUnderLocked(targetActual)
	if targetActual != newRel {
		targetSessions = append(targetSessions, v.sessionsUnderLocked(newRel)...)
	}
	sourceSet := make(map[*writeSession]bool, len(sourceSessions))
	for _, session := range sourceSessions {
		sourceSet[session.s] = true
	}
	// A case-insensitive namespace can resolve a target spelling such as
	// "FOO" to an existing object named "foo". On a case-sensitive backend
	// Rename(old, "FOO") would create a new FOO and leave foo in place, so
	// back the resolved alias target up first and remove it after success.
	aliasTarget := targetExists && targetActual != newRel && targetActual != oldActual
	if aliasTarget {
		if _, serr := v.backend.Stat(v.ctx, targetActual); errors.Is(serr, os.ErrNotExist) {
			// The alias target exists only in the write overlay; the normal
			// target-session discard below replaces it, so there is nothing
			// to back up in the backend.
			aliasTarget = false
		} else if serr != nil {
			v.writeMu.Unlock()
			return mapBackendError(serr)
		}
	}
	var aliasBackup string
	var cleanupErr *renameCleanupError
	if aliasTarget {
		backupRel, bkErr := v.uniqueRenameBackupRel(v.ctx, targetActual)
		if bkErr != nil {
			v.writeMu.Unlock()
			return fmt.Errorf("rename %s -> %s: prepare case-alias target backup: %w", oldActual, newRel, bkErr)
		}
		var backupCleanup *renameCleanupError
		if err := v.backend.Rename(v.ctx, targetActual, backupRel); err != nil && !errors.As(err, &backupCleanup) {
			v.writeMu.Unlock()
			return fmt.Errorf("rename %s -> %s: backup case-alias target %s: %w", oldActual, newRel, targetActual, mapBackendError(err))
		}
		aliasBackup = backupRel
		cleanupErr = backupCleanup
	}

	// Preserve the target's requested spelling (the destination might not
	// exist yet); only the source needs canonical case.
	v.renameState.Store(&renameState{seq: renameGen, active: true, moving: true})
	renameErr := v.backend.Rename(v.ctx, oldActual, newRel)
	var renameCleanup *renameCleanupError
	if renameErr != nil && !errors.As(renameErr, &renameCleanup) {
		if aliasBackup != "" {
			restoreCtx, cancelRestore := context.WithTimeout(context.WithoutCancel(v.ctx), 30*time.Second)
			restoreErr := v.backend.Rename(restoreCtx, aliasBackup, targetActual)
			cancelRestore()
			if restoreErr != nil {
				var restoreCleanup *renameCleanupError
				if errors.As(restoreErr, &restoreCleanup) {
					v.invalidateSubtree(oldActual)
					v.invalidateSubtree(targetActual)
					v.invalidateSubtree(aliasBackup)
					v.invalidateSubtree(newRel)
					errs := []error{mapBackendError(renameErr), restoreCleanup.Err}
					if cleanupErr != nil {
						errs = append(errs, cleanupErr.Err)
					}
					v.writeMu.Unlock()
					return fmt.Errorf("rename %s -> %s: %w (restore case-alias target completed with cleanup error)", oldActual, newRel, errors.Join(errs...))
				}
				discarded := make(map[*writeSession]bool)
				for _, session := range targetSessions {
					if sourceSet[session.s] || discarded[session.s] {
						continue
					}
					discarded[session.s] = true
					v.discardRenameTargetSessionLocked(session.s)
				}
				v.publishWriteViewLocked()
				v.invalidateSubtree(oldActual)
				v.invalidateSubtree(newRel)
				v.invalidateSubtree(targetActual)
				v.invalidateSubtree(aliasBackup)
				errs := []error{mapBackendError(renameErr), mapBackendError(restoreErr)}
				if cleanupErr != nil {
					errs = append(errs, cleanupErr.Err)
				}
				v.writeMu.Unlock()
				return fmt.Errorf("rename %s -> %s: restore case-alias target failed; backup retained at %s: %w", oldActual, newRel, aliasBackup, errors.Join(errs...))
			}
			v.invalidateSubtree(oldActual)
			v.invalidateSubtree(newRel)
			v.invalidateSubtree(targetActual)
			v.invalidateSubtree(aliasBackup)
			if cleanupErr != nil {
				v.writeMu.Unlock()
				return fmt.Errorf("rename %s -> %s: %w (case-alias backup cleanup error: %w)", oldActual, newRel, mapBackendError(renameErr), cleanupErr.Err)
			}
		}
		v.writeMu.Unlock()
		return mapBackendError(renameErr)
	}
	if renameCleanup != nil {
		if cleanupErr != nil {
			cleanupErr = &renameCleanupError{Err: errors.Join(cleanupErr.Err, renameCleanup.Err)}
		} else {
			cleanupErr = renameCleanup
		}
	}
	// A case-insensitive backend may keep the old canonical spelling after a
	// case-only rename (for example foo -> FOO remains "foo"). Resolve the
	// post-rename actual path before rebinding sessions so their write keys,
	// directory index and metadata caches all use the backend's real spelling.
	v.invalidateSubtree(oldActual)
	v.invalidateSubtree(newRel)
	if targetActual != newRel {
		v.invalidateSubtree(targetActual)
	}
	finalNewRel := newRel
	finalNewRel = v.resolvePostRenameActual(v.ctx, newRel)
	for _, session := range sourceSessions {
		if retiredSource[session.s] {
			continue
		}
		suffix := strings.TrimPrefix(session.key, oldActual)
		newKey := finalNewRel + suffix
		if v.writes[session.key] == session.s {
			delete(v.writes, session.key)
		}
		session.s.mu.Lock()
		session.s.rel = newKey
		session.s.mu.Unlock()
		v.writes[newKey] = session.s
	}
	discarded := make(map[*writeSession]bool)
	for _, session := range targetSessions {
		if sourceSet[session.s] || discarded[session.s] {
			continue
		}
		discarded[session.s] = true
		v.discardRenameTargetSessionLocked(session.s)
	}
	if finalNewRel != newRel {
		v.invalidateSubtree(finalNewRel)
	}
	if aliasBackup != "" {
		v.invalidateSubtree(aliasBackup)
		if v.aliasCleanup == nil {
			v.aliasCleanup = make(map[string]struct{})
		}
		v.aliasCleanup[aliasBackup] = struct{}{}
		v.aliasCleanupWG.Add(1)
	}
	v.publishWriteViewLocked()
	// Release writeMu before touching read handles: a read holding f.mu may
	// be waiting for writeMu.RLock in its metadata refresh path.
	v.writeMu.Unlock()
	v.rebindReadHandles(oldActual, finalNewRel, renameGen)
	v.recordRenameAliasLocked(oldActual, finalNewRel, renameGen)
	if aliasBackup != "" {
		// The namespace and session state are already consistent; clean the
		// hidden backup without holding writeMu so unrelated writes/uploads
		// are not stalled by a recursive remote cleanup. renameMu remains
		// held, excluding competing namespace mutations.
		removeCtx, cancelRemove := context.WithTimeout(context.WithoutCancel(v.ctx), 30*time.Second)
		removeErr := v.removeBackupTree(removeCtx, aliasBackup)
		cancelRemove()
		if removeErr != nil {
			aliasErr := fmt.Errorf("rename succeeded but removing case-alias target backup %s failed: %w", aliasBackup, removeErr)
			if cleanupErr != nil {
				cleanupErr = &renameCleanupError{Err: errors.Join(cleanupErr.Err, aliasErr)}
			} else {
				cleanupErr = &renameCleanupError{Err: aliasErr}
			}
		}
		// Reacquire writeMu to release the cleanup reservation and discard any
		// session that raced with the reservation window.
		v.writeMu.Lock()
		for _, session := range v.sessionsUnderLocked(aliasBackup) {
			v.discardSessionLocked(session.s)
		}
		// Evict transient backup metadata (and bump the namespace epoch while
		// the cleanup reservation is still active) before allowing opens to
		// reserve a new session.
		v.invalidateSubtree(aliasBackup)
		delete(v.aliasCleanup, aliasBackup)
		v.publishWriteViewLocked()
		v.writeMu.Unlock()
		v.aliasCleanupWG.Done()
	}
	if cleanupErr != nil {
		// The namespace change happened. Keep VFS session/metadata state in
		// sync with it and surface the leftover-backup problem via logs; a
		// WinFsp error here would make gofs reopen the handle at the old path.
		log.Errorf("mount: rename completed with a cleanup error: %v", cleanupErr)
	}
	return nil
}

func (v *VFS) uniqueRenameBackupRel(ctx context.Context, target string) (string, error) {
	parent := stdpath.Dir(target)
	sum := sha256.Sum256([]byte(target))
	short := hex.EncodeToString(sum[:8])
	for i := 0; i < 32; i++ {
		name := fmt.Sprintf(".openlist-rename-%s-%d-%d", short, time.Now().UnixNano(), i)
		rel := relFromParts(parent, name)
		if v.writes[rel] != nil || v.opening[rel] != nil || len(v.sessionsUnderLocked(rel)) > 0 {
			continue
		}
		if _, err := v.backend.Stat(ctx, rel); errors.Is(err, os.ErrNotExist) {
			return rel, nil
		} else if err != nil {
			return "", mapBackendError(err)
		}
	}
	return "", errors.New("could not allocate a unique rename backup name")
}

func (v *VFS) aliasCleanupReservedLocked(rel string) bool {
	for backup := range v.aliasCleanup {
		if rel == backup || strings.HasPrefix(rel, backup+"/") {
			return true
		}
	}
	return false
}

func (v *VFS) removeBackupTree(ctx context.Context, rel string) error {
	e, err := v.backend.Stat(ctx, rel)
	if err != nil {
		return err
	}
	if !e.IsDir {
		return v.backend.Remove(ctx, rel)
	}
	entries, err := v.backend.List(ctx, rel)
	if err != nil {
		return err
	}
	for _, child := range entries {
		if err := v.removeBackupTree(ctx, relFromParts(rel, child.Name)); err != nil {
			return err
		}
	}
	return v.backend.Remove(ctx, rel)
}

func (v *VFS) invalidateSubtree(rel string) {
	prefix := rel + "/"
	var cacheKeys []string
	v.metaMu.Lock()
	v.metaEpoch++
	v.namespaceEpoch++
	for key := range v.attrs {
		if key == rel || strings.HasPrefix(key, prefix) {
			delete(v.attrs, key)
		}
	}
	if rel != "." {
		delete(v.attrs, ".")
	}
	for key := range v.dirs {
		if key == rel || strings.HasPrefix(key, prefix) {
			delete(v.dirs, key)
		}
	}
	if rel != "." {
		if parent := stdpath.Dir(rel); parent != "/" && parent != "." {
			delete(v.dirs, parent)
			delete(v.attrs, parent)
		} else {
			delete(v.dirs, ".")
		}
	}
	for key := range v.fileEpoch {
		if key == rel || strings.HasPrefix(key, prefix) {
			delete(v.fileEpoch, key)
		}
	}
	v.metaMu.Unlock()
	v.cacheKeyMu.Lock()
	for key := range v.cacheKeys {
		if key == rel || strings.HasPrefix(key, prefix) {
			cacheKeys = append(cacheKeys, key)
			if v.cacheKeyActive[key] == 0 {
				delete(v.cacheKeys, key)
			}
		}
	}
	for key := range v.unknownRangeIdent {
		if key == rel || strings.HasPrefix(key, prefix) {
			delete(v.unknownRangeIdent, key)
		}
	}
	if v.rangeCache != nil {
		v.rangeCache.Invalidate(rel)
		for _, key := range cacheKeys {
			if key != rel {
				v.rangeCache.Invalidate(key)
			}
		}
	}
	v.cacheKeyMu.Unlock()
}

func init() {
	// Keep sha256 referenced here for platforms/builds where temp-file naming
	// helpers are optimized away.
	_ = sha256.Size
}
