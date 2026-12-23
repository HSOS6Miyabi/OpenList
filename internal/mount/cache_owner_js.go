//go:build js

package mount

func fallbackLeaseOwnerAlive(pid int) bool {
	// Other JS instances may share the same cache directory; without a
	// cross-instance liveness probe assume a foreign PID is alive. Same-PID
	// stale leases are handled by the in-process registry in the caller.
	return true
}

func fallbackLeaseOwnerLivenessKnown() bool { return false }
