package mount

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/sirupsen/logrus"
)

// The range cache is a sparse, on-disk block cache for remote range reads.
//
// Blocks are fixed-size slices of a file identified by an opaque caller key.
// Keys are hashed with SHA-256 before they touch the filesystem, so a key may
// contain any character (path separators, colons, "..", even NUL) without
// escaping the cache directory. Each rangeCache instance owns a fresh
// subdirectory of the caller-supplied root; two mounts sharing a root never
// see or remove each other's files, and Close removes only the instance's own
// subdirectory.
//
// A block is written to a temporary file and atomically renamed into place
// only after every byte of the block was received. Cached files are
// immutable. A cache hit is validated (length and expected block geometry)
// before it is served; a short, missing, or corrupted block is dropped and
// fetched again rather than being zero-filled. Failures are never cached.
// A short source is normally retried, except the terminal block of an
// unknown-size read (size == math.MaxInt64), which is stored at its actual
// length so repeated tail reads stay local.
//
// Concurrency:
//   - All bookkeeping (LRU, expiry order, in-flight map) is guarded by one
//     mutex. Network fetches and file I/O run outside that mutex.
//   - Concurrent misses on the same key and block share one fetch
//     (singleflight); waiters may leave early when their context is canceled
//     without aborting a fetch others (or a prefetch) may still need.
//   - Cache hits pin their block so LRU eviction and Invalidate cannot remove
//     the backing file while it is being read. Deletion of a pinned block is
//     deferred until its last reader releases it.
//   - readAhead schedules blocks after the requested range on a fixed pool of
//     two prefetch workers fed by a bounded queue. At most
//     rangeCacheMaxPrefetchBlocks blocks are considered per ReadAt call and
//     excess queue entries are dropped instead of blocking the read.
//   - Close cancels all outstanding fetches (via the cache context), waits for
//     prefetch workers, in-flight fetches and active ReadAt calls, and then
//     removes the session's directory. A well-behaved fetch must honor its
//     context. No background fetch is started after Close begins.
//
// Age and size limits:
//   - maxSize == 0 means no size limit. A positive maxSize is a hard limit on
//     the sum of cached block lengths; least-recently-used unpinned blocks
//     are evicted to make room. A block larger than maxSize is passed through
//     to the caller but not cached. Pinned blocks are never evicted, so a
//     new block is left uncached if pinned blocks prevent making room.
//   - maxAge == 0 means no expiry. Otherwise a block is valid for strictly
//     less than maxAge from the time it was admitted; expired blocks are
//     dropped when looked up or when new blocks are admitted. The age is not
//     extended by cache hits. No background sweeper goroutine is used.
//   - If ReadAt is called with a different size for a key, that key's cached
//     blocks (and in-flight results from the old size) are invalidated before
//     the read proceeds. Callers that change a file's contents without
//     changing its size must call Invalidate.
type rangeCache struct {
	dir       string
	blockSize int64
	maxSize   int64
	maxAge    time.Duration

	// now is time.Now in production; tests may replace it before first use to
	// exercise maxAge deterministically.
	now func() time.Time

	ctx    context.Context
	cancel context.CancelFunc

	prefetchCh chan rangePrefetchTask

	// wg tracks prefetch workers and every fetch goroutine.
	wg sync.WaitGroup
	// readWG tracks active ReadAt calls so Close can let cache readers finish
	// before deleting the session directory.
	readWG sync.WaitGroup

	closeOnce        sync.Once
	closeCleanupMu   sync.Mutex
	closeErr         error
	removeDir        func(string) error
	lease            *cacheSessionLease
	leaseRef         *cacheSessionLease
	leasePath        string
	leaseCleanupPath string
	heartbeatStop    chan struct{}
	heartbeatWG      sync.WaitGroup

	fileSeq atomic.Uint64

	mu        sync.Mutex
	closed    bool
	keys      map[string]*rangeKeyState
	lru       *list.List // *rangeBlockEntry, least recently used at the front
	expOrder  *list.List // *rangeBlockEntry, oldest cachedAt at the front
	inflight  map[rangeFlightID]*rangeBlockFlight
	totalSize int64
	nextGen   uint64
	// removed tracks block files that were unlinked from the indexes but not
	// yet successfully deleted from disk. orphanSize is the on-disk bytes of
	// pinned-but-removed blocks and failed removals, counted against maxSize
	// until deletion succeeds or a retry removes them.
	removeFile    func(string) error
	removed       map[string]removedCacheFile
	failedRemoved map[string]struct{}
	orphanSize    int64
	orphanPending atomic.Bool
	prefetchRefs  map[*rangeKeyState]int
	retainedFiles int
}

type removedCacheFile struct {
	size      int64
	failed    bool
	deferred  bool
	accounted bool
}

// rangeFetchFunc fetches length bytes at offset. The returned reader is
// owned by the cache and always closed. The context is the cache's lifetime
// context, canceled by Close; a caller that abandons a ReadAt does not cancel
// a shared fetch still useful to other readers or to the prefetcher.
type rangeFetchFunc func(ctx context.Context, offset, length int64) (io.ReadCloser, error)

// rangeKeyState is the per-key cache generation. blocks maps a block index to
// its cached entry. gen changes whenever the key is invalidated or its size
// changes so that fetches started under the old generation are not admitted.
type rangeKeyState struct {
	hash   string
	size   int64
	gen    uint64
	blocks map[int64]*rangeBlockEntry
	// terminalBlock caches the highest short block seen for unknown-size
	// keys so prefetch does not scan every cached block on each read.
	terminalBlock int64
	// observedSize is the finite size adopted by TrimBlocksToSize. While it
	// matches ks.size, unknown-size (MaxInt64) reads may share the same cached
	// blocks without purging them on every unknown/known boundary crossing.
	observedSize int64
}

type rangeBlockEntry struct {
	ks              *rangeKeyState
	block           int64
	path            string
	length          int64
	cachedAt        time.Time
	lastUsed        time.Time
	forceRevalidate bool
	pins            int
	removed         bool
	file            *os.File
	lruElem         *list.Element
	expElem         *list.Element
}

type rangeFlightID struct {
	hash  string
	gen   uint64
	block int64
	want  int64
}

// rangeBlockFlight is one in-flight fetch of one block. data and err are
// written by the flight goroutine before done is closed and are immutable
// afterwards. Waiters get the bytes from memory, so an eviction or
// invalidation racing with the completion cannot break a reader that joined
// the flight.
type rangeBlockFlight struct {
	id      rangeFlightID
	keyHash string
	size    int64
	block   int64
	offset  int64
	want    int64
	ks      *rangeKeyState
	gen     uint64
	done    chan struct{}
	data    []byte
	err     error
}

type rangePrefetchTask struct {
	hash  string
	size  int64
	gen   uint64
	ks    *rangeKeyState
	block int64
	fetch rangeFetchFunc
}

const (
	// rangeCacheMaxBlockSize caps a single block (and therefore one fetch
	// buffer) at 256 MiB. Block sizes need not be powers of two.
	rangeCacheMaxBlockSize = 256 << 20
	// rangeCachePrefetchWorkers bounds concurrent background prefetches.
	rangeCachePrefetchWorkers = 2
	// rangeCachePrefetchQueue bounds queued prefetch work. The queue is also
	// the maximum number of ahead blocks considered by a single ReadAt call.
	rangeCachePrefetchQueue = 64
	// rangeCacheMaxPrefetchBlocks caps how many blocks one ReadAt may queue.
	rangeCacheMaxPrefetchBlocks = rangeCachePrefetchQueue
	// rangeCacheMaxOpenFiles bounds retained read handles so huge caches do
	// not exhaust OS file-descriptor tables. Beyond the cap new handles are
	// opened transiently and closed after serving the hit.
	rangeCacheMaxOpenFiles = 256
	// rangeCacheUnknownEOFRevalidate bounds how long a cached zero-length
	// unknown-size terminal marker may satisfy EOF reads before re-probing
	// the backend for in-place growth.
	rangeCacheUnknownEOFRevalidate = 200 * time.Millisecond
	// rangeCacheUnknownFullBlockRevalidate is the longer TTL for full cached
	// blocks of unknown-size objects before revalidating possible truncation.
	rangeCacheUnknownFullBlockRevalidate = time.Second
)

var errRangeCacheClosed = fmt.Errorf("mount: range cache is closed: %w", os.ErrClosed)

// newRangeCache creates a block cache rooted at a new, uniquely named
// subdirectory of dir. dir is created (with 0700 permissions) if necessary;
// the caller's root itself is left in place by Close.
//
// blockSize must be positive and at most 256 MiB. maxSize < 0 and maxAge < 0
// are rejected. maxSize == 0 means unlimited cache size; maxAge == 0 means
// blocks never expire. Two workers and the fetch bookkeeping goroutines are
// started before newRangeCache returns.
func newRangeCache(dir string, blockSize, maxSize int64, maxAge time.Duration) (*rangeCache, error) {
	if dir == "" {
		return nil, errors.New("mount: range cache: cache directory is required")
	}
	if blockSize <= 0 {
		return nil, fmt.Errorf("mount: range cache: block size must be positive, got %d", blockSize)
	}
	if blockSize > rangeCacheMaxBlockSize {
		return nil, fmt.Errorf("mount: range cache: block size %d exceeds maximum %d", blockSize, rangeCacheMaxBlockSize)
	}
	if maxSize < 0 {
		return nil, fmt.Errorf("mount: range cache: max size must not be negative, got %d", maxSize)
	}
	if maxAge < 0 {
		return nil, fmt.Errorf("mount: range cache: max age must not be negative, got %s", maxAge)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("mount: range cache: create cache root: %w", err)
	}
	reapStaleRangeCacheSessions(dir)
	var lease *cacheSessionLease
	var leasePath, root string
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		var token [12]byte
		if _, err := rand.Read(token[:]); err != nil {
			lastErr = err
			continue
		}
		suffix := hex.EncodeToString(token[:])
		candidateLeasePath := filepath.Join(dir, ".rangecache-lease-"+suffix)
		candidateLease, err := acquireCacheSessionLease(candidateLeasePath)
		if err != nil {
			lastErr = err
			continue
		}
		candidateRoot := filepath.Join(dir, "rangecache-"+suffix)
		if err := os.Mkdir(candidateRoot, 0o700); err != nil {
			lastErr = err
			_ = candidateLease.release()
			_ = os.Remove(candidateLeasePath)
			continue
		}
		lease, leasePath, root = candidateLease, candidateLeasePath, candidateRoot
		break
	}
	if lease == nil || root == "" {
		return nil, fmt.Errorf("mount: range cache: create leased session directory: %w", lastErr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &rangeCache{
		dir:           root,
		lease:         lease,
		leaseRef:      lease,
		leasePath:     leasePath,
		blockSize:     blockSize,
		maxSize:       maxSize,
		maxAge:        maxAge,
		now:           time.Now,
		removeDir:     os.RemoveAll,
		ctx:           ctx,
		cancel:        cancel,
		prefetchCh:    make(chan rangePrefetchTask, rangeCachePrefetchQueue),
		keys:          make(map[string]*rangeKeyState),
		lru:           list.New(),
		expOrder:      list.New(),
		inflight:      make(map[rangeFlightID]*rangeBlockFlight),
		removed:       make(map[string]removedCacheFile),
		failedRemoved: make(map[string]struct{}),
		prefetchRefs:  make(map[*rangeKeyState]int),
		removeFile:    os.Remove,
		nextGen:       1,
	}
	c.wg.Add(rangeCachePrefetchWorkers)
	for i := 0; i < rangeCachePrefetchWorkers; i++ {
		go c.prefetchWorker()
	}
	c.heartbeatStop = make(chan struct{})
	c.heartbeatWG.Add(1)
	go c.leaseHeartbeatLoop()
	return c, nil
}

const cacheLeaseHeartbeatInterval = 30 * time.Second

func (c *rangeCache) leaseHeartbeatLoop() {
	defer c.heartbeatWG.Done()
	ticker := time.NewTicker(cacheLeaseHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if c.lease != nil {
				if err := c.lease.heartbeat(); err != nil {
					log.Warnf("mount: range cache lease heartbeat failed: %v", err)
				}
			}
		case <-c.heartbeatStop:
			return
		}
	}
}

// reapStaleRangeCacheSessions removes sibling rangecache-* / .rangecache-new-*
// directories whose per-session lease can be acquired, proving their owner is
// gone, plus orphaned lease files with no matching directory. A live session
// holds an exclusive lock on its sibling .rangecache-lease-* file for its
// lifetime.
func reapStaleRangeCacheSessions(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	sessions := make(map[string][]string)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		var suffix string
		switch {
		case strings.HasPrefix(name, "rangecache-"):
			suffix = strings.TrimPrefix(name, "rangecache-")
		case strings.HasPrefix(name, ".rangecache-new-"):
			suffix = strings.TrimPrefix(name, ".rangecache-new-")
		default:
			continue
		}
		sessions[suffix] = append(sessions[suffix], filepath.Join(dir, name))
	}
	// Clean orphaned lease/claim tombstones before deciding that a session is
	// unowned: a live record may be temporarily parked in a .claim-* file
	// while its owner restores it.
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, ".rangecache-lease-") {
			continue
		}
		suffix := strings.TrimPrefix(name, ".rangecache-lease-")
		if !strings.Contains(suffix, ".claim-") {
			if _, hasDir := sessions[suffix]; hasDir {
				continue
			}
		}
		leasePath := filepath.Join(dir, name)
		lease, err := acquireCacheSessionLease(leasePath)
		if err != nil {
			continue
		}
		removesFile := lease.releaseRemovesFile()
		_ = lease.release()
		if !removesFile {
			_ = os.Remove(leasePath)
		}
	}
	for suffix, paths := range sessions {
		if rangeCacheSuffixHasClaim(dir, entries, suffix) {
			continue
		}
		leasePath := filepath.Join(dir, ".rangecache-lease-"+suffix)
		lease, err := acquireCacheSessionLease(leasePath)
		if err != nil {
			continue
		}
		for _, path := range paths {
			_ = os.RemoveAll(path)
		}
		removesFile := lease.releaseRemovesFile()
		_ = lease.release()
		if !removesFile {
			_ = os.Remove(leasePath)
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, ".rangecache-lease-") {
			continue
		}
		if _, ok := sessions[strings.TrimPrefix(name, ".rangecache-lease-")]; ok {
			continue
		}
		leasePath := filepath.Join(dir, name)
		lease, err := acquireCacheSessionLease(leasePath)
		if err != nil {
			continue
		}
		removesFile := lease.releaseRemovesFile()
		_ = lease.release()
		if !removesFile {
			_ = os.Remove(leasePath)
		}
	}
}

func rangeCacheSuffixHasClaim(dir string, entries []os.DirEntry, suffix string) bool {
	prefix := ".rangecache-lease-" + suffix + ".claim-"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, entry.Name())); err == nil {
			return true
		}
	}
	return false
}

// rangeCacheKeyHash returns the lower-case hex SHA-256 of an opaque caller
// key. Only this hash is ever used in filesystem paths or logs.
func rangeCacheKeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// rangeBlockLength returns the number of valid bytes in block blockIdx for a
// file of size bytes, or zero when the block starts beyond the file.
func rangeBlockLength(size, blockIdx, blockSize int64) int64 {
	start := blockIdx * blockSize
	if start >= size {
		return 0
	}
	n := size - start
	if n > blockSize {
		n = blockSize
	}
	return n
}

// ReadAt reads up to len(dst) bytes at off from the logical file identified
// by key and size, populating missing blocks via fetch. It follows
// io.ReaderAt semantics: it returns n < len(dst) together with io.EOF when the
// declared size ends before dst is full (or when the source ends early), and
// a nil error when all len(dst) bytes were read. off must not be negative and
// size must not be negative. A zero-length dst performs no I/O and returns
// (0, nil). An off at or beyond size returns (0, io.EOF), after applying any
// pending size-change invalidation for the key.
//
// fetch is called as fetch(ctx, blockStart, blockLength) for whole blocks and
// must return a reader covering the requested range; the cache closes it.
// fetch must honor ctx, which is canceled by Close. The same key and size
// must map to the same data for all concurrent callers: singleflight shares
// the first caller's fetch with every waiter and with read-ahead.
//
// readAhead, when positive, is the number of bytes past the end of the
// requested range to prefetch asynchronously. It is rounded up to whole
// blocks, clamped to size, and at most rangeCacheMaxPrefetchBlocks blocks are
// queued per call; work is executed by two background workers and excess
// queue entries are dropped rather than blocking the read. ReadAt returns as
// soon as the requested bytes are available and never waits for read-ahead.
// readAhead == 0 disables prefetch for this call.
//
// If a different size is seen for key than the cache recorded, that key's
// cached blocks and in-flight commits are invalidated first, including when
// size is zero. Call Invalidate when file contents change at the same size.
func (c *rangeCache) ReadAt(ctx context.Context, key string, size, off int64, dst []byte, fetch func(context.Context, int64, int64) (io.ReadCloser, error), readAhead int64) (int, error) {
	return c.readAt(ctx, rangeCacheKeyHash(key), size, off, dst, fetch, readAhead)
}

// ReadAtHash is ReadAt with a precomputed rangeCacheKeyHash(key). The VFS uses
// it to avoid hashing the same path again for its active-read bookkeeping.
func (c *rangeCache) ReadAtHash(ctx context.Context, hash string, size, off int64, dst []byte, fetch func(context.Context, int64, int64) (io.ReadCloser, error), readAhead int64) (int, error) {
	return c.readAt(ctx, hash, size, off, dst, fetch, readAhead)
}

func (c *rangeCache) readAt(ctx context.Context, hash string, size, off int64, dst []byte, fetch func(context.Context, int64, int64) (io.ReadCloser, error), readAhead int64) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if fetch == nil {
		return 0, errors.New("mount: range cache: nil fetch function")
	}
	if size < 0 {
		return 0, fmt.Errorf("mount: range cache: negative file size %d", size)
	}
	if off < 0 {
		return 0, fmt.Errorf("mount: range cache: negative offset %d", off)
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, errRangeCacheClosed
	}
	c.readWG.Add(1)
	c.mu.Unlock()
	defer c.readWG.Done()

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// Retry any block files whose earlier deletion failed before starting a
	// new read; successful cleanup frees both disk space and orphanSize.
	c.retryOrphans()

	// Apply a pending size change (including a truncation to zero) before
	// deciding that the read is empty or beyond EOF, so a stale block can
	// never satisfy a later read under the new size.
	now := c.now()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, errRangeCacheClosed
	}
	_, stale := c.keyForReadLocked(hash, size, now)
	c.mu.Unlock()
	c.removePaths(stale)
	defer func() {
		// Reads that only touch zero-length ranges, EOF or fail before any
		// block is committed must not leave an empty key state behind.
		c.mu.Lock()
		c.maybePruneEmptyKeyLocked(c.keys[hash])
		c.mu.Unlock()
	}()

	if len(dst) == 0 {
		return 0, nil
	}
	if off >= size {
		return 0, io.EOF
	}

	want := int64(len(dst))
	if want > size-off {
		want = size - off
	}
	end := off + want
	read := int64(0)
	for pos := off; pos < end; {
		if err := ctx.Err(); err != nil {
			return int(read), err
		}
		blockIdx := pos / c.blockSize
		blockStart := blockIdx * c.blockSize
		blockLen := rangeBlockLength(size, blockIdx, c.blockSize)
		blockOff := int(pos - blockStart)
		n := blockLen - int64(blockOff)
		if n > end-pos {
			n = end - pos
		}
		got, err := c.readBlock(ctx, hash, size, blockIdx, blockOff, dst[read:read+n], fetch)
		read += int64(got)
		if err != nil {
			return int(read), err
		}
		if int64(got) < n {
			return int(read), io.EOF
		}
		pos += n
	}
	if read < int64(len(dst)) {
		// The declared size ended before the destination was filled.
		return int(read), io.EOF
	}
	if readAhead > 0 && ctx.Err() == nil {
		c.schedulePrefetch(hash, size, end, readAhead, fetch)
	}
	return int(read), nil
}

// Invalidate drops every cached block for key and prevents fetches that were
// already in flight for the old generation from being admitted. Readers that
// already pinned a block finish reading it; new calls fetch fresh data. The
// backing files are removed (or deferred until a pinned reader releases
// them). Invalidate is safe to call for unknown keys, repeatedly, and
// concurrently with ReadAt; it is a no-op after Close.
func (c *rangeCache) Invalidate(key string) {
	hash := rangeCacheKeyHash(key)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	ks := c.keys[hash]
	if ks == nil {
		c.mu.Unlock()
		return
	}
	delete(c.keys, hash)
	paths := c.purgeKeyLocked(ks)
	c.mu.Unlock()
	c.removePaths(paths)
}

// TrimBlocksToSize drops cached blocks that are not compatible with the newly
// observed object size, while retaining valid prefix blocks. It is used when
// an unknown-size scan discovers the real size (growth or truncation).
func (c *rangeCache) TrimBlocksToSize(key string, size int64) {
	if size < 0 {
		return
	}
	hash := rangeCacheKeyHash(key)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	ks := c.keys[hash]
	if ks == nil {
		c.mu.Unlock()
		return
	}
	var paths []string
	for idx, e := range ks.blocks {
		if e.length != rangeBlockLength(size, idx, c.blockSize) {
			if p := c.removeEntryLocked(e); p != "" {
				paths = append(paths, p)
			}
		} else {
			// Retaining a length-compatible block is only an optimization;
			// content may have been rewritten in place. Revalidate on next hit.
			e.forceRevalidate = true
		}
	}
	// Adopt the observed size as the key's generation size; otherwise the next
	// known-size ReadAt sees MaxInt64 != size in keyForReadLocked and purges
	// every length-compatible prefix block we just retained.
	ks.size = size
	ks.terminalBlock = -1
	ks.observedSize = size
	// Reject any pre-trim in-flight flights/prefetch tasks for this key.
	ks.gen = c.nextGen
	c.nextGen++
	if len(ks.blocks) == 0 {
		c.maybePruneEmptyKeyLocked(ks)
	}
	c.mu.Unlock()
	c.removePaths(paths)
	c.enforceBudget()
}

// HasKey reports whether the cache currently has a key state for key. It is
// used by the VFS to prune its path bookkeeping after cache eviction/expiry.
func (c *rangeCache) HasKey(key string) bool {
	return c.HasKeyHash(rangeCacheKeyHash(key))
}

func (c *rangeCache) HasKeyHash(hash string) bool {
	c.mu.Lock()
	_, ok := c.keys[hash]
	c.mu.Unlock()
	return ok
}

// Close stops the cache. It cancels all outstanding fetches and prefetch
// work, waits for prefetch workers, in-flight fetches and active ReadAt calls
// to finish, and removes the session's own directory. It does not remove the
// caller-supplied cache root and never touches another rangeCache instance's
// files. Shutdown is once-only and idempotent; if session directory removal
// fails transiently, later Close calls retry it and may return a different
// result. After Close begins, no new background fetch is started and ReadAt
// returns errRangeCacheClosed. fetch implementations must honor their context
// for Close to return promptly.
func (c *rangeCache) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		c.cancel()
		// Fetch goroutines and prefetch workers are tracked by wg; active
		// ReadAt callers are tracked by readWG. Cancel first so blocked
		// fetches return, then wait for flights, workers and readers before
		// removing files they may still be reading.
		c.wg.Wait()
		c.readWG.Wait()
		c.releaseQueuedPrefetch()
		close(c.heartbeatStop)
		c.heartbeatWG.Wait()
		c.mu.Lock()
		for _, ks := range c.keys {
			for _, e := range ks.blocks {
				c.closeEntryFileLocked(e)
			}
		}
		c.retainedFiles = 0
		c.mu.Unlock()
		var leaseErr error
		var removesFile bool
		if c.lease != nil {
			removesFile = c.lease.releaseRemovesFile()
			leaseErr = c.lease.release()
			c.lease = nil
		}
		if c.leasePath != "" {
			if removesFile {
				if leaseErr != nil {
					owned, ownErr := true, error(nil)
					if c.leaseRef != nil {
						owned, ownErr = c.leaseRef.pathStillOwned()
					}
					if ownErr != nil {
						leaseErr = errors.Join(leaseErr, ownErr)
						c.leaseCleanupPath = c.leasePath
					} else if owned {
						if rmErr := os.Remove(c.leasePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
							leaseErr = errors.Join(leaseErr, rmErr)
							c.leaseCleanupPath = c.leasePath
						}
					}
				}
			} else {
				if rmErr := os.Remove(c.leasePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					leaseErr = errors.Join(leaseErr, rmErr)
					c.leaseCleanupPath = c.leasePath
				}
			}
			c.leasePath = ""
		}
		c.closeErr = errors.Join(leaseErr, c.removeSessionDir())
	})
	c.closeCleanupMu.Lock()
	defer c.closeCleanupMu.Unlock()
	if c.closeErr != nil {
		// A transient failure (for example a Windows directory handle) must
		// not latch the session-directory leak forever; retry removal on later
		// Close calls.
		var errs []error
		if c.leaseCleanupPath != "" {
			owned, ownErr := true, error(nil)
			if c.leaseRef != nil {
				owned, ownErr = c.leaseRef.pathStillOwned()
			}
			if ownErr != nil {
				errs = append(errs, ownErr)
			} else if !owned {
				c.leaseCleanupPath = ""
			} else if err := os.Remove(c.leaseCleanupPath); err == nil || errors.Is(err, os.ErrNotExist) {
				c.leaseCleanupPath = ""
			} else {
				errs = append(errs, err)
			}
		}
		if err := c.removeSessionDir(); err != nil {
			errs = append(errs, err)
		}
		c.closeErr = errors.Join(errs...)
	}
	return c.closeErr
}

func (c *rangeCache) releaseQueuedPrefetch() {
	for {
		select {
		case task := <-c.prefetchCh:
			c.releasePrefetchRef(task.ks)
		default:
			return
		}
	}
}

func (c *rangeCache) removeSessionDir() error {
	remove := c.removeDir
	if remove == nil {
		remove = os.RemoveAll
	}
	if err := remove(c.dir); err != nil {
		return fmt.Errorf("mount: range cache: remove session directory: %w", err)
	}
	c.mu.Lock()
	clear(c.removed)
	clear(c.failedRemoved)
	c.orphanSize = 0
	c.orphanPending.Store(false)
	c.mu.Unlock()
	return nil
}

// keyForReadLocked returns the key state for hash, creating it or resetting
// it when the declared size changed. Stale files that can be removed
// immediately are returned for deletion outside the lock. c.mu must be held.
func (c *rangeCache) keyForReadLocked(hash string, size int64, now time.Time) (*rangeKeyState, []string) {
	ks := c.keys[hash]
	if ks == nil {
		ks = &rangeKeyState{
			hash:          hash,
			size:          size,
			gen:           c.nextGen,
			blocks:        make(map[int64]*rangeBlockEntry),
			terminalBlock: -1,
			observedSize:  -1,
		}
		c.nextGen++
		c.keys[hash] = ks
		return ks, nil
	}
	if ks.size == size {
		return ks, nil
	}
	if ks.observedSize >= 0 {
		if ks.size == math.MaxInt64 && ks.observedSize == size {
			ks.size = size
			return ks, nil
		}
		if size == math.MaxInt64 && ks.size == ks.observedSize {
			for idx, e := range ks.blocks {
				if e.length >= 0 && e.length < rangeBlockLength(size, idx, c.blockSize) {
					// A finite-size tail fetch only asked for the remaining
					// bytes and cannot reveal growth. Re-probe shorts with
					// the full unknown-size block width before trusting EOF.
					e.forceRevalidate = true
				}
			}
			ks.size = size
			return ks, nil
		}
	}
	paths := c.purgeKeyLocked(ks)
	ks.size = size
	ks.gen = c.nextGen
	c.nextGen++
	return ks, paths
}

// purgeKeyLocked removes every cached block of ks from the indexes and marks
// its entry removed, returning files that can be deleted immediately. Pinned
// entries have their file removed when the last reader unpins them. c.mu must
// be held.
func (c *rangeCache) purgeKeyLocked(ks *rangeKeyState) []string {
	var paths []string
	for _, e := range ks.blocks {
		if p := c.removeEntryLocked(e); p != "" {
			paths = append(paths, p)
		}
	}
	clear(ks.blocks)
	ks.terminalBlock = -1
	ks.observedSize = -1
	return paths
}

// removeEntryLocked unlinks e from the block index, LRU and expiry lists and
// marks it removed. It returns e.path when no reader pins the file (so the
// caller can remove it outside the lock), or "" when removal is deferred to
// unpinEntry. c.mu must be held.
func (c *rangeCache) removeEntryLocked(e *rangeBlockEntry) string {
	if e.removed {
		return ""
	}
	e.removed = true
	if e.ks != nil && e.ks.blocks[e.block] == e {
		delete(e.ks.blocks, e.block)
		if e.ks.terminalBlock == e.block {
			e.ks.terminalBlock = -1
		}
	}
	if e.lruElem != nil {
		c.lru.Remove(e.lruElem)
		e.lruElem = nil
	}
	if e.expElem != nil {
		c.expOrder.Remove(e.expElem)
		e.expElem = nil
	}
	if e.path != "" {
		c.removed[e.path] = removedCacheFile{size: e.length, deferred: e.pins > 0}
	}
	c.totalSize -= e.length
	if e.pins == 0 {
		c.closeEntryFileLocked(e)
		return e.path
	}
	if e.path != "" {
		// The file remains on disk until the last reader unpins it; count its
		// bytes against the cache budget until deletion actually succeeds.
		info := c.removed[e.path]
		info.accounted = true
		c.removed[e.path] = info
		c.orphanSize += e.length
	}
	return ""
}

func (c *rangeCache) closeEntryFileLocked(e *rangeBlockEntry) {
	if e.file == nil {
		return
	}
	_ = e.file.Close()
	e.file = nil
	if c.retainedFiles > 0 {
		c.retainedFiles--
	}
}

// removePaths removes files whose entries have already been unlinked and
// retries files whose earlier removal failed. A failed delete remains counted
// in orphanSize (and therefore against maxSize) until a later retry or Close
// removes the session directory.
func (c *rangeCache) removePaths(paths []string) {
	if len(paths) == 0 && !c.orphanPending.Load() {
		return
	}
	retry := make([]string, 0, len(paths))
	var seen map[string]bool
	for _, p := range paths {
		if p != "" {
			if seen == nil {
				seen = make(map[string]bool, len(paths))
			}
			if seen[p] {
				continue
			}
			seen[p] = true
			retry = append(retry, p)
		}
	}
	c.mu.Lock()
	for p := range c.failedRemoved {
		if !seen[p] {
			if seen == nil {
				seen = make(map[string]bool, len(paths))
			}
			seen[p] = true
			retry = append(retry, p)
		}
	}
	c.mu.Unlock()
	removeFile := c.removeFile
	if removeFile == nil {
		removeFile = os.Remove
	}
	for _, p := range retry {
		err := removeFile(p)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			c.mu.Lock()
			if info, ok := c.removed[p]; ok {
				delete(c.removed, p)
				delete(c.failedRemoved, p)
				if info.accounted {
					c.orphanSize -= info.size
					if c.orphanSize < 0 {
						c.orphanSize = 0
					}
				}
			}
			c.mu.Unlock()
			continue
		}
		c.mu.Lock()
		if info, ok := c.removed[p]; ok && !info.failed {
			info.failed = true
			if !info.accounted {
				info.accounted = true
				c.orphanSize += info.size
			}
			c.removed[p] = info
			c.failedRemoved[p] = struct{}{}
			c.orphanPending.Store(true)
		}
		c.mu.Unlock()
		log.Warnf("mount: range cache: remove cached block %s: %v", p, err)
	}
}

// retryOrphans retries deletions of block files that previously failed to
// unlink, freeing their orphanSize accounting when the filesystem recovers.
func (c *rangeCache) retryOrphans() {
	if !c.orphanPending.Load() {
		return
	}
	c.removePaths(nil)
	c.mu.Lock()
	c.orphanPending.Store(len(c.failedRemoved) > 0)
	c.mu.Unlock()
}

// discardUnadmitted removes a block file that was never linked into the cache
// index (a stale/duplicate/oversized committed block or its temporary file).
// Failures are tracked like evicted blocks so they are retried and keep
// counting against the budget until reclaimed.
func (c *rangeCache) discardUnadmitted(path string, size int64) {
	if path == "" {
		return
	}
	c.mu.Lock()
	if _, exists := c.removed[path]; !exists {
		c.removed[path] = removedCacheFile{size: size}
	}
	c.mu.Unlock()
	c.removePaths([]string{path})
	c.enforceBudget()
}

// enforceBudget evicts unpinned blocks until totalSize+orphanSize fits maxSize
// again. It is called after admissions/deletions when a removal failure may
// have pushed the accounting over budget.
func (c *rangeCache) enforceBudget() {
	if c.maxSize <= 0 {
		return
	}
	for {
		c.mu.Lock()
		if c.closed || c.totalSize+c.orphanSize <= c.maxSize {
			c.mu.Unlock()
			return
		}
		paths, emptied := c.evictForLocked(0)
		for _, ks := range emptied {
			c.maybePruneEmptyKeyLocked(ks)
		}
		c.mu.Unlock()
		if len(paths) == 0 {
			// Pinned blocks (or undeletable orphans) leave no further victim.
			return
		}
		c.removePaths(paths)
	}
}

// expireLocked drops blocks whose age has reached maxAge, returning files to
// remove. The expiry list is in admission order (cachedAt is non-decreasing),
// so the scan stops at the first block that is still valid. c.mu must be
// held.
func (c *rangeCache) expireLocked(now time.Time) (paths []string, emptied []*rangeKeyState) {
	if c.maxAge <= 0 {
		return nil, nil
	}
	for f := c.expOrder.Front(); f != nil; {
		next := f.Next()
		e := f.Value.(*rangeBlockEntry)
		if now.Sub(e.cachedAt) < c.maxAge {
			break
		}
		if p := c.removeEntryLocked(e); p != "" {
			paths = append(paths, p)
		}
		if len(e.ks.blocks) == 0 {
			emptied = append(emptied, e.ks)
		}
		f = next
	}
	return paths, emptied
}

// evictForLocked removes least-recently-used unpinned entries until need more
// bytes fit under maxSize. It never evicts a pinned entry. If all remaining
// candidates are pinned, it stops; the caller checks the budget again. c.mu
// must be held.
func (c *rangeCache) evictForLocked(need int64) (paths []string, emptied []*rangeKeyState) {
	if c.maxSize <= 0 {
		return nil, nil
	}
	// Walk the LRU once instead of restarting from the front after every
	// eviction; otherwise a pinned prefix is rescanned for each victim.
	for f := c.lru.Front(); f != nil && c.totalSize+c.orphanSize+need > c.maxSize; {
		next := f.Next()
		e := f.Value.(*rangeBlockEntry)
		if e.pins == 0 {
			if p := c.removeEntryLocked(e); p != "" {
				paths = append(paths, p)
			}
			if len(e.ks.blocks) == 0 {
				emptied = append(emptied, e.ks)
			}
		}
		f = next
	}
	return paths, emptied
}

// keyHasActiveWorkLocked reports whether an in-flight flight or a queued
// prefetch still references ks. Such key state must remain indexed so those
// operations can validate their generation and commit their blocks.
func (c *rangeCache) keyHasActiveWorkLocked(ks *rangeKeyState) bool {
	if ks == nil {
		return false
	}
	if c.prefetchRefs[ks] > 0 {
		return true
	}
	for fid := range c.inflight {
		if fid.hash == ks.hash && fid.gen == ks.gen {
			return true
		}
	}
	return false
}

func (c *rangeCache) maybePruneEmptyKeyLocked(ks *rangeKeyState) {
	if ks == nil || len(ks.blocks) > 0 || c.keys[ks.hash] != ks || c.keyHasActiveWorkLocked(ks) {
		return
	}
	delete(c.keys, ks.hash)
}

func (c *rangeCache) releasePrefetchRefLocked(ks *rangeKeyState) {
	if ks == nil {
		return
	}
	if n := c.prefetchRefs[ks] - 1; n > 0 {
		c.prefetchRefs[ks] = n
	} else {
		delete(c.prefetchRefs, ks)
		c.maybePruneEmptyKeyLocked(ks)
	}
}

func (c *rangeCache) releasePrefetchRef(ks *rangeKeyState) {
	c.mu.Lock()
	c.releasePrefetchRefLocked(ks)
	c.mu.Unlock()
}

// acquireBlock atomically resolves a block request to either a pinned cache
// entry or an in-flight fetch. The cache lookup and the in-flight lookup
// happen under the same lock, so two concurrent misses cannot both start a
// fetch and a reader cannot slip between a completing fetch and its cached
// entry. Stale file paths are returned for removal outside the lock.
func (c *rangeCache) acquireBlock(hash string, size, blockIdx, want int64, fetch rangeFetchFunc) (*rangeBlockEntry, *rangeBlockFlight, []string, error) {
	now := c.now()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, nil, nil, errRangeCacheClosed
	}
	ks, stale := c.keyForReadLocked(hash, size, now)
	if existing := ks.blocks[blockIdx]; existing != nil {
		if !existing.forceRevalidate && c.validBlockEntry(existing, want, size, now) {
			existing.pins++
			existing.lastUsed = now
			if existing.lruElem != nil {
				c.lru.MoveToBack(existing.lruElem)
			}
			c.mu.Unlock()
			return existing, nil, stale, nil
		}
		if p := c.removeEntryLocked(existing); p != "" {
			stale = append(stale, p)
		}
	}
	fid := rangeFlightID{hash: hash, gen: ks.gen, block: blockIdx, want: want}
	fl := c.inflight[fid]
	if fl == nil {
		fl = &rangeBlockFlight{
			id:      fid,
			keyHash: hash,
			size:    size,
			block:   blockIdx,
			offset:  blockIdx * c.blockSize,
			want:    want,
			ks:      ks,
			gen:     ks.gen,
			done:    make(chan struct{}),
		}
		c.inflight[fid] = fl
		c.wg.Add(1)
		go c.runFlight(fl, fetch)
	}
	c.mu.Unlock()
	return nil, fl, stale, nil
}

// validBlockEntry reports whether a cached block can satisfy the nominal
// block length. For unknown-size reads a shorter non-empty entry is a cached
// terminal block and remains valid for requests inside its prefix.
func (c *rangeCache) validBlockEntry(e *rangeBlockEntry, want, size int64, now time.Time) bool {
	if e == nil || (c.maxAge > 0 && now.Sub(e.cachedAt) >= c.maxAge) {
		return false
	}
	if e.length == want {
		return true
	}
	return size == math.MaxInt64 && e.length >= 0 && e.length < want
}

// readBlock serves the part of one block described by blockOff and dst from
// either the disk cache or an in-flight fetch. On a cache hit dst is read
// directly from the block file; on a miss the bytes are copied from the
// flight's in-memory result after the flight completes. A corrupt or
// unreadable cached entry is dropped and fetched again.
func (c *rangeCache) readBlock(ctx context.Context, hash string, size, blockIdx int64, blockOff int, dst []byte, fetch rangeFetchFunc) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	want := rangeBlockLength(size, blockIdx, c.blockSize)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		entry, fl, stale, err := c.acquireBlock(hash, size, blockIdx, want, fetch)
		c.removePaths(stale)
		if err != nil {
			return 0, err
		}
		if entry != nil {
			// For unknown-size reads any cached full block may outlive an
			// in-place truncation. Revalidate aged blocks on the same window.
			if size == math.MaxInt64 && entry.length == want && c.now().Sub(entry.cachedAt) >= rangeCacheUnknownFullBlockRevalidate {
				c.mu.Lock()
				p := c.removeEntryLocked(entry)
				c.maybePruneEmptyKeyLocked(entry.ks)
				c.mu.Unlock()
				c.removePaths([]string{p})
				c.unpinEntry(entry)
				continue
			}
			// A cached unknown-size terminal block is only a point-in-time EOF
			// observation. Reads reaching its end use the short EOF TTL;
			// interior reads use the longer full-block TTL to limit refetching
			// large terminal blocks after metadata-only same-size rewrites.
			if entry.length < want {
				ttl := rangeCacheUnknownFullBlockRevalidate
				if entry.length-int64(blockOff) <= int64(len(dst)) {
					ttl = rangeCacheUnknownEOFRevalidate
				}
				if c.now().Sub(entry.cachedAt) >= ttl {
					c.mu.Lock()
					p := c.removeEntryLocked(entry)
					c.maybePruneEmptyKeyLocked(entry.ks)
					c.mu.Unlock()
					c.removePaths([]string{p})
					c.unpinEntry(entry)
					continue
				}
			}
			// A cached unknown-size terminal block can be shorter than the
			// nominal block length; serve its available prefix and report EOF.
			target := dst
			if available := entry.length - int64(blockOff); available < int64(len(target)) {
				if available < 0 {
					available = 0
				}
				target = dst[:available]
			}
			var rerr error
			if len(target) > 0 {
				rerr = c.readEntry(entry, blockOff, target)
			}
			if rerr == nil {
				c.unpinEntry(entry)
				if len(target) < len(dst) {
					return len(target), io.EOF
				}
				return len(dst), nil
			}
			lastErr = rerr
			// Drop the unusable entry and retry; the next iteration will
			// either fetch the block or join someone else's fetch.
			c.mu.Lock()
			p := c.removeEntryLocked(entry)
			c.maybePruneEmptyKeyLocked(entry.ks)
			c.mu.Unlock()
			c.removePaths([]string{p})
			c.unpinEntry(entry)
			continue
		}
		select {
		case <-fl.done:
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-c.ctx.Done():
			return 0, errRangeCacheClosed
		}
		data, ferr := fl.data, fl.err
		n := 0
		if blockOff < len(data) {
			n = copy(dst, data[blockOff:])
		}
		if ferr != nil {
			return n, ferr
		}
		if n < len(dst) {
			return n, io.EOF
		}
		return n, nil
	}
	if lastErr == nil {
		lastErr = errors.New("cached block could not be read")
	}
	return 0, fmt.Errorf("mount: range cache: block %d: %w", blockIdx, lastErr)
}

func validateEntryFile(f *os.File, path string, expectedLen int64) error {
	fi, statErr := f.Stat()
	if statErr != nil {
		return statErr
	}
	pfi, pathErr := os.Stat(path)
	if pathErr != nil {
		return pathErr
	}
	if fi.Size() != expectedLen || pfi.Size() != expectedLen || !os.SameFile(fi, pfi) {
		return fmt.Errorf("cached block file changed: handle size %d, path size %d, want %d", fi.Size(), pfi.Size(), expectedLen)
	}
	return nil
}

// entryFile returns a read-only handle for an entry. Cached handles are reused
// only after checking that the path still names the same file with the
// expected size. The caller must hold a pin on the entry; removal closes
// cached handles only after the last pin is released. The transient result is
// true when the retained-handle cap was reached and the caller must close the
// returned handle after reading.
func (c *rangeCache) entryFile(entry *rangeBlockEntry) (*os.File, bool, error) {
	c.mu.Lock()
	f := entry.file
	c.mu.Unlock()
	if f != nil {
		if err := validateEntryFile(f, entry.path, entry.length); err != nil {
			return nil, false, err
		}
		return f, false, nil
	}
	f, err := openCacheBlockFile(entry.path)
	if err != nil {
		return nil, false, err
	}
	if err := validateEntryFile(f, entry.path, entry.length); err != nil {
		_ = f.Close()
		return nil, false, err
	}
	c.mu.Lock()
	if entry.file == nil {
		if c.retainedFiles >= rangeCacheMaxOpenFiles {
			c.mu.Unlock()
			return f, true, nil
		}
		entry.file = f
		c.retainedFiles++
		c.mu.Unlock()
		return f, false, nil
	}
	existing := entry.file
	c.mu.Unlock()
	_ = f.Close()
	if err := validateEntryFile(existing, entry.path, entry.length); err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (c *rangeCache) readEntry(entry *rangeBlockEntry, off int, dst []byte) error {
	f, transient, err := c.entryFile(entry)
	if err != nil {
		return err
	}
	if transient {
		defer func() { _ = f.Close() }()
	}
	n, rerr := f.ReadAt(dst, int64(off))
	if n == len(dst) {
		return nil
	}
	if rerr != nil {
		return rerr
	}
	return io.ErrUnexpectedEOF
}

// unpinEntry releases a reader's pin. If the entry was removed while pinned,
// its file is deleted now that no reader can still open it.
func (c *rangeCache) unpinEntry(e *rangeBlockEntry) {
	c.mu.Lock()
	e.pins--
	var path string
	var file *os.File
	if e.pins == 0 && e.removed {
		path = e.path
		if path != "" {
			if info, ok := c.removed[path]; ok && info.deferred {
				info.deferred = false
				c.removed[path] = info
			}
		}
		file = e.file
		e.file = nil
		if file != nil && c.retainedFiles > 0 {
			c.retainedFiles--
		}
	}
	c.mu.Unlock()
	if file != nil {
		_ = file.Close()
	}
	if path != "" {
		c.removePaths([]string{path})
		c.enforceBudget()
	}
}

// runFlight fetches one block, commits it to the disk cache when the full
// expected block was received and the key generation is still current, then
// wakes waiters and unregisters the flight. All flights are tracked by c.wg.
func (c *rangeCache) runFlight(fl *rangeBlockFlight, fetch rangeFetchFunc) {
	defer c.wg.Done()
	data, cacheable, err := c.fetchBlock(fl, fetch)
	fl.data = data
	fl.err = err
	if cacheable {
		c.commitBlock(fl, data)
	}
	c.mu.Lock()
	if c.inflight[fl.id] == fl {
		delete(c.inflight, fl.id)
	}
	c.maybePruneEmptyKeyLocked(fl.ks)
	c.mu.Unlock()
	close(fl.done)
}

// fetchBlock performs the network fetch for one flight using the cache
// lifetime context. It reads exactly want bytes or returns the shorter data
// and error. A short reader (EOF before want bytes) is reported as nil error
// with short data; it is cacheable only as the terminal block of an
// unknown-size read. The reader is always closed. Read errors are wrapped so
// errors.Is still finds the underlying error.
func (c *rangeCache) fetchBlock(fl *rangeBlockFlight, fetch rangeFetchFunc) (data []byte, cacheable bool, err error) {
	if cerr := c.ctx.Err(); cerr != nil {
		return nil, false, errRangeCacheClosed
	}
	rc, ferr := fetch(c.ctx, fl.offset, fl.want)
	if ferr != nil {
		if rc != nil {
			_ = rc.Close()
		}
		return nil, false, fmt.Errorf("mount: range cache: fetch block %d: %w", fl.block, ferr)
	}
	if rc == nil {
		return nil, false, fmt.Errorf("mount: range cache: fetch block %d: nil reader", fl.block)
	}
	defer func() { _ = rc.Close() }()

	// blockSize is capped at 256 MiB, so int(fl.want) always fits.
	buf := make([]byte, int(fl.want))
	n, rerr := io.ReadFull(rc, buf)
	data = buf[:n]
	switch rerr {
	case nil:
		return data, true, nil
	case io.EOF, io.ErrUnexpectedEOF:
		// For unknown-size reads the backend EOF defines the terminal block;
		// cache the short block so repeated reads in the tail stay local.
		if fl.size == math.MaxInt64 {
			return data, true, nil
		}
		return data, false, nil
	default:
		return data, false, fmt.Errorf("mount: range cache: read block %d: %w", fl.block, rerr)
	}
}

// commitBlock writes a fully fetched block to the session directory and
// admits it to the cache indexes if the key state is still the one the flight
// was started for. All disk I/O and the expensive validation happen outside
// c.mu; only index updates and budget checks hold it.
func (c *rangeCache) commitBlock(fl *rangeBlockFlight, data []byte) {
	dataLen := int64(len(data))
	if dataLen > fl.want || (dataLen != fl.want && fl.size != math.MaxInt64) {
		return
	}
	// A transient delete failure may have left orphan files counted against
	// the budget; try to reclaim them before deciding this block cannot fit.
	c.retryOrphans()
	// Cheap pre-check before allocating and writing a block that may already
	// be stale.
	c.mu.Lock()
	if c.closed || c.keys[fl.keyHash] != fl.ks || fl.ks.gen != fl.gen || fl.ks.size != fl.size {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	if c.maxSize > 0 && dataLen > c.maxSize {
		// The block can never be admitted; pass it through from flight memory
		// without writing and immediately deleting a temp/cache file.
		return
	}
	tmp, werr := c.writeTemp(data)
	if werr != nil {
		return
	}
	final := filepath.Join(c.dir, fmt.Sprintf("%s-%d-%d.blk", fl.keyHash, fl.block, c.fileSeq.Add(1)))
	if rerr := os.Rename(tmp, final); rerr != nil {
		c.discardUnadmitted(tmp, dataLen)
		return
	}

	var paths []string
	var emptied []*rangeKeyState
	c.mu.Lock()
	if c.closed || c.keys[fl.keyHash] != fl.ks || fl.ks.gen != fl.gen || fl.ks.size != fl.size {
		// Invalidate or a size change raced with the write; the filename is
		// unique to this flight, so removing it cannot affect a newer entry.
		c.mu.Unlock()
		c.discardUnadmitted(final, dataLen)
		return
	}
	now := c.now()
	ks := fl.ks
	pruneEmptied := func(includeCurrent bool) {
		for _, ek := range emptied {
			if ek == nil || (!includeCurrent && ek == ks) {
				continue
			}
			c.maybePruneEmptyKeyLocked(ek)
		}
	}
	if old := ks.blocks[fl.block]; old != nil {
		if c.validBlockEntry(old, fl.want, fl.size, now) {
			// Another flight already admitted a valid block for this index.
			c.mu.Unlock()
			c.discardUnadmitted(final, dataLen)
			return
		}
		if p := c.removeEntryLocked(old); p != "" {
			paths = append(paths, p)
		}
		if len(ks.blocks) == 0 {
			emptied = append(emptied, ks)
		}
	}
	if c.maxAge > 0 {
		p, e := c.expireLocked(now)
		paths = append(paths, p...)
		emptied = append(emptied, e...)
	}
	if c.maxSize > 0 {
		if dataLen > c.maxSize {
			// A single block larger than the budget is passed through to the
			// caller from flight memory but is never cached.
			pruneEmptied(true)
			c.mu.Unlock()
			c.discardUnadmitted(final, dataLen)
			c.removePaths(paths)
			c.enforceBudget()
			return
		}
		p, e := c.evictForLocked(dataLen)
		paths = append(paths, p...)
		emptied = append(emptied, e...)
		if c.totalSize+c.orphanSize+dataLen > c.maxSize {
			// Pinned blocks occupy the remaining budget; skip caching this
			// block instead of exceeding maxSize or evicting a pinned block.
			pruneEmptied(true)
			c.mu.Unlock()
			c.discardUnadmitted(final, dataLen)
			c.removePaths(paths)
			c.enforceBudget()
			return
		}
	}
	e := &rangeBlockEntry{
		ks:       ks,
		block:    fl.block,
		path:     final,
		length:   dataLen,
		cachedAt: now,
		lastUsed: now,
	}
	e.lruElem = c.lru.PushBack(e)
	if c.maxAge > 0 {
		e.expElem = c.expOrder.PushBack(e)
		// cachedAt is sampled under c.mu, so admissions are normally already in
		// timestamp order; the backward walk still handles clock jumps.
		// expireLocked may safely stop at the first still-valid entry.
		for prev := e.expElem.Prev(); prev != nil; prev = e.expElem.Prev() {
			if !prev.Value.(*rangeBlockEntry).cachedAt.After(e.cachedAt) {
				break
			}
			c.expOrder.MoveBefore(e.expElem, prev)
		}
	}
	ks.blocks[fl.block] = e
	if e.length >= 0 && e.length < rangeBlockLength(ks.size, e.block, c.blockSize) {
		if e.block > ks.terminalBlock {
			ks.terminalBlock = e.block
		}
	}
	c.totalSize += e.length
	pruneEmptied(false)
	c.mu.Unlock()
	c.removePaths(paths)
	c.enforceBudget()
}

// writeTemp writes data to a uniquely named temporary file in the session
// directory and returns its path. The caller renames it into place or removes
// it. Temp files never appear in the cache index, so a partial write can
// never be observed as a cached block.
func (c *rangeCache) writeTemp(data []byte) (string, error) {
	f, err := os.CreateTemp(c.dir, ".rc-*.tmp")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		c.discardUnadmitted(name, int64(len(data)))
		return "", werr
	}
	if cerr := f.Close(); cerr != nil {
		c.discardUnadmitted(name, int64(len(data)))
		return "", cerr
	}
	return name, nil
}

// schedulePrefetch queues blocks after the requested range for asynchronous
// fetch. It runs after ReadAt has already returned the requested bytes. The
// window is [after, after+readAhead) clamped to size, rounded up to whole
// blocks, and capped at rangeCacheMaxPrefetchBlocks. Blocks already cached or
// in flight for the same generation are skipped; queue overflow is dropped.
func (c *rangeCache) schedulePrefetch(hash string, size, after, readAhead int64, fetch rangeFetchFunc) {
	if readAhead <= 0 || after >= size || fetch == nil {
		return
	}
	end := after + readAhead
	if end < after || end > size {
		end = size
	}
	if end <= after {
		return
	}
	firstBlock := after / c.blockSize
	if after%c.blockSize != 0 {
		firstBlock++
	}
	lastBlock := (end - 1) / c.blockSize
	if lastBlock < firstBlock {
		return
	}
	if lastBlock-firstBlock+1 > rangeCacheMaxPrefetchBlocks {
		lastBlock = firstBlock + rangeCacheMaxPrefetchBlocks - 1
	}
	now := c.now()
	var tasks []rangePrefetchTask
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	ks := c.keys[hash]
	if ks == nil || ks.size != size {
		c.mu.Unlock()
		return
	}
	gen := ks.gen
	terminalBlock := int64(-1)
	if size == math.MaxInt64 {
		if ks.terminalBlock >= 0 {
			if e := ks.blocks[ks.terminalBlock]; e != nil && e.length >= 0 &&
				e.length < rangeBlockLength(size, e.block, c.blockSize) &&
				(c.maxAge <= 0 || now.Sub(e.cachedAt) < c.maxAge) {
				terminalBlock = ks.terminalBlock
			}
		}
		if terminalBlock < 0 {
			for idx, e := range ks.blocks {
				if idx > terminalBlock && e.length >= 0 && e.length < rangeBlockLength(size, idx, c.blockSize) &&
					(c.maxAge <= 0 || now.Sub(e.cachedAt) < c.maxAge) {
					terminalBlock = idx
				}
			}
			ks.terminalBlock = terminalBlock
		}
	}
	if terminalBlock >= 0 && firstBlock > terminalBlock {
		c.mu.Unlock()
		return
	}
	for b := firstBlock; b <= lastBlock; b++ {
		if terminalBlock >= 0 && b > terminalBlock {
			break
		}
		blockLen := rangeBlockLength(size, b, c.blockSize)
		if c.maxSize > 0 && blockLen > c.maxSize {
			// Blocks larger than the whole cache budget are never admitted
			// by commitBlock; fetching them ahead would be pure churn.
			continue
		}
		if e := ks.blocks[b]; e != nil {
			if c.validBlockEntry(e, blockLen, size, now) {
				continue
			}
		}
		if _, ok := c.inflight[rangeFlightID{hash: hash, gen: gen, block: b, want: blockLen}]; ok {
			continue
		}
		tasks = append(tasks, rangePrefetchTask{
			hash:  hash,
			size:  size,
			gen:   gen,
			ks:    ks,
			block: b,
			fetch: fetch,
		})
	}
	for _, task := range tasks {
		c.prefetchRefs[task.ks]++
	}
	c.mu.Unlock()
	for i, task := range tasks {
		select {
		case c.prefetchCh <- task:
		default:
			// The queue is full; skip the rest instead of delaying ReadAt.
			c.mu.Lock()
			for _, dropped := range tasks[i:] {
				c.releasePrefetchRefLocked(dropped.ks)
			}
			c.mu.Unlock()
			return
		}
	}
}

// prefetchWorker consumes prefetch tasks until Close cancels the cache
// context. Workers are started by newRangeCache and tracked by c.wg.
func (c *rangeCache) prefetchWorker() {
	defer c.wg.Done()
	for {
		select {
		case <-c.ctx.Done():
			return
		case task := <-c.prefetchCh:
			c.runPrefetch(task)
		}
	}
}

// runPrefetch handles one prefetch task. It validates the key generation,
// skips blocks that became cached or in flight, and otherwise starts a
// background flight and waits for it so at most rangeCachePrefetchWorkers
// background fetches run concurrently.
func (c *rangeCache) runPrefetch(task rangePrefetchTask) {
	defer c.releasePrefetchRef(task.ks)
	if c.ctx.Err() != nil {
		return
	}
	now := c.now()
	c.mu.Lock()
	if c.closed || c.keys[task.hash] != task.ks || task.ks.gen != task.gen || task.ks.size != task.size {
		c.mu.Unlock()
		return
	}
	want := rangeBlockLength(task.size, task.block, c.blockSize)
	if want <= 0 {
		c.mu.Unlock()
		return
	}
	if e := task.ks.blocks[task.block]; e != nil {
		if c.validBlockEntry(e, want, task.size, now) {
			// A hit for read-ahead counts as a use for LRU purposes.
			e.lastUsed = now
			if e.lruElem != nil {
				c.lru.MoveToBack(e.lruElem)
			}
			c.mu.Unlock()
			return
		}
	}
	fid := rangeFlightID{hash: task.hash, gen: task.gen, block: task.block, want: want}
	if c.inflight[fid] != nil {
		c.mu.Unlock()
		return
	}
	fl := &rangeBlockFlight{
		id:      fid,
		keyHash: task.hash,
		size:    task.size,
		block:   task.block,
		offset:  task.block * c.blockSize,
		want:    want,
		ks:      task.ks,
		gen:     task.gen,
		done:    make(chan struct{}),
	}
	c.inflight[fid] = fl
	c.wg.Add(1)
	go c.runFlight(fl, task.fetch)
	c.mu.Unlock()
	select {
	case <-fl.done:
	case <-c.ctx.Done():
	}
}
