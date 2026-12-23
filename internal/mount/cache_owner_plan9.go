//go:build plan9

package mount

import (
	"os"
	"strconv"
)

func fallbackLeaseOwnerAlive(pid int) bool {
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}

func fallbackLeaseOwnerLivenessKnown() bool { return true }
