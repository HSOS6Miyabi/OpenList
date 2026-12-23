package mount

import (
	"os"
	"testing"
)

// TestMain closes the package test database after all mount tests finish and
// removes its SQLite file and sidecars, so repeated test runs do not leave
// openlist-mount-test-*.db debris in the temp directory.
func TestMain(m *testing.M) {
	code := m.Run()
	if mountTestDB != nil {
		if sqlDB, err := mountTestDB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
	if mountTestDBFile != "" {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(mountTestDBFile + suffix)
		}
	}
	os.Exit(code)
}
