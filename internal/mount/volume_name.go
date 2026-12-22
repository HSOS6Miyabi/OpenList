package mount

import (
	"strings"
	"unicode/utf16"
)

// WinFSPVolumeLabel prepares a requested volume name for the gofs label setter:
// surrounding whitespace is removed and the result is limited to 31 UTF-16
// code units (the winfsp label buffer leaves one unit for the terminator).
func WinFSPVolumeLabel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	var out []rune
	units := 0
	for _, r := range name {
		n := utf16.RuneLen(r)
		if n < 0 {
			continue
		}
		if units+n > 31 {
			break
		}
		out = append(out, r)
		units += n
	}
	return strings.TrimSpace(string(out))
}
