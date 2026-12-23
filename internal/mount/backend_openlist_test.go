package mount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/local"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	olnet "github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

var (
	mountTestDBOnce sync.Once
	mountTestDB     *gorm.DB
	mountTestDBFile string
)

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
		mountTestDB = g
		mountTestDBFile = dsn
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

	// Renaming across directories with a different basename must not clobber
	// an unrelated file in the destination directory that happens to have the
	// source's old basename. op.Move would overwrite that file natively.
	if err := os.WriteFile(filepath.Join(root, "move-src.txt"), []byte("SOURCE"), 0o600); err != nil {
		t.Fatal(err)
	}
	moveDst := filepath.Join(root, "movedst")
	if err := os.MkdirAll(moveDst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moveDst, "move-src.txt"), []byte("UNRELATED"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moveDst, "target.txt"), []byte("TARGET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backend.Rename(ctx, "move-src.txt", "movedst/target.txt"); err != nil {
		t.Fatalf("cross-directory replace rename: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(moveDst, "target.txt")); err != nil || string(data) != "SOURCE" {
		t.Fatalf("moved target = %q, %v; want SOURCE", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(moveDst, "move-src.txt")); err != nil || string(data) != "UNRELATED" {
		t.Fatalf("basename collision file = %q, %v; want UNRELATED", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "move-src.txt")); !os.IsNotExist(err) {
		t.Fatalf("source still exists after cross-directory rename: %v", err)
	}
	// No temporary backup files should remain after a successful rename.
	leftovers, err := filepath.Glob(filepath.Join(root, ".openlist-mount-tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	leftovers2, _ := filepath.Glob(filepath.Join(moveDst, ".openlist-mount-tmp-*"))
	if len(leftovers)+len(leftovers2) != 0 {
		t.Fatalf("temporary rename backups left behind: %v %v", leftovers, leftovers2)
	}
	if runtime.GOOS == "windows" {
		// On a case-insensitive filesystem a differing-case destination
		// directory is the same directory as the source's parent.
		if err := os.MkdirAll(filepath.Join(root, "CaseAliasDir"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "CaseAliasDir", "alias-src.txt"), []byte("ALIAS"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := backend.Rename(ctx, "CaseAliasDir/alias-src.txt", "casealiasdir/alias-dst.txt"); err != nil {
			t.Fatalf("case-insensitive directory alias rename: %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(root, "CaseAliasDir", "alias-dst.txt")); err != nil || string(data) != "ALIAS" {
			t.Fatalf("case-alias renamed content = %q, %v", data, err)
		}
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
	// All lexical root aliases must behave like ".", without leaking the base
	// folder's basename or forwarding MakeDir to the mounted folder itself.
	for _, alias := range []string{".", "/", "//", "./", `\`} {
		entry, err := sub.Stat(context.Background(), alias)
		if err != nil || !entry.IsDir || entry.Name != "" {
			t.Fatalf("sub.Stat(%q) = %+v, %v; want unnamed root dir", alias, entry, err)
		}
		if err := sub.MakeDir(context.Background(), alias); err != nil {
			t.Fatalf("sub.MakeDir(%q) = %v; want nil", alias, err)
		}
	}
	if runtime.GOOS == "windows" {
		for _, alias := range []string{". ", ". .", "...", ".. "} {
			entry, err := sub.Stat(context.Background(), alias)
			if err != nil || !entry.IsDir || entry.Name != "" {
				t.Fatalf("sub.Stat(%q) = %+v, %v; want unnamed root dir", alias, entry, err)
			}
			listed, err := sub.List(context.Background(), alias)
			if err != nil || len(listed) != 1 || listed[0].Name != "a.txt" {
				t.Fatalf("sub.List(%q) = %+v, %v; want a.txt", alias, listed, err)
			}
			if err := sub.MakeDir(context.Background(), alias); err != nil {
				t.Fatalf("sub.MakeDir(%q) = %v; want nil", alias, err)
			}
		}
	}
}

func TestOpenListBackendWindowsLocalBasePathAlias(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows local trailing-dot alias behavior")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "foo", "bar"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "foo", "bar", "a.txt"), []byte("alias"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "foo", "parentfile"), []byte("parent"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := loadLocalTestStorage(t, root)
	_ = base
	driver, err := op.GetStorageByMountPath("/mount-test-" + strings.ReplaceAll(t.Name(), "/", "-"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		base      string
		child     string
		entryName string
	}{
		{"/foo/bar.", "a.txt", "a.txt"},
		{"/foo/bar...", "a.txt", "a.txt"},
		{"/foo/. ", "parentfile", "bar"},
		{"/foo/...", "parentfile", "bar"},
		{"/foo/.. ", "parentfile", "bar"},
	} {
		sub := NewOpenListBackend(driver, tc.base)
		if _, err := sub.Stat(context.Background(), tc.child); err != nil {
			t.Fatalf("child through aliased mounted subpath %q: %v", tc.base, err)
		}
		entries, err := sub.List(context.Background(), ".")
		found := false
		for _, entry := range entries {
			if entry.Name == tc.entryName {
				found = true
			}
		}
		if err != nil || !found {
			t.Fatalf("aliased mounted subpath %q list = %+v, %v; want %q", tc.base, entries, err, tc.entryName)
		}
	}
}

func TestOpenListBackendExtendedLocalRootPreservesLiteralNames(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows extended-length local root behavior")
	}
	root := t.TempDir()
	extRoot := `\\?\` + root
	for _, name := range []string{"foo", "foo.", "..."} {
		if err := os.Mkdir(extRoot+`\`+name, 0o700); err != nil {
			t.Fatalf("mkdir literal %q: %v", name, err)
		}
	}
	for name, content := range map[string]string{"foo": "fff", "foo.": "dot", "...": "three"} {
		if err := os.WriteFile(extRoot+`\`+name+`\x.txt`, []byte(content), 0o600); err != nil {
			t.Fatalf("write under literal %q: %v", name, err)
		}
	}
	ensureMountTestDB(t)
	addition, err := json.Marshal(map[string]any{
		"root_folder_path": extRoot,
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
	if err := op.LoadStorage(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	driver, err := op.GetStorageByMountPath(st.MountPath)
	if err != nil {
		t.Fatal(err)
	}
	backend := NewOpenListBackend(driver, "/")
	entries, err := backend.List(context.Background(), ".")
	if err != nil || len(entries) != 3 {
		t.Fatalf("extended root list = %+v, %v; want foo, foo., ...", entries, err)
	}
	entry, err := backend.Stat(context.Background(), "...")
	if err != nil || !entry.IsDir || entry.Name == "" {
		t.Fatalf("literal ... stat = %+v, %v; want directory named ...", entry, err)
	}
	for _, name := range []string{"foo.", "..."} {
		sub := NewOpenListBackend(driver, "/"+name)
		entries, err := sub.List(context.Background(), ".")
		if err != nil || len(entries) != 1 || entries[0].Name != "x.txt" {
			t.Fatalf("extended literal base %q list = %+v, %v; want x.txt", name, entries, err)
		}
	}
	rc, err := backend.OpenRange(context.Background(), "foo./x.txt", 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(data) != "dot" {
		t.Fatalf("literal foo./x.txt = %q, %v; want dot", data, err)
	}
}

func TestOpenListBackendOpenRangeZeroLength(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "range.txt"), []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := loadLocalTestStorage(t, root)
	defer backend.Close()
	ctx := context.Background()
	for _, off := range []int64{0, 3, 11} {
		rc, err := backend.OpenRange(ctx, "range.txt", off, 0)
		if err != nil {
			t.Fatalf("OpenRange(offset=%d,length=0): %v", off, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || len(data) != 0 {
			t.Fatalf("OpenRange(offset=%d,length=0) = %q, %v; want empty nil", off, data, err)
		}
	}
	if _, err := backend.OpenRange(ctx, "missing.txt", 0, 0); err == nil {
		t.Fatal("zero-length range on missing path returned nil error")
	}
	if _, err := backend.OpenRange(ctx, "dir", 0, 0); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("zero-length range on directory error = %v, want os.ErrInvalid", err)
	}
	if _, err := backend.OpenRange(ctx, "range.txt", -1, 0); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("negative offset error = %v, want os.ErrInvalid", err)
	}
}

func TestOpenListBackendRootAliasesProtected(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "inside", "f.txt"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := loadLocalTestStorage(t, root)
	defer base.Close()
	sub := NewOpenListBackend(base.storage, "/inside")
	ctx := context.Background()
	for _, alias := range []string{"/", "//", "./", ".\\"} {
		if err := sub.Remove(ctx, alias); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("Remove(%q) error = %v, want os.ErrPermission", alias, err)
		}
	}
	for _, dest := range []string{".", "/", "./"} {
		if err := sub.Rename(ctx, "f.txt", dest); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("Rename(f.txt, %q) error = %v, want os.ErrPermission", dest, err)
		}
	}
	if err := sub.Rename(ctx, ".", "moved"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Rename(root, moved) error = %v, want os.ErrPermission", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "inside", "f.txt")); err != nil || string(data) != "abc" {
		t.Fatalf("root alias operation damaged mounted root: data=%q err=%v", data, err)
	}
}

func TestResolveLinkURL(t *testing.T) {
	tests := []struct {
		raw, base, want string
		wantErr         bool
	}{
		{"https://cdn.example/file?x=1", "", "https://cdn.example/file?x=1", false},
		{"/api/raw?path=x", "https://openlist.example:5244", "https://openlist.example:5244/api/raw?path=x", false},
		{"api/raw", "https://openlist.example/base/", "https://openlist.example/base/api/raw", false},
		{"/p/file?sign=x", "https://openlist.example/openlist", "https://openlist.example/openlist/p/file?sign=x", false},
		{"api/raw", "https://openlist.example/openlist", "https://openlist.example/openlist/api/raw", false},
		{"api/raw", "https://openlist.example", "https://openlist.example/api/raw", false},
		{"/p/file", "https://openlist.example/a%2Fb", "https://openlist.example/a%2Fb/p/file", false},
		{"%2Fapi", "https://openlist.example/openlist", "https://openlist.example/openlist/%2Fapi", false},
		{"/api/raw", "/openlist", "", true},
		{"/api/raw", "", "", true},
		{"/api/raw", "not a url", "", true},
	}
	for _, tt := range tests {
		got, err := resolveLinkURL(tt.raw, tt.base)
		if (err != nil) != tt.wantErr {
			t.Errorf("resolveLinkURL(%q,%q) err=%v wantErr=%v", tt.raw, tt.base, err, tt.wantErr)
			continue
		}
		if err == nil && got != tt.want {
			t.Errorf("resolveLinkURL(%q,%q)=%q want %q", tt.raw, tt.base, got, tt.want)
		}
	}
}

func TestTrimURLPathSlashOnlyTrimsPath(t *testing.T) {
	if got := trimURLPathSlash("https://host/openlist/?next=/"); got != "https://host/openlist?next=/" {
		t.Fatalf("trimURLPathSlash kept/trimmed wrong slash: %q", got)
	}
	if got := trimURLPathSlash("https://host/a%2Fb/"); got != "https://host/a%2Fb" {
		t.Fatalf("trimURLPathSlash encoded path = %q", got)
	}
	if got := trimURLPathSlash("https://host/a%2F"); got != "https://host/a%2F" {
		t.Fatalf("trimURLPathSlash encoded trailing slash = %q", got)
	}
	if got := trimURLPathSlash("https://host/a%2F/"); got != "https://host/a%2F" {
		t.Fatalf("trimURLPathSlash encoded slash with separator = %q", got)
	}
}

type countingCloser struct {
	n atomic.Int32
}

func (c *countingCloser) Close() error {
	c.n.Add(1)
	return nil
}

func (c *countingCloser) Read([]byte) (int, error) {
	return 0, io.EOF
}

func TestLinkedRangeReaderCloseIdempotentConcurrent(t *testing.T) {
	rc := &countingCloser{}
	linkResource := &countingCloser{}
	link := &model.Link{}
	link.Add(linkResource)
	reader := &linkedRangeReader{ReadCloser: rc, link: link}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = reader.Close()
		}()
	}
	wg.Wait()
	if got := rc.n.Load(); got != 1 {
		t.Fatalf("underlying reader closed %d times, want 1", got)
	}
	if got := linkResource.n.Load(); got != 1 {
		t.Fatalf("link resource closed %d times, want 1", got)
	}
}

func TestLimitedReadCloserBoundsUnknownSizeOverread(t *testing.T) {
	rc := &countingCloser{}
	limited := &limitedReadCloser{Reader: io.LimitReader(io.NopCloser(strings.NewReader("0123456789")), 4), closer: rc}
	data, err := io.ReadAll(limited)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "0123" {
		t.Fatalf("limited reader = %q", data)
	}
	if err := limited.Close(); err != nil {
		t.Fatal(err)
	}
	if got := rc.n.Load(); got != 1 {
		t.Fatalf("limited reader closer calls = %d, want 1", got)
	}
}

type countingGetDriver struct {
	*local.Local
	gets atomic.Int32
}

func (d *countingGetDriver) Get(ctx context.Context, path string) (model.Obj, error) {
	d.gets.Add(1)
	return d.Local.Get(ctx, path)
}

func TestOpenRangeReusesResolvedObjectForLink(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "count.txt"), []byte("abcdefgh"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := loadLocalTestStorage(t, root)
	localDriver, ok := backend.storage.(*local.Local)
	if !ok {
		t.Fatal("unexpected local test driver type")
	}
	counted := &countingGetDriver{Local: localDriver}
	b := NewOpenListBackend(counted, "/")
	rc, err := b.OpenRange(context.Background(), "count.txt", 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if string(data) != "cdef" {
		t.Fatalf("OpenRange data = %q", data)
	}
	if got := counted.gets.Load(); got != 1 {
		t.Fatalf("Get calls for one OpenRange = %d, want 1 (duplicate GetUnwrap removed)", got)
	}
}

func TestOpenListBackendRejectsParentTraversal(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside.txt"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseBackend := loadLocalTestStorage(t, root)
	b := NewOpenListBackend(baseBackend.storage, "/sub")
	ctx := context.Background()
	checkInvalid := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("%s error = %v, want os.ErrInvalid", name, err)
		}
	}
	_, err := b.Stat(ctx, "../outside.txt")
	checkInvalid("Stat", err)
	_, err = b.List(ctx, "..")
	checkInvalid("List", err)
	_, err = b.OpenRange(ctx, "../outside.txt", 0, 1)
	checkInvalid("OpenRange", err)
	_, err = b.OpenRange(ctx, "../outside.txt", 0, 0)
	checkInvalid("OpenRange zero-length", err)
	err = b.Create(ctx, "../escape.txt", strings.NewReader("x"), 1, time.Now(), true)
	checkInvalid("Create", err)
	err = b.MakeDir(ctx, "../newdir")
	checkInvalid("MakeDir", err)
	err = b.Remove(ctx, "../outside.txt")
	checkInvalid("Remove", err)
	err = b.Rename(ctx, "../outside.txt", "inside.txt")
	checkInvalid("Rename source", err)
	err = b.Rename(ctx, "missing.txt", "../outside.txt")
	checkInvalid("Rename target", err)
	// Parent traversal is rejected even when it would clean back inside.
	_, err = b.Stat(ctx, "a/../outside.txt")
	checkInvalid("cleaned traversal", err)
}

func TestOpenListBackendVFSLocalWritesAndRenameReplacement(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "edit.txt"), []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ReplaceSrc.txt"), []byte("source content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ReplaceDst.txt"), []byte("destination content"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := loadLocalTestStorage(t, root)
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4 << 10
	eff.ReadAhead = 0
	v, err := NewVFS(backend, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	// Partial overwrite through VFS + OpenList backend must preserve the tail
	// and be visible on disk after the handle is closed.
	f, err := v.OpenFile("/edit.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("HELLO"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "edit.txt")); err != nil || string(data) != "HELLO world" {
		t.Fatalf("disk after VFS edit = %q, %v", data, err)
	}

	f, err = v.OpenFile("/created.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("created via backend integration")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "created.txt")); err != nil || string(data) != "created via backend integration" {
		t.Fatalf("disk after VFS create = %q, %v", data, err)
	}
	if err := v.Mkdir("/newdir", 0o777); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/created.txt", "/newdir/moved.txt"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "newdir", "moved.txt")); err != nil || string(data) != "created via backend integration" {
		t.Fatalf("disk after VFS move = %q, %v", data, err)
	}

	// Same-directory rename over an existing file must replace it atomically
	// from the caller's point of view (result is the source, not the target).
	if err := v.Rename("/ReplaceSrc.txt", "/ReplaceDst.txt"); err != nil {
		t.Fatalf("replace rename: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "ReplaceDst.txt")); err != nil || string(data) != "source content" {
		t.Fatalf("disk after replace rename = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "ReplaceSrc.txt")); !os.IsNotExist(err) {
		t.Fatalf("source still exists after replace rename: %v", err)
	}
	f, err = v.OpenFile("/ReplaceDst.txt", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(f); err != nil || string(data) != "source content" {
		t.Fatalf("VFS read after replace rename = %q, %v", data, err)
	}
	_ = f.Close()
}

type renameFaultDriver struct {
	*local.Local
	failSuffix     string
	failMoveSuffix string
	failCount      int
	failMoveCount  int
	failMoveAfter  int
	moveCalls      int
	failAfter      int
	renameMatches  int
}

func (d *renameFaultDriver) Rename(ctx context.Context, srcObj model.Obj, newName string) error {
	if d.failCount > 0 && strings.HasSuffix(strings.ReplaceAll(srcObj.GetPath(), "\\", "/"), d.failSuffix) {
		d.renameMatches++
		if d.renameMatches > d.failAfter {
			d.failCount--
			return errors.New("injected rename failure")
		}
	}
	return d.Local.Rename(ctx, srcObj, newName)
}

func (d *renameFaultDriver) Move(ctx context.Context, srcObj, dstDir model.Obj) error {
	matches := strings.HasSuffix(strings.ReplaceAll(srcObj.GetPath(), "\\", "/"), d.failMoveSuffix)
	d.moveCalls++
	if d.failMoveCount > 0 && matches && d.moveCalls > d.failMoveAfter {
		d.failMoveCount--
		return errors.New("injected move failure")
	}
	return d.Local.Move(ctx, srcObj, dstDir)
}

func TestOpenListBackendRenameFallbackAndRollback(t *testing.T) {
	root := t.TempDir()
	backend := loadLocalTestStorage(t, root)
	localDriver, ok := backend.storage.(*local.Local)
	if !ok {
		t.Fatal("unexpected local test driver type")
	}
	ctx := context.Background()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(data)
	}

	// Simulate a driver that refuses to overwrite an existing target. The
	// first Rename call fails, the target is backed up, and the retry succeeds.
	write("fallback-src.txt", "SOURCE")
	write("fallback-dst.txt", "TARGET")
	fault := &renameFaultDriver{Local: localDriver, failSuffix: "/fallback-src.txt", failCount: 1}
	faultBackend := NewOpenListBackend(fault, "/")
	if err := faultBackend.Rename(ctx, "fallback-src.txt", "fallback-dst.txt"); err != nil {
		t.Fatalf("rename with backup fallback: %v", err)
	}
	if got := read("fallback-dst.txt"); got != "SOURCE" {
		t.Fatalf("fallback target = %q, want SOURCE", got)
	}
	if _, err := os.Stat(filepath.Join(root, "fallback-src.txt")); !os.IsNotExist(err) {
		t.Fatalf("fallback source still exists: %v", err)
	}

	// Inject permanent failures for the source rename. The existing target
	// and source must both survive; no backup files may be left behind.
	write("rollback-src.txt", "SOURCE2")
	write("rollback-dst.txt", "TARGET2")
	fault = &renameFaultDriver{Local: localDriver, failSuffix: "/rollback-src.txt", failCount: 100}
	faultBackend = NewOpenListBackend(fault, "/")
	if err := faultBackend.Rename(ctx, "rollback-src.txt", "rollback-dst.txt"); err == nil {
		t.Fatal("rename unexpectedly succeeded despite injected failures")
	}
	if got := read("rollback-src.txt"); got != "SOURCE2" {
		t.Fatalf("rollback source = %q", got)
	}
	if got := read("rollback-dst.txt"); got != "TARGET2" {
		t.Fatalf("rollback target = %q", got)
	}

	// Cross-directory rename: fail the final basename rename after op.Move.
	// The source must move back and the overwritten target must be restored.
	if err := os.MkdirAll(filepath.Join(root, "rollback-dst"), 0o700); err != nil {
		t.Fatal(err)
	}
	write("cross-src.txt", "CROSS")
	write(filepath.Join("rollback-dst", "cross-target.txt"), "KEEP")
	fault = &renameFaultDriver{Local: localDriver, failSuffix: "/rollback-dst/cross-src.txt", failCount: 100}
	faultBackend = NewOpenListBackend(fault, "/")
	if err := faultBackend.Rename(ctx, "cross-src.txt", "rollback-dst/cross-target.txt"); err == nil {
		t.Fatal("cross-directory rename unexpectedly succeeded despite injected final rename failure")
	}
	if got := read("cross-src.txt"); got != "CROSS" {
		t.Fatalf("cross rollback source = %q", got)
	}
	if got := read(filepath.Join("rollback-dst", "cross-target.txt")); got != "KEEP" {
		t.Fatalf("cross rollback target = %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "rollback-dst", "cross-src.txt")); !os.IsNotExist(err) {
		t.Fatalf("moved source still present after rollback: %v", err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(root, ".openlist-mount-tmp-*"))
	moreLeftovers, _ := filepath.Glob(filepath.Join(root, "rollback-dst", ".openlist-mount-tmp-*"))
	if len(leftovers)+len(moreLeftovers) != 0 {
		t.Fatalf("temporary backups left after rollback: %v %v", leftovers, moreLeftovers)
	}

	// If both the final rename AND moving the source back fail, the collision
	// backup must not be restored over the source. Source bytes, target bytes
	// and the retained unrelated backup must all survive.
	if err := os.MkdirAll(filepath.Join(root, "rollback-both"), 0o700); err != nil {
		t.Fatal(err)
	}
	write("both-src.txt", "SOURCE3")
	write(filepath.Join("rollback-both", "both-src.txt"), "UNRELATED3")
	write(filepath.Join("rollback-both", "both-target.txt"), "TARGET3")
	fault = &renameFaultDriver{
		Local:          localDriver,
		failSuffix:     "/rollback-both/both-src.txt",
		failCount:      100,
		failMoveSuffix: "/rollback-both/both-src.txt",
		failMoveCount:  100,
		failMoveAfter:  1,
		failAfter:      1,
	}
	faultBackend = NewOpenListBackend(fault, "/")
	err := faultBackend.Rename(ctx, "both-src.txt", "rollback-both/both-target.txt")
	if err == nil {
		t.Fatal("rename unexpectedly succeeded despite final rename and move-back failures")
	}
	if got := read(filepath.Join("rollback-both", "both-src.txt")); got != "SOURCE3" {
		t.Fatalf("source was overwritten when move-back failed: got %q", got)
	}
	if got := read(filepath.Join("rollback-both", "both-target.txt")); got != "TARGET3" {
		t.Fatalf("target was not restored: got %q", got)
	}
	retained, _ := filepath.Glob(filepath.Join(root, "rollback-both", ".openlist-mount-tmp-*"))
	if len(retained) != 1 {
		t.Fatalf("expected one retained collision backup, got %v", retained)
	}
	if data, err := os.ReadFile(retained[0]); err != nil || string(data) != "UNRELATED3" {
		t.Fatalf("retained collision backup = %q, %v; want UNRELATED3", data, err)
	}
	if !strings.Contains(err.Error(), filepath.Base(retained[0])) {
		t.Fatalf("error does not name retained backup %s: %v", filepath.Base(retained[0]), err)
	}
	_ = os.Remove(retained[0])
}

func TestMapBackendErrorClassifiesHTTPAuthFailures(t *testing.T) {
	for _, msg := range []string{
		"request failed, status: 403 Forbidden",
		"request failed, status: 401 Unauthorized",
		"request failed,code: 403, message: denied",
		"request failed,code: 401, message: token invalid",
		"403 Forbidden",
		"upload not supported",
	} {
		mapped := mapBackendError(errors.New(msg))
		if !errors.Is(mapped, os.ErrPermission) {
			t.Fatalf("mapBackendError(%q) = %v, want os.ErrPermission", msg, mapped)
		}
	}
	for _, msg := range []string{
		"request failed, status: 500 Internal Server Error",
		"request failed, status: 404 Not Found",
		"connection reset",
	} {
		mapped := mapBackendError(errors.New(msg))
		if errors.Is(mapped, os.ErrPermission) {
			t.Fatalf("mapBackendError(%q) = %v, unexpectedly permission", msg, mapped)
		}
	}
}

func TestMapBackendErrorHTTPStatusAndTextBoundaries(t *testing.T) {
	structured := []struct {
		code int
		want error
	}{
		{401, os.ErrPermission},
		{403, os.ErrPermission},
		{404, os.ErrNotExist},
		{410, os.ErrNotExist},
		{405, platformNotSupportedError()},
		{501, platformNotSupportedError()},
	}
	for _, tc := range structured {
		err := fmt.Errorf("http request failure,status: %w response:body", olnet.HttpStatusCodeError(tc.code))
		mapped := mapBackendError(err)
		if !errors.Is(mapped, tc.want) {
			t.Fatalf("structured HTTP %d mapped to %v, want %v", tc.code, mapped, tc.want)
		}
	}
	for _, tc := range []struct {
		msg  string
		want error
	}{
		{"request failed: status=403 body=denied", os.ErrPermission},
		{"request failed: status=404 body=missing", os.ErrNotExist},
		{"request failed: status: 403.", os.ErrPermission},
		{"request failed: status=404.", os.ErrNotExist},
		{"request failed: status code: 404.", os.ErrNotExist},
		{"upload file failed: 403 Forbidden", os.ErrPermission},
		{"list failed: 404 Not Found", os.ErrNotExist},
		{"operation failed: 405 Method Not Allowed", platformNotSupportedError()},
		{"request failed, status: 404 Not Found", os.ErrNotExist},
		{"request failed, status: 405 Method Not Allowed", platformNotSupportedError()},
		{"request failed, status: 501 Not Implemented", platformNotSupportedError()},
		{"HTTP 404: Not Found", os.ErrNotExist},
		{"404: Not Found", os.ErrNotExist},
		{"HTTP 405: Method Not Allowed", platformNotSupportedError()},
		{"HTTP 410: Gone", os.ErrNotExist},
		{"status_code: 404", os.ErrNotExist},
		{"status-code: 403", os.ErrPermission},
		{"HTTP 404 - Not Found", os.ErrNotExist},
		{"403 - Forbidden", os.ErrPermission},
		{"HTTP status code is 403", os.ErrPermission},
		{"HTTP status is 404", os.ErrNotExist},
		{"HTTP 404:Not Found", os.ErrNotExist},
		{"404-Not Found", os.ErrNotExist},
		{"HTTP 404:\tNot Found", os.ErrNotExist},
		{"status:\t404", os.ErrNotExist},
		{"status code:\t403", os.ErrPermission},
	} {
		if mapped := mapBackendError(errors.New(tc.msg)); !errors.Is(mapped, tc.want) {
			t.Fatalf("mapBackendError(%q) = %v, want %v", tc.msg, mapped, tc.want)
		}
	}
	for _, msg := range []string{
		"open /mnt/forbidden: no such file or directory",
		"open /mnt/unauthorized/file.txt: no such file or directory",
		"stat /mnt/forbidden.txt/child: not a directory",
		"request failed: code: 4031 numeric id unknown",
		"request failed, status: 500 Internal Server Error body: access denied",
		"request failed: status: 500 Internal Server Error; upstream: code: 404",
		"gateway error: status: 500; upstream status: 403 Forbidden",
		"download failed: 500 Internal Server Error; upstream 404 Not Found",
		"download failed: 500 Internal Server Error; upstream 403 Forbidden",
		"open /mnt/403 Forbidden/file: no such file or directory",
		"open /mnt/no such file or directory.txt: input/output error",
		"open /mnt/code=403 notes.txt: input/output error",
		`Get "https://example.com/download?fields=status,code=404": dial tcp: connection refused`,
		"get size from url https://example.com/download?fields=status,code=403 failed: connection reset",
		`Get "https://example.com/download?fields=id,code=404": dial tcp: connection refused`,
		"get size from url https://example.com/download?fields=id,code=404 failed",
		"get size from url https://example.com/download?fields=name,code=403 failed",
		`Get "https://example.com/download?page=100,status=403": dial tcp: connection refused`,
		`Get "https://example.com/download?limit=100,code=404": dial tcp: connection refused`,
		`Get "https://example.com/download?fields=id,status:403": dial tcp: connection refused`,
		"code: 404abc",
	} {
		if mapped := mapBackendError(errors.New(msg)); errors.Is(mapped, os.ErrPermission) {
			t.Fatalf("mapBackendError(%q) = %v, incorrectly permission", msg, mapped)
		}
	}
	if mapped := mapBackendError(errors.New("request failed: status: 500 Internal Server Error; upstream: code: 404")); errors.Is(mapped, os.ErrNotExist) {
		t.Fatalf("outer HTTP 500 overridden by upstream 404: %v", mapped)
	}
	if mapped := mapBackendError(errors.New("open /mnt/barcode: 404.txt: permission denied")); !errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("barcode path misclassified: %v", mapped)
	}
	for _, msg := range []string{
		"open /mnt/status=404/file: permission denied",
		"open /mnt/code:404/notes.txt: permission denied",
		"open /mnt/code:404.txt: permission denied",
		"open /mnt/status=404 notes.txt: permission denied",
		"open status=404 notes.txt: permission denied",
		"open 404 Not Found notes.txt: permission denied",
	} {
		if mapped := mapBackendError(errors.New(msg)); !errors.Is(mapped, os.ErrPermission) {
			t.Fatalf("path status token masked permission for %q: %v", msg, mapped)
		}
	}
	if mapped := mapBackendError(errors.New("open /mnt/no such file or directory.txt: input/output error")); errors.Is(mapped, os.ErrNotExist) || errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("filename phrase fallback misclassified io error: %v", mapped)
	}
	if mapped := mapBackendError(errors.New("open /mnt/404 Not Found/file: permission denied")); !errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("path with embedded status phrase masked permission: %v", mapped)
	}
	if mapped := mapBackendError(errors.New("open /mnt/403 Forbidden/file: no such file or directory")); errors.Is(mapped, os.ErrPermission) || !errors.Is(mapped, os.ErrNotExist) {
		t.Fatalf("path with embedded 403 phrase = %v, want not-exist (not permission)", mapped)
	}
	if mapped := mapBackendError(errors.New("download failed: 500 Internal Server Error; upstream 404 Not Found")); errors.Is(mapped, os.ErrNotExist) || errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("outer 500 text overridden by upstream 404: %v", mapped)
	}
	gateway := fmt.Errorf("gateway failure: %w; upstream status: 403 Forbidden", olnet.HttpStatusCodeError(502))
	if mapped := mapBackendError(gateway); errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("outer structured 502 overridden by embedded 403: %v", mapped)
	}
	if mapped := mapBackendError(fmt.Errorf("gateway failure: %w: permission denied", olnet.HttpStatusCodeError(502))); errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("structured 502 with permission body text overridden: %v", mapped)
	}
	if mapped := mapBackendError(errors.New("open /mnt/404 Not Found.txt: permission denied")); !errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("path with status phrase and .txt suffix = %v, want os.ErrPermission", mapped)
	}
	if mapped := mapBackendError(errors.New("open /mnt/403 Forbidden/file: input/output error")); errors.Is(mapped, os.ErrPermission) {
		t.Fatalf("path with 403 phrase and io error = %v, incorrectly permission", mapped)
	}
	urlCases := []struct {
		msg  string
		want error
	}{
		{"get size from url https://example.com/download?code=404 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/download?status=404 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/download?status=500 failed, status code: 404", os.ErrNotExist},
		{"get size from URL HTTPS://example.com/download?status=404 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/download?filter[name]=x&status=404 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/download?note=(x)&status=404 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/a'b?status=404 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/download?status=404,status:403", os.ErrPermission},
		{"get size from url https://example.com/download?fields=status,code=500 failed, status code: 403", os.ErrPermission},
		{"get size from url https://example.com/download?fields=status,code=404 failed, status code: 403", os.ErrPermission},
		{`Get "https://example.com/download?status=404,status=403": dial tcp: connection refused`, os.ErrPermission},
		{"get size from url https://example.com/download?status=404,status:403 failed to fetch", os.ErrPermission},
		{"open /mnt/f: 403 Forbidden: token expired", os.ErrPermission},
		{"open /mnt/f: upstream returned status 403: token expired", os.ErrPermission},
		{"upstream returned 404 Not Found\r\n", os.ErrNotExist},
		{"upstream returned 403 Forbidden\r\n", os.ErrPermission},
		{"upstream said \"404 Not Found\"", os.ErrNotExist},
		{"upstream returned <404 Not Found>", os.ErrNotExist},
		{"upstream said \"403 Forbidden.\"", os.ErrPermission},
		{"upstream said \"404 Not Found.\"", os.ErrNotExist},
		{"upstream returned <404 Not Found.>", os.ErrNotExist},
		{"upstream said (403 Forbidden.)", os.ErrPermission},
		{"upstream said \"403 Forbidden!\"", os.ErrPermission},
	}
	for _, tc := range urlCases {
		if mapped := mapBackendError(errors.New(tc.msg)); !errors.Is(mapped, tc.want) {
			t.Fatalf("mapBackendError(%q) = %v, want %v", tc.msg, mapped, tc.want)
		}
	}
	if !isNotFoundBackendError(fmt.Errorf("probe: %w", olnet.HttpStatusCodeError(404))) ||
		!isNotFoundBackendError(fmt.Errorf("probe: %w", olnet.HttpStatusCodeError(410))) {
		t.Fatal("structured 404/410 not recognized as not-found for existence probes")
	}
	if isNotFoundBackendError(olnet.HttpStatusCodeError(403)) {
		t.Fatal("structured 403 incorrectly recognized as not-found")
	}
	for _, msg := range []string{
		"unexpected status code: 416", "status: 416", "416 Range Not Satisfiable",
		"416 Requested Range Not Satisfiable", olnet.HttpStatusCodeError(416).Error(),
	} {
		if !isRangeNotSatisfiable(errors.New(msg)) {
			t.Fatalf("isRangeNotSatisfiable(%q) = false", msg)
		}
	}
	if isRangeNotSatisfiable(errors.New("status: 403 Forbidden")) {
		t.Fatal("403 incorrectly recognized as range-not-satisfiable")
	}
	structured403 := fmt.Errorf("upstream body: 416 Range Not Satisfiable; outer: %w", olnet.HttpStatusCodeError(403))
	if isRangeNotSatisfiable(structured403) {
		t.Fatalf("structured 403 overridden by 416 body text: %v", structured403)
	}
	if isRangeNotSatisfiable(errors.New("open /mnt/status=416 report.bin: input/output error")) {
		t.Fatal("status=416 filename misclassified as range-not-satisfiable")
	}
	if isRangeNotSatisfiable(errors.New("open status=416 report.bin: input/output error")) {
		t.Fatal("relative status=416 filename misclassified as range-not-satisfiable")
	}
	for _, msg := range []string{
		`Get "https://example.com/download?fields=status,code=404": dial tcp: connection refused`,
		"get size from url https://example.com/download?fields=status,code=403 failed: connection reset",
	} {
		mapped := mapBackendError(errors.New(msg))
		if errors.Is(mapped, os.ErrNotExist) || errors.Is(mapped, os.ErrPermission) {
			t.Fatalf("URL query comma token leaked for %q: %v", msg, mapped)
		}
	}
}
