//go:build windows

package cmd

import (
	"strings"

	xsys "golang.org/x/sys/windows"
)

// resolveExistingFinalPath resolves drive aliases (SUBST/mapped drives),
// junctions and symlinks for an existing path via GetFinalPathNameByHandle.
func resolveExistingFinalPath(dir string) (string, error) {
	p, err := xsys.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	h, err := xsys.CreateFile(p, xsys.FILE_READ_ATTRIBUTES,
		xsys.FILE_SHARE_READ|xsys.FILE_SHARE_WRITE|xsys.FILE_SHARE_DELETE,
		nil, xsys.OPEN_EXISTING, xsys.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer xsys.CloseHandle(h)
	buf := make([]uint16, 512)
	for {
		n, err := xsys.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return normalizeWindowsFinalPath(xsys.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, int(n)+1)
	}
}

func normalizeWindowsFinalPath(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) {
		return `\\` + path[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(path, `\\?\`) {
		return path[4:]
	}
	return path
}
