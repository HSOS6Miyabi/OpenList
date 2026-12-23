package mount

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	stdpath "path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	olnet "github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// OpenListBackend exposes one initialized OpenList storage driver and an
// actual subdirectory inside it as a mount Backend.
type OpenListBackend struct {
	storage           driver.Driver
	basePath          string
	caps              Capabilities
	extendedLocalRoot bool
}

// NewOpenListBackend creates a backend rooted at basePath inside storage.
// basePath uses OpenList driver path semantics (leading slash, cleaned).
func NewOpenListBackend(storage driver.Driver, basePath string) *OpenListBackend {
	cfg := storage.Config()
	st := storage.GetStorage()
	driverKey := strings.ToLower(st.Driver)
	readOnly := cfg.NoUpload
	if !readOnly {
		_, put := storage.(driver.Put)
		_, putResult := storage.(driver.PutResult)
		readOnly = !put && !putResult
	}
	normalizedBase := utils.FixAndCleanPath(basePath)
	extendedLocalRoot := runtime.GOOS == "windows" && driverKey == "local" && localRootUsesExtendedNamespace(st)
	if runtime.GOOS == "windows" && driverKey == "local" && !extendedLocalRoot {
		parts := strings.Split(normalizedBase, "/")
		for i, part := range parts {
			if part != "" && part != "." && part != ".." {
				if trimmed := strings.TrimRight(part, " ."); trimmed != "" {
					parts[i] = trimmed
				} else {
					// Win32 resolves dot/space-only final components such as
					// ".. ", ". " and "..." to the current directory; when
					// used as a basePath they must become "." so child paths
					// (which place the alias in an intermediate component)
					// resolve to the same directory.
					parts[i] = "."
				}
			}
		}
		normalizedBase = utils.FixAndCleanPath(strings.Join(parts, "/"))
	}
	return &OpenListBackend{
		storage:           storage,
		basePath:          normalizedBase,
		extendedLocalRoot: extendedLocalRoot,
		caps: Capabilities{
			Driver:       driverKey,
			Name:         cfg.Name,
			Local:        driverKey == "local",
			ReadOnly:     readOnly,
			RangeReads:   true,
			RandomWrites: !readOnly,
			// These drivers may only expose metadata or require a proxy
			// response; they are the high-latency cases the auto-tuner gives
			// a full, large-chunk cache.
			StreamingOnly: cfg.OnlyIndices || cfg.NoLinkURL,
			ProxyOnly:     cfg.OnlyProxy,
			PreferProxy:   cfg.PreferProxy,
			NoCache:       cfg.NoCache,
			OnlyIndices:   cfg.OnlyIndices,
		},
	}
}

func (b *OpenListBackend) Capabilities() Capabilities { return b.caps }

func (b *OpenListBackend) full(rel string) string {
	full, _ := b.fullPath(rel)
	return full
}

func (b *OpenListBackend) fullPath(rel string) (string, error) {
	raw := rel
	rel = strings.ReplaceAll(rel, "\\", "/")
	if runtime.GOOS == "windows" && b.caps.Local && !b.extendedLocalRoot {
		// Win32 resolves dot/space-only final components (such as ". ",
		// "...", ".. ") to the current directory; classify those whole-path
		// aliases as the mounted root. Intermediate components are left to
		// native Win32 resolution, which rejects trailing-dot directories.
		// Backend spellings tolerate leading/trailing separators here.
		if trimmed := strings.Trim(rel, "/"); trimmed != "" && trimmed != ".." && isDotSpaceOnly(trimmed) {
			rel = "."
		}
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			return "", invalidOperation("backend path %q escapes mounted root", raw)
		}
	}
	rel = strings.TrimLeft(rel, "/")
	if rel == "" || rel == "." {
		return b.basePath, nil
	}
	return utils.FixAndCleanPath(stdpath.Join(b.basePath, rel)), nil
}

func localRootUsesExtendedNamespace(st *model.Storage) bool {
	if st == nil {
		return false
	}
	var addition struct {
		RootFolderPath string `json:"root_folder_path"`
	}
	if err := json.Unmarshal([]byte(st.Addition), &addition); err != nil {
		return false
	}
	root := strings.TrimSpace(addition.RootFolderPath)
	lower := strings.ToLower(root)
	// Only the extended-length \\?\ namespace reliably preserves literal
	// trailing spaces/dots in Win32 creation calls; device prefixes such as
	// \\.\ and //?/ still normalize them.
	return strings.HasPrefix(lower, `\\?\`)
}

func isDotSpaceOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '.' && s[i] != ' ' {
			return false
		}
	}
	return true
}

func (b *OpenListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	full, err := b.fullPath(rel)
	if err != nil {
		return nil, err
	}
	objs, err := op.List(ctx, b.storage, full, model.ListArgs{})
	if err != nil {
		return nil, mapBackendError(err)
	}
	entries := make([]Entry, 0, len(objs))
	for _, obj := range objs {
		name := strings.TrimRight(obj.GetName(), "/")
		if name == "" || name == "." || name == ".." {
			continue
		}
		entries = append(entries, Entry{
			Name:    name,
			Size:    obj.GetSize(),
			ModTime: obj.ModTime(),
			IsDir:   obj.IsDir(),
			ID:      obj.GetID(),
		})
	}
	return entries, nil
}

func (b *OpenListBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	full, err := b.fullPath(rel)
	if err != nil {
		return Entry{}, err
	}
	if full == b.basePath {
		st := b.storage.GetStorage()
		if b.basePath != "/" {
			obj, err := op.Get(ctx, b.storage, b.basePath, true)
			if err != nil {
				return Entry{}, mapBackendError(err)
			}
			if !obj.IsDir() {
				return Entry{}, fmt.Errorf("mounted remote path %q is not a directory", b.basePath)
			}
			return Entry{Name: "", IsDir: true, ModTime: obj.ModTime()}, nil
		}
		return Entry{Name: "", IsDir: true, ModTime: st.Modified}, nil
	}
	obj, err := op.Get(ctx, b.storage, full, true)
	if err != nil {
		return Entry{}, mapBackendError(err)
	}
	return Entry{
		Name:    obj.GetName(),
		Size:    obj.GetSize(),
		ModTime: obj.ModTime(),
		IsDir:   obj.IsDir(),
		ID:      obj.GetID(),
	}, nil
}

type linkedRangeReader struct {
	io.ReadCloser
	link      *model.Link
	closeOnce sync.Once
	closeErr  error
}

func (r *linkedRangeReader) Close() error {
	r.closeOnce.Do(func() {
		err := error(nil)
		if r.ReadCloser != nil {
			err = r.ReadCloser.Close()
			r.ReadCloser = nil
		}
		if r.link != nil {
			err = joinCloseErrors(err, r.link.Close())
			r.link = nil
		}
		r.closeErr = err
	})
	return r.closeErr
}

type limitedReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *limitedReadCloser) Close() error {
	return r.closer.Close()
}

func joinCloseErrors(a, b error) error {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	default:
		return fmt.Errorf("%v; %w", a, b)
	}
}

// OpenRange returns a reader for one contiguous byte range. Drivers that
// provide a native RangeReader stay entirely in-process; URL links go
// through OpenList's range-aware HTTP implementation (including multipart
// download hints supplied by the driver).
func (b *OpenListBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	full, err := b.fullPath(rel)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, invalidOperation("negative range offset %d", offset)
	}
	obj, err := op.GetUnwrap(ctx, b.storage, full)
	if err != nil {
		return nil, mapBackendError(err)
	}
	if obj.IsDir() {
		return nil, invalidOperation("%s is a directory", rel)
	}
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	size := obj.GetSize()
	if size >= 0 && offset >= size {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if length < 0 || (size >= 0 && length > size-offset) {
		if size >= 0 {
			length = size - offset
		}
	}
	link, _, err := op.LinkWithObj(ctx, b.storage, full, model.LinkArgs{}, obj)
	if err != nil {
		return nil, mapBackendError(err)
	}
	// op.Link returns a cached, reference-counted link. Every successful and
	// unsuccessful acquisition must be released in the same way as server
	// streaming code: on error close immediately, otherwise the wrapped
	// reader owns the release.
	// op.Link can return a shared cached link. Do not mutate link.URL: another
	// mount reader can hold the same pointer concurrently. Build a local view
	// for the range reader while the original link remains responsible for
	// releasing its reference in linkedRangeReader.Close.
	rangeLink := &model.Link{
		URL:           link.URL,
		Header:        link.Header,
		RangeReader:   link.RangeReader,
		Concurrency:   link.Concurrency,
		PartSize:      link.PartSize,
		ContentLength: link.ContentLength,
	}
	if link.URL != "" {
		resolved, rerr := resolveLinkURL(link.URL, apiBaseURL(ctx))
		if rerr != nil {
			_ = link.Close()
			return nil, rerr
		}
		rangeLink.URL = resolved
	}
	rr, err := stream.GetRangeReaderFromLink(size, rangeLink)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	rc, err := rr.RangeRead(ctx, http_range.Range{Start: offset, Length: length})
	if err != nil {
		if rc != nil {
			_ = rc.Close()
		}
		if size < 0 && isRangeNotSatisfiable(err) {
			_ = link.Close()
			return io.NopCloser(bytes.NewReader(nil)), nil
		}
		_ = link.Close()
		return nil, mapBackendError(err)
	}
	if rc == nil {
		_ = link.Close()
		return nil, fmt.Errorf("storage returned an empty range reader")
	}
	if length >= 0 {
		// Some drivers/HTTP range implementations over-return when the object
		// size is unknown; preserve the OpenRange contract for direct callers.
		rc = &limitedReadCloser{Reader: io.LimitReader(rc, length), closer: rc}
	}
	return &linkedRangeReader{ReadCloser: rc, link: link}, nil
}

func apiBaseURL(ctx context.Context) string {
	if v := conf.GetApiUrl(ctx); v != "" {
		return trimURLPathSlash(v)
	}
	if conf.Conf == nil {
		return ""
	}
	return trimURLPathSlash(conf.Conf.SiteURL)
}

func trimURLPathSlash(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return strings.TrimRight(raw, "/")
	}
	// Trim only literal trailing slashes in the escaped path; an encoded
	// segment such as "%2F" at the end is not a separator and must stay.
	escaped := u.EscapedPath()
	trimmed := strings.TrimRight(escaped, "/")
	if trimmed != escaped {
		decoded, decodeErr := url.PathUnescape(trimmed)
		if decodeErr != nil {
			return strings.TrimRight(raw, "/")
		}
		u.Path = decoded
		if trimmed == decoded {
			u.RawPath = ""
		} else {
			u.RawPath = trimmed
		}
	}
	return u.String()
}

func resolveLinkURL(raw, base string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid storage link URL: %w", err)
	}
	if u.IsAbs() {
		return raw, nil
	}
	if base == "" {
		return "", fmt.Errorf("storage returned a relative link URL %q, but site_url is not configured", raw)
	}
	b, err := url.Parse(base)
	if err != nil || !b.IsAbs() || b.Host == "" {
		return "", fmt.Errorf("invalid site_url %q for relative storage link URL", base)
	}
	if u.Host != "" {
		return b.ResolveReference(u).String(), nil
	}
	// Treat site_url's path as a directory prefix: both root-relative links
	// ("/p/file", which url.ResolveReference would otherwise anchor at the
	// origin) and relative links ("api/raw") belong under that prefix.
	baseDir := *b
	if baseDir.Path == "" {
		baseDir.Path = "/"
	} else if !strings.HasSuffix(baseDir.Path, "/") {
		baseDir.Path += "/"
		if baseDir.RawPath != "" {
			baseDir.RawPath = strings.TrimSuffix(baseDir.RawPath, "/") + "/"
		}
	}
	rel := *u
	// Only a literal leading slash is root-relative. An encoded "%2Fapi"
	// segment decodes to a leading Path slash but must stay a relative segment
	// so the site_url path prefix is preserved.
	if strings.HasPrefix(u.EscapedPath(), "/") {
		rel.Path = strings.TrimPrefix(rel.Path, "/")
		if rel.RawPath != "" {
			rel.RawPath = strings.TrimPrefix(rel.RawPath, "/")
		}
	}
	return baseDir.ResolveReference(&rel).String(), nil
}

func (b *OpenListBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	full, err := b.fullPath(rel)
	if err != nil {
		return err
	}
	if full == b.basePath {
		return invalidOperation("cannot replace the mounted root")
	}
	if !overwrite {
		if _, err := op.Get(ctx, b.storage, full, true); err == nil {
			return os.ErrExist
		} else if !isNotFoundBackendError(err) {
			return mapBackendError(err)
		}
	}
	if modTime.IsZero() {
		modTime = time.Now()
	}
	name := stdpath.Base(full)
	dirPath := stdpath.Dir(full)
	streamFile := &stream.FileStream{
		Ctx:      ctx,
		Obj:      &model.Object{Name: name, Size: size, Modified: modTime, Ctime: modTime},
		Reader:   r,
		Mimetype: utils.GetMimeType(name),
	}
	if c, ok := r.(io.Closer); ok {
		streamFile.Add(c)
	}
	if err := op.Put(ctx, b.storage, dirPath, streamFile, func(float64) {}); err != nil {
		return mapBackendError(err)
	}
	return nil
}

func (b *OpenListBackend) MakeDir(ctx context.Context, rel string) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	full, err := b.fullPath(rel)
	if err != nil {
		return err
	}
	if full == b.basePath {
		return nil
	}
	return mapBackendError(op.MakeDir(ctx, b.storage, full))
}

func (b *OpenListBackend) Remove(ctx context.Context, rel string) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	if rel == "" || rel == "." {
		return os.ErrPermission
	}
	full, err := b.fullPath(rel)
	if err != nil {
		return err
	}
	if full == b.basePath {
		return os.ErrPermission
	}
	return mapBackendError(op.Remove(ctx, b.storage, full))
}

func (b *OpenListBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	oldFull, err := b.fullPath(oldRel)
	if err != nil {
		return err
	}
	newFull, err := b.fullPath(newRel)
	if err != nil {
		return err
	}
	if oldFull == b.basePath || newFull == b.basePath {
		return os.ErrPermission
	}
	if oldFull == newFull {
		return nil
	}
	oldDir, oldBase := stdpath.Split(oldFull)
	newDir, newBase := stdpath.Split(newFull)
	oldDir = utils.FixAndCleanPath(oldDir)
	newDir = utils.FixAndCleanPath(newDir)
	// Probe for source and destination existence before mutating anything.
	// On case-insensitive backends (notably Local on Windows), Stat of a
	// case-variant destination resolves to the source itself; removing that
	// "target" first would delete the file we are about to rename.
	oldObj, err := op.Get(ctx, b.storage, oldFull, true)
	if err != nil {
		return mapBackendError(err)
	}
	targetExists := false
	var targetObj model.Obj
	if obj, err := op.Get(ctx, b.storage, newFull, true); err == nil {
		targetObj = obj
		targetExists = true
	} else if !isNotFoundBackendError(err) {
		return mapBackendError(err)
	}
	// Case differences are only an alias on a case-insensitive namespace.
	// On a case-sensitive backend "/A/x" -> "/a/y" may move between distinct
	// directories, and "/dir/a" -> "/dir/A" may replace a distinct file.
	caseOnly := oldFull != newFull && strings.EqualFold(oldFull, newFull) && b.sameStorageObject(oldObj, targetObj)
	// Paths differing only by case refer to the same directory on
	// case-insensitive backends (notably Local on Windows). Treat them as a
	// same-directory rename instead of going through the cross-directory
	// backup flow, which would mistake the source for a basename collision.
	sameDir := oldDir == newDir
	if !sameDir && strings.EqualFold(oldDir, newDir) {
		// Compare the two directory objects. Local uses os.SameFile and other
		// drivers use IDs or canonical metadata, so two genuinely distinct
		// case-variant directories are not folded into one.
		oldDirObj, oerr := op.Get(ctx, b.storage, oldDir, true)
		newDirObj, nerr := op.Get(ctx, b.storage, newDir, true)
		if oerr == nil && nerr == nil {
			sameDir = b.sameStorageObject(oldDirObj, newDirObj)
		} else if oerr != nil && !isNotFoundBackendError(oerr) {
			return mapBackendError(oerr)
		} else if nerr != nil && !isNotFoundBackendError(nerr) {
			return mapBackendError(nerr)
		}
	}
	if sameDir {
		// Try the driver's rename directly first. Most drivers replace an
		// existing target atomically; for those that refuse a collision we
		// temporarily move the target aside and restore it on failure.
		firstErr := op.Rename(ctx, b.storage, oldFull, newBase)
		if firstErr == nil {
			return nil
		}
		if !targetExists || caseOnly {
			// Case-only renames resolve destination to the source itself;
			// never remove it before retrying.
			return mapBackendError(firstErr)
		}
		backupFull, bkErr := b.uniqueTemporarySibling(ctx, newFull)
		if bkErr != nil {
			return fmt.Errorf("rename %s -> %s: %w (prepare target backup: %v)", oldFull, newFull, mapBackendError(firstErr), bkErr)
		}
		if err := op.Rename(ctx, b.storage, newFull, stdpath.Base(backupFull)); err != nil {
			return fmt.Errorf("rename %s -> %s: %w (backup target: %v)", oldFull, newFull, mapBackendError(firstErr), mapBackendError(err))
		}
		if err := op.Rename(ctx, b.storage, oldFull, newBase); err != nil {
			restoreCtx, cancelRestore := compensationContext(ctx)
			restoreErr := op.Rename(restoreCtx, b.storage, backupFull, newBase)
			cancelRestore()
			if restoreErr != nil {
				return fmt.Errorf("rename %s -> %s: %w (restore target failed; original target backup retained at %s: %v)", oldFull, newFull, mapBackendError(err), backupFull, mapBackendError(restoreErr))
			}
			return mapBackendError(err)
		}
		cleanupCtx, cancelCleanup := compensationContext(ctx)
		removeErr := op.Remove(cleanupCtx, b.storage, backupFull)
		cancelCleanup()
		if removeErr != nil {
			return &renameCleanupError{Err: fmt.Errorf("rename succeeded but removing backup %s failed: %w", backupFull, removeErr)}
		}
		return nil
	}

	// Cross-directory move. op.Move can only preserve the old basename and
	// may overwrite an unrelated file with that name in the destination
	// directory, so temporarily back up both the requested target and any
	// basename collision. Both are restored if the move/final rename fails.
	type backupFile struct {
		original, backup string
		keepOnSuccess    bool
	}
	var backups []backupFile
	restoreBackups := func(protectCollision bool) error {
		// Create the compensation context only when rollback starts; a slow
		// forward move must not consume its deadline.
		rollbackCtx, cancelRollback := compensationContext(ctx)
		defer cancelRollback()
		var restoreErrs []error
		for i := len(backups) - 1; i >= 0; i-- {
			bk := backups[i]
			if protectCollision && bk.keepOnSuccess {
				occupied, existsErr := b.pathExists(rollbackCtx, bk.original)
				if existsErr != nil || occupied {
					// Moving the source back failed, so collisionFull still
					// contains the moved source. Restoring the unrelated
					// collision file to the same name would overwrite and
					// lose the source. Keep the backup and report its path.
					restoreErrs = append(restoreErrs, fmt.Errorf("collision backup retained at %s; original name %s is still occupied", bk.backup, bk.original))
					continue
				}
			}
			if err := op.Rename(rollbackCtx, b.storage, bk.backup, stdpath.Base(bk.original)); err != nil {
				restoreErrs = append(restoreErrs, fmt.Errorf("restore backup %s (retained at %s): %w", bk.original, bk.backup, mapBackendError(err)))
			}
		}
		return errors.Join(restoreErrs...)
	}
	backupPath := func(full string, keepOnSuccess bool) error {
		backupFull, err := b.uniqueTemporarySibling(ctx, full)
		if err != nil {
			return err
		}
		if err := op.Rename(ctx, b.storage, full, stdpath.Base(backupFull)); err != nil {
			return mapBackendError(err)
		}
		backups = append(backups, backupFile{original: full, backup: backupFull, keepOnSuccess: keepOnSuccess})
		return nil
	}
	if targetExists && !caseOnly {
		if err := backupPath(newFull, false); err != nil {
			return fmt.Errorf("rename %s -> %s: backup target: %w", oldFull, newFull, err)
		}
	}
	collisionFull := stdpath.Join(newDir, oldBase)
	if oldBase != newBase && collisionFull != newFull {
		collisionExists, err := b.pathExists(ctx, collisionFull)
		if err != nil {
			if restoreErr := restoreBackups(false); restoreErr != nil {
				return errors.Join(mapBackendError(err), restoreErr)
			}
			return mapBackendError(err)
		}
		if collisionExists {
			if err := backupPath(collisionFull, true); err != nil {
				restoreErr := restoreBackups(false)
				if restoreErr != nil {
					return fmt.Errorf("rename %s -> %s: backup basename collision: %w (restore failed: %v)", oldFull, newFull, err, restoreErr)
				}
				return fmt.Errorf("rename %s -> %s: backup basename collision: %w", oldFull, newFull, err)
			}
		}
	}
	if err := op.Move(ctx, b.storage, oldFull, newDir); err != nil {
		restoreErr := restoreBackups(false)
		if restoreErr != nil {
			return fmt.Errorf("move %s -> %s: %w (restore failed: %v)", oldFull, newDir, mapBackendError(err), restoreErr)
		}
		return mapBackendError(err)
	}
	if oldBase != newBase {
		if err := op.Rename(ctx, b.storage, collisionFull, newBase); err != nil {
			finalErr := mapBackendError(err)
			var errsList []error
			errsList = append(errsList, fmt.Errorf("rename %s -> %s: %w", collisionFull, newFull, finalErr))
			backCtx, cancelBack := compensationContext(ctx)
			backErr := op.Move(backCtx, b.storage, collisionFull, oldDir)
			cancelBack()
			if backErr != nil {
				errsList = append(errsList, fmt.Errorf("restore source: %w", mapBackendError(backErr)))
			}
			if restoreErr := restoreBackups(backErr != nil); restoreErr != nil {
				errsList = append(errsList, restoreErr)
			}
			return errors.Join(errsList...)
		}
	}
	var cleanupErrs []error
	cleanupCtx, cancelCleanup := compensationContext(ctx)
	defer cancelCleanup()
	for _, bk := range backups {
		if bk.keepOnSuccess {
			// The backup was an unrelated file occupying the moved source's
			// old basename; put it back now that the moved source has been
			// renamed to its requested final name.
			if err := op.Rename(cleanupCtx, b.storage, bk.backup, stdpath.Base(bk.original)); err != nil {
				// One immediate retry; a transient backend error should not
				// leave the unrelated file stranded under the backup name.
				if retryErr := op.Rename(cleanupCtx, b.storage, bk.backup, stdpath.Base(bk.original)); retryErr != nil {
					cleanupErrs = append(cleanupErrs, fmt.Errorf("rename succeeded but restoring unrelated file %s from %s failed: %w", bk.original, bk.backup, errors.Join(err, retryErr)))
				}
			}
		} else if err := op.Remove(cleanupCtx, b.storage, bk.backup); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("rename succeeded but removing replaced target backup %s failed: %w", bk.backup, err))
		}
	}
	if len(cleanupErrs) > 0 {
		return &renameCleanupError{Err: errors.Join(cleanupErrs...)}
	}
	return nil
}

// renameCleanupError reports that the namespace change succeeded but a
// temporary backup could not be removed or restored. The VFS treats the rename
// as completed (so its sessions and metadata match the backend) and logs this
// error instead of making WinFsp roll back its handle tree for a failure that
// already happened.
type renameCleanupError struct{ Err error }

func (e *renameCleanupError) Error() string { return e.Err.Error() }
func (e *renameCleanupError) Unwrap() error { return e.Err }

func (b *OpenListBackend) pathExists(ctx context.Context, full string) (bool, error) {
	if _, err := op.Get(ctx, b.storage, full, true); err == nil {
		return true, nil
	} else if isNotFoundBackendError(err) {
		return false, nil
	} else {
		return false, mapBackendError(err)
	}
}

// sameStorageObject reports whether a and other identify the same backend
// object. Local uses os.SameFile; other drivers use unique IDs when available,
// falling back to canonical name/type/size/modification time.
func (b *OpenListBackend) sameStorageObject(a, other model.Obj) bool {
	if a == nil || other == nil {
		return false
	}
	// The Local driver can answer alias identity exactly via os.SameFile,
	// distinguishing a Windows case-insensitive alias from two genuinely
	// distinct case-variant files/directories on a case-sensitive filesystem.
	if strings.EqualFold(b.storage.Config().Name, "local") {
		ai, aerr := os.Stat(a.GetPath())
		otherInfo, otherErr := os.Stat(other.GetPath())
		if aerr == nil && otherErr == nil {
			return os.SameFile(ai, otherInfo)
		}
	}
	aid, bid := a.GetID(), other.GetID()
	if aid != "" || bid != "" {
		return aid != "" && aid == bid
	}
	return a.GetName() == other.GetName() && a.IsDir() == other.IsDir() &&
		a.GetSize() == other.GetSize() && a.ModTime().Equal(other.ModTime())
}

func compensationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

func (b *OpenListBackend) uniqueTemporarySibling(ctx context.Context, full string) (string, error) {
	dir := stdpath.Dir(full)
	for i := 0; i < 16; i++ {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", fmt.Errorf("generate temporary name: %w", err)
		}
		candidate := stdpath.Join(dir, ".openlist-mount-tmp-"+hex.EncodeToString(random[:]))
		exists, err := b.pathExists(ctx, candidate)
		if err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
	}
	return "", errors.New("could not allocate a free temporary sibling name")
}

func (b *OpenListBackend) Close() error { return nil }

// mapBackendError translates OpenList's sentinel errors to the standard
// errors that gofs (and callers of the portable VFS) understand.
func mapBackendError(err error) error {
	if err == nil {
		return nil
	}
	if errs.IsObjectNotFound(err) || errs.IsNotFoundError(err) {
		return os.ErrNotExist
	}
	if errs.IsObjectAlreadyExists(err) {
		return os.ErrExist
	}
	if errors.Is(err, errs.NotImplement) || errors.Is(err, errs.NotSupport) || errors.Is(err, errs.UploadNotSupported) {
		return fmt.Errorf("%w: %v", platformNotSupportedError(), err)
	}
	var statusErr olnet.HttpStatusCodeError
	if errors.As(err, &statusErr) {
		if mapped := mapHTTPStatusError(int(statusErr), err); mapped != nil {
			return mapped
		}
		// A mapped outer HTTP status is authoritative; for an unmapped one
		// keep the original error rather than letting response-body text
		// override it, while still honoring explicit sentinel errors.
		if errors.Is(err, os.ErrPermission) || errors.Is(err, errs.PermissionDenied) {
			return fmt.Errorf("%w: %v", os.ErrPermission, err)
		}
		if errors.Is(err, os.ErrInvalid) {
			return invalidOperation("%v", err)
		}
		return err
	}
	if errors.Is(err, os.ErrNotExist) {
		return os.ErrNotExist
	}
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w: %v", os.ErrPermission, err)
	}
	if code := httpStatusFromErrorText(err.Error()); code != 0 {
		if mapped := mapHTTPStatusError(code, err); mapped != nil {
			return mapped
		}
		if errorsIsPermission(err) {
			return fmt.Errorf("%w: %v", os.ErrPermission, err)
		}
		if errors.Is(err, os.ErrInvalid) {
			return invalidOperation("%v", err)
		}
		return err
	}
	if errorsIsPermission(err) {
		return fmt.Errorf("%w: %v", os.ErrPermission, err)
	}
	if errors.Is(err, os.ErrInvalid) {
		return invalidOperation("%v", err)
	}
	trimmed := strings.TrimSpace(strings.ToLower(err.Error()))
	if strings.HasSuffix(trimmed, "no such file or directory") {
		return os.ErrNotExist
	}
	return err
}

func isNotFoundBackendError(err error) bool {
	if err == nil {
		return false
	}
	if errs.IsObjectNotFound(err) || errs.IsNotFoundError(err) || errors.Is(err, os.ErrNotExist) {
		return true
	}
	return errors.Is(mapBackendError(err), os.ErrNotExist)
}

func errorsIsPermission(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, errs.PermissionDenied) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"permission denied", "not support upload", "upload not supported",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func mapHTTPStatusError(code int, err error) error {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %v", os.ErrPermission, err)
	case http.StatusNotFound, http.StatusGone:
		return os.ErrNotExist
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return fmt.Errorf("%w: %v", platformNotSupportedError(), err)
	}
	return nil
}

// httpStatusFromErrorText recognizes only status-shaped tokens so filenames
// and response bodies containing words like "forbidden" are not reclassified.
// The earliest status-shaped token wins so an outer status is not overridden
// by an upstream/body token later in the message.
func httpStatusFromErrorText(text string) int {
	msg := strings.ToLower(text)
	if reason, ok := osErrorReason(msg); ok {
		return scanStatusText(reason)
	}
	return scanStatusText(msg)
}

func scanStatusText(msg string) int {
	msg = strings.ReplaceAll(stripURLSpans(msg), "|", " ")
	bestPos, bestCode := len(msg)+1, 0
	consider := func(pos, code int) {
		if pos >= 0 && code >= 100 && code <= 599 && pos < bestPos {
			bestPos, bestCode = pos, code
		}
	}
	for _, prefix := range []string{"status:", "status=", "status ", "status is ", "status code ", "status code is ", "statuscode:", "statuscode=", "status_code:", "status_code=", "status-code:", "status-code=", "code:", "code="} {
		pos, code := scanStatusPrefix(msg, prefix)
		consider(pos, code)
	}
	for _, phrase := range []struct {
		code int
		text string
	}{
		{http.StatusBadRequest, "bad request"},
		{http.StatusUnauthorized, "unauthorized"},
		{http.StatusPaymentRequired, "payment required"},
		{http.StatusForbidden, "forbidden"},
		{http.StatusNotFound, "not found"},
		{http.StatusMethodNotAllowed, "method not allowed"},
		{http.StatusNotAcceptable, "not acceptable"},
		{http.StatusRequestTimeout, "request timeout"},
		{http.StatusConflict, "conflict"},
		{http.StatusGone, "gone"},
		{http.StatusRequestEntityTooLarge, "payload too large"},
		{http.StatusRequestEntityTooLarge, "request entity too large"},
		{http.StatusUnsupportedMediaType, "unsupported media type"},
		{http.StatusRequestedRangeNotSatisfiable, "range not satisfiable"},
		{http.StatusRequestedRangeNotSatisfiable, "requested range not satisfiable"},
		{http.StatusUnprocessableEntity, "unprocessable entity"},
		{http.StatusTooManyRequests, "too many requests"},
		{http.StatusInternalServerError, "internal server error"},
		{http.StatusNotImplemented, "not implemented"},
		{http.StatusBadGateway, "bad gateway"},
		{http.StatusServiceUnavailable, "service unavailable"},
		{http.StatusGatewayTimeout, "gateway timeout"},
	} {
		pos, code := scanStatusPhrase(msg, phrase.code, phrase.text)
		consider(pos, code)
	}
	return bestCode
}

// osErrorReason avoids treating status-shaped path components as HTTP status
// tokens: for os.PathError-style messages the path before the first ": " is
// skipped, while later status tokens in the reason are still classified.
func osErrorReason(msg string) (string, bool) {
	for _, verb := range []string{"open ", "stat ", "lstat ", "read ", "write ", "remove ", "rename ", "mkdir ", "chdir ", "access ", "create "} {
		for search := 0; ; {
			i := strings.Index(msg[search:], verb)
			if i < 0 {
				break
			}
			i += search
			if i == 0 || strings.HasSuffix(msg[:i], ": ") {
				if first := strings.Index(msg[i:], ": "); first >= 0 {
					return msg[i+first+2:], true
				}
				break
			}
			search = i + 1
		}
	}
	return "", false
}

func stripURLSpans(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		next := -1
		for _, scheme := range []string{"http://", "https://"} {
			if j := strings.Index(text[i:], scheme); j >= 0 {
				if next < 0 || i+j < next {
					next = i + j
				}
			}
		}
		if next < 0 {
			out.WriteString(text[i:])
			break
		}
		out.WriteString(text[i:next])
		j := next
		for j < len(text) {
			c := text[j]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				break
			}
			if (c == ']' || c == '>' || c == '"' || c == '\'') &&
				(j+1 == len(text) || text[j+1] == ' ' || text[j+1] == '\t' || text[j+1] == '\n' || text[j+1] == '\r') {
				j++
				break
			}
			if c == ',' {
				tail := text[j+1:]
				// A status-list split requires the item before the comma to be
				// an actual status/code=NNN value. Ordinary query pairs such as
				// fields=id,code=404 or page=100,status=403 stay in the URL.
				if strings.HasPrefix(tail, "status:") || strings.HasPrefix(tail, "code:") ||
					strings.HasPrefix(tail, "status=") || strings.HasPrefix(tail, "code=") {
					if endsWithStatusCodeValue(text[:j]) {
						break
					}
				}
			}
			j++
		}
		out.WriteByte(' ')
		i = j
	}
	return out.String()
}

func endsWithStatusCodeValue(s string) bool {
	s = strings.TrimRight(s, " ")
	n := len(s)
	if n < 3 || s[n-1] < '0' || s[n-1] > '9' || s[n-2] < '0' || s[n-2] > '9' || s[n-3] < '0' || s[n-3] > '9' {
		return false
	}
	prefix := s[:n-3]
	if prefix == "" || (prefix[len(prefix)-1] != '=' && prefix[len(prefix)-1] != ':') {
		return false
	}
	key := prefix[:len(prefix)-1]
	return strings.HasSuffix(key, "status") || strings.HasSuffix(key, "code")
}

func isStatusWordBoundary(ch byte) bool {
	return !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_')
}

func isStatusPrefixRightBoundary(msg string, k int) bool {
	if k >= len(msg) {
		return true
	}
	switch msg[k] {
	case ' ', '\t', '\n', '\r', ',', ';', ')', ']', '}', ':', '|', '"', '\'', '>':
		return true
	case '.':
		return k+1 == len(msg) || msg[k+1] == ' ' || msg[k+1] == '\t' || msg[k+1] == '\n' || msg[k+1] == '\r'
	}
	return false
}

func scanStatusPrefix(msg, prefix string) (int, int) {
	for search := 0; search < len(msg); {
		i := strings.Index(msg[search:], prefix)
		if i < 0 {
			return -1, 0
		}
		i += search
		if i > 0 && (!isStatusWordBoundary(msg[i-1]) || msg[i-1] == '/' || msg[i-1] == '\\') {
			search = i + 1
			continue
		}
		j := i + len(prefix)
		for j < len(msg) && (msg[j] == ' ' || msg[j] == '\t') {
			j++
		}
		if j+3 > len(msg) || msg[j] < '0' || msg[j] > '9' ||
			msg[j+1] < '0' || msg[j+1] > '9' || msg[j+2] < '0' || msg[j+2] > '9' {
			search = i + 1
			continue
		}
		k := j + 3
		if k < len(msg) && !isStatusPrefixRightBoundary(msg, k) {
			search = i + 1
			continue
		}
		return i, int(msg[j]-'0')*100 + int(msg[j+1]-'0')*10 + int(msg[j+2]-'0')
	}
	return -1, 0
}

func scanStatusPhrase(msg string, code int, phrase string) (int, int) {
	needle := strconv.Itoa(code)
	for search := 0; search < len(msg); {
		i := strings.Index(msg[search:], needle)
		if i < 0 {
			return -1, 0
		}
		i += search
		if i > 0 && !isStatusPhraseLeftBoundary(msg[i-1]) {
			search = i + 1
			continue
		}
		j := i + len(needle)
		spaces := 0
		for j < len(msg) && (msg[j] == ' ' || msg[j] == '\t') {
			j++
			spaces++
		}
		hadSeparator := false
		if j < len(msg) && (msg[j] == ':' || msg[j] == '-') {
			j++
			hadSeparator = true
			for j < len(msg) && (msg[j] == ' ' || msg[j] == '\t') {
				j++
				spaces++
			}
		}
		for j < len(msg) && (msg[j] == ' ' || msg[j] == '\t') {
			j++
			spaces++
		}
		if (!hadSeparator && spaces == 0) || j+len(phrase) > len(msg) || msg[j:j+len(phrase)] != phrase {
			search = i + 1
			continue
		}
		end := j + len(phrase)
		if isStatusPhraseRightBoundary(msg, end) {
			return i, code
		}
		search = i + 1
	}
	return -1, 0
}

func isStatusPhraseLeftBoundary(ch byte) bool {
	switch ch {
	case ' ', '\t', '\n', '\r', ':', '=', '(', '[', '|', ';', ',', '"', '\'', '<':
		return true
	}
	return false
}

func isStatusPhraseRightBoundary(msg string, end int) bool {
	if end >= len(msg) {
		return true
	}
	isClosing := func(ch byte) bool {
		return ch == '"' || ch == '\'' || ch == ')' || ch == ']' || ch == '}' || ch == '>'
	}
	i := end
	for i < len(msg) && isClosing(msg[i]) {
		i++
	}
	if i < len(msg) && (msg[i] == '.' || msg[i] == '!' || msg[i] == '?') {
		i++
		for i < len(msg) && isClosing(msg[i]) {
			i++
		}
		if i >= len(msg) {
			return true
		}
		switch msg[i] {
		case ' ', '\t', '\n', '\r', ',', ';', ':', '|':
			return true
		}
		return false
	}
	if i >= len(msg) {
		return true
	}
	if i != end {
		switch msg[i] {
		case ' ', '\t', '\n', '\r', ',', ';', ':', '|':
			return true
		}
		return false
	}
	switch msg[end] {
	case ' ', '\t', '\n', '\r', ',', ';', ')', ']', '}', ':', '|', '"', '\'', '>':
		return true
	}
	return false
}
