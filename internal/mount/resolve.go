package mount

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// ResolvedRemote identifies one enabled OpenList storage and a subdirectory
// inside it. SubPath is an actual driver path (leading slash, cleaned).
type ResolvedRemote struct {
	Storage model.Storage
	SubPath string
	Remote  string
}

// StorageRemoteName returns the short, rclone-style remote name for an
// OpenList storage. OpenList mount paths are unique, so they are natural
// remote names: "/drive" -> "drive", and "/" -> "root".
func StorageRemoteName(st *model.Storage) string {
	name := strings.Trim(utils.FixAndCleanPath(st.MountPath), "/")
	if name == "" {
		return "root"
	}
	return name
}

// ResolveRemote parses rclone-style "remote:path" or an OpenList absolute
// path such as "/drive/subdir". The returned SubPath is relative to the
// selected storage's root and always starts with "/".
func ResolveRemote(remote string, storages []model.Storage) (*ResolvedRemote, error) {
	// Preserve trailing spaces: Windows local path aliases such as "foo/.. "
	// depend on the final space. Leading option whitespace and trailing
	// tabs/newlines are still removed.
	remote = strings.TrimRight(strings.TrimLeftFunc(remote, unicode.IsSpace), "\t\r\n")
	if remote == "" {
		return nil, fmt.Errorf("remote is required (use storage:path, for example onedrive: or onedrive:Documents)")
	}
	// Absolute OpenList paths are checked before rclone's colon syntax:
	// a path such as "/drive/2026:archive" may legitimately contain a colon.
	if !strings.HasPrefix(remote, "/") {
		name, sub, ok := strings.Cut(remote, ":")
		if !ok {
			return nil, fmt.Errorf("invalid remote %q: use rclone syntax storage:path or an OpenList path starting with /", remote)
		}
		name = strings.Trim(name, "/")
		if name == "" {
			// An empty remote is ambiguous unless there is exactly one
			// configured storage. It is useful for scripted single-storage use.
			if len(storages) != 1 {
				return nil, fmt.Errorf("empty remote name is only allowed with exactly one storage; got %d", len(storages))
			}
			return resolved(&storages[0], sub, remote)
		}
		matches := make([]*model.Storage, 0, 1)
		for i := range storages {
			if strings.EqualFold(StorageRemoteName(&storages[i]), name) {
				matches = append(matches, &storages[i])
			}
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("storage %q is not configured or is disabled (available: %s)", name, remoteNames(storages))
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("storage remote name %q is ambiguous; rename one mount path", name)
		}
		return resolved(matches[0], sub, remote)
	}
	// Keep the old rclone-compatible "/storage:path" spelling when the part
	// before the colon names an enabled storage. For "/drive/2026:archive"
	// the candidate "drive/2026" is not a storage name, so the colon stays
	// part of the absolute OpenList path below.
	if name, sub, ok := strings.Cut(remote, ":"); ok {
		candidate := strings.Trim(name, "/")
		var matches []*model.Storage
		for i := range storages {
			if strings.EqualFold(StorageRemoteName(&storages[i]), candidate) {
				matches = append(matches, &storages[i])
			}
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("storage remote name %q is ambiguous; rename one mount path", candidate)
		}
		if len(matches) == 1 {
			return resolved(matches[0], sub, remote)
		}
	}
	want := utils.FixAndCleanPath(remote)
	var best *model.Storage
	bestLen := -1
	bestSub := "/"
	bestExact := false
	for i := range storages {
		mp := utils.FixAndCleanPath(storages[i].MountPath)
		if mp == "/" {
			if len(mp) > bestLen {
				best = &storages[i]
				bestLen = len(mp)
				bestSub = want
				bestExact = true
			}
			continue
		}
		trimmed := strings.TrimSuffix(mp, "/")
		if len(want) < len(trimmed) {
			continue
		}
		prefix := want[:len(trimmed)]
		exact := prefix == trimmed
		if !exact && !strings.EqualFold(prefix, trimmed) {
			continue
		}
		var sub string
		switch {
		case len(want) == len(trimmed):
			sub = "/"
		case want[len(trimmed)] == '/':
			sub = want[len(trimmed):]
		default:
			continue
		}
		if len(mp) > bestLen || (len(mp) == bestLen && exact && !bestExact) {
			best = &storages[i]
			bestLen = len(mp)
			bestSub = sub
			bestExact = exact
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no enabled storage covers path %q (available: %s)", remote, remoteNames(storages))
	}
	return resolved(best, bestSub, remote)
}

func resolved(st *model.Storage, sub, original string) (*ResolvedRemote, error) {
	if st.Disabled {
		return nil, fmt.Errorf("storage %q is disabled", StorageRemoteName(st))
	}
	// The colon syntax mirrors rclone: "remote:dir/file". Backslashes are
	// accepted for convenience on Windows. Clean before joining so remote
	// subpaths can never escape the mounted storage root.
	sub = strings.ReplaceAll(sub, "\\", "/")
	clean := utils.FixAndCleanPath("/" + strings.TrimLeft(sub, "/"))
	return &ResolvedRemote{Storage: *st, SubPath: clean, Remote: original}, nil
}

func remoteNames(storages []model.Storage) string {
	if len(storages) == 0 {
		return "(none)"
	}
	names := make([]string, 0, len(storages))
	for i := range storages {
		names = append(names, StorageRemoteName(&storages[i]))
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
