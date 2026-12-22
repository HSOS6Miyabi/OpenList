//go:build !windows

package mount

import "os"

func openCacheBlockFile(path string) (*os.File, error) {
	return os.Open(path)
}
