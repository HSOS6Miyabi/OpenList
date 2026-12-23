//go:build !windows && !unix

package mount

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLegacyPIDOnlyLeaseForeignPIDAgeExpiry(t *testing.T) {
	if fallbackLeaseOwnerLivenessKnown() {
		t.Skip("liveness-known fallback host; PID-only expiry is covered by process probes")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, ".rangecache-lease-legacy")
	if err := os.WriteFile(path, []byte("999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if record, dead := fallbackLeaseOwnerDead(path); !dead || record != "999999" {
		t.Fatalf("old foreign-PID legacy lease = %q dead=%v; want dead", record, dead)
	}
	lease, err := acquireCacheSessionLease(path)
	if err != nil {
		t.Fatalf("acquire stale foreign-PID legacy lease: %v", err)
	}
	if err := lease.release(); err != nil {
		t.Fatalf("release legacy lease: %v", err)
	}

	// A fresh foreign-PID record still gets the creator grace period.
	if err := os.WriteFile(path, []byte("999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	if record, dead := fallbackLeaseOwnerDead(path); dead {
		t.Fatalf("fresh foreign-PID legacy lease %q unexpectedly dead", record)
	}
}
