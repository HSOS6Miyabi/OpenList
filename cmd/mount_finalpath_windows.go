//go:build windows

package cmd

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	xsys "golang.org/x/sys/windows"
)

// normalizeWindowsVolumeGUIDPath maps a volume-GUID path such as
// \\?\Volume{GUID}\dir to the first drive-letter mount path for that volume,
// so overlap comparisons against ordinary drive paths use the same root.
func normalizeWindowsVolumeGUIDPath(path string) string {
	lower := strings.ToLower(path)
	if !strings.HasPrefix(lower, `\\?\volume{`) {
		return path
	}
	closeIdx := strings.IndexByte(path[4:], '}')
	if closeIdx < 0 {
		return path
	}
	end := 4 + closeIdx + 1
	if end < len(path) && path[end] != '\\' {
		return path
	}
	volumeName := path[:end]
	if !strings.HasSuffix(volumeName, `\`) {
		volumeName += `\`
	}
	rest := strings.TrimPrefix(path[end:], `\`)
	volumePtr, err := xsys.UTF16PtrFromString(volumeName)
	if err != nil {
		return path
	}
	buf := make([]uint16, 1024)
	for {
		var needed uint32
		err = xsys.GetVolumePathNamesForVolumeName(volumePtr, &buf[0], uint32(len(buf)), &needed)
		if errors.Is(err, xsys.ERROR_MORE_DATA) && int(needed) > len(buf) {
			buf = make([]uint16, int(needed))
			continue
		}
		break
	}
	if err != nil {
		return path
	}
	mountPath := xsys.UTF16ToString(buf)
	if mountPath == "" {
		return path
	}
	out := strings.TrimRight(mountPath, `\`)
	if rest == "" {
		return out + `\`
	}
	return out + `\` + rest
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
	lower := strings.ToLower(path)
	prefixes := []string{`\\localhost\`, `\\127.0.0.1\`}
	if host, err := os.Hostname(); err == nil && host != "" {
		prefixes = append(prefixes, `\\`+strings.ToLower(host)+`\`)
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
