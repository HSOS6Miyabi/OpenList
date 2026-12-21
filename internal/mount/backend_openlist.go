package mount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	stdpath "path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// OpenListBackend exposes one initialized OpenList storage driver and an
// actual subdirectory inside it as a mount Backend.
type OpenListBackend struct {
	storage  driver.Driver
	basePath string
	caps     Capabilities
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
	return &OpenListBackend{
		storage:  storage,
		basePath: utils.FixAndCleanPath(basePath),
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
	rel = strings.ReplaceAll(rel, "\\", "/")
	rel = strings.TrimLeft(rel, "/")
	if rel == "" || rel == "." {
		return b.basePath
	}
	return utils.FixAndCleanPath(stdpath.Join(b.basePath, rel))
}

func (b *OpenListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	objs, err := op.List(ctx, b.storage, b.full(rel), model.ListArgs{})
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
	if rel == "" || rel == "." || rel == "/" {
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
	obj, err := op.Get(ctx, b.storage, b.full(rel), true)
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
	link *model.Link
}

func (r *linkedRangeReader) Close() error {
	err := error(nil)
	if r.ReadCloser != nil {
		err = r.ReadCloser.Close()
	}
	if r.link != nil {
		err = joinCloseErrors(err, r.link.Close())
		r.link = nil
	}
	return err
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
	if offset < 0 {
		return nil, fmt.Errorf("negative range offset %d", offset)
	}
	full := b.full(rel)
	obj, err := op.GetUnwrap(ctx, b.storage, full)
	if err != nil {
		return nil, mapBackendError(err)
	}
	if obj.IsDir() {
		return nil, fmt.Errorf("%w: %s is a directory", os.ErrInvalid, rel)
	}
	size := obj.GetSize()
	if size >= 0 && offset >= size {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if length < 0 || (size >= 0 && length > size-offset) {
		length = size - offset
	}
	link, _, err := op.Link(ctx, b.storage, full, model.LinkArgs{})
	if err != nil {
		return nil, mapBackendError(err)
	}
	// op.Link returns a cached, reference-counted link. Every successful and
	// unsuccessful acquisition must be released in the same way as server
	// streaming code: on error close immediately, otherwise the wrapped
	// reader owns the release.
	if link.URL != "" {
		if resolved, rerr := resolveLinkURL(link.URL, apiBaseURL(ctx)); rerr != nil {
			_ = link.Close()
			return nil, rerr
		} else {
			link.URL = resolved
		}
	}
	rr, err := stream.GetRangeReaderFromLink(size, link)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	rc, err := rr.RangeRead(ctx, http_range.Range{Start: offset, Length: length})
	if err != nil {
		_ = link.Close()
		return nil, mapBackendError(err)
	}
	if rc == nil {
		_ = link.Close()
		return nil, fmt.Errorf("storage returned an empty range reader")
	}
	return &linkedRangeReader{ReadCloser: rc, link: link}, nil
}

func apiBaseURL(ctx context.Context) string {
	if v := conf.GetApiUrl(ctx); v != "" {
		return v
	}
	return strings.TrimRight(conf.Conf.SiteURL, "/")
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
	if err != nil || !b.IsAbs() {
		return "", fmt.Errorf("invalid site_url %q for relative storage link URL", base)
	}
	return b.ResolveReference(u).String(), nil
}

func (b *OpenListBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	full := b.full(rel)
	if full == b.basePath {
		return fmt.Errorf("%w: cannot replace the mounted root", os.ErrInvalid)
	}
	if !overwrite {
		if _, err := op.Get(ctx, b.storage, full, true); err == nil {
			return os.ErrExist
		} else if !errs.IsObjectNotFound(err) {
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
	if rel == "" || rel == "." {
		return nil
	}
	return mapBackendError(op.MakeDir(ctx, b.storage, b.full(rel)))
}

func (b *OpenListBackend) Remove(ctx context.Context, rel string) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	if rel == "" || rel == "." {
		return os.ErrPermission
	}
	return mapBackendError(op.Remove(ctx, b.storage, b.full(rel)))
}

func (b *OpenListBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	if b.caps.ReadOnly {
		return os.ErrPermission
	}
	oldFull := b.full(oldRel)
	newFull := b.full(newRel)
	if oldFull == newFull {
		return nil
	}
	if oldFull == b.basePath {
		return os.ErrPermission
	}
	oldDir, oldBase := stdpath.Split(oldFull)
	newDir, newBase := stdpath.Split(newFull)
	oldDir = utils.FixAndCleanPath(oldDir)
	newDir = utils.FixAndCleanPath(newDir)
	// Probe for source and destination existence before mutating anything.
	// On case-insensitive backends (notably Local on Windows), Stat of a
	// case-variant destination resolves to the source itself; removing that
	// "target" first would delete the file we are about to rename.
	if _, err := op.Get(ctx, b.storage, oldFull, true); err != nil {
		return mapBackendError(err)
	}
	targetExists := false
	if _, err := op.Get(ctx, b.storage, newFull, true); err == nil {
		targetExists = true
	} else if !errs.IsObjectNotFound(err) {
		return mapBackendError(err)
	}
	caseOnly := oldFull != newFull && strings.EqualFold(oldFull, newFull)
	if oldDir == newDir {
		if targetExists && !caseOnly {
			if err := op.Remove(ctx, b.storage, newFull); err != nil {
				return mapBackendError(err)
			}
		}
		if caseOnly {
			// Drivers backed by a case-insensitive namespace rename in place.
			// Do not remove the resolved destination: it can be the source.
			return mapBackendError(op.Rename(ctx, b.storage, oldFull, newBase))
		}
		return mapBackendError(op.Rename(ctx, b.storage, oldFull, newBase))
	}
	if targetExists && !caseOnly {
		if err := op.Remove(ctx, b.storage, newFull); err != nil {
			return mapBackendError(err)
		}
	}
	if err := op.Move(ctx, b.storage, oldFull, newDir); err != nil {
		return mapBackendError(err)
	}
	if oldBase != newBase {
		moved := stdpath.Join(newDir, oldBase)
		if err := op.Rename(ctx, b.storage, moved, newBase); err != nil {
			return mapBackendError(err)
		}
	}
	return nil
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
	if errorsIsPermission(err) {
		return fmt.Errorf("%w: %v", os.ErrPermission, err)
	}
	return err
}

func errorsIsPermission(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, os.ErrPermission) || errors.Is(err, errs.PermissionDenied) ||
		errors.Is(err, errs.UploadNotSupported) || errors.Is(err, errs.NotImplement) ||
		errors.Is(err, errs.NotSupport) ||
		strings.Contains(strings.ToLower(err.Error()), "permission denied") ||
		strings.Contains(strings.ToLower(err.Error()), "not support upload") ||
		strings.Contains(strings.ToLower(err.Error()), "upload not supported") ||
		strings.Contains(strings.ToLower(err.Error()), "not implement") ||
		strings.Contains(strings.ToLower(err.Error()), "not support")
}
