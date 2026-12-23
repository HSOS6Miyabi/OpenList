//go:build !windows && !unix && !plan9 && !js

package mount

// fallbackLeaseOwnerAlive cannot prove another process dead on these hosts;
// only same-process stale leases are reclaimed by the fallback.
func fallbackLeaseOwnerAlive(int) bool { return true }

func fallbackLeaseOwnerLivenessKnown() bool { return false }
