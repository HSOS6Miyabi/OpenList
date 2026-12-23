package mount

import "strings"

// trimPathWhitespace trims surrounding whitespace from option paths, except
// that trailing whitespace is preserved for extended/device Windows paths
// (\\?\..., //?/..., //./..., \\.\...) so canonicalization and overlap checks
// keep literal trailing spaces/dots distinct.
func trimPathWhitespace(path string) string {
	left := strings.TrimLeft(path, " \t\r\n")
	for _, prefix := range []string{`\\?\`, `//?/`, `//./`, `\\.\`} {
		if strings.HasPrefix(left, prefix) {
			return left
		}
	}
	return strings.TrimSpace(path)
}
