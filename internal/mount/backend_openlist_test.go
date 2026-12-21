package mount

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/OpenListTeam/OpenList/v4/drivers/local"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

var mountTestDBOnce sync.Once

// ensureMountTestDB gives op.LoadStorage the database it uses to persist
// refreshed driver state. It uses a throwaway SQLite file so package tests do
// not touch the repository's data directory.
func ensureMountTestDB(t *testing.T) {
	t.Helper()
	mountTestDBOnce.Do(func() {
		conf.Conf = &conf.Config{}
		dsn := filepath.Join(os.TempDir(), fmt.Sprintf("openlist-mount-test-%d.db", os.Getpid()))
		g, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{NamingStrategy: schema.NamingStrategy{}})
		if err != nil {
			t.Fatalf("open test database: %v", err)
		}
		db.Init(g)
	})
}

// loadLocalTestStorage registers a real local driver through OpenList's
// storage loader. This exercises the production backend adapter (not a mock)
// including range links, listing, uploads, mkdir and rename.
func loadLocalTestStorage(t *testing.T, root string) *OpenListBackend {
	t.Helper()
	ensureMountTestDB(t)
	addition, err := json.Marshal(map[string]any{
		"root_folder_path": root,
		"show_hidden":      true,
		"mkdir_perm":       "777",
	})
	if err != nil {
		t.Fatal(err)
	}
	st := model.Storage{
		MountPath: "/mount-test-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Driver:    "Local",
		Addition:  string(addition),
		Status:    op.WORK,
	}
	// OpenList's initStorage sets WORK itself, but keeping the value above
	// documents the expected post-init state.
	if err := op.LoadStorage(context.Background(), st); err != nil {
		t.Fatalf("load local test storage: %v", err)
	}
	driver, err := op.GetStorageByMountPath(st.MountPath)
	if err != nil {
		t.Fatal(err)
	}
	return NewOpenListBackend(driver, "/")
}

func TestOpenListBackendLocalRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello from OpenList"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "nested.txt"), []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := loadLocalTestStorage(t, root)
	ctx := context.Background()
	caps := backend.Capabilities()
	if !caps.Local || caps.ReadOnly || !caps.RangeReads {
		t.Fatalf("unexpected local capabilities: %+v", caps)
	}
	entries, err := backend.List(ctx, ".")
	if err != nil {
		t.Fatalf("list root: %v", err)
	}
	names := map[string]Entry{}
	for _, e := range entries {
		names[e.Name] = e
	}
	if !names["sub"].IsDir || names["hello.txt"].Size != int64(len("hello from OpenList")) {
		t.Fatalf("unexpected root entries: %+v", entries)
	}
	e, err := backend.Stat(ctx, "hello.txt")
	if err != nil || e.Size != int64(len("hello from OpenList")) || e.IsDir {
		t.Fatalf("stat hello.txt: %+v %v", e, err)
	}
	rc, err := backend.OpenRange(ctx, "hello.txt", 6, 4)
	if err != nil {
		t.Fatalf("open range: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(got) != "from" {
		t.Fatalf("range read = %q, %v", got, err)
	}
	if err := backend.MakeDir(ctx, "created"); err != nil {
		t.Fatalf("make dir: %v", err)
	}
	if err := backend.Create(ctx, "created/new.txt", strings.NewReader("brand new"), 9, time.Now(), false); err != nil {
		t.Fatalf("create: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "created", "new.txt"))
	if err != nil || string(data) != "brand new" {
		t.Fatalf("uploaded local file = %q, %v", data, err)
	}
	if err := backend.Rename(ctx, "hello.txt", "sub/greeting.txt"); err != nil {
		t.Fatalf("cross-directory rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sub", "greeting.txt")); err != nil {
		t.Fatalf("renamed target missing: %v", err)
	}
	if err := backend.Remove(ctx, "sub/greeting.txt"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "sub", "greeting.txt")); !os.IsNotExist(err) {
		t.Fatalf("removed target still exists: %v", err)
	}
	// Case-only renames on Windows resolve the destination to the source
	// itself. They must not delete the source before renaming.
	if err := os.WriteFile(filepath.Join(root, "CaseName.txt"), []byte("case"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backend.Rename(ctx, "CaseName.txt", "casename.txt"); err != nil {
		t.Fatalf("case-only rename: %v", err)
	}
	dirEntries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	foundLower := false
	for _, entry := range dirEntries {
		if entry.Name() == "casename.txt" {
			foundLower = true
		}
	}
	if !foundLower {
		t.Fatalf("case-only rename did not update the on-disk name")
	}
	if data, err := os.ReadFile(filepath.Join(root, "casename.txt")); err != nil || string(data) != "case" {
		t.Fatalf("case-only renamed content = %q, %v", data, err)
	}
}

func TestOpenListBackendSubPath(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "inside", "a.txt"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	full := loadLocalTestStorage(t, root)
	_ = full
	driver, err := op.GetStorageByMountPath("/mount-test-" + strings.ReplaceAll(t.Name(), "/", "-"))
	if err != nil {
		t.Fatal(err)
	}
	sub := NewOpenListBackend(driver, "/inside")
	entries, err := sub.List(context.Background(), ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name != "a.txt" {
		t.Fatalf("mounted subpath listed %+v", entries)
	}
	if _, err := sub.Stat(context.Background(), "outside.txt"); err == nil {
		t.Fatal("file outside mounted subpath should not resolve")
	}
}
