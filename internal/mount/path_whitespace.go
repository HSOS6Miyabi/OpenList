package mount

import "strings"

// trimPathWhitespace trims surrounding whitespace from option paths, except
// that trailing whitespace is significant for extended Windows paths
// (\\?\... or //?/...), where literal trailing spaces/dots name a distinct
// directory.
func trimPathWhitespace(path string) string {
	left := strings.TrimLeft(path, " \t\r\n")
	if strings.HasPrefix(left, `\\?\`) || strings.HasPrefix(left, `//?/`) {
		return left
	}
	return strings.TrimSpace(path)
}
