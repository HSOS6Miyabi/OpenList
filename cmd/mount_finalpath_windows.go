//go:build windows

package cmd

import (
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	xsys "golang.org/x/sys/windows"
)

// normalizeWindowsVolumeGUIDPath maps a path to its volume-GUID identity plus
// volume-relative path. Drive-letter and directory-mount aliases of the same
// volume (and volumes with multiple mount points) then share one canonical
// representation for containment checks. Existing paths (including existing
// volume-GUID paths) are resolved through reparse points first; nonexistent
// volume-GUID paths pass through unchanged.
func normalizeWindowsVolumeGUIDPath(path string) string {
	return normalizeWindowsVolumeGUIDPathResolved(path, false)
}

func normalizeWindowsVolumeGUIDPathResolved(path string, alreadyResolved bool) string {
	if !alreadyResolved {
		if resolved, err := resolveExistingFinalPath(path); err == nil {
			path = normalizeWindowsFinalPath(resolved)
		}
	}
	lower := strings.ToLower(path)
	if strings.HasPrefix(lower, `\\?\volume{`) {
		return path
	}
	pathPtr, err := xsys.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	var mountBuf [1024]uint16
	if err := xsys.GetVolumePathName(pathPtr, &mountBuf[0], uint32(len(mountBuf))); err != nil {
		return path
	}
	mountRoot := xsys.UTF16ToString(mountBuf[:])
	if mountRoot == "" || len(path) < len(mountRoot) || !strings.EqualFold(path[:len(mountRoot)], mountRoot) {
		return path
	}
	rootPtr, err := xsys.UTF16PtrFromString(mountRoot)
	if err != nil {
		return path
	}
	var guidBuf [1024]uint16
	if err := xsys.GetVolumeNameForVolumeMountPoint(rootPtr, &guidBuf[0], uint32(len(guidBuf))); err != nil {
		return path
	}
	guid := strings.TrimRight(xsys.UTF16ToString(guidBuf[:]), `\`)
	if guid == "" {
		return path
	}
	rest := strings.TrimLeft(path[len(mountRoot):], `\`)
	if rest == "" {
		return guid + `\`
	}
	return guid + `\` + rest
}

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

// normalizeWindowsLocalAdminShare maps local admin-share spellings such as
// \\localhost\D$\dir back to D:\dir so overlap checks compare the same volume.
func normalizeWindowsLocalAdminShare(path string) string {
	path = normalizeWindowsUNCAuthority(path)
	if !strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	lower := strings.ToLower(path)
	prefixes := []string{`\\localhost\`, `\\127.0.0.1\`}
	if host, err := os.Hostname(); err == nil && host != "" {
		prefixes = append(prefixes, `\\`+strings.ToLower(host)+`\`)
	}
	for _, nameType := range []uint32{xsys.ComputerNameDnsFullyQualified, xsys.ComputerNamePhysicalDnsFullyQualified} {
		var nameBuf [256]uint16
		nameLen := uint32(len(nameBuf))
		if err := xsys.GetComputerNameEx(nameType, &nameBuf[0], &nameLen); err == nil && nameLen > 0 {
			if fqdn := strings.ToLower(xsys.UTF16ToString(nameBuf[:])); fqdn != "" {
				prefixes = append(prefixes, `\\`+fqdn+`\`)
			}
		}
	}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, aerr := iface.Addrs()
			if aerr != nil {
				continue
			}
			for _, addr := range addrs {
				ip, _, perr := net.ParseCIDR(addr.String())
				if perr != nil || ip == nil {
					continue
				}
				text := ip.String()
				prefixes = append(prefixes, `\\`+text+`\`)
				if strings.Contains(text, ":") {
					prefixes = append(prefixes, `\\[`+text+`]\`)
					if ip.IsLinkLocalUnicast() {
						prefixes = append(prefixes, `\\[`+text+`%`+strconv.Itoa(iface.Index)+`]\`)
						prefixes = append(prefixes, `\\`+text+`%`+strconv.Itoa(iface.Index)+`\`)
					}
				}
			}
		}
	}
	for _, prefix := range prefixes {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := path[len(prefix):]
		if len(rest) >= 2 && rest[1] == '$' && (len(rest) == 2 || rest[2] == '\\') &&
			((rest[0] >= 'a' && rest[0] <= 'z') || (rest[0] >= 'A' && rest[0] <= 'Z')) {
			drive := strings.ToUpper(rest[:1])
			if len(rest) == 2 {
				return drive + `:\`
			}
			return drive + `:\` + rest[3:]
		}
	}
	return path
}

func normalizeWindowsUNCAuthority(path string) string {
	if !strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	rest := path[2:]
	slash := strings.IndexByte(rest, '\\')
	if slash <= 0 {
		return path
	}
	authority := rest[:slash]
	bracketed := strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]")
	if bracketed {
		authority = authority[1 : len(authority)-1]
	}
	host, zone := authority, ""
	if pct := strings.LastIndexByte(authority, '%'); pct >= 0 {
		host, zone = authority[:pct], authority[pct+1:]
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
	}
	if zone != "" {
		scope := zone
		allDigits := true
		for i := 0; i < len(scope); i++ {
			if scope[i] < '0' || scope[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			if n, err := strconv.ParseUint(scope, 10, 32); err == nil {
				zone = strconv.FormatUint(n, 10)
			}
		}
		host += "%" + zone
	}
	if bracketed {
		host = "[" + host + "]"
	}
	return `\\` + host + rest[slash:]
}
