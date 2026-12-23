package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/OpenListTeam/OpenList/v4/cmd/flags"
	"github.com/OpenListTeam/OpenList/v4/internal/bootstrap"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	storageModel "github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/mount"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type mountCLI struct {
	opts               mount.Options
	cacheMode          string
	cacheMaxSize       string
	cacheMaxAge        string
	readAhead          string
	readChunkSize      string
	readChunkSizeLimit string
	bufferSize         string
	dirCacheTime       string
	attrTimeout        string
	dryRun             bool
}

var mountCLIState mountCLI

var MountCmd = &cobra.Command{
	Use:   "mount <remote:path> <mountpoint>",
	Short: "Mount an OpenList storage as a native Windows drive using WinFsp",
	Long: `Mount an enabled OpenList storage through WinFsp, without an external rclone
executable. The remote syntax follows rclone: <storage>:<path>, where <storage>
is the OpenList mount path without its leading slash (the root storage is
"root"). An OpenList absolute path such as /storage/subdir is also accepted.

Examples:
  openlist mount cloud: X:
  openlist mount cloud:Documents O: --network-mode=false
  openlist mount media: X: --vfs-cache-mode off --vfs-read-chunk-size 1Mi
  openlist mount cloud: X: --dry-run

The default network mode exposes a network drive; pass --network-mode=false to
expose a local disk drive instead. By default, cache mode, chunk sizes,
read-ahead and metadata TTLs are selected from the storage backend. Any of the
--vfs-* or cache-related flags explicitly overrides the corresponding default.`,
	Args: cobra.ExactArgs(2),
	RunE: runMount,
}

func init() {
	addMountFlags(MountCmd.Flags(), &mountCLIState)
	RootCmd.AddCommand(MountCmd)
}

func addMountFlags(fs *pflag.FlagSet, c *mountCLI) {
	c.opts = mount.DefaultOptions()
	fs.StringVar(&c.cacheMode, "vfs-cache-mode", string(mount.CacheModeAuto),
		"VFS cache mode: auto, off, minimal, writes or full (default auto, chosen from the backend)")
	fs.StringVar(&c.cacheMaxSize, "vfs-cache-max-size", "",
		"maximum VFS disk cache size, e.g. 10Gi (0/off = unlimited; default auto)")
	fs.StringVar(&c.cacheMaxAge, "vfs-cache-max-age", "",
		"maximum age of VFS disk cache entries, e.g. 24h or 7d (0/off = never expire; default auto)")
	fs.StringVar(&c.opts.CacheDir, "vfs-cache-dir", c.opts.CacheDir, "directory for the VFS disk cache and staged uploads")
	fs.StringVar(&c.readAhead, "vfs-read-ahead", "",
		"extra bytes to read ahead per request, e.g. 16Mi (0 = disabled; default auto)")
	fs.StringVar(&c.readChunkSize, "vfs-read-chunk-size", "",
		"VFS read block size, e.g. 4Mi (default auto per backend)")
	fs.StringVar(&c.readChunkSizeLimit, "vfs-read-chunk-size-limit", "",
		"upper bound for the read-ahead window, e.g. 64Mi (0 = unlimited; default auto)")
	fs.StringVar(&c.bufferSize, "buffer-size", "",
		"per-handle buffer for direct-read modes, e.g. 1Mi (0 = use the read chunk size; default auto)")
	fs.StringVar(&c.dirCacheTime, "dir-cache-time", "",
		"how long directory listings are cached, e.g. 1m or 30s (0 = disabled; default auto)")
	fs.StringVar(&c.attrTimeout, "attr-timeout", "",
		"how long file attributes are cached, e.g. 1s (0 = disabled; default auto)")
	fs.BoolVar(&c.opts.NetworkMode, "network-mode", true,
		"expose the mount as a Windows network drive (default true); use --network-mode=false for a local drive")
	fs.StringVar(&c.opts.VolumeName, "volname", c.opts.VolumeName, "volume label / UNC share suffix; the WinFsp filesystem name stays OpenList")
	fs.BoolVar(&c.opts.ReadOnly, "read-only", false, "force the mount to be read-only")
	fs.BoolVar(&c.dryRun, "dry-run", false, "resolve the storage and print effective tuning without mounting")
}

// loadMountStorage loads target and any Reference-driver dependencies (a
// storage whose Remark starts with "ref:/...") in dependency order. The
// returned drivers are the ones this process initialized and should Drop on
// shutdown.
func loadMountStorage(ctx context.Context, target storageModel.Storage, enabled []storageModel.Storage) ([]driver.Driver, error) {
	byPath := make(map[string]storageModel.Storage, len(enabled))
	for _, st := range enabled {
		byPath[utils.FixAndCleanPath(st.MountPath)] = st
	}
	visiting := make(map[string]bool)
	var loaded []driver.Driver
	var load func(storageModel.Storage) error
	load = func(st storageModel.Storage) error {
		mp := utils.FixAndCleanPath(st.MountPath)
		if op.HasStorage(mp) {
			existing, err := op.GetStorageByMountPath(mp)
			if err != nil {
				return err
			}
			if existing.GetStorage().Status == op.WORK {
				return nil
			}
			// A previous initialization failed before cleanup. Reuse the
			// mount path only after dropping the failed driver's timers.
			if err := existing.Drop(context.Background()); err != nil {
				return fmt.Errorf("drop failed driver for storage %q: %w", mp, err)
			}
		}
		if visiting[mp] {
			return fmt.Errorf("reference cycle at storage %q", mp)
		}
		visiting[mp] = true
		defer delete(visiting, mp)
		usesReference := false
		if strings.HasPrefix(st.Remark, "ref:/") {
			newDriver, err := op.GetDriver(st.Driver)
			if err != nil {
				return err
			}
			_, usesReference = newDriver().(driver.Reference)
		}
		if usesReference {
			refPath := strings.TrimPrefix(st.Remark, "ref:")
			if i := strings.IndexByte(refPath, '\n'); i >= 0 {
				refPath = refPath[:i]
			}
			refPath = utils.FixAndCleanPath(refPath)
			refStorage, ok := byPath[refPath]
			if !ok {
				return fmt.Errorf("reference target storage %q is not enabled or does not exist", refPath)
			}
			if err := load(refStorage); err != nil {
				return err
			}
		}
		if err := op.LoadStorage(ctx, st); err != nil {
			// LoadStorage stores partially initialized drivers (and their
			// timers) even when Init fails; keep them in the cleanup list.
			if failed, getErr := op.GetStorageByMountPath(st.MountPath); getErr == nil {
				loaded = append(loaded, failed)
			}
			return err
		}
		drv, err := op.GetStorageByMountPath(st.MountPath)
		if err != nil {
			return err
		}
		loaded = append(loaded, drv)
		return nil
	}
	if err := load(target); err != nil {
		return loaded, err
	}
	return loaded, nil
}

func runMount(cmd *cobra.Command, args []string) error {
	c := &mountCLIState
	opts := c.opts
	opts.Remote = args[0]
	opts.MountPoint = args[1]
	opts.Debug = flags.Debug
	opts.Explicit = make(map[string]bool)
	changed := cmd.Flags()
	for _, name := range []string{
		"vfs-cache-mode", "vfs-cache-max-size", "vfs-cache-max-age", "vfs-cache-dir",
		"vfs-read-ahead", "vfs-read-chunk-size", "vfs-read-chunk-size-limit", "buffer-size",
		"dir-cache-time", "attr-timeout", "read-only", "network-mode", "volname", "debug",
	} {
		if changed.Changed(name) {
			opts.Explicit[name] = true
		}
	}
	opts.CacheMode = mount.CacheMode(strings.ToLower(strings.TrimSpace(c.cacheMode)))
	var err error
	if opts.Explicit["vfs-cache-max-size"] {
		if opts.CacheMaxSize, err = parseMountSize(c.cacheMaxSize); err != nil {
			return fmt.Errorf("--vfs-cache-max-size: %w", err)
		}
	}
	if opts.Explicit["vfs-cache-max-age"] {
		if opts.CacheMaxAge, err = parseMountDuration(c.cacheMaxAge); err != nil {
			return fmt.Errorf("--vfs-cache-max-age: %w", err)
		}
	}
	if opts.Explicit["vfs-read-ahead"] {
		if opts.ReadAhead, err = parseMountSize(c.readAhead); err != nil {
			return fmt.Errorf("--vfs-read-ahead: %w", err)
		}
	}
	if opts.Explicit["vfs-read-chunk-size"] {
		if opts.ReadChunkSize, err = parseMountSize(c.readChunkSize); err != nil {
			return fmt.Errorf("--vfs-read-chunk-size: %w", err)
		}
	}
	if opts.Explicit["vfs-read-chunk-size-limit"] {
		if opts.ReadChunkSizeLimit, err = parseMountSize(c.readChunkSizeLimit); err != nil {
			return fmt.Errorf("--vfs-read-chunk-size-limit: %w", err)
		}
	}
	if opts.Explicit["buffer-size"] {
		if opts.BufferSize, err = parseMountSize(c.bufferSize); err != nil {
			return fmt.Errorf("--buffer-size: %w", err)
		}
	}
	if opts.Explicit["dir-cache-time"] {
		if opts.DirCacheTime, err = parseMountDuration(c.dirCacheTime); err != nil {
			return fmt.Errorf("--dir-cache-time: %w", err)
		}
	}
	if opts.Explicit["attr-timeout"] {
		if opts.AttrTimeout, err = parseMountDuration(c.attrTimeout); err != nil {
			return fmt.Errorf("--attr-timeout: %w", err)
		}
	}
	if err := opts.Validate(); err != nil {
		return err
	}

	if !c.dryRun && runtime.GOOS != "windows" {
		return errors.New("WinFsp mounts are only supported on Windows")
	}
	// Validate mount-point shape/occupancy and an explicit cache directory
	// before bootstrapping storage or touching any remote driver.
	if err := mount.ValidateMountSettings(mount.MountSettings{MountPoint: opts.MountPoint, NetworkMode: opts.NetworkMode}); err != nil {
		return err
	}
	// Auto may resolve to off (especially for read-only/local backends), so
	// defer its cache-dir validation until the effective profile is known.
	if mountCacheDirNeededEarly(opts.CacheMode) {
		if err := validateMountCacheDir(opts.CacheDir); err != nil {
			return err
		}
	}
	bootstrap.Init()
	defer bootstrap.Release()
	storages, err := db.GetEnabledStorages()
	if err != nil {
		return fmt.Errorf("query enabled storages: %w", err)
	}
	resolved, err := mount.ResolveRemote(opts.Remote, storages)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Restore default signal handling as soon as the first interrupt arrives,
	// so a second Ctrl+C can force-exit even while preflight, MountFS or
	// cleanup is blocked before the mount becomes ready.
	go func() {
		<-ctx.Done()
		stop()
	}()
	loadedDrivers, loadErr := loadMountStorage(ctx, resolved.Storage, storages)
	defer func() {
		for i := len(loadedDrivers) - 1; i >= 0; i-- {
			_ = loadedDrivers[i].Drop(context.Background())
		}
	}()
	if loadErr != nil {
		return fmt.Errorf("initialize storage %q: %w", mount.StorageRemoteName(&resolved.Storage), loadErr)
	}
	storageDriver, err := op.GetStorageByMountPath(resolved.Storage.MountPath)
	if err != nil {
		return fmt.Errorf("get initialized storage: %w", err)
	}
	backend := mount.NewOpenListBackend(storageDriver, resolved.SubPath)
	defer backend.Close()
	// Resolve and validate option/capability combinations before any remote
	// metadata request; capability discovery is local to the loaded driver.
	caps := backend.Capabilities()
	effective, err := opts.Resolve(caps)
	if err != nil {
		return err
	}
	if mountCacheDirNeeded(effective.CacheMode, effective.ReadOnly, caps.StreamingOnly, caps.RangeReads) {
		if err := validateMountCacheDir(effective.CacheDir); err != nil {
			return err
		}
		if !effective.ReadOnly {
			if err := validateMountWriteStaging(effective.CacheDir); err != nil {
				return err
			}
		}
	}
	settings := mount.MountSettings{
		MountPoint:  opts.MountPoint,
		NetworkMode: effective.NetworkMode,
		VolumeName:  effective.VolumeName,
		Debug:       effective.Debug,
		ReadOnly:    effective.ReadOnly,
	}
	if err := mount.ValidateMountSettings(settings); err != nil {
		return err
	}
	if err := validateMountCacheOverlap(opts.MountPoint, effective, caps); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := backend.Stat(ctx, "."); err != nil {
		return fmt.Errorf("remote path %s:%s is not accessible: %w", mount.StorageRemoteName(&resolved.Storage), resolved.SubPath, err)
	}
	// Backend.Stat(".") for a root mount is synthetic and does not touch the
	// driver; list the root as the real accessibility preflight.
	if _, err := backend.List(ctx, "."); err != nil {
		return fmt.Errorf("remote path %s:%s is not accessible: %w", mount.StorageRemoteName(&resolved.Storage), resolved.SubPath, err)
	}
	out := cmd.OutOrStdout()
	printEffective := func() {
		fmt.Fprintf(out, "remote: %s (%s: %s, path %s)\n", opts.Remote, caps.Name, resolved.Storage.Driver, resolved.SubPath)
		fmt.Fprintf(out, "profile: %s\n", effective.Profile)
		fmt.Fprintf(out, "vfs-cache-mode: %s (requested %s)\n", effective.CacheMode, opts.CacheMode)
		fmt.Fprintf(out, "vfs-cache-dir: %s\n", effective.CacheDir)
		fmt.Fprintf(out, "vfs-cache-max-size: %s\n", formatMountBytes(effective.CacheMaxSize, "unlimited"))
		fmt.Fprintf(out, "vfs-cache-max-age: %s\n", formatMountDuration(effective.CacheMaxAge, "never expires"))
		fmt.Fprintf(out, "vfs-read-chunk-size: %s\n", formatMountBytes(effective.ReadChunkSize, "unlimited"))
		fmt.Fprintf(out, "vfs-read-chunk-size-limit: %s\n", formatMountBytes(effective.ReadChunkSizeLimit, "unlimited"))
		fmt.Fprintf(out, "vfs-read-ahead: %s\n", formatMountBytes(effective.ReadAhead, "disabled"))
		fmt.Fprintf(out, "buffer-size: %s\n", formatMountBytes(effective.BufferSize, "uses vfs-read-chunk-size"))
		fmt.Fprintf(out, "dir-cache-time: %s\n", formatMountDuration(effective.DirCacheTime, "disabled"))
		fmt.Fprintf(out, "attr-timeout: %s\n", formatMountDuration(effective.AttrTimeout, "disabled"))
		fmt.Fprintf(out, "read-only: %t\n", effective.ReadOnly)
		fmt.Fprintf(out, "network-mode: %t\n", effective.NetworkMode)
		fmt.Fprintf(out, "volname: %s\n", effective.VolumeName)
	}
	if c.dryRun {
		if err := ctx.Err(); err != nil {
			return err
		}
		printEffective()
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"effective": effective,
			"backend":   caps,
		})
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	vfs, err := mount.NewVFS(backend, effective)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		if closeErr := vfs.Close(); closeErr != nil {
			return errors.Join(err, fmt.Errorf("close VFS after cancellation: %w", closeErr))
		}
		return err
	}
	handle, err := mount.MountFS(vfs, settings)
	if err != nil {
		mountErr := err
		if cancelErr := ctx.Err(); cancelErr != nil {
			mountErr = errors.Join(cancelErr, err)
		}
		if closeErr := vfs.Close(); closeErr != nil {
			return errors.Join(mountErr, fmt.Errorf("flush staged writes: %w", closeErr))
		}
		return mountErr
	}
	canceledDuringMount := ctx.Err() != nil
	printEffective()
	mode := "local disk"
	if effective.NetworkMode {
		mode = "network"
	}
	fmt.Fprintf(out, "mounted %s at %s as %s drive; press Ctrl+C to unmount\n", opts.Remote, opts.MountPoint, mode)
	externallyUnmounted := false
	ticker := time.NewTicker(time.Second)
	missingPolls := 0
waitLoop:
	for {
		select {
		case <-ctx.Done():
			break waitLoop
		case <-ticker.C:
			active := false
			if watcher, ok := handle.(interface{ MountPointActive() bool }); ok {
				active = watcher.MountPointActive()
			} else {
				active = mount.MountPointActive(opts.MountPoint)
			}
			if active {
				missingPolls = 0
				continue
			}
			missingPolls++
			if missingPolls >= 2 {
				externallyUnmounted = true
				break waitLoop
			}
		}
	}
	ticker.Stop()
	// Restore default signal handling so a second Ctrl+C can force-exit if a
	// backend flush/unmount hangs on a dead connection.
	stop()
	if err := handle.Unmount(); err != nil {
		if closeErr := vfs.Close(); closeErr != nil {
			cleanupErr := errors.Join(fmt.Errorf("unmount %s: %w", opts.MountPoint, err), fmt.Errorf("flush staged writes: %w", closeErr))
			if canceledDuringMount {
				return errors.Join(ctx.Err(), cleanupErr)
			}
			return cleanupErr
		}
		if canceledDuringMount {
			return errors.Join(ctx.Err(), fmt.Errorf("unmount %s: %w", opts.MountPoint, err))
		}
		return fmt.Errorf("unmount %s: %w", opts.MountPoint, err)
	}
	if err := vfs.Close(); err != nil {
		if canceledDuringMount {
			return errors.Join(ctx.Err(), fmt.Errorf("unmounted %s but flushing staged writes failed: %w", opts.MountPoint, err))
		}
		return fmt.Errorf("unmounted %s but flushing staged writes failed: %w", opts.MountPoint, err)
	}
	if externallyUnmounted {
		fmt.Fprintf(out, "mount point %s was unmounted externally\n", opts.MountPoint)
	}
	fmt.Fprintf(out, "unmounted %s\n", opts.MountPoint)
	if canceledDuringMount {
		return ctx.Err()
	}
	return nil
}

// parseMountSize parses rclone-like byte sizes. Single-letter and IEC
// suffixes are binary, matching rclone's SizeSuffix flags.
// validateMountCacheDir rejects an existing non-directory cache path (and
// non-directory existing ancestors) before a dry-run reports success. It does
// not create directories; real startup creates missing ones as needed.
func mountCacheDirNeeded(mode mount.CacheMode, readOnly, streamingOnly, rangeReads bool) bool {
	switch mode {
	case mount.CacheModeFull:
		return true
	case mount.CacheModeMinimal, mount.CacheModeWrites:
		// These modes use a read cache only for streaming/non-range
		// backends; otherwise the directory is only used for write staging.
		return streamingOnly || !rangeReads || !readOnly
	default:
		// Off only needs the cache directory for write staging.
		return !readOnly
	}
}

func mountCacheDirNeededEarly(mode mount.CacheMode) bool {
	// Only full mode unconditionally uses a read cache. Auto/off/minimal/
	// writes depend on resolved capabilities/read-only state, so defer them.
	return mode == mount.CacheModeFull
}

func validateMountCacheDir(path string) error {
	path = trimMountPath(path)
	if path == "" {
		return nil
	}
	cur := filepath.Clean(path)
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				target, statErr := os.Stat(cur)
				if statErr != nil {
					return fmt.Errorf("--vfs-cache-dir %q: %q is an unusable symlink: %w", path, cur, statErr)
				}
				info = target
			}
			if !info.IsDir() {
				return fmt.Errorf("--vfs-cache-dir %q: %q is not a directory", path, cur)
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("--vfs-cache-dir %q: %w", path, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return fmt.Errorf("--vfs-cache-dir %q: root %q does not exist", path, cur)
		}
		cur = parent
	}
}

// validateMountWriteStaging rejects an existing non-directory entry (or
// unusable symlink) at the reserved write-staging path that createWriteSession
// will create. Read-only mounts skip this because they never stage uploads.
func validateMountWriteStaging(path string) error {
	path = trimMountPath(path)
	if path == "" {
		path = os.TempDir()
	}
	if err := validateMountCacheDir(filepath.Join(path, "openlist-vfs-writes")); err != nil {
		return fmt.Errorf("write staging: %w", err)
	}
	return nil
}

// validateMountCacheOverlap rejects cache/staging paths inside a directory
// mount point: NewVFS creates them before mounting, which can turn the mount
// point itself into an already-existing directory or stage writes through the
// mounted filesystem recursively.
func validateMountCacheOverlap(mountPoint string, effective mount.EffectiveOptions, caps mount.Capabilities) error {
	if effective.NetworkMode || !mountCacheDirNeeded(effective.CacheMode, effective.ReadOnly, caps.StreamingOnly, caps.RangeReads) {
		return nil
	}
	cacheRoot := trimMountPath(effective.CacheDir)
	if cacheRoot == "" {
		return nil
	}
	overlapMountPoint := mountPoint
	if normalized, _, nerr := mount.NormalizeMountPoint(mountPoint); nerr == nil {
		overlapMountPoint = normalized
	}
	mountPath, err := canonicalLocalPath(overlapMountPoint)
	if err != nil {
		return fmt.Errorf("resolve mount point %q for cache overlap check: %w", mountPoint, err)
	}
	cacheTarget, err := canonicalLocalPath(cacheRoot)
	if err != nil {
		return fmt.Errorf("resolve cache directory %q for overlap check: %w", cacheRoot, err)
	}
	paths := []struct {
		label   string
		path    string
		staging bool
	}{{"cache directory", cacheRoot, false}}
	if !effective.ReadOnly {
		paths = append(paths, struct {
			label   string
			path    string
			staging bool
		}{"write staging directory", filepath.Join(cacheRoot, "openlist-vfs-writes"), true})
	}
	for _, candidate := range paths {
		target := cacheTarget
		if candidate.staging {
			// Resolve the staging path again even when it is absent: the cache
			// root may have been swapped for a symlink/junction since cacheTarget
			// was resolved, and this second walk observes that replacement.
			target, err = canonicalLocalPath(candidate.path)
			if err != nil {
				return fmt.Errorf("resolve %s %q for overlap check: %w", candidate.label, candidate.path, err)
			}
		}
		if target == "" {
			continue
		}
		if localPathWithin(mountPath, target) {
			return fmt.Errorf("--vfs-cache-dir %s (%s) must not be the directory mount point or inside it (%s); choose a cache directory outside the mount point", candidate.path, candidate.label, mountPoint)
		}
	}
	return nil
}

func canonicalLocalPath(path string) (string, error) {
	path = trimMountPath(path)
	if path == "" {
		return "", nil
	}
	extendedPath := false
	if runtime.GOOS == "windows" {
		extendedPath = strings.HasPrefix(strings.ToLower(trimMountPath(path)), `\\?\`)
		for _, prefix := range []string{`//?/`, `//./`, `\\.\`} {
			if strings.HasPrefix(path, prefix) {
				path = `\\?\` + strings.ReplaceAll(strings.TrimPrefix(path, prefix), `/`, `\`)
				break
			}
		}
		path = normalizeWindowsInputPath(path)
		if !extendedPath && strings.HasPrefix(strings.ToLower(path), `\\?\`) {
			// A non-\\?\ device spelling such as \\.\Volume{...}\dir still
			// goes through Win32 trailing-dot/space normalization, even
			// though converting it to \\?\ is needed for probing the volume.
			path = normalizeConvertedExtendedComponents(path)
		}
	}
	abs := path
	if extendedPath {
		// filepath.Abs/Clean on Windows trim literal trailing dots and spaces
		// from non-extended drive paths; keep the caller's extended spelling
		// so "mnt." remains distinct from "mnt".
		abs = filepath.Clean(path)
		if !filepath.IsAbs(abs) {
			var err error
			abs, err = filepath.Abs(abs)
			if err != nil {
				return "", err
			}
		}
	} else {
		var err error
		abs, err = filepath.Abs(path)
		if err != nil {
			return "", err
		}
		abs = filepath.Clean(abs)
	}
	cur := abs
	var tail []string
	for {
		probePath := cur
		if extendedPath {
			if len(probePath) >= 2 && probePath[1] == ':' {
				probePath = `\\?\` + probePath
			} else if strings.HasPrefix(probePath, `\\`) &&
				!strings.HasPrefix(probePath, `\\?\`) && !strings.HasPrefix(probePath, `\\.\`) {
				probePath = `\\?\UNC\` + strings.TrimPrefix(probePath, `\\`)
			}
		}
		if runtime.GOOS == "windows" {
			if resolved, rerr := resolveExistingFinalPath(probePath); rerr == nil {
				resolved = normalizeWindowsLocalAdminShare(resolved)
				resolved = normalizeWindowsVolumeGUIDPathResolved(resolved, true)
				for i := len(tail) - 1; i >= 0; i-- {
					resolved = filepath.Join(resolved, tail[i])
				}
				return resolved, nil
			}
		}
		if resolved, rerr := filepath.EvalSymlinks(probePath); rerr == nil {
			if runtime.GOOS == "windows" {
				resolved = normalizeWindowsLocalAdminShare(resolved)
				resolved = normalizeWindowsVolumeGUIDPathResolved(resolved, true)
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("could not resolve an existing ancestor of %q", abs)
		}
		part := filepath.Base(cur)
		if runtime.GOOS == "windows" && !extendedPath && part != "." && part != ".." {
			part = strings.TrimRight(part, " .")
		}
		tail = append(tail, part)
		cur = parent
	}
}

// trimMountPath trims option whitespace but preserves a significant trailing
// space when the path uses extended Windows syntax (\\?\ or //?/).
func trimMountPath(path string) string {
	left := strings.TrimLeft(path, " \t\r\n")
	for _, prefix := range []string{`\\?\`, `//?/`, `//./`, `\\.\`} {
		if strings.HasPrefix(left, prefix) {
			return left
		}
	}
	return strings.TrimSpace(path)
}

func normalizeConvertedExtendedComponents(path string) string {
	const prefix = `\\?\`
	if !strings.HasPrefix(path, prefix) {
		return path
	}
	parts := strings.Split(strings.TrimPrefix(path, prefix), `\`)
	for i, part := range parts {
		if part == "." || part == ".." {
			continue
		}
		trimmed := strings.TrimRight(part, " .")
		if trimmed == "" {
			trimmed = "."
		}
		parts[i] = trimmed
	}
	return prefix + strings.Join(parts, `\`)
}

// normalizeWindowsInputPath strips only drive-letter extended prefixes and
// \\?\UNC\ aliases. Volume-GUID paths must retain their \\?\ prefix for
// filepath.Abs and Win32 handle APIs to treat them as absolute.
func normalizeWindowsInputPath(path string) string {
	lower := strings.ToLower(path)
	if strings.HasPrefix(lower, `\\?\unc\`) {
		return `\\` + path[len(`\\?\UNC\`):]
	}
	for _, prefix := range []string{`\\?\`, `\\.\`} {
		if strings.HasPrefix(path, prefix) {
			rest := path[len(prefix):]
			if len(rest) >= 2 && rest[1] == ':' {
				return rest
			}
		}
	}
	return path
}

func localPathWithin(parent, target string) bool {
	if runtime.GOOS == "windows" {
		parent = strings.ToLower(parent)
		target = strings.ToLower(target)
	}
	rel, err := filepath.Rel(parent, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func parseMountSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if strings.EqualFold(s, "off") {
		return 0, nil
	}
	if s == "0" {
		return 0, nil
	}
	lower := strings.ToLower(s)
	i := 0
	for i < len(lower) && (unicode.IsDigit(rune(lower[i])) || lower[i] == '.') {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	numStr := lower[:i]
	suffix := strings.TrimSpace(lower[i:])
	multI := int64(1)
	switch suffix {
	case "", "k", "kb", "ki", "kib":
		// rclone's SizeSuffix treats a bare number as KiB.
		multI = 1 << 10
	case "b", "byte", "bytes":
		multI = 1
	case "m", "mb", "mi", "mib":
		multI = 1 << 20
	case "g", "gb", "gi", "gib":
		multI = 1 << 30
	case "t", "tb", "ti", "tib":
		multI = 1 << 40
	case "p", "pb", "pi", "pib":
		multI = 1 << 50
	case "e", "eb", "ei", "eib":
		multI = 1 << 60
	default:
		return 0, fmt.Errorf("unknown size suffix %q", suffix)
	}
	if !strings.Contains(numStr, ".") {
		n, err := strconv.ParseUint(numStr, 10, 64)
		if err != nil || n > uint64(math.MaxInt64)/uint64(multI) {
			return 0, fmt.Errorf("size %q out of range", s)
		}
		return int64(n) * multI, nil
	}
	num, ok := new(big.Rat).SetString(numStr)
	if !ok {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	num.Mul(num, new(big.Rat).SetInt64(multI))
	if num.Sign() > 0 && num.Cmp(big.NewRat(1, 1)) < 0 {
		return 0, fmt.Errorf("size %q is positive but smaller than 1 byte; use 0 or off to disable", s)
	}
	num.Add(num, big.NewRat(1, 2))
	q := new(big.Int).Quo(num.Num(), num.Denom())
	if !q.IsInt64() || q.Cmp(big.NewInt(math.MaxInt64)) > 0 {
		return 0, fmt.Errorf("size %q out of range", s)
	}
	return q.Int64(), nil
}

// parseMountDuration accepts Go durations plus day/week units commonly used
// with rclone. "off" means zero (which the VFS interprets as disabled or
// never-expiring depending on the field).
func parseMountDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	neg := strings.HasPrefix(s, "-")
	body := s
	if neg || strings.HasPrefix(s, "+") {
		body = s[1:]
	}
	if body == "" {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	if strings.EqualFold(body, "off") {
		return 0, nil
	}
	if body == "0" {
		return 0, nil
	}
	total := new(big.Rat)
	for len(body) > 0 {
		i := 0
		for i < len(body) && (unicode.IsDigit(rune(body[i])) || body[i] == '.') {
			i++
		}
		if i == 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		numPart := body[:i]
		v, ok := new(big.Rat).SetString(numPart)
		if !ok {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		body = body[i:]
		j := 0
		for j < len(body) {
			r, size := utf8.DecodeRuneInString(body[j:])
			if !unicode.IsLetter(r) {
				break
			}
			j += size
		}
		if j == 0 {
			return 0, fmt.Errorf("invalid duration %q: missing unit", s)
		}
		rawUnit := body[:j]
		unit := strings.ToLower(rawUnit)
		body = body[j:]
		var mult time.Duration
		switch {
		case rawUnit == "M":
			// rclone age syntax uses M for 30 days (Go's m remains minute).
			mult = 30 * 24 * time.Hour
		case rawUnit == "y" || rawUnit == "Y":
			mult = 365 * 24 * time.Hour
		default:
			switch unit {
			case "ns":
				mult = time.Nanosecond
			case "us", "µs", "μs":
				mult = time.Microsecond
			case "ms":
				mult = time.Millisecond
			case "s":
				mult = time.Second
			case "m":
				mult = time.Minute
			case "h":
				mult = time.Hour
			case "d":
				mult = 24 * time.Hour
			case "w":
				mult = 7 * 24 * time.Hour
			default:
				return 0, fmt.Errorf("unknown duration unit %q", unit)
			}
		}
		v.Mul(v, new(big.Rat).SetInt64(int64(mult)))
		total.Add(total, v)
	}
	if total.Sign() > 0 && total.Cmp(big.NewRat(1, 1)) < 0 {
		return 0, fmt.Errorf("duration %q is non-zero but smaller than 1ns; use 0 or off to disable", s)
	}
	q := new(big.Int).Quo(total.Num(), total.Denom())
	if neg {
		if q.Cmp(new(big.Int).Lsh(big.NewInt(1), 63)) > 0 {
			return 0, fmt.Errorf("duration %q out of range", s)
		}
		if !q.IsInt64() {
			return math.MinInt64, nil
		}
		return -time.Duration(q.Int64()), nil
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("duration %q out of range", s)
	}
	return time.Duration(q.Int64()), nil
}

func formatMountBytes(v int64, zero string) string {
	if v == 0 {
		return zero + " (0)"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f := float64(v)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", v)
	}
	return fmt.Sprintf("%.2f %s (%d bytes)", f, units[i], v)
}

func formatMountDuration(v time.Duration, zero string) string {
	if v == 0 {
		return zero + " (0s)"
	}
	return v.String()
}
