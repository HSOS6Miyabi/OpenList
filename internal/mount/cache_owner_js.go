//go:build js

package mount

import "os"

func fallbackLeaseOwnerAlive(pid int) bool {
	return pid == os.Getpid()
}
