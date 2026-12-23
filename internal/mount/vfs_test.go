package mount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	olnet "github.com/OpenListTeam/OpenList/v4/internal/net"
)

// memBackend is a deterministic in-memory Backend for portable VFS tests.
type memBackend struct {
	mu       sync.Mutex
	files    map[string][]byte
	dirs     map[string]bool
	dirsTime map[string]time.Time
	caps     Capabilities
	reads    []memRead
}

type memRead struct {
	Path   string
	Offset int64
	Length int64
}

func newMemBackend(caps Capabilities) *memBackend {
	return &memBackend{
		files:    make(map[string][]byte),
		dirs:     map[string]bool{".": true},
		dirsTime: map[string]time.Time{},
		caps:     caps,
	}
}

func (m *memBackend) Capabilities() Capabilities { return m.caps }
func (m *memBackend) Close() error               { return nil }

func (m *memBackend) parentDirs(rel string) []string {
	var out []string
	for d := stdpath.Dir(rel); ; d = stdpath.Dir(d) {
		if d == "/" || d == "." {
			return out
		}
		out = append(out, d)
	}
}

func (m *memBackend) List(_ context.Context, rel string) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.dirs[rel] {
		return nil, os.ErrNotExist
	}
	var out []Entry
	for p := range m.dirs {
		if p != "." && stdpath.Dir(p) == rel {
			out = append(out, Entry{Name: stdpath.Base(p), IsDir: true, ModTime: m.dirsTime[p]})
		}
	}
	for p, data := range m.files {
		if stdpath.Dir(p) == rel {
			out = append(out, Entry{Name: stdpath.Base(p), Size: int64(len(data)), ModTime: time.Unix(1700000000, 0), ID: p})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memBackend) Stat(_ context.Context, rel string) (Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rel == "." {
		return Entry{Name: "", IsDir: true}, nil
	}
	if m.dirs[rel] {
		return Entry{Name: stdpath.Base(rel), IsDir: true, ModTime: m.dirsTime[rel]}, nil
	}
	if data, ok := m.files[rel]; ok {
		return Entry{Name: stdpath.Base(rel), Size: int64(len(data)), ModTime: time.Unix(1700000000, 0), ID: rel}, nil
	}
	return Entry{}, os.ErrNotExist
}

func (m *memBackend) OpenRange(_ context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[rel]
	if !ok {
		if m.dirs[rel] {
			return nil, os.ErrInvalid
		}
		return nil, os.ErrNotExist
	}
	m.reads = append(m.reads, memRead{Path: rel, Offset: offset, Length: length})
	if offset > int64(len(data)) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	end := int64(len(data))
	if length >= 0 && offset+length < end {
		end = offset + length
	}
	return io.NopCloser(bytes.NewReader(append([]byte(nil), data[offset:end]...))), nil
}

func (m *memBackend) Create(_ context.Context, rel string, r io.Reader, size int64, _ time.Time, overwrite bool) error {
	if m.caps.ReadOnly {
		return os.ErrPermission
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return errors.New("size mismatch")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dirs[rel] {
		return os.ErrExist
	}
	if _, ok := m.files[rel]; ok && !overwrite {
		return os.ErrExist
	}
	if !m.dirs[stdpath.Dir(rel)] {
		return os.ErrNotExist
	}
	m.files[rel] = data
	return nil
}

func (m *memBackend) MakeDir(_ context.Context, rel string) error {
	if m.caps.ReadOnly {
		return os.ErrPermission
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dirs[rel] || m.files[rel] != nil {
		return os.ErrExist
	}
	m.dirs[rel] = true
	m.dirsTime[rel] = time.Unix(1700000000, 0)
	return nil
}

func (m *memBackend) Remove(_ context.Context, rel string) error {
	if m.caps.ReadOnly {
		return os.ErrPermission
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dirs[rel] {
		delete(m.dirs, rel)
		return nil
	}
	if _, ok := m.files[rel]; ok {
		delete(m.files, rel)
		return nil
	}
	return os.ErrNotExist
}

func (m *memBackend) Rename(_ context.Context, oldRel, newRel string) error {
	if m.caps.ReadOnly {
		return os.ErrPermission
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if data, ok := m.files[oldRel]; ok {
		delete(m.files, oldRel)
		m.files[newRel] = data
		return nil
	}
	if m.dirs[oldRel] {
		prefix := oldRel + "/"
		for p := range m.dirs {
			if p != oldRel && strings.HasPrefix(p, prefix) {
				np := newRel + strings.TrimPrefix(p, oldRel)
				m.dirs[np] = true
				if t, ok := m.dirsTime[p]; ok {
					m.dirsTime[np] = t
					delete(m.dirsTime, p)
				}
				delete(m.dirs, p)
			}
		}
		for p, data := range m.files {
			if strings.HasPrefix(p, prefix) {
				np := newRel + strings.TrimPrefix(p, oldRel)
				m.files[np] = data
				delete(m.files, p)
			}
		}
		delete(m.dirs, oldRel)
		m.dirs[newRel] = true
		return nil
	}
	return os.ErrNotExist
}

func testEffective(mode CacheMode, dir string) EffectiveOptions {
	return EffectiveOptions{
		CacheMode:     mode,
		CacheDir:      dir,
		CacheMaxSize:  64 << 20,
		CacheMaxAge:   time.Hour,
		ReadChunkSize: 4,
		ReadAhead:     0,
		DirCacheTime:  time.Hour,
		AttrTimeout:   time.Hour,
		NetworkMode:   true,
		VolumeName:    "OpenList",
	}
}

func newTestVFS(t *testing.T, mode CacheMode, caps Capabilities) (*VFS, *memBackend) {
	t.Helper()
	b := newMemBackend(caps)
	v, err := NewVFS(b, testEffective(mode, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	return v, b
}

func TestVFSReadMultipleModesAcrossChunkBoundaries(t *testing.T) {
	for _, mode := range []CacheMode{CacheModeOff, CacheModeWrites, CacheModeMinimal, CacheModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			v, b := newTestVFS(t, mode, Capabilities{RangeReads: true, RandomWrites: true})
			data := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
			b.files["dir/data.bin"] = data
			b.dirs["dir"] = true
			f, err := v.OpenFile("/dir/data.bin", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			for _, tc := range []struct {
				off  int64
				size int
			}{{0, 7}, {3, 15}, {10, 4}, {34, 10}, {36, 2}, {0, 36}} {
				got := make([]byte, tc.size)
				n, err := f.ReadAt(got, tc.off)
				wantN := tc.size
				if tc.off+int64(tc.size) > int64(len(data)) {
					wantN = int(int64(len(data)) - tc.off)
				}
				if n != wantN {
					t.Fatalf("ReadAt(%d,%d) n=%d err=%v want n=%d", tc.off, tc.size, n, err, wantN)
				}
				if !bytes.Equal(got[:n], data[tc.off:tc.off+int64(n)]) {
					t.Fatalf("ReadAt(%d,%d)=%q want %q", tc.off, tc.size, got[:n], data[tc.off:tc.off+int64(n)])
				}
				if tc.off+int64(tc.size) > int64(len(data)) && !errors.Is(err, io.EOF) {
					t.Fatalf("expected EOF for short ReadAt, got %v", err)
				}
			}
			// Sequential Read and Seek must agree.
			if _, err := f.Seek(5, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 9)
			if _, err := io.ReadFull(f, buf); err != nil {
				t.Fatal(err)
			}
			if string(buf) != "56789abcd" {
				t.Fatalf("sequential read got %q", buf)
			}
			if _, err := f.Seek(-3, io.SeekEnd); err != nil {
				t.Fatal(err)
			}
			tail, err := io.ReadAll(f)
			if err != nil || string(tail) != "xyz" {
				t.Fatalf("tail=%q err=%v", tail, err)
			}
		})
	}
}

func TestVFSWriteUploadsOnCloseForEveryMode(t *testing.T) {
	for _, mode := range []CacheMode{CacheModeOff, CacheModeWrites, CacheModeMinimal, CacheModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			v, b := newTestVFS(t, mode, Capabilities{RangeReads: true, RandomWrites: true})
			f, err := v.OpenFile("/new.txt", os.O_CREATE|os.O_RDWR, 0666)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte("hello")); err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte(" world"), 5); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, 11)
			if n, err := f.ReadAt(got, 0); err != nil || n != len(got) || string(got) != "hello world" {
				t.Fatalf("read your writes: n=%d err=%v got=%q", n, err, got)
			}
			st, err := f.Stat()
			if err != nil || st.Size() != 11 {
				t.Fatalf("stat=%v err=%v", st, err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			b.mu.Lock()
			data := append([]byte(nil), b.files["new.txt"]...)
			b.mu.Unlock()
			if string(data) != "hello world" {
				t.Fatalf("uploaded=%q", data)
			}
			// A fresh read handle must see the uploaded bytes and size.
			f2, err := v.OpenFile("/new.txt", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f2.Close()
			got2, err := io.ReadAll(f2)
			if err != nil || string(got2) != "hello world" {
				t.Fatalf("fresh read=%q err=%v", got2, err)
			}
		})
	}
}

func TestVFSOpenExistingForOverwriteMaterializesAndTruncates(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["a.bin"] = []byte("abcdef")
	f, err := v.OpenFile("/a.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("ZZ"), 2); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if string(b.files["a.bin"]) != "abZZef" {
		t.Fatalf("after overwrite=%q", b.files["a.bin"])
	}
	f, err = v.OpenFile("/a.bin", os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if string(b.files["a.bin"]) != "new" {
		t.Fatalf("after truncate=%q", b.files["a.bin"])
	}
}

func TestVFSMetadataCasePreservationAndMutations(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.dirs["Docs"] = true
	b.files["Docs/ReadMe.txt"] = []byte("Hi")
	st, err := v.Stat(`\docs\readme.TXT`)
	if err != nil {
		t.Fatal(err)
	}
	if st.Name() != "ReadMe.txt" || st.Size() != 2 {
		t.Fatalf("stat=%v size=%d", st.Name(), st.Size())
	}
	f, err := v.OpenFile(`\DOCS\readme.txt`, os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil || string(data) != "Hi" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if err := v.Mkdir(`\Docs\Sub`, 0777); err != nil {
		t.Fatal(err)
	}
	if !b.dirs["Docs/Sub"] {
		t.Fatal("Mkdir did not create Docs/Sub")
	}
	if err := v.Rename(`\docs\readme.TXT`, `\Docs\Sub\Renamed.txt`); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.files["Docs/Sub/Renamed.txt"]; !ok {
		t.Fatalf("rename did not reach backend: %#v", b.files)
	}
	if err := v.Remove(`\docs\sub\renamed.TXT`); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.files["Docs/Sub/Renamed.txt"]; ok {
		t.Fatal("Remove did not remove file")
	}
}

func TestVFSReadOnlyAndPermissions(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, ReadOnly: true})
	b.files["a"] = []byte("x")
	eff := v.opts
	eff.ReadOnly = true
	v.opts = eff
	if _, err := v.OpenFile("/a", os.O_RDWR, 0); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("write open on read-only: %v", err)
	}
	if _, err := v.OpenFile("/a", os.O_RDONLY|os.O_TRUNC, 0); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read-only truncate open on read-only mount: %v", err)
	}
	if err := v.Mkdir("/d", 0777); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("mkdir on read-only: %v", err)
	}
	if err := v.Remove("/a"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("remove on read-only: %v", err)
	}
	if err := v.Rename("/a", "/b"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("rename on read-only: %v", err)
	}
}

func TestVFSReadOnlyMkdirExistingReturnsExist(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, ReadOnly: true})
	b.dirs["d"] = true
	if err := v.Mkdir("/d", 0o777); !errors.Is(err, os.ErrExist) {
		t.Fatalf("mkdir existing dir on read-only = %v, want os.ErrExist", err)
	}
	if err := v.Mkdir("/", 0o777); !errors.Is(err, os.ErrExist) {
		t.Fatalf("mkdir root on read-only = %v, want os.ErrExist", err)
	}
	if err := v.Mkdir("/missing", 0o777); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("mkdir missing dir on read-only = %v, want os.ErrPermission", err)
	}
}

func TestVFSReadOnlyOptionBlocksMutationsWithWritableBackend(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("x")
	mb.dirs["d"] = true
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.ReadOnly = true
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Mkdir("/missing", 0o777); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Mkdir on read-only option = %v, want os.ErrPermission", err)
	}
	if err := v.Mkdir("/d", 0o777); !errors.Is(err, os.ErrExist) {
		t.Fatalf("Mkdir existing on read-only option = %v, want os.ErrExist", err)
	}
	if err := v.Remove("/a"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Remove on read-only option = %v, want os.ErrPermission", err)
	}
	if err := v.Rename("/a", "/b"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Rename on read-only option = %v, want os.ErrPermission", err)
	}
	for _, flag := range []int{os.O_WRONLY, os.O_RDWR, os.O_RDONLY | os.O_TRUNC, os.O_WRONLY | os.O_APPEND} {
		if _, err := v.OpenFile("/a", flag, 0); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("write open %#x on read-only option = %v, want os.ErrPermission", flag, err)
		}
	}
	existing, err := v.OpenFile("/a", os.O_RDONLY|os.O_CREATE, 0)
	if err != nil {
		t.Fatalf("O_CREATE|O_RDONLY existing on read-only option: %v", err)
	}
	_ = existing.Close()
	appendRead, err := v.OpenFile("/a", os.O_APPEND, 0)
	if err != nil {
		t.Fatalf("O_RDONLY|O_APPEND existing on read-only option: %v", err)
	}
	buf := make([]byte, 1)
	if n, rerr := appendRead.Read(buf); n != 1 || rerr != nil || string(buf) != "x" {
		t.Fatalf("read through O_RDONLY|O_APPEND on read-only option = %q n=%d err=%v", buf[:n], n, rerr)
	}
	_ = appendRead.Close()
	if _, err := v.OpenFile("/new-readonly", os.O_CREATE|os.O_RDONLY, 0); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("creating file on read-only option = %v, want os.ErrPermission", err)
	}
	if err := v.Remove("../escape"); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid Remove path on read-only option = %v, want os.ErrInvalid", err)
	}
	if err := v.Rename("../escape", "/b"); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid Rename path on read-only option = %v, want os.ErrInvalid", err)
	}
	if err := v.Rename("/a", "../escape"); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid Rename target on read-only option = %v, want os.ErrInvalid", err)
	}
	mb.mu.Lock()
	content := string(mb.files["a"])
	_, bCreated := mb.files["b"]
	_, missingCreated := mb.files["missing"]
	_, newCreated := mb.files["new-readonly"]
	dirD := mb.dirs["d"]
	mb.mu.Unlock()
	if content != "x" || bCreated || missingCreated || newCreated || !dirD {
		t.Fatalf("denied mutations changed writable backend: a=%q b=%v missing=%v new=%v d=%v", content, bCreated, missingCreated, newCreated, dirD)
	}
}

func TestVFSDirectoryOpenFlags(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		caps := Capabilities{RangeReads: true, RandomWrites: !readOnly, ReadOnly: readOnly}
		v, b := newTestVFS(t, CacheModeOff, caps)
		b.files["d/a.txt"] = []byte("a")
		b.dirs["d"] = true
		for _, flag := range []int{
			os.O_WRONLY,
			os.O_RDWR,
			os.O_RDONLY | os.O_TRUNC,
			os.O_WRONLY | os.O_TRUNC,
			os.O_RDONLY | os.O_CREATE,
			os.O_WRONLY | os.O_APPEND,
			os.O_RDWR | os.O_CREATE,
		} {
			f, err := v.OpenFile("/d", flag, 0)
			if err != nil {
				t.Fatalf("readOnly=%v OpenFile(dir, %#x): %v", readOnly, flag, err)
			}
			infos, rerr := f.Readdir(-1)
			if rerr != nil || len(infos) != 1 || infos[0].Name() != "a.txt" {
				t.Fatalf("readOnly=%v OpenFile(dir, %#x) readdir = %v, %v", readOnly, flag, infos, rerr)
			}
			if cerr := f.Close(); cerr != nil {
				t.Fatalf("readOnly=%v OpenFile(dir, %#x) close: %v", readOnly, flag, cerr)
			}
		}
		_ = v.Close()
	}
}

func TestVFSInvalidOperationErrorsWrapErrInvalid(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.dirs["d"] = true
	dir, err := v.OpenFile("/d", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	checkInvalid := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, os.ErrInvalid) || !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("%s error = %v, want both os.ErrInvalid and syscall.EINVAL", name, err)
		}
	}
	_, rerr := dir.Read(buf)
	checkInvalid("Read on directory", rerr)
	_, rerr = dir.ReadAt(buf, 0)
	checkInvalid("ReadAt on directory", rerr)
	_, rerr = dir.Write(buf)
	checkInvalid("Write on directory", rerr)
	_, rerr = dir.WriteAt(buf, 0)
	checkInvalid("WriteAt on directory", rerr)
	if !strings.Contains(rerr.Error(), "write on directory") {
		t.Fatalf("WriteAt on directory message = %q, want write on directory", rerr)
	}
	_, rerr = dir.Append(buf)
	checkInvalid("Append on directory", rerr)
	if !strings.Contains(rerr.Error(), "append on directory") {
		t.Fatalf("Append on directory message = %q, want append on directory", rerr)
	}
	_, rerr = dir.ConstrainedWriteAt(buf, 0)
	checkInvalid("ConstrainedWriteAt on directory", rerr)
	if !strings.Contains(rerr.Error(), "write on directory") {
		t.Fatalf("ConstrainedWriteAt on directory message = %q, want write on directory", rerr)
	}
	checkInvalid("Truncate on directory", dir.Truncate(0))
	_ = dir.Close()
	b.files["file"] = []byte("x")
	file, err := v.OpenFile("/file", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, rerr = file.Readdir(-1)
	checkInvalid("Readdir on regular file", rerr)
	_, rerr = file.ReadAt(buf, -1)
	checkInvalid("negative ReadAt offset", rerr)
	_, rerr = file.Seek(-1, io.SeekStart)
	checkInvalid("negative Seek", rerr)
	_, rerr = file.Seek(0, 99)
	checkInvalid("invalid Seek whence", rerr)
	_ = file.Close()
	rw, err := v.OpenFile("/file", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkInvalid("negative Truncate", rw.Truncate(-1))
	_ = rw.Close()
}

func TestVFSReadAtNegativeOffsetInvalidWithSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["file"] = []byte("data")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	buf := make([]byte, 1)
	writer, err := v.OpenFile("/file", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := v.OpenFile("/file", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]File{"reader with session": reader, "writer": writer} {
		if _, err := f.ReadAt(buf, -1); !errors.Is(err, os.ErrInvalid) || !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("%s ReadAt(-1) = %v, want os.ErrInvalid and syscall.EINVAL", name, err)
		}
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVFSAppendAdvancesHandleOffset(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/append.log", os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Append([]byte("cd")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if n, err := f.Read(buf); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("Read after Append = %d, %q, %v; want 0, empty, io.EOF at advanced offset", n, buf[:n], err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	data := string(mb.files["append.log"])
	mb.mu.Unlock()
	if data != "abcd" {
		t.Fatalf("backend append data = %q, want abcd", data)
	}
}

func TestVFSMetadataCachesSweepExpiredEntries(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	v.metaMu.Lock()
	past := time.Now().Add(-time.Minute)
	for i := 0; i < 1100; i++ {
		v.attrs[fmt.Sprintf("old-a-%d", i)] = attrCacheEntry{expires: past}
	}
	for i := 0; i < 300; i++ {
		v.dirs[fmt.Sprintf("old-d-%d", i)] = dirCacheEntry{expires: past}
	}
	v.metaMu.Unlock()
	v.rememberEntry("fresh", Entry{Name: "fresh"})
	v.metaMu.RLock()
	attrs, dirs := len(v.attrs), len(v.dirs)
	v.metaMu.RUnlock()
	if attrs != 1 || dirs != 0 {
		t.Fatalf("after sweep attrs=%d dirs=%d, want 1/0", attrs, dirs)
	}
}

func TestVFSMetadataCachesHardCap(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	v.metaMu.Lock()
	future := time.Now().Add(time.Hour)
	for i := 0; i < 5000; i++ {
		v.attrs[fmt.Sprintf("a-%d", i)] = attrCacheEntry{expires: future}
	}
	for i := 0; i < 1500; i++ {
		v.dirs[fmt.Sprintf("d-%d", i)] = dirCacheEntry{expires: future}
	}
	v.metaMu.Unlock()
	v.rememberEntry("fresh", Entry{Name: "fresh"})
	v.metaMu.RLock()
	attrs, dirs := len(v.attrs), len(v.dirs)
	v.metaMu.RUnlock()
	if attrs > 4096 || dirs > 1024 {
		t.Fatalf("metadata hard cap exceeded: attrs=%d dirs=%d", attrs, dirs)
	}
}

func TestVFSMetadataHardCapAllActiveEntries(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	v.metaMu.Lock()
	future := time.Now().Add(time.Hour)
	for i := 0; i < 4096; i++ {
		v.attrs[fmt.Sprintf("active-%d", i)] = attrCacheEntry{expires: future, activeRename: true}
	}
	for i := 0; i < 1024; i++ {
		v.dirs[fmt.Sprintf("active-d-%d", i)] = dirCacheEntry{expires: future, activeRename: true}
	}
	v.metaMu.Unlock()
	v.renameState.Store(&renameState{active: true, moving: true})
	for i := 0; i < 100; i++ {
		v.rememberEntry(fmt.Sprintf("new-%d", i), Entry{Name: fmt.Sprintf("new-%d", i)})
	}
	v.metaMu.RLock()
	attrs, dirs := len(v.attrs), len(v.dirs)
	v.metaMu.RUnlock()
	if attrs > 4096 || dirs > 1024 {
		t.Fatalf("all-active hard cap exceeded: attrs=%d dirs=%d", attrs, dirs)
	}
}

func TestVFSFileEpochMapIsBounded(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	v.metaMu.Lock()
	for i := 0; i < 5000; i++ {
		v.fileEpoch[fmt.Sprintf("old-%d", i)] = 1
	}
	v.fileEpoch["x"] = 7
	v.metaMu.Unlock()
	beforeNamespace := v.writeOpenNamespaceEpoch()
	token := v.writeOpenToken("x")
	v.afterMutationWrite("x", 10)
	if got := len(v.fileEpoch); got > 4096 {
		t.Fatalf("fileEpoch map after prune = %d entries, want bounded", got)
	}
	if v.writeOpenNamespaceEpoch() == beforeNamespace {
		t.Fatal("namespaceEpoch did not advance when pruning fileEpoch")
	}
	if v.writeOpenTokenCurrent("x", token) {
		t.Fatal("stale write-open token still current after fileEpoch prune")
	}
	v.metaMu.Lock()
	for i := 0; i < 5000; i++ {
		v.fileEpoch[fmt.Sprintf("burst-%d", i)] = 1
	}
	v.metaMu.Unlock()
	beforeBurst := v.writeOpenNamespaceEpoch()
	v.afterMutationWrite("y", 1)
	if got := len(v.fileEpoch); got > 4096 {
		t.Fatalf("fileEpoch burst map after prune = %d entries, want bounded", got)
	}
	if v.writeOpenNamespaceEpoch() == beforeBurst {
		t.Fatal("namespaceEpoch did not advance on burst prune")
	}
}

func TestVFSReadAtEOFWithNearMaxOffset(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["huge"] = []byte("x")
	hb := &hugeSparseBackend{memBackend: mb, huge: "huge"}
	v, err := NewVFS(hb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/huge", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	n, err := f.ReadAt(buf, math.MaxInt64-1)
	if n != 1 || buf[0] != 'Z' || !errors.Is(err, io.EOF) {
		t.Fatalf("ReadAt near MaxInt64 = n=%d data=%q err=%v; want 1, Z, io.EOF", n, buf[:n], err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEffectiveReadAheadClampedByWindowLimit(t *testing.T) {
	const (
		mi = int64(1 << 20)
	)
	cases := []struct {
		chunk, ahead, limit, want int64
	}{
		{4 * mi, 16 * mi, 0, 16 * mi},
		{4 * mi, 16 * mi, 64 * mi, 16 * mi},
		{4 * mi, 128 * mi, 64 * mi, 60 * mi},
		{16, 256, 16, 0},
		{4 * mi, 16 * mi, 4 * mi, 0},
		{4 * mi, -1, 0, 0},
	}
	for _, tc := range cases {
		if got := effectiveReadAhead(tc.chunk, tc.ahead, tc.limit); got != tc.want {
			t.Errorf("effectiveReadAhead(%d, %d, %d) = %d, want %d", tc.chunk, tc.ahead, tc.limit, got, tc.want)
		}
	}
}

func TestVFSReaddirAndStat(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["d/a.txt"] = []byte("a")
	b.files["d/b.txt"] = []byte("bb")
	b.dirs["d"] = true
	b.dirs["d/sub"] = true
	dir, err := v.OpenFile("/d", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := dir.Readdir(-1)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 {
		t.Fatalf("got %d children", len(infos))
	}
	if _, err := dir.Readdir(1); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after Readdir(-1), got %v", err)
	}
	_ = dir.Close()
	fi, err := v.Stat("/d")
	if err != nil || !fi.IsDir() || strings.Contains(fi.Name(), "/") {
		t.Fatalf("root stat: %+v %v", fi, err)
	}

	// Windows directory enumeration expects an empty directory to return an
	// empty batch with a nil error first, and io.EOF only on the next call.
	b.dirs["empty"] = true
	empty, err := v.OpenFile("/empty", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err = empty.Readdir(-1)
	if err != nil || len(infos) != 0 {
		t.Fatalf("empty Readdir = %v, %v; want empty, nil", infos, err)
	}
	if _, err := empty.Readdir(-1); !errors.Is(err, io.EOF) {
		t.Fatalf("second empty Readdir error = %v, want EOF", err)
	}
	_ = empty.Close()
}

func TestVFSActiveWriteVisibleBeforeClose(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	f, err := v.OpenFile("/pending.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("hello pending")); err != nil {
		t.Fatal(err)
	}
	dir, err := v.OpenFile("/", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := dir.Readdir(-1)
	_ = dir.Close()
	if err != nil {
		t.Fatal(err)
	}
	var pending os.FileInfo
	for _, fi := range infos {
		if fi.Name() == "pending.txt" {
			pending = fi
		}
	}
	if pending == nil || pending.Size() != int64(len("hello pending")) {
		t.Fatalf("pending file not visible with live size: %+v", infos)
	}
	reader, err := v.OpenFile("/pending.txt", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("open pending file before writer close: %v", err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "hello pending" {
		t.Fatalf("pending read = %q, %v", data, err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	committed := string(b.files["pending.txt"])
	b.mu.Unlock()
	if committed != "hello pending" {
		t.Fatalf("reader flush committed %q", committed)
	}
	if _, err := f.WriteAt([]byte("!"), 5); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	final := string(b.files["pending.txt"])
	b.mu.Unlock()
	if final != "hello!pending" {
		t.Fatalf("final committed %q", final)
	}
}

func TestVFSCloseFlushesDirtyWriteSession(t *testing.T) {
	b := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(b, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := v.OpenFile("/unmount-during-write.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("flushed during unmount")); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("VFS.Close: %v", err)
	}
	b.mu.Lock()
	got := string(b.files["unmount-during-write.txt"])
	b.mu.Unlock()
	if got != "flushed during unmount" {
		t.Fatalf("dirty session after VFS.Close = %q", got)
	}
}

func TestVFSRemoveInvalidatesParentListingAndCachedDescendants(t *testing.T) {
	v, b := newTestVFS(t, CacheModeFull, Capabilities{RangeReads: true, RandomWrites: true})
	b.dirs["dir"] = true
	b.files["dir/a.txt"] = []byte("AAAA")

	// Warm both the directory listing and the full-mode content cache.
	dir, err := v.OpenFile("/dir", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := dir.Readdir(-1)
	_ = dir.Close()
	if err != nil || len(infos) != 1 {
		t.Fatalf("warm listing: %v, %v", infos, err)
	}
	readAll := func(path string) string {
		t.Helper()
		f, err := v.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(data)
	}
	if got := readAll("/dir/a.txt"); got != "AAAA" {
		t.Fatalf("warm read = %q", got)
	}

	// Removing a child must evict the parent's cached listing immediately.
	if err := v.Remove("/dir/a.txt"); err != nil {
		t.Fatal(err)
	}
	dir, err = v.OpenFile("/dir", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err = dir.Readdir(-1)
	_ = dir.Close()
	if err != nil || len(infos) != 0 {
		t.Fatalf("listing after Remove = %v, %v; want empty", infos, err)
	}

	// The same path may be recreated externally with the same size and
	// different content. Removing the old name must also drop its disk cache.
	b.mu.Lock()
	b.files["dir/a.txt"] = []byte("BBBB")
	b.mu.Unlock()
	if got := readAll("/dir/a.txt"); got != "BBBB" {
		t.Fatalf("content after external replacement = %q, want BBBB (stale block cache?)", got)
	}

	// Recursively cached descendants must be dropped when their directory is
	// removed and later recreated at the same paths.
	if err := v.Remove("/dir"); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	delete(b.files, "dir/a.txt")
	delete(b.dirs, "dir")
	b.dirs["dir"] = true
	b.files["dir/a.txt"] = []byte("CCCC")
	b.mu.Unlock()
	if got := readAll("/dir/a.txt"); got != "CCCC" {
		t.Fatalf("descendant content after directory recreate = %q, want CCCC", got)
	}
}

func readVFSFile(t *testing.T, v *VFS, name string) string {
	t.Helper()
	f, err := v.OpenFile(name, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

type failCreateBackend struct {
	*memBackend
	mu   sync.Mutex
	fail bool
}

func (b *failCreateBackend) setFail(fail bool) {
	b.mu.Lock()
	b.fail = fail
	b.mu.Unlock()
}

func (b *failCreateBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	b.mu.Lock()
	fail := b.fail
	b.mu.Unlock()
	if fail {
		return errors.New("simulated upload failure")
	}
	return b.memBackend.Create(ctx, rel, r, size, modTime, overwrite)
}

func TestVFSFailedUploadKeepsStagingForRetry(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/lost.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("important data")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err == nil {
		t.Fatal("Close succeeded despite simulated upload failure")
	}
	mb.mu.Lock()
	_, uploaded := mb.files["lost.txt"]
	mb.mu.Unlock()
	if uploaded {
		t.Fatal("backend unexpectedly contains file after failed upload")
	}
	v.writeMu.Lock()
	s := v.writes["lost.txt"]
	v.writeMu.Unlock()
	if s == nil {
		t.Fatal("staging session was dropped after failed upload")
	}
	s.mu.Lock()
	tempPath := s.path
	s.mu.Unlock()
	if _, err := os.Stat(tempPath); err != nil {
		t.Fatalf("staging file missing after failed upload: %v", err)
	}
	if st, err := v.Stat("/lost.txt"); err != nil || st.Size() != int64(len("important data")) {
		t.Fatalf("retained staged file stat = %+v, %v", st, err)
	}

	// Reopening the file attaches to the retained session. Closing that
	// read-only handle retries the upload and commits the staged data.
	fb.setFail(false)
	if got := readVFSFile(t, v, "/lost.txt"); got != "important data" {
		t.Fatalf("read from retained staging = %q", got)
	}
	mb.mu.Lock()
	committed := string(mb.files["lost.txt"])
	mb.mu.Unlock()
	if committed != "important data" {
		t.Fatalf("backend after retry = %q", committed)
	}
}

func TestVFSClosePreservesStagingWhenUploadStillFails(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := v.OpenFile("/still-lost.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("preserve me")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err == nil {
		t.Fatal("Close succeeded despite failing backend")
	}
	v.writeMu.Lock()
	s := v.writes["still-lost.txt"]
	v.writeMu.Unlock()
	if s == nil {
		t.Fatal("staging session missing")
	}
	s.mu.Lock()
	tempPath := s.path
	s.mu.Unlock()
	if err := v.Close(); err == nil {
		t.Fatal("VFS.Close succeeded despite failing flush")
	}
	if err2 := v.Close(); err2 == nil {
		t.Fatal("second VFS.Close forgot the earlier flush error")
	}
	if data, err := os.ReadFile(tempPath); err != nil || string(data) != "preserve me" {
		t.Fatalf("staged copy after failed VFS.Close = %q, %v", data, err)
	}
	// A late non-uploading release (for example a reader detach after it saw
	// s.f == nil) must not delete the only copy of the dirty staging file.
	if err := v.releaseWrite(s, false); err != nil {
		t.Fatalf("late non-upload release: %v", err)
	}
	if data, err := os.ReadFile(tempPath); err != nil || string(data) != "preserve me" {
		t.Fatalf("staged copy after late non-upload release = %q, %v", data, err)
	}
	_ = os.Remove(tempPath)
}

func TestVFSCreateReadOnlyFlagCreatesEmptyFile(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	f, err := v.OpenFile("/lock", os.O_CREATE|os.O_RDONLY, 0o666)
	if err != nil {
		t.Fatalf("O_CREATE|O_RDONLY: %v", err)
	}
	if _, err := f.Write([]byte("x")); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("write through O_RDONLY create handle = %v, want permission", err)
	}
	if st, err := v.Stat("/lock"); err != nil || st.Size() != 0 {
		t.Fatalf("stat created lock file = %v, %v", st, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	_, exists := b.files["lock"]
	b.mu.Unlock()
	if !exists {
		t.Fatal("O_CREATE|O_RDONLY did not create an empty backend file")
	}

	// Existing-file open with O_CREATE|O_RDONLY remains allowed on a
	// read-only mount, while creating a missing file is not.
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["exists"] = []byte("ok")
	roEff := testEffective(CacheModeOff, t.TempDir())
	roEff.ReadOnly = true
	rov, err := NewVFS(mb, roEff)
	if err != nil {
		t.Fatal(err)
	}
	defer rov.Close()
	if got := readVFSFile(t, rov, "/exists"); got != "ok" {
		t.Fatalf("read existing on readonly = %q", got)
	}
	existing, err := rov.OpenFile("/exists", os.O_RDONLY|os.O_CREATE, 0)
	if err != nil {
		t.Fatalf("existing O_CREATE|O_RDONLY on read-only mount: %v", err)
	}
	_ = existing.Close()
	if _, err := rov.OpenFile("/new", os.O_CREATE|os.O_RDONLY, 0); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("creating file on read-only mount = %v, want permission", err)
	}
}

func TestVFSCaseInsensitiveBackendUsesCanonicalKeys(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["A.txt"] = []byte("OLD!")
	cb := &ciBackend{memBackend: mb}
	v, err := NewVFS(cb, testEffective(CacheModeFull, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if got := readVFSFile(t, v, "/A.txt"); got != "OLD!" {
		t.Fatalf("warm read = %q", got)
	}
	if st, err := v.Stat("/a.TXT"); err != nil || st.Name() != "A.txt" {
		t.Fatalf("alias stat name=%v err=%v; want A.txt", st, err)
	}
	w1, err := v.OpenFile("/a.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w1.WriteAt([]byte("NEW!"), 0); err != nil {
		t.Fatal(err)
	}
	if got := readVFSFile(t, v, "/A.txt"); got != "NEW!" {
		t.Fatalf("reader via canonical alias sees %q while writer is open, want NEW!", got)
	}
	// A second writer opened via another case spelling must share the same
	// staging session rather than creating an independent last-close-wins copy.
	w2, err := v.OpenFile("/A.TXT", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w2.WriteAt([]byte("?"), 0); err != nil {
		t.Fatal(err)
	}
	if err := w1.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readVFSFile(t, v, "/a.txt"); got != "?EW!" {
		t.Fatalf("read after first writer close = %q", got)
	}
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	final := string(mb.files["A.txt"])
	mb.mu.Unlock()
	if final != "?EW!" {
		t.Fatalf("backend after two alias writers = %q", final)
	}
	if len(mb.files) != 1 {
		t.Fatalf("case-insensitive aliases created extra backend files: %v", mb.files)
	}
	if got := readVFSFile(t, v, "/A.txt"); got != "?EW!" {
		t.Fatalf("cached read after close = %q, want ?EW!", got)
	}
}

type ciBackend struct{ *memBackend }

// ciCaseChangingBackend mimics NTFS/SMB rename behavior: a case-only rename
// of an existing object changes its stored casing instead of being a no-op.
type ciCaseChangingBackend struct{ *ciBackend }

type listFailingBackend struct {
	*ciCaseChangingBackend
	failList atomic.Bool
}

// ciEchoStatBackend resolves case-insensitively like ciBackend but echoes the
// requested basename from Stat, like several real backends do.
type ciEchoStatBackend struct{ *ciBackend }

func (b *ciEchoStatBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	e, err := b.ciBackend.Stat(ctx, rel)
	if err == nil && rel != "." && rel != "" {
		e.Name = stdpath.Base(rel)
	}
	return e, err
}

type staleFoldedListBackend struct {
	*ciCaseChangingBackend
	staleList  atomic.Bool
	failFolded atomic.Bool
}

type echoStatFailOnceBackend struct {
	*ciEchoStatBackend
	failOnce atomic.Bool
}

func (b *echoStatFailOnceBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if b.failOnce.Swap(false) && rel == "dir/foo" {
		return Entry{}, errors.New("injected transient folded Stat failure")
	}
	return b.ciEchoStatBackend.Stat(ctx, rel)
}

func (b *staleFoldedListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	if b.staleList.Load() && rel == "." {
		return []Entry{{Name: "foo.txt", Size: 5, ModTime: time.Unix(1700000000, 0)}}, nil
	}
	return b.ciCaseChangingBackend.List(ctx, rel)
}

func (b *staleFoldedListBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if b.failFolded.Swap(false) && rel == "foo.txt" {
		return Entry{}, errors.New("injected folded Stat failure")
	}
	return b.ciCaseChangingBackend.Stat(ctx, rel)
}

func (b *listFailingBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	if b.failList.Load() {
		return nil, errors.New("injected list failure")
	}
	return b.ciCaseChangingBackend.List(ctx, rel)
}

func (b *ciCaseChangingBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	oldActual := b.resolve(oldRel)
	parent := stdpath.Dir(newRel)
	parentActual := "."
	if parent != "." && parent != "/" {
		parentActual = b.resolve(parent)
	}
	newActual := relFromParts(parentActual, stdpath.Base(newRel))
	if oldActual != newActual && strings.EqualFold(oldActual, newActual) {
		b.mu.Lock()
		isDir := b.dirs[oldActual]
		data, isFile := b.files[oldActual]
		if isFile {
			delete(b.files, oldActual)
			b.files[newActual] = data
			b.mu.Unlock()
			return nil
		}
		b.mu.Unlock()
		if isDir {
			// Move the directory and all descendants to the new casing.
			return b.memBackend.Rename(ctx, oldActual, newActual)
		}
	}
	return b.ciBackend.Rename(ctx, oldRel, newRel)
}

func (b *ciBackend) resolveLocked(rel string) string {
	if rel == "." || rel == "" {
		return "."
	}
	if b.dirs[rel] || b.files[rel] != nil {
		return rel
	}
	parent := stdpath.Dir(rel)
	base := stdpath.Base(rel)
	parentActual := b.resolveLocked(parent)
	lookup := relFromParts(parentActual, base)
	for candidate := range b.dirs {
		if strings.EqualFold(candidate, lookup) {
			return candidate
		}
	}
	for candidate := range b.files {
		if strings.EqualFold(candidate, lookup) {
			return candidate
		}
	}
	return lookup
}

func (b *ciBackend) resolve(rel string) string {
	b.memBackend.mu.Lock()
	defer b.memBackend.mu.Unlock()
	return b.resolveLocked(rel)
}

func (b *ciBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	return b.memBackend.List(ctx, b.resolve(rel))
}

func (b *ciBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	resolved := b.resolve(rel)
	e, err := b.memBackend.Stat(ctx, resolved)
	if err == nil && resolved != "." {
		e.Name = stdpath.Base(resolved)
	}
	return e, err
}

func (b *ciBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	return b.memBackend.OpenRange(ctx, b.resolve(rel), offset, length)
}

func (b *ciBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	return b.memBackend.Create(ctx, b.resolve(rel), r, size, modTime, overwrite)
}

func (b *ciBackend) MakeDir(ctx context.Context, rel string) error {
	return b.memBackend.MakeDir(ctx, b.resolve(rel))
}

func (b *ciBackend) Remove(ctx context.Context, rel string) error {
	return b.memBackend.Remove(ctx, b.resolve(rel))
}

func (b *ciBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	return b.memBackend.Rename(ctx, b.resolve(oldRel), b.resolve(newRel))
}

func TestVFSRemoveAndRenameCoordinateWithActiveWrites(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	// Removing a file that exists only in the staging session must succeed
	// and must not be resurrected by Close.
	pending, err := v.OpenFile("/pending.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pending.Write([]byte("pending")); err != nil {
		t.Fatal(err)
	}
	if err := v.Remove("/pending.txt"); err != nil {
		t.Fatalf("remove pending staged file: %v", err)
	}
	if err := pending.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Fatalf("close deleted pending handle: %v", err)
	}
	b.mu.Lock()
	_, resurrected := b.files["pending.txt"]
	b.mu.Unlock()
	if resurrected {
		t.Fatal("deleted pending file was resurrected by writer Close")
	}
	if _, err := v.Stat("/pending.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat removed pending file = %v, want not exist", err)
	}

	// Removing a dirty existing file must also discard its pending edit.
	b.files["remove-me.txt"] = []byte("old")
	w, err := v.OpenFile("/remove-me.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("NEW"), 0); err != nil {
		t.Fatal(err)
	}
	if err := v.Remove("/remove-me.txt"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	b.mu.Lock()
	_, resurrected = b.files["remove-me.txt"]
	b.mu.Unlock()
	if resurrected {
		t.Fatal("removed file was resurrected by dirty writer Close")
	}

	// Renaming an open dirty file flushes it before the move, then rebinds the
	// session to the new path for later writes.
	b.files["move.txt"] = []byte("old")
	mv, err := v.OpenFile("/move.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mv.WriteAt([]byte("before"), 0); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/move.txt", "/moved.txt"); err != nil {
		t.Fatalf("rename with active writer: %v", err)
	}
	if st, err := mv.Stat(); err != nil || st.Name() != "moved.txt" {
		t.Fatalf("stat renamed writer = %v, %v; want name moved.txt", st, err)
	}
	if _, err := mv.WriteAt([]byte("FINAL!"), 0); err != nil {
		t.Fatalf("write after rename: %v", err)
	}
	if err := mv.Close(); err != nil {
		t.Fatalf("close renamed writer: %v", err)
	}
	b.mu.Lock()
	final := string(b.files["moved.txt"])
	_, oldStillThere := b.files["move.txt"]
	b.mu.Unlock()
	if final != "FINAL!" || oldStillThere {
		t.Fatalf("post-rename backend: moved.txt=%q oldExists=%v", final, oldStillThere)
	}

	// A session below a renamed directory must also be rebound.
	b.dirs["d"] = true
	b.files["d/f.txt"] = []byte("old")
	df, err := v.OpenFile("/d/f.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := df.WriteAt([]byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/d", "/e"); err != nil {
		t.Fatalf("rename directory with active session: %v", err)
	}
	if err := df.Close(); err != nil {
		t.Fatalf("close child after directory rename: %v", err)
	}
	b.mu.Lock()
	childFinal := string(b.files["e/f.txt"])
	_, oldChildExists := b.files["d/f.txt"]
	b.mu.Unlock()
	if childFinal != "new" || oldChildExists {
		t.Fatalf("rebound child: e/f.txt=%q oldExists=%v", childFinal, oldChildExists)
	}
}

func TestVFSReadHandleRefreshesAfterOtherWriter(t *testing.T) {
	for _, mode := range []CacheMode{CacheModeOff, CacheModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			v, b := newTestVFS(t, mode, Capabilities{RangeReads: true, RandomWrites: true})
			b.files["grow.bin"] = []byte("abcd")
			reader, err := v.OpenFile("/grow.bin", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			before := make([]byte, 4)
			if _, err := reader.ReadAt(before, 0); err != nil || string(before) != "abcd" {
				t.Fatalf("warm read = %q, %v", before, err)
			}
			writer, err := v.OpenFile("/grow.bin", os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.WriteAt([]byte("ABCD"), 0); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.WriteAt([]byte("efgh"), 4); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			head := make([]byte, 4)
			if n, err := reader.ReadAt(head, 0); err != nil || n != 4 || string(head) != "ABCD" {
				t.Fatalf("old reader head = %q n=%d err=%v", head, n, err)
			}
			tail := make([]byte, 4)
			if n, err := reader.ReadAt(tail, 4); err != nil || n != 4 || string(tail) != "efgh" {
				t.Fatalf("old reader tail = %q n=%d err=%v", tail, n, err)
			}
			if st, err := reader.Stat(); err != nil || st.Size() != 8 {
				t.Fatalf("old reader stat = %v, %v; want size 8", st, err)
			}
		})
	}
}

type blockingListBackend struct {
	*memBackend
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (b *blockingListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	entries, err := b.memBackend.List(ctx, rel)
	b.once.Do(func() {
		close(b.started)
		<-b.release
	})
	return entries, err
}

type blockingFirstListBackend struct {
	*memBackend
	mu      sync.Mutex
	blocked bool
	started chan struct{}
	release chan struct{}
}

type blockingFirstStatEmptyListBackend struct {
	*memBackend
	mu       sync.Mutex
	blocked  bool
	blockRel string
	started  chan struct{}
	release  chan struct{}
}

func (b *blockingFirstStatEmptyListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	return nil, nil
}

func (b *blockingFirstStatEmptyListBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	e, err := b.memBackend.Stat(ctx, rel)
	if rel == b.blockRel {
		b.mu.Lock()
		block := !b.blocked
		if block {
			b.blocked = true
		}
		b.mu.Unlock()
		if block {
			close(b.started)
			<-b.release
		}
	}
	return e, err
}

func (b *blockingFirstListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	entries, err := b.memBackend.List(ctx, rel)
	b.mu.Lock()
	block := !b.blocked
	if block {
		b.blocked = true
	}
	b.mu.Unlock()
	if block {
		close(b.started)
		<-b.release
	}
	return entries, err
}

type blockingListBeforeBackend struct {
	*memBackend
	once     sync.Once
	blockRel string
	started  chan struct{}
	release  chan struct{}
}

func (b *blockingListBeforeBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	if rel == b.blockRel {
		b.once.Do(func() {
			close(b.started)
			<-b.release
		})
	}
	return b.memBackend.List(ctx, rel)
}

func TestVFSInFlightListDoesNotRepopulateAfterInvalidation(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["gone.txt"] = []byte("soon gone")
	bb := &blockingListBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	result := make(chan error, 1)
	go func() {
		_, err := v.Stat("/gone.txt")
		result <- err
	}()
	<-bb.started
	mb.mu.Lock()
	delete(mb.files, "gone.txt")
	mb.mu.Unlock()
	v.invalidateSubtree("gone.txt")
	close(bb.release)
	select {
	case <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight Stat did not finish")
	}
	if _, err := v.Stat("/gone.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat after invalidation returned %v; stale in-flight listing was cached", err)
	}
}

func TestVFSLookupDoesNotJoinPreMutationSingleflight(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingFirstStatEmptyListBackend{memBackend: mb, blockRel: "a", started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	type lookupOutcome struct {
		actual string
		err    error
	}
	oldLookup := make(chan lookupOutcome, 1)
	go func() {
		actual, _, err := v.lookup(v.ctx, "a")
		oldLookup <- lookupOutcome{actual: actual, err: err}
	}()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("pre-mutation lookup did not reach backend listing")
	}
	// Mutate the namespace while the old lookup is blocked after taking its
	// backend listing snapshot.
	mb.mu.Lock()
	mb.files["b"] = mb.files["a"]
	delete(mb.files, "a")
	mb.mu.Unlock()
	v.clearMeta()
	newLookup := make(chan error, 1)
	go func() {
		_, _, err := v.lookup(v.ctx, "a")
		newLookup <- err
	}()
	joinedStale := false
	select {
	case err := <-newLookup:
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("post-mutation lookup returned %v, want ErrNotExist", err)
		}
	case <-time.After(2 * time.Second):
		joinedStale = true
	}
	close(bb.release)
	if joinedStale {
		t.Fatal("post-mutation lookup joined the pre-mutation singleflight")
	}
	old := <-oldLookup
	if old.err != nil || old.actual != "a" {
		t.Fatalf("pre-mutation lookup result = %q, %v; want stale a success", old.actual, old.err)
	}
}

func TestVFSConcurrentAppendsDoNotLoseData(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	f1, err := v.OpenFile("/append.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := v.OpenFile("/append.log", os.O_WRONLY|os.O_APPEND, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	const each = 100
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < each; i++ {
			if _, err := f1.Write([]byte("A")); err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < each; i++ {
			if _, err := f2.Append([]byte("B")); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := f1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f2.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	data := string(b.files["append.log"])
	b.mu.Unlock()
	if len(data) != 2*each {
		t.Fatalf("append lost data: len=%d want=%d content=%q", len(data), 2*each, data)
	}
	if strings.Count(data, "A") != each || strings.Count(data, "B") != each {
		t.Fatalf("append counts wrong: A=%d B=%d", strings.Count(data, "A"), strings.Count(data, "B"))
	}
}

func TestVFSStreamingBackendMinimalWritesUseReadCache(t *testing.T) {
	for _, mode := range []CacheMode{CacheModeMinimal, CacheModeWrites} {
		t.Run(string(mode), func(t *testing.T) {
			b := newMemBackend(Capabilities{StreamingOnly: true, RandomWrites: true})
			b.files["stream.bin"] = []byte("streaming-only backend")
			v, err := NewVFS(b, testEffective(mode, t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			defer v.Close()
			if v.rangeCache == nil {
				t.Fatalf("%s mode on streaming-only backend did not enable the read cache", mode)
			}
			if got := readVFSFile(t, v, "/stream.bin"); got != "streaming-only backend" {
				t.Fatalf("streaming read = %q", got)
			}
		})
	}
}

func TestVFSReadHandleSeesSameMetadataOverwriteAndRecreate(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["same.bin"] = []byte("abcd")
	eff := testEffective(CacheModeMinimal, t.TempDir())
	// Disable metadata caches so the test exercises the direct-read buffer,
	// not attribute TTL refresh.
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/same.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	buf := make([]byte, 4)
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "abcd" {
		t.Fatalf("warm direct read = %q, %v", buf, err)
	}
	// Same-size overwrite with identical metadata tuple.
	writer, err := v.OpenFile("/same.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteAt([]byte("ABCD"), 0); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "ABCD" {
		t.Fatalf("reader after same-size overwrite = %q, %v; stale direct buffer?", buf, err)
	}

	// Remove and recreate with the same size/metadata behind the VFS.
	mb.mu.Lock()
	mb.files["recreate.bin"] = []byte("AAAA")
	mb.mu.Unlock()
	reader2, err := v.OpenFile("/recreate.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader2.Close()
	if _, err := reader2.ReadAt(buf, 0); err != nil || string(buf) != "AAAA" {
		t.Fatalf("warm recreate read = %q, %v", buf, err)
	}
	if err := v.Remove("/recreate.bin"); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	mb.files["recreate.bin"] = []byte("BBBB")
	mb.mu.Unlock()
	if _, err := reader2.ReadAt(buf, 0); err != nil || string(buf) != "BBBB" {
		t.Fatalf("reader after remove+recreate = %q, %v; stale direct buffer?", buf, err)
	}
}

func TestVFSExistingReaderAttachesToActiveWriter(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["live.bin"] = []byte("abcd")
	reader, err := v.OpenFile("/live.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "abcd" {
		t.Fatalf("warm read = %q, %v", buf, err)
	}
	writer, err := v.OpenFile("/live.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteAt([]byte("WXYZ"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "WXYZ" {
		t.Fatalf("reader during active write = %q, %v; want WXYZ", buf, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "WXYZ" {
		t.Fatalf("reader after writer close = %q, %v", buf, err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	final := string(b.files["live.bin"])
	b.mu.Unlock()
	if final != "WXYZ" {
		t.Fatalf("backend final = %q", final)
	}
}

type blockingRenameBackend struct {
	*memBackend
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (b *blockingRenameBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	if err := b.memBackend.Rename(ctx, oldRel, newRel); err != nil {
		return err
	}
	b.once.Do(func() {
		close(b.started)
		<-b.release
	})
	return nil
}

func TestVFSSyncDuringRenameUploadsToNewPath(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["old.txt"] = []byte("stale")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	w, err := v.OpenFile("/old.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("NEW1"), 0); err != nil {
		t.Fatal(err)
	}
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/old.txt", "/new.txt") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	// The backend has moved old.txt -> new.txt, but Rename is still holding
	// writeMu before it rebinds the staging session.
	if _, err := w.WriteAt([]byte("NEW2"), 0); err != nil {
		t.Fatal(err)
	}
	syncDone := make(chan error, 1)
	go func() { syncDone <- w.Sync() }()
	time.Sleep(20 * time.Millisecond)
	close(bb.release)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := <-syncDone; err != nil {
		t.Fatalf("sync during rename: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	newContent := string(mb.files["new.txt"])
	_, oldExists := mb.files["old.txt"]
	mb.mu.Unlock()
	if newContent != "NEW2e" || oldExists {
		t.Fatalf("post-rename backend: new.txt=%q oldExists=%v", newContent, oldExists)
	}
}

func TestVFSMkdirDuringBlockedRenameWaitsForInvalidation(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["a"] = true
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer v.Close()
	defer release()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mkdirDone := make(chan error, 1)
	mkdirStarted := make(chan struct{})
	go func() {
		close(mkdirStarted)
		mkdirDone <- v.Mkdir("/a/new", 0o777)
	}()
	<-mkdirStarted
	select {
	case err := <-mkdirDone:
		release()
		t.Fatalf("Mkdir completed while rename was blocked after backend move: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := <-mkdirDone; !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Mkdir old parent after rename = %v, want os.ErrNotExist", err)
	}
	mb.mu.Lock()
	oldParent := mb.dirs["a"]
	newParent := mb.dirs["b"]
	orphan := mb.dirs["a/new"]
	mb.mu.Unlock()
	if oldParent || !newParent || orphan {
		t.Fatalf("directory state after blocked rename + Mkdir: a=%v b=%v a/new=%v; want false/true/false", oldParent, newParent, orphan)
	}
}

func TestVFSWriteCreateWaitsForBlockedMkdir(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	bb := &blockingMakeDirBackend{memBackend: mb, blockRel: "x", started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer v.Close()
	defer release()
	mkdirDone := make(chan error, 1)
	go func() { mkdirDone <- v.Mkdir("/x", 0o777) }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Mkdir did not reach backend")
	}
	type openResult struct {
		f   File
		err error
	}
	openDone := make(chan openResult, 1)
	openStarted := make(chan struct{})
	go func() {
		close(openStarted)
		f, err := v.OpenFile("/x", os.O_CREATE|os.O_WRONLY, 0o666)
		openDone <- openResult{f: f, err: err}
	}()
	<-openStarted
	select {
	case res := <-openDone:
		release()
		if res.f != nil {
			_ = res.f.Close()
		}
		t.Fatalf("OpenFile(O_CREATE) completed while Mkdir was blocked: f=%v err=%v", res.f, res.err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if err := <-mkdirDone; err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	res := <-openDone
	if res.err != nil {
		t.Fatalf("OpenFile after Mkdir: %v", res.err)
	}
	vf, ok := res.f.(*vfsFile)
	if !ok || !vf.dir {
		_ = res.f.Close()
		t.Fatalf("OpenFile(O_CREATE) did not resolve to the created directory: %T", res.f)
	}
	if err := res.f.Close(); err != nil {
		t.Fatalf("close directory handle: %v", err)
	}
	v.writeMu.Lock()
	sessions := len(v.writes)
	v.writeMu.Unlock()
	mb.mu.Lock()
	dir := mb.dirs["x"]
	_, file := mb.files["x"]
	mb.mu.Unlock()
	if dir != true || file || sessions != 0 {
		t.Fatalf("after blocked Mkdir + O_CREATE: dir=%v file=%v sessions=%d; want true/false/0", dir, file, sessions)
	}
}

func TestVFSNamespaceOpsWaitForBlockedRemove(t *testing.T) {
	for _, kind := range []string{"mkdir", "rename"} {
		t.Run(kind, func(t *testing.T) {
			mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
			mb.dirs["a"] = true
			mb.files["x"] = []byte("payload")
			bb := &blockingRemoveBackend{memBackend: mb, blockRel: "a", started: make(chan struct{}), release: make(chan struct{})}
			eff := testEffective(CacheModeOff, t.TempDir())
			eff.AttrTimeout = time.Hour
			eff.DirCacheTime = time.Hour
			v, err := NewVFS(bb, eff)
			if err != nil {
				t.Fatal(err)
			}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(bb.release) }) }
			defer v.Close()
			defer release()
			if _, err := v.Stat("/a"); err != nil {
				t.Fatalf("warm Stat(/a): %v", err)
			}
			removeDone := make(chan error, 1)
			go func() { removeDone <- v.Remove("/a") }()
			select {
			case <-bb.started:
			case <-time.After(5 * time.Second):
				t.Fatal("Remove did not reach backend")
			}
			opDone := make(chan error, 1)
			opStarted := make(chan struct{})
			go func() {
				close(opStarted)
				if kind == "mkdir" {
					opDone <- v.Mkdir("/a/new", 0o777)
					return
				}
				opDone <- v.Rename("/x", "/a/y")
			}()
			<-opStarted
			select {
			case err := <-opDone:
				release()
				t.Fatalf("%s completed while Remove was blocked: %v", kind, err)
			case <-time.After(100 * time.Millisecond):
			}
			release()
			if err := <-removeDone; err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if err := <-opDone; !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s into removed parent = %v, want os.ErrNotExist", kind, err)
			}
			mb.mu.Lock()
			oldParent := mb.dirs["a"]
			orphanNew := mb.dirs["a/new"]
			orphanY := mb.dirs["a/y"]
			_, xStill := mb.files["x"]
			mb.mu.Unlock()
			if oldParent || orphanNew || orphanY || !xStill {
				t.Fatalf("after blocked Remove + %s: a=%v a/new=%v a/y=%v x=%v; want false/false/false/true", kind, oldParent, orphanNew, orphanY, xStill)
			}
		})
	}
}

func TestVFSNamespaceOpsAfterCloseDoNotMutate(t *testing.T) {
	for _, kind := range []string{"remove", "rename"} {
		t.Run(kind, func(t *testing.T) {
			mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
			mb.dirs["dir"] = true
			mb.files["dir/victim"] = []byte("data")
			mb.files["x"] = []byte("x")
			bb := &blockingListBeforeBackend{memBackend: mb, blockRel: "dir", started: make(chan struct{}), release: make(chan struct{})}
			eff := testEffective(CacheModeOff, t.TempDir())
			eff.AttrTimeout = 0
			eff.DirCacheTime = 0
			v, err := NewVFS(bb, eff)
			if err != nil {
				t.Fatal(err)
			}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(bb.release) }) }
			defer release()
			opDone := make(chan error, 1)
			if kind == "remove" {
				go func() { opDone <- v.Remove("/dir/victim") }()
			} else {
				go func() { opDone <- v.Rename("/x", "/dir/y") }()
			}
			select {
			case <-bb.started:
			case <-time.After(5 * time.Second):
				t.Fatal("operation did not reach blocked lookup")
			}
			closeDone := make(chan error, 1)
			go func() { closeDone <- v.Close() }()
			select {
			case err := <-closeDone:
				if err != nil {
					t.Fatalf("Close: %v", err)
				}
			case <-time.After(5 * time.Second):
				release()
				t.Fatal("Close blocked behind a namespace operation still in lookup")
			}
			release()
			if err := <-opDone; !errors.Is(err, os.ErrClosed) {
				t.Fatalf("%s after Close = %v, want os.ErrClosed", kind, err)
			}
			mb.mu.Lock()
			_, victim := mb.files["dir/victim"]
			_, x := mb.files["x"]
			_, y := mb.files["dir/y"]
			mb.mu.Unlock()
			if !victim || !x || y {
				t.Fatalf("post-Close namespace mutated: victim=%v x=%v dir/y=%v", victim, x, y)
			}
		})
	}
	t.Run("mkdir", func(t *testing.T) {
		mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
		v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		// Hold renameMu so Mkdir pauses before its writeMu acquisition; Close
		// can finish while the operation is pending, then the closed recheck
		// must abort it.
		v.renameMu.Lock()
		started := make(chan struct{})
		mkdirDone := make(chan error, 1)
		v.testHookBeforeRenameLock = func() { close(started) }
		go func() {
			mkdirDone <- v.Mkdir("/new", 0o777)
		}()
		<-started
		if err := v.Close(); err != nil {
			v.renameMu.Unlock()
			t.Fatalf("Close: %v", err)
		}
		v.renameMu.Unlock()
		if err := <-mkdirDone; !errors.Is(err, os.ErrClosed) {
			t.Fatalf("Mkdir after Close = %v, want os.ErrClosed", err)
		}
		mb.mu.Lock()
		created := mb.dirs["new"]
		mb.mu.Unlock()
		if created {
			t.Fatal("Mkdir after Close created backend directory")
		}
	})
}

func TestVFSCloseCleanIdleWriterHandleCloseSucceeds(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["clean.txt"] = []byte("data")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	writer, err := v.OpenFile("/clean.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("VFS.Close: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("closing idle writer after VFS.Close = %v, want nil", err)
	}
}

func TestVFSCloseRetriesCacheAndStagingCleanup(t *testing.T) {
	t.Run("cache", func(t *testing.T) {
		mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
		mb.files["cached"] = []byte("data")
		v, err := NewVFS(mb, testEffective(CacheModeFull, t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		f, err := v.OpenFile("/cached", os.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		if _, err := f.ReadAt(buf, 0); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		realRemove := v.rangeCache.removeDir
		attempts := 0
		v.rangeCache.removeDir = func(path string) error {
			attempts++
			if attempts <= 3 {
				return errors.New("injected transient cache cleanup failure")
			}
			return realRemove(path)
		}
		if err := v.Close(); err == nil {
			t.Fatal("first VFS.Close unexpectedly succeeded")
		}
		if err := v.Close(); err != nil {
			t.Fatalf("second VFS.Close retry: %v", err)
		}
		if _, err := os.Stat(v.rangeCache.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cache session dir after retry: %v; want not exist", err)
		}
	})
	t.Run("staging", func(t *testing.T) {
		mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
		fb := &failCreateBackend{memBackend: mb, fail: true}
		eff := testEffective(CacheModeOff, t.TempDir())
		v, err := NewVFS(fb, eff)
		if err != nil {
			t.Fatal(err)
		}
		w, err := v.OpenFile("/lost.txt", os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("payload")); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err == nil {
			t.Fatal("upload Close should fail")
		}
		v.writeMu.Lock()
		session := v.writes["lost.txt"]
		v.writeMu.Unlock()
		if session == nil {
			t.Fatal("failed upload did not retain session")
		}
		session.mu.Lock()
		stagingPath := session.path
		session.mu.Unlock()
		fb.setFail(false)
		attempts := 0
		v.testRemoveStagingFile = func(path string) error {
			attempts++
			if attempts <= 2 {
				return errors.New("injected transient staging cleanup failure")
			}
			return os.Remove(path)
		}
		if err := v.Close(); err == nil {
			t.Fatal("first VFS.Close unexpectedly succeeded")
		}
		if err := v.Close(); err != nil {
			t.Fatalf("second VFS.Close retry: %v", err)
		}
		if _, err := os.Stat(stagingPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("staging file after retry: %v; want not exist", err)
		}
	})
}

func TestVFSCloseAggregatesBaseErrors(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	b := &closeAndUploadFailBackend{memBackend: mb, failUpload: true, closeErr: errCloseBackend}
	v, err := NewVFS(b, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"/a", "/b"} {
		w, err := v.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
	}
	firstErr := v.Close()
	if firstErr == nil || !errors.Is(firstErr, errUploadBackend) {
		t.Fatalf("first Close error = %v; want upload errors", firstErr)
	}
	if errors.Is(firstErr, errCloseBackend) {
		t.Fatalf("backend Close ran while dirty flushes were pending: %v", firstErr)
	}
	msg := firstErr.Error()
	if strings.Count(msg, "upload failure") < 2 {
		t.Fatalf("first Close error did not retain both flush failures: %v", firstErr)
	}
	b.mu.Lock()
	firstUploads := b.uploads
	b.mu.Unlock()
	if firstUploads != 2 {
		t.Fatalf("first Close upload attempts = %d, want 2 (no immediate retry)", firstUploads)
	}
	b.setFailUpload(false)
	secondErr := v.Close()
	if !errors.Is(secondErr, errCloseBackend) {
		t.Fatalf("second Close after flush retry = %v, want backend close error", secondErr)
	}
	if errors.Is(secondErr, errUploadBackend) {
		t.Fatalf("resolved upload error retained after successful flush: %v", secondErr)
	}
	if err := v.Close(); !errors.Is(err, errCloseBackend) {
		t.Fatalf("third Close = %v, want cached backend close error", err)
	}
	b.mu.Lock()
	closeCalls := b.closeCalls
	b.mu.Unlock()
	if closeCalls != 1 {
		t.Fatalf("backend Close calls = %d, want once-only", closeCalls)
	}
	mb.mu.Lock()
	a, bData := string(mb.files["a"]), string(mb.files["b"])
	mb.mu.Unlock()
	if a != "data" || bData != "data" {
		t.Fatalf("backend files after flush retry = %q/%q, want data/data", a, bData)
	}
}

func TestVFSCloseRetriesFailedFlushAfterBackendRecovers(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	w, err := v.OpenFile("/recover.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("recover me")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("writer Close should fail initially")
	}
	if err := v.Close(); err == nil {
		t.Fatal("first VFS.Close should fail while backend rejects uploads")
	}
	fb.setFail(false)
	if err := v.Close(); err != nil {
		t.Fatalf("second VFS.Close after backend recovery: %v", err)
	}
	mb.mu.Lock()
	got := string(mb.files["recover.txt"])
	mb.mu.Unlock()
	if got != "recover me" {
		t.Fatalf("backend after Close retry = %q, want recover me", got)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("idempotent Close after successful retry: %v", err)
	}
}

func TestVFSCloseRetryReportsMissingStaging(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	w, err := v.OpenFile("/missing.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("payload")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("writer Close should fail initially")
	}
	if err := v.Close(); err == nil {
		t.Fatal("first VFS.Close should fail")
	}
	v.closeFlushMu.Lock()
	var stagingPath string
	for s := range v.closePendingFlush {
		stagingPath = s.path
	}
	v.closeFlushMu.Unlock()
	if stagingPath == "" {
		t.Fatal("no pending flush session")
	}
	if err := os.Remove(stagingPath); err != nil {
		t.Fatal(err)
	}
	fb.setFail(false)
	err = v.Close()
	if err == nil || !strings.Contains(err.Error(), "reopen staging") {
		t.Fatalf("Close retry with missing staging = %v; want reopen staging error", err)
	}
}

func TestVFSCloseFlushTimeoutSharedRetryBudget(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	bb := &ctxBlockingBackend{memBackend: mb}
	bb.block.Store(true)
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	v.testCloseFlushTimeout = 120 * time.Millisecond
	var handles []File
	for i := 0; i < 6; i++ {
		f, err := v.OpenFile(fmt.Sprintf("/slow-%d.txt", i), os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("payload")); err != nil {
			t.Fatal(err)
		}
		handles = append(handles, f)
	}
	start := time.Now()
	if err := v.Close(); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first Close = %v, want deadline error", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("first Close took %s, want one shared 120ms timeout budget", elapsed)
	}
	if got := bb.attempts.Load(); got != 6 {
		t.Fatalf("first Close backend attempts = %d, want 6", got)
	}
	start = time.Now()
	if err := v.Close(); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Close retry = %v, want deadline error", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("second Close retry took %s, want one shared 120ms retry budget", elapsed)
	}
	if got := bb.attempts.Load(); got != 12 {
		t.Fatalf("second Close retry backend attempts = %d, want 12", got)
	}
	bb.block.Store(false)
	if err := v.Close(); err != nil {
		t.Fatalf("Close after backend recovery: %v", err)
	}
	mb.mu.Lock()
	uploaded := len(mb.files)
	mb.mu.Unlock()
	if uploaded != 6 {
		t.Fatalf("uploaded %d/6 timed-out sessions after recovery", uploaded)
	}
	for _, f := range handles {
		_ = f.Close()
	}
}

func TestVFSRenameOverwriteKeepsOpenTargetHandlesUsable(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["src.txt"] = []byte("SOURCE")
	mb.files["dst.txt"] = []byte("TARGET")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	dst, err := v.OpenFile("/dst.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 6)
	if _, err := dst.ReadAt(buf, 0); err != nil || string(buf) != "TARGET" {
		t.Fatalf("pre-rename destination read = %q, %v", buf, err)
	}
	if err := v.Rename("/src.txt", "/dst.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.ReadAt(buf, 0); err != nil || string(buf) != "TARGET" {
		t.Fatalf("open destination handle after overwrite = %q, %v", buf, err)
	}
	if st, err := dst.Stat(); err != nil || st.Size() != int64(len("TARGET")) {
		t.Fatalf("open destination Stat after overwrite = %+v, %v", st, err)
	}
	if _, err := dst.WriteAt([]byte("OLD!"), 0); err != nil {
		t.Fatalf("open destination write after overwrite: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("close old destination handle: %v", err)
	}
	if got := readVFSFile(t, v, "/dst.txt"); got != "SOURCE" {
		t.Fatalf("fresh read after overwrite = %q, want SOURCE", got)
	}
}

func TestVFSCloseCleansRenameDiscardedHandleStaging(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["src.txt"] = []byte("SOURCE")
	mb.files["dst.txt"] = []byte("TARGET")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	dst, err := v.OpenFile("/dst.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	stagingPath := dst.(*vfsFile).session.path
	if err := v.Rename("/src.txt", "/dst.txt"); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("VFS.Close: %v", err)
	}
	if _, err := os.Stat(stagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rename-discarded staging path after VFS.Close: %v; want not exist", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("late handle Close after VFS.Close: %v", err)
	}
}

func TestVFSStagingCleanupFailureDeferredToClose(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	v.testRemoveStagingFile = func(path string) error {
		attempts++
		if attempts == 1 {
			return errors.New("injected busy staging file")
		}
		return os.Remove(path)
	}
	w, err := v.OpenFile("/f.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	wf := w.(*vfsFile)
	stagingPath := wf.session.path
	if _, err := w.Write([]byte("payload")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("writer Close: %v", err)
	}
	if _, err := os.Stat(stagingPath); err != nil {
		t.Fatalf("staging path after deferred cleanup failure: %v", err)
	}
	v.closeRetryMu.Lock()
	pending := len(v.closePendingStaging)
	v.closeRetryMu.Unlock()
	if pending != 1 {
		t.Fatalf("pending staging paths = %d, want 1", pending)
	}
	w2, err := v.OpenFile("/g.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w2.Write([]byte("second")); err != nil {
		t.Fatal(err)
	}
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending staging path after next successful cleanup: %v; want removed by drain", err)
	}
	v.closeRetryMu.Lock()
	pending = len(v.closePendingStaging)
	v.closeRetryMu.Unlock()
	if pending != 0 {
		t.Fatalf("pending staging paths after drain = %d, want 0", pending)
	}
	if err := v.Close(); err != nil {
		t.Fatalf("VFS.Close: %v", err)
	}
	if _, err := os.Stat(stagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging path after VFS.Close retry: %v; want not exist", err)
	}
}

func TestVFSReadOpenAfterCloseReturnsErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["dir"] = true
	mb.files["dir/victim"] = []byte("data")
	bb := &blockingListBeforeBackend{memBackend: mb, blockRel: "dir", started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer release()
	type openResult struct {
		f   File
		err error
	}
	openDone := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/dir/victim", os.O_RDONLY, 0)
		openDone <- openResult{f: f, err: err}
	}()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("read open did not reach blocked lookup")
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	release()
	res := <-openDone
	if res.err == nil || !errors.Is(res.err, os.ErrClosed) || res.f != nil {
		if res.f != nil {
			_ = res.f.Close()
		}
		t.Fatalf("read OpenFile after Close = (%v, %v), want (nil, os.ErrClosed)", res.f, res.err)
	}
	v.readMu.Lock()
	handles := len(v.readHandles)
	v.readMu.Unlock()
	if handles != 0 {
		t.Fatalf("read handle registered after Close: %d handles", handles)
	}
}

func TestVFSRegularReadAndWriteOpenAfterCloseReturnErrClosed(t *testing.T) {
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
			mb.files["victim"] = []byte("data")
			bb := &blockingListBeforeBackend{memBackend: mb, blockRel: ".", started: make(chan struct{}), release: make(chan struct{})}
			eff := testEffective(CacheModeOff, t.TempDir())
			eff.AttrTimeout = 0
			eff.DirCacheTime = 0
			v, err := NewVFS(bb, eff)
			if err != nil {
				t.Fatal(err)
			}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(bb.release) }) }
			defer release()
			type openResult struct {
				f   File
				err error
			}
			openDone := make(chan openResult, 1)
			var hookEntered, hookRelease chan struct{}
			if mode == "write" {
				hookEntered = make(chan struct{})
				hookRelease = make(chan struct{})
				v.testHookBeforeWriteSession = func() {
					close(hookEntered)
					<-hookRelease
				}
			}
			go func() {
				if mode == "read" {
					f, err := v.OpenFile("/victim", os.O_RDONLY, 0)
					openDone <- openResult{f: f, err: err}
					return
				}
				f, err := v.OpenFile("/victim", os.O_CREATE|os.O_RDWR, 0o666)
				openDone <- openResult{f: f, err: err}
			}()
			if mode == "write" {
				release()
				select {
				case <-hookEntered:
				case <-time.After(5 * time.Second):
					t.Fatal("write open did not reach session creation hook")
				}
				if err := v.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				close(hookRelease)
			} else {
				select {
				case <-bb.started:
				case <-time.After(5 * time.Second):
					t.Fatal("open did not reach blocked lookup")
				}
				if err := v.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				release()
			}
			res := <-openDone
			if res.err == nil || !errors.Is(res.err, os.ErrClosed) || res.f != nil {
				if res.f != nil {
					_ = res.f.Close()
				}
				t.Fatalf("OpenFile after Close = (%v, %v), want (nil, os.ErrClosed)", res.f, res.err)
			}
			v.readMu.Lock()
			readHandles := len(v.readHandles)
			v.readMu.Unlock()
			v.writeMu.Lock()
			writeSessions := len(v.writes)
			v.writeMu.Unlock()
			if readHandles != 0 || writeSessions != 0 {
				t.Fatalf("handles after Close: read=%d write=%d", readHandles, writeSessions)
			}
			entries, rerr := os.ReadDir(stdpath.Join(eff.CacheDir, "openlist-vfs-writes"))
			if mode == "write" {
				if rerr != nil {
					t.Fatalf("staging directory after post-Close write open: %v", rerr)
				}
				if len(entries) != 0 {
					t.Fatalf("staging leftovers after post-Close write open: %v", entries)
				}
			} else if rerr == nil && len(entries) != 0 {
				t.Fatalf("unexpected staging leftovers after read open: %v", entries)
			}
		})
	}
}

func TestVFSWriteOpenAfterCloseMapsContextCanceledToErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	cb := &contextAwareBackend{memBackend: mb}
	eff := testEffective(CacheModeOff, t.TempDir())
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	v.testHookBeforeWriteSession = func() {
		close(entered)
		<-release
	}
	type openResult struct {
		f   File
		err error
	}
	openDone := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/victim", os.O_RDWR, 0)
		openDone <- openResult{f: f, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("write open did not reach session creation hook")
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(release)
	res := <-openDone
	if res.err == nil || !errors.Is(res.err, os.ErrClosed) || res.f != nil {
		if res.f != nil {
			_ = res.f.Close()
		}
		t.Fatalf("OpenFile after Close with canceled backend = (%v, %v), want (nil, os.ErrClosed)", res.f, res.err)
	}
	v.writeMu.Lock()
	writeSessions := len(v.writes)
	v.writeMu.Unlock()
	if writeSessions != 0 {
		t.Fatalf("write sessions after post-Close open: %d", writeSessions)
	}
	entries, err := os.ReadDir(stdpath.Join(eff.CacheDir, "openlist-vfs-writes"))
	if err != nil {
		t.Fatalf("staging directory: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging leftovers after context-canceled open: %v", entries)
	}
}

func TestVFSWriteOpenWaiterAfterCloseReturnsErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	firstEntered := make(chan struct{})
	firstRelease := make(chan struct{})
	waiterEntered := make(chan struct{})
	v.testHookBeforeWriteSession = func() {
		close(firstEntered)
		<-firstRelease
	}
	v.testHookBeforeOpeningWait = func() { close(waiterEntered) }
	type openResult struct {
		f   File
		err error
	}
	firstDone := make(chan openResult, 1)
	waiterDone := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/victim", os.O_RDWR, 0)
		firstDone <- openResult{f: f, err: err}
	}()
	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first write open did not reach session hook")
	}
	go func() {
		f, err := v.OpenFile("/victim", os.O_RDWR, 0)
		waiterDone <- openResult{f: f, err: err}
	}()
	select {
	case <-waiterEntered:
	case <-time.After(5 * time.Second):
		close(firstRelease)
		t.Fatal("second write open did not wait on the per-path opener")
	}
	if err := v.Close(); err != nil {
		close(firstRelease)
		t.Fatalf("Close: %v", err)
	}
	wres := <-waiterDone
	if wres.err == nil || !errors.Is(wres.err, os.ErrClosed) || wres.f != nil {
		if wres.f != nil {
			_ = wres.f.Close()
		}
		close(firstRelease)
		t.Fatalf("waiting OpenFile after Close = (%v, %v), want (nil, os.ErrClosed)", wres.f, wres.err)
	}
	close(firstRelease)
	fres := <-firstDone
	if fres.err == nil || !errors.Is(fres.err, os.ErrClosed) || fres.f != nil {
		if fres.f != nil {
			_ = fres.f.Close()
		}
		t.Fatalf("first OpenFile after Close = (%v, %v), want (nil, os.ErrClosed)", fres.f, fres.err)
	}
}

func TestVFSWriteOpenLookupAfterCloseMapsContextCanceledToErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	cb := &contextCancelListBackend{memBackend: mb, started: make(chan struct{})}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	type openResult struct {
		f   File
		err error
	}
	openDone := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/victim", os.O_CREATE|os.O_RDWR, 0o666)
		openDone <- openResult{f: f, err: err}
	}()
	select {
	case <-cb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("write open did not reach blocked backend List")
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	res := <-openDone
	if res.err == nil || !errors.Is(res.err, os.ErrClosed) || res.f != nil {
		if res.f != nil {
			_ = res.f.Close()
		}
		t.Fatalf("OpenFile after Close lookup cancellation = (%v, %v), want (nil, os.ErrClosed)", res.f, res.err)
	}
	v.writeMu.Lock()
	writeSessions := len(v.writes)
	v.writeMu.Unlock()
	v.readMu.Lock()
	readHandles := len(v.readHandles)
	v.readMu.Unlock()
	if writeSessions != 0 || readHandles != 0 {
		t.Fatalf("post-Close lookup failure left handles: write=%d read=%d", writeSessions, readHandles)
	}
}

func TestVFSWriteRevalidateAfterCloseMapsContextCanceledToErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	v.testHookBeforeWriteRevalidate = func() {
		close(entered)
		<-release
	}
	type openResult struct {
		f   File
		err error
	}
	openDone := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/victim", os.O_RDWR, 0)
		openDone <- openResult{f: f, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("write open did not reach revalidation hook")
	}
	if err := v.Close(); err != nil {
		close(release)
		t.Fatalf("Close: %v", err)
	}
	close(release)
	res := <-openDone
	if res.err == nil || !errors.Is(res.err, os.ErrClosed) || res.f != nil {
		if res.f != nil {
			_ = res.f.Close()
		}
		t.Fatalf("OpenFile after revalidation Close = (%v, %v), want (nil, os.ErrClosed)", res.f, res.err)
	}
	v.writeMu.Lock()
	opening := len(v.opening)
	writes := len(v.writes)
	v.writeMu.Unlock()
	if opening != 0 || writes != 0 {
		t.Fatalf("post-Close revalidation leftovers: opening=%d writes=%d", opening, writes)
	}
}

func TestVFSMetadataLookupAfterCloseMapsContextCanceledToErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	cb := &contextCancelListBackend{memBackend: mb, started: make(chan struct{})}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := v.Stat("/victim")
		done <- err
	}()
	select {
	case <-cb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Stat did not reach blocked backend List")
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := <-done; !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Stat after Close lookup cancellation = %v, want os.ErrClosed", err)
	}
}

func TestVFSReadAfterCloseMapsContextCanceledToErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	cb := &contextCancelRangeBackend{memBackend: mb, started: make(chan struct{})}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := v.OpenFile("/victim", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	type readResult struct {
		n   int
		err error
	}
	done := make(chan readResult, 1)
	go func() {
		buf := make([]byte, 4)
		n, err := f.Read(buf)
		done <- readResult{n: n, err: err}
	}()
	select {
	case <-cb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Read did not reach blocked backend OpenRange")
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	res := <-done
	if !errors.Is(res.err, os.ErrClosed) {
		t.Fatalf("Read after Close cancellation = (%d, %v), want os.ErrClosed", res.n, res.err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("handle Close: %v", err)
	}
}

func TestVFSUnknownSizeStatAfterCloseMapsContextCanceledToErrClosed(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["victim"] = []byte("data")
	cb := &contextCancelUnknownSizeBackend{
		unknownSizeBackend: &unknownSizeBackend{memBackend: mb},
		started:            make(chan struct{}),
	}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := v.OpenFile("/victim", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.Stat()
		done <- err
	}()
	select {
	case <-cb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("unknown-size Stat did not reach blocked OpenRange")
	}
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := <-done; !errors.Is(err, os.ErrClosed) {
		t.Fatalf("unknown-size Stat after Close = %v, want os.ErrClosed", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("handle Close: %v", err)
	}
}

func TestVFSUnknownSizeCachedMetadataIdentityChangeInvalidatesBlocks(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["f"] = []byte("AAAA")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.AttrTimeout = 40 * time.Millisecond
	eff.DirCacheTime = 40 * time.Millisecond
	v, err := NewVFS(&unknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	first, err := v.OpenFile("/f", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(first); err != nil || string(got) != "AAAA" {
		t.Fatalf("initial unknown-size read = %q, %v", got, err)
	}
	time.Sleep(70 * time.Millisecond)
	mb.mu.Lock()
	mb.files["f"] = []byte("BBBBBB")
	mb.mu.Unlock()
	if _, err := v.Stat("/f"); err != nil {
		t.Fatalf("fresh Stat after replacement: %v", err)
	}
	second, err := v.OpenFile("/f", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(second); err != nil || string(got) != "BBBBBB" {
		t.Fatalf("unknown-size read after cached metadata identity change = %q, %v; want BBBBBB", got, err)
	}
	_ = first.Close()
	_ = second.Close()
}

func TestRangeCacheClosedErrorWrapsErrClosed(t *testing.T) {
	if !errors.Is(errRangeCacheClosed, os.ErrClosed) {
		t.Fatalf("errRangeCacheClosed = %v, want errors.Is(os.ErrClosed)", errRangeCacheClosed)
	}
}

func TestWriteSessionSyncCleanRetiredIsNoop(t *testing.T) {
	clean := &writeSession{}
	if err := clean.sync(); err != nil {
		t.Fatalf("sync on clean retired session = %v, want nil", err)
	}
	dirty := &writeSession{dirty: true}
	if err := dirty.sync(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("sync on dirty session without staging = %v, want os.ErrClosed", err)
	}
}

func TestVFSStagingPathsUniqueAcrossRenameReopen(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	for i := 0; i < 30; i++ {
		src := fmt.Sprintf("/a%d", i)
		dst := fmt.Sprintf("/b%d", i)
		w1, err := v.OpenFile(src, os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w1.Write([]byte("one")); err != nil {
			t.Fatal(err)
		}
		if err := v.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		w2, err := v.OpenFile(src, os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		p1 := w1.(*vfsFile).session.path
		p2 := w2.(*vfsFile).session.path
		if p1 == p2 {
			t.Fatalf("iteration %d: reopened src reused renamed session staging path %s", i, p1)
		}
		st1, err := os.Stat(p1)
		if err != nil {
			t.Fatalf("iteration %d: renamed session staging file missing: %v", i, err)
		}
		st2, err := os.Stat(p2)
		if err != nil {
			t.Fatalf("iteration %d: reopened session staging file missing: %v", i, err)
		}
		if os.SameFile(st1, st2) {
			t.Fatalf("iteration %d: distinct staging paths name the same file", i)
		}
		if st, err := w1.Stat(); err != nil || st.Size() != 3 {
			t.Fatalf("iteration %d: renamed session size after reopen = %v, %v; want 3", i, st, err)
		}
		if n, werr := w2.WriteAt([]byte("two!"), 0); n != 4 || werr != nil {
			t.Fatalf("iteration %d: w2.WriteAt = %d, %v", i, n, werr)
		}
		buf := make([]byte, 3)
		if n, rerr := w1.ReadAt(buf, 0); n != 3 || rerr != nil || string(buf) != "one" {
			t.Fatalf("iteration %d: renamed session data after new staging write = %q n=%d err=%v", i, buf[:n], n, rerr)
		}
		writeDir := filepath.Dir(p1)
		if err := w1.Close(); err != nil {
			t.Fatal(err)
		}
		if err := w2.Close(); err != nil {
			t.Fatal(err)
		}
		if got := readVFSFile(t, v, dst); got != "one" {
			t.Fatalf("iteration %d: backend renamed target after closes = %q, want one", i, got)
		}
		if got := readVFSFile(t, v, src); got != "two!" {
			t.Fatalf("iteration %d: backend replacement after closes = %q, want two!", i, got)
		}
		if entries, err := os.ReadDir(writeDir); err != nil || len(entries) != 0 {
			t.Fatalf("iteration %d: staging directory leftovers=%v err=%v", i, entries, err)
		}
	}
}

type blockingCreateBackend struct {
	*memBackend
	blockRel string
	once     sync.Once
	started  chan struct{}
	release  chan struct{}
}

type blockingRemoveBackend struct {
	*memBackend
	once     sync.Once
	blockRel string
	started  chan struct{}
	release  chan struct{}
}

type blockingMakeDirBackend struct {
	*memBackend
	once     sync.Once
	blockRel string
	started  chan struct{}
	release  chan struct{}
}

var (
	errRenameSource  = errors.New("injected source rename failure")
	errRenameRestore = errors.New("injected restore rename failure")
	errUploadBackend = errors.New("injected upload failure")
	errCloseBackend  = errors.New("injected backend close failure")
)

type closeAndUploadFailBackend struct {
	*memBackend
	mu         sync.Mutex
	uploads    int
	failUpload bool
	closeErr   error
	closeCalls int
}

func (b *closeAndUploadFailBackend) setFailUpload(fail bool) {
	b.mu.Lock()
	b.failUpload = fail
	b.mu.Unlock()
}

func (b *closeAndUploadFailBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	b.mu.Lock()
	fail := b.failUpload
	if fail {
		b.uploads++
	}
	n := b.uploads
	b.mu.Unlock()
	if fail {
		return fmt.Errorf("upload failure %d: %w", n, errUploadBackend)
	}
	return b.memBackend.Create(ctx, rel, r, size, modTime, overwrite)
}

func (b *closeAndUploadFailBackend) Close() error {
	b.mu.Lock()
	b.closeCalls++
	b.mu.Unlock()
	return b.closeErr
}

type ctxBlockingBackend struct {
	*memBackend
	block    atomic.Bool
	attempts atomic.Int64
}

func (b *ctxBlockingBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	b.attempts.Add(1)
	if b.block.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return b.memBackend.Create(ctx, rel, r, size, modTime, overwrite)
}

type renameFaultBackend struct {
	*memBackend
	failSource  bool
	failRestore bool
	sourceHook  func()
}

type failRenameBackend struct {
	*failCreateBackend
	fail bool
}

func (b *failRenameBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	if b.fail {
		return errRenameSource
	}
	return b.failCreateBackend.memBackend.Rename(ctx, oldRel, newRel)
}

func (b *renameFaultBackend) Rename(ctx context.Context, oldRel, newRel string) error {
	if b.failSource && oldRel == "bar" && newRel == "FOO" {
		if b.sourceHook != nil {
			b.sourceHook()
		}
		return errRenameSource
	}
	if b.failRestore && strings.HasPrefix(oldRel, ".openlist-rename-") && newRel == "foo" {
		return errRenameRestore
	}
	return b.memBackend.Rename(ctx, oldRel, newRel)
}

type blockingAliasCleanupBackend struct {
	*memBackend
	once    sync.Once
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	removed string
}

type contextAwareBackend struct {
	*memBackend
}

func (b *contextAwareBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.memBackend.OpenRange(ctx, rel, offset, length)
}

type contextCancelListBackend struct {
	*memBackend
	once    sync.Once
	started chan struct{}
}

func (b *contextCancelListBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	if rel == "." {
		b.once.Do(func() { close(b.started) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return b.memBackend.List(ctx, rel)
}

func (b *contextCancelListBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	return b.memBackend.Stat(ctx, rel)
}

type contextCancelRangeBackend struct {
	*memBackend
	once    sync.Once
	started chan struct{}
}

func (b *contextCancelRangeBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	if rel == "victim" {
		b.once.Do(func() { close(b.started) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return b.memBackend.OpenRange(ctx, rel, offset, length)
}

type contextCancelUnknownSizeBackend struct {
	*unknownSizeBackend
	once    sync.Once
	started chan struct{}
}

func (b *contextCancelUnknownSizeBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	if rel == "victim" {
		b.once.Do(func() { close(b.started) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return b.unknownSizeBackend.OpenRange(ctx, rel, offset, length)
}

type hugeSparseBackend struct {
	*memBackend
	huge string
}

func (b *hugeSparseBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	e, err := b.memBackend.Stat(ctx, rel)
	if err == nil && rel == b.huge {
		e.Size = math.MaxInt64
	}
	return e, err
}

func (b *hugeSparseBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	entries, err := b.memBackend.List(ctx, rel)
	if err == nil {
		for i := range entries {
			if entries[i].Name == stdpath.Base(b.huge) && rel == "." {
				entries[i].Size = math.MaxInt64
			}
		}
	}
	return entries, err
}

func (b *hugeSparseBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	if rel == b.huge {
		return io.NopCloser(bytes.NewReader([]byte("Z"))), nil
	}
	return b.memBackend.OpenRange(ctx, rel, offset, length)
}

func (b *blockingAliasCleanupBackend) Remove(ctx context.Context, rel string) error {
	if strings.HasPrefix(rel, ".openlist-rename-") {
		b.mu.Lock()
		b.removed = rel
		b.mu.Unlock()
		b.once.Do(func() {
			close(b.started)
			<-b.release
		})
	}
	return b.memBackend.Remove(ctx, rel)
}

func (b *blockingAliasCleanupBackend) blockedRel() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.removed
}

func (b *blockingMakeDirBackend) MakeDir(ctx context.Context, rel string) error {
	if rel == b.blockRel {
		b.once.Do(func() {
			close(b.started)
			<-b.release
		})
	}
	return b.memBackend.MakeDir(ctx, rel)
}

func (b *blockingRemoveBackend) Remove(ctx context.Context, rel string) error {
	err := b.memBackend.Remove(ctx, rel)
	if err == nil && rel == b.blockRel {
		b.once.Do(func() {
			close(b.started)
			<-b.release
		})
	}
	return err
}

func TestVFSMetadataOperationsProceedDuringBlockedMutations(t *testing.T) {
	checkUnrelated := func(t *testing.T, v *VFS, w File, started, release chan struct{}) {
		t.Helper()
		var held File
		done := make(chan error, 1)
		go func() {
			if _, err := v.Stat("/other.txt"); err != nil {
				done <- fmt.Errorf("Stat(other): %w", err)
				return
			}
			rf, err := v.OpenFile("/other.txt", os.O_RDONLY, 0)
			if err != nil {
				done <- fmt.Errorf("Open(other): %w", err)
				return
			}
			buf := make([]byte, 5)
			_, err = rf.ReadAt(buf, 0)
			_ = rf.Close()
			if err != nil || string(buf) != "hello" {
				done <- fmt.Errorf("Read(other)=%q,%v", buf, err)
				return
			}
			st, err := v.Stat("/live.txt")
			if err != nil || st.Size() != 4 {
				done <- fmt.Errorf("Stat(live)=%v,%v", st, err)
				return
			}
			lf, err := v.OpenFile("/live.txt", os.O_RDONLY, 0)
			if err != nil {
				done <- fmt.Errorf("Open(live): %w", err)
				return
			}
			lbuf := make([]byte, 4)
			_, err = lf.ReadAt(lbuf, 0)
			if err != nil || string(lbuf) != "LIVE" {
				done <- fmt.Errorf("Read(live)=%q,%v", lbuf, err)
				return
			}
			// Closing a handle attached to an active writer takes writeMu;
			// hold it until the mutation releases the lock.
			held = lf
			entries, err := v.listDir(v.ctx, ".")
			if err != nil {
				done <- fmt.Errorf("listDir(root): %w", err)
				return
			}
			foundLive := false
			for _, e := range entries {
				if e.Name == "live.txt" {
					foundLive = true
				}
			}
			if !foundLive {
				done <- errors.New("listDir(root) missing active staged live.txt")
				return
			}
			done <- nil
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("unrelated metadata/read operations blocked by in-flight mutation")
		}
		close(release)
		if held != nil {
			_ = held.Close()
		}
	}

	t.Run("remove", func(t *testing.T) {
		mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
		mb.files["victim.txt"] = []byte("gone")
		mb.files["other.txt"] = []byte("hello")
		bb := &blockingRemoveBackend{memBackend: mb, blockRel: "victim.txt", started: make(chan struct{}), release: make(chan struct{})}
		v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		w, err := v.OpenFile("/live.txt", os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("LIVE")); err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		removeDone := make(chan error, 1)
		go func() { removeDone <- v.Remove("/victim.txt") }()
		select {
		case <-bb.started:
		case <-time.After(5 * time.Second):
			t.Fatal("remove did not reach backend")
		}
		checkUnrelated(t, v, w, bb.started, bb.release)
		if err := <-removeDone; err != nil {
			t.Fatalf("remove: %v", err)
		}
	})

	t.Run("rename", func(t *testing.T) {
		mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
		mb.files["victim.txt"] = []byte("gone")
		mb.files["other.txt"] = []byte("hello")
		bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
		v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		defer v.Close()
		w, err := v.OpenFile("/live.txt", os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("LIVE")); err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		renameDone := make(chan error, 1)
		go func() { renameDone <- v.Rename("/victim.txt", "/renamed.txt") }()
		select {
		case <-bb.started:
		case <-time.After(5 * time.Second):
			t.Fatal("rename did not reach backend")
		}
		checkUnrelated(t, v, w, bb.started, bb.release)
		if err := <-renameDone; err != nil {
			t.Fatalf("rename: %v", err)
		}
	})
}

func TestVFSRenameDirectoryIntoItselfRejected(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["a"] = true
	mb.dirs["a/existing"] = true
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Rename("/a", "/a/new"); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("rename directory into itself error = %v, want os.ErrInvalid", err)
	}
	if err := v.Rename("/a", "/a/existing/new"); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("rename directory into nested child error = %v, want os.ErrInvalid", err)
	}
	mb.mu.Lock()
	aExists := mb.dirs["a"]
	nestedExists := mb.dirs["a/new"] || mb.dirs["a/existing/new"]
	mb.mu.Unlock()
	if !aExists || nestedExists {
		t.Fatalf("directory state after invalid self-rename: a=%v nested=%v", aExists, nestedExists)
	}
}

func TestVFSRenameReplacesCaseAliasTarget(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["foo"] = []byte("old-target")
	mb.files["bar"] = []byte("source")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	target, err := v.OpenFile("/foo", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, werr := target.WriteAt([]byte("NEWTARGET!"), 0); n != 10 || werr != nil {
		t.Fatalf("target write = %d, %v", n, werr)
	}
	if err := v.Rename("/bar", "/FOO"); err != nil {
		t.Fatalf("rename onto case alias target: %v", err)
	}
	mb.mu.Lock()
	foo, fooExists := mb.files["foo"]
	upper, upperExists := mb.files["FOO"]
	_, barExists := mb.files["bar"]
	mb.mu.Unlock()
	if fooExists || !upperExists || barExists || string(upper) != "source" {
		t.Fatalf("backend after case-alias replace: foo=%q(%v) FOO=%q(%v) bar=%v; want only FOO=source", foo, fooExists, upper, upperExists, barExists)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	foo, fooExists = mb.files["foo"]
	upper = append([]byte(nil), mb.files["FOO"]...)
	mb.mu.Unlock()
	if fooExists || string(upper) != "source" {
		t.Fatalf("after closing replaced target session: foo=%q(%v) FOO=%q; want only FOO=source", foo, fooExists, upper)
	}
	if got := readVFSFile(t, v, "/FOO"); got != "source" {
		t.Fatalf("read replacement FOO = %q, want source", got)
	}
}

func TestVFSRenameCaseAliasRollbackFailureInvalidatesCaches(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["foo"] = []byte("old-target")
	mb.files["bar"] = []byte("source")
	fb := &renameFaultBackend{memBackend: mb, failSource: true, failRestore: true}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(fb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err := v.Stat("/foo"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.listDir(v.ctx, "."); err != nil {
		t.Fatal(err)
	}
	target, err := v.OpenFile("/foo", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, werr := target.WriteAt([]byte("dirty-target"), 0); n != 12 || werr != nil {
		t.Fatalf("target write = %d, %v", n, werr)
	}
	err = v.Rename("/bar", "/FOO")
	if !errors.Is(err, errRenameSource) || !errors.Is(err, errRenameRestore) {
		t.Fatalf("rename rollback failure = %v; want both source and restore errors", err)
	}
	if _, err := v.Stat("/foo"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat(/foo) after failed restore = %v, want os.ErrNotExist from invalidated cache", err)
	}
	entries, err := v.listDir(v.ctx, ".")
	if err != nil {
		t.Fatal(err)
	}
	foundBar, foundBackup, foundFoo := false, false, false
	for _, entry := range entries {
		switch {
		case entry.Name == "bar":
			foundBar = true
		case strings.HasPrefix(entry.Name, ".openlist-rename-"):
			foundBackup = true
		case entry.Name == "foo" || entry.Name == "FOO":
			foundFoo = true
		}
	}
	if !foundBar || !foundBackup || foundFoo {
		t.Fatalf("listDir after failed restore = %+v; want bar and hidden backup, not foo/FOO", entries)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	_, fooRecreated := mb.files["foo"]
	_, backupStill := mb.files["bar"]
	backupCount := 0
	for key := range mb.files {
		if strings.HasPrefix(key, ".openlist-rename-") {
			backupCount++
		}
	}
	mb.mu.Unlock()
	if fooRecreated || !backupStill || backupCount != 1 {
		t.Fatalf("after closing rolled-back target session: foo=%v bar=%v backups=%d; want no foo, bar present, one backup", fooRecreated, backupStill, backupCount)
	}
}

func TestVFSRenameCaseAliasRollbackSuccessInvalidatesCaches(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["foo"] = []byte("old-target")
	mb.files["bar"] = []byte("source")
	fb := &renameFaultBackend{memBackend: mb, failSource: true}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(fb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	entered := make(chan struct{})
	release := make(chan struct{})
	fb.sourceHook = func() {
		close(entered)
		<-release
	}
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/bar", "/FOO") }()
	<-entered
	// Clear metadata caches while the alias target is parked under the hidden
	// backup name so a concurrent listing caches that transient state.
	v.clearMeta()
	transient, err := v.listDir(v.ctx, ".")
	if err != nil {
		t.Fatal(err)
	}
	foundTransientBackup := false
	for _, entry := range transient {
		if strings.HasPrefix(entry.Name, ".openlist-rename-") {
			foundTransientBackup = true
		}
	}
	if !foundTransientBackup {
		close(release)
		t.Fatalf("transient listing did not observe hidden backup: %+v", transient)
	}
	close(release)
	if err := <-renameDone; !errors.Is(err, errRenameSource) || errors.Is(err, errRenameRestore) {
		t.Fatalf("source rename failure with successful rollback = %v", err)
	}
	if _, err := v.Stat("/foo"); err != nil {
		t.Fatalf("Stat(/foo) after successful rollback = %v", err)
	}
	entries, err := v.listDir(v.ctx, ".")
	if err != nil {
		t.Fatal(err)
	}
	foundFoo, foundBar, foundBackup := false, false, false
	for _, entry := range entries {
		switch {
		case entry.Name == "foo":
			foundFoo = true
		case entry.Name == "bar":
			foundBar = true
		case strings.HasPrefix(entry.Name, ".openlist-rename-"):
			foundBackup = true
		}
	}
	if !foundFoo || !foundBar || foundBackup {
		t.Fatalf("listDir after successful rollback = %+v; want foo and bar without backup", entries)
	}
}

func TestVFSRenameReplacesCaseAliasDirectoryTarget(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["foo"] = true
	mb.files["foo/old.txt"] = []byte("old-target")
	mb.dirs["foo/sub"] = true
	mb.dirs["bar"] = true
	mb.files["bar/source.txt"] = []byte("source")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Rename("/bar", "/FOO"); err != nil {
		t.Fatalf("rename directory onto case alias target: %v", err)
	}
	mb.mu.Lock()
	_, oldFooDir := mb.dirs["foo"]
	_, oldFooChild := mb.files["foo/old.txt"]
	_, newFooDir := mb.dirs["FOO"]
	_, newFooChild := mb.files["FOO/source.txt"]
	_, barDir := mb.dirs["bar"]
	leftovers := 0
	for key := range mb.files {
		if strings.HasPrefix(key, ".openlist-rename-") {
			leftovers++
		}
	}
	for key := range mb.dirs {
		if strings.HasPrefix(key, ".openlist-rename-") {
			leftovers++
		}
	}
	mb.mu.Unlock()
	if oldFooDir || oldFooChild || !newFooDir || !newFooChild || barDir || leftovers != 0 {
		t.Fatalf("directory alias replacement: oldFoo=%v/%v newFoo=%v/%v bar=%v leftovers=%d", oldFooDir, oldFooChild, newFooDir, newFooChild, barDir, leftovers)
	}
}

func TestVFSCaseOnlyDirectoryRenameKeepsSessionOverlayCanonical(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["foo"] = true
	cb := &ciBackend{memBackend: mb}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/foo/new.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/foo", "/FOO"); err != nil {
		t.Fatalf("case-only directory rename: %v", err)
	}
	if _, err := writer.Write([]byte("_second")); err != nil {
		t.Fatal(err)
	}
	if got := readVFSFile(t, v, "/FOO/new.txt"); got != "first_second" {
		t.Fatalf("read via requested case after rename = %q; session overlay not canonical", got)
	}
	if st, err := v.Stat("/foo/new.txt"); err != nil || st.Size() != int64(len("first_second")) {
		t.Fatalf("Stat canonical spelling after rename = %+v, %v", st, err)
	}
	entries, err := v.listDir(v.ctx, "foo")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Name == "new.txt" {
			found = true
			if e.Size != int64(len("first_second")) {
				t.Fatalf("listing size after rename = %d, want %d", e.Size, len("first_second"))
			}
		}
	}
	if !found {
		t.Fatalf("listing after rename missing new.txt: %+v", entries)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVFSRenameOpenFileUsesBackendCanonicalCase(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/foo.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/foo.txt", "/FOO.txt"); err != nil {
		t.Fatalf("case-only file rename: %v", err)
	}
	if _, err := writer.Write([]byte("_second")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer Close after rename: %v", err)
	}
	mb.mu.Lock()
	_, oldExists := mb.files["foo.txt"]
	content := string(mb.files["FOO.txt"])
	mb.mu.Unlock()
	if oldExists {
		t.Fatalf("old lowercase path remained alongside renamed FOO.txt")
	}
	if content != "first_second" {
		t.Fatalf("FOO.txt after post-rename append = %q, want first_second", content)
	}
	if got := readVFSFile(t, v, "/FOO.txt"); got != "first_second" {
		t.Fatalf("read FOO.txt = %q", got)
	}
}

func TestVFSRenameOpenFileUpdatesCaseOnCaseInsensitiveBackend(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["dir"] = true
	mb.files["dir/foo"] = []byte("first")
	cb := &ciCaseChangingBackend{ciBackend: &ciBackend{memBackend: mb}}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/dir/foo", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/dir/foo", "/dir/FOO"); err != nil {
		t.Fatalf("case-changing rename: %v", err)
	}
	if _, err := writer.Write([]byte("_second")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer Close after case-changing rename: %v", err)
	}
	mb.mu.Lock()
	_, oldExists := mb.files["dir/foo"]
	content := string(mb.files["dir/FOO"])
	mb.mu.Unlock()
	if oldExists {
		t.Fatalf("old lowercase path recreated after case-changing rename")
	}
	if content != "first_second" {
		t.Fatalf("dir/FOO content = %q, want first_second", content)
	}
}

func TestVFSRenameCanonicalFallsBackToStatWhenListFails(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["dir"] = true
	mb.files["dir/foo"] = []byte("first")
	cb := &ciCaseChangingBackend{ciBackend: &ciBackend{memBackend: mb}}
	lb := &listFailingBackend{ciCaseChangingBackend: cb}
	v, err := NewVFS(lb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/dir/foo", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Stat("/dir"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Stat("/dir/foo"); err != nil {
		t.Fatal(err)
	}
	lb.failList.Store(true)
	if err := v.Rename("/dir/foo", "/dir/FOO"); err != nil {
		t.Fatalf("rename with list failure: %v", err)
	}
	if _, err := writer.Write([]byte("_second")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer Close: %v", err)
	}
	mb.mu.Lock()
	_, oldExists := mb.files["dir/foo"]
	content := string(mb.files["dir/FOO"])
	mb.mu.Unlock()
	if oldExists || content != "first_second" {
		t.Fatalf("after list-failure rename: oldExists=%v FOO=%q", oldExists, content)
	}
}

func TestVFSNestedCaseOnlyRenameKeepsRetainedCasingSessions(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["dir"] = true
	mb.dirs["dir/foo"] = true
	mb.files["dir/foo/child"] = []byte("base")
	cb := &ciEchoStatBackend{ciBackend: &ciBackend{memBackend: mb}}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/dir/foo/child", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteAt([]byte("PRE!"), 0); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/dir/foo", "/dir/FOO"); err != nil {
		t.Fatalf("nested case-only directory rename: %v", err)
	}
	if _, err := writer.WriteAt([]byte("POST"), 4); err != nil {
		t.Fatal(err)
	}
	if got := readVFSFile(t, v, "/dir/foo/child"); got != "PRE!POST" {
		t.Fatalf("read canonical child after nested case-only rename = %q, want PRE!POST", got)
	}
	writer2, err := v.OpenFile("/dir/foo/child", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer2.WriteAt([]byte("2"), 8); err != nil {
		t.Fatal(err)
	}
	if err := writer2.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	content := string(mb.files["dir/foo/child"])
	mb.mu.Unlock()
	if content != "PRE!POST2" {
		t.Fatalf("backend after two writers = %q, want PRE!POST2", content)
	}
}

func TestVFSRenameUsesNewStatWhenFoldedStatFails(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["foo.txt"] = []byte("first")
	cb := &ciCaseChangingBackend{ciBackend: &ciBackend{memBackend: mb}}
	sb := &staleFoldedListBackend{ciCaseChangingBackend: cb}
	v, err := NewVFS(sb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/foo.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	sb.staleList.Store(true)
	sb.failFolded.Store(true)
	if err := v.Rename("/foo.txt", "/FOO.txt"); err != nil {
		t.Fatalf("rename with stale folded listing: %v", err)
	}
	if _, err := writer.Write([]byte("_second")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer Close: %v", err)
	}
	mb.mu.Lock()
	_, oldExists := mb.files["foo.txt"]
	content := string(mb.files["FOO.txt"])
	mb.mu.Unlock()
	if oldExists || content != "first_second" {
		t.Fatalf("after stale folded Stat failure: oldExists=%v FOO=%q", oldExists, content)
	}
}

func TestVFSRenameRetriesTransientFoldedStatFailureOnEchoBackend(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["dir"] = true
	mb.dirs["dir/foo"] = true
	mb.files["dir/foo/child"] = []byte("base")
	cb := &ciEchoStatBackend{ciBackend: &ciBackend{memBackend: mb}}
	fb := &echoStatFailOnceBackend{ciEchoStatBackend: cb}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	writer, err := v.OpenFile("/dir/foo/child", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteAt([]byte("PRE!"), 0); err != nil {
		t.Fatal(err)
	}
	fb.failOnce.Store(true)
	if err := v.Rename("/dir/foo", "/dir/FOO"); err != nil {
		t.Fatalf("rename with transient folded Stat failure: %v", err)
	}
	if _, err := writer.WriteAt([]byte("POST"), 4); err != nil {
		t.Fatal(err)
	}
	if got := readVFSFile(t, v, "/dir/foo/child"); got != "PRE!POST" {
		t.Fatalf("canonical child after transient folded Stat failure = %q, want PRE!POST", got)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVFSRenameAliasCleanupBlocksBackupWrites(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["foo"] = []byte("old-target")
	mb.files["bar"] = []byte("source")
	bb := &blockingAliasCleanupBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer v.Close()
	defer release()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/bar", "/FOO") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("alias backup cleanup did not reach backend Remove")
	}
	backupRel := bb.blockedRel()
	if backupRel == "" {
		release()
		t.Fatal("blocked cleanup did not record backup path")
	}
	f, err := v.OpenFile("/"+backupRel, os.O_CREATE|os.O_RDWR, 0o666)
	if err == nil {
		_ = f.Close()
		release()
		t.Fatalf("write open on backup path %q succeeded during cleanup", backupRel)
	}
	if !errors.Is(err, os.ErrNotExist) {
		release()
		t.Fatalf("write open on backup path during cleanup = %v, want os.ErrNotExist", err)
	}
	release()
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	mb.mu.Lock()
	_, hidden := mb.files[backupRel]
	upper := append([]byte(nil), mb.files["FOO"]...)
	mb.mu.Unlock()
	if hidden || string(upper) != "source" {
		t.Fatalf("after cleanup: hidden=%v FOO=%q; want hidden=false FOO=source", hidden, upper)
	}
}

func TestVFSCloseWaitsForAliasBackupCleanup(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["foo"] = []byte("old-target")
	mb.files["bar"] = []byte("source")
	bb := &blockingAliasCleanupBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer release()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/bar", "/FOO") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("alias backup cleanup did not reach backend Remove")
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- v.Close() }()
	select {
	case err := <-closeDone:
		release()
		t.Fatalf("Close returned while alias backup cleanup was blocked: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	mb.mu.Lock()
	hidden := false
	for key := range mb.files {
		if strings.HasPrefix(key, ".openlist-rename-") {
			hidden = true
		}
	}
	upper := append([]byte(nil), mb.files["FOO"]...)
	mb.mu.Unlock()
	if hidden || string(upper) != "source" {
		t.Fatalf("after rename+Close: hidden=%v FOO=%q; want hidden=false FOO=source", hidden, upper)
	}
}

func TestVFSRenameReplacesStagedCaseAliasTarget(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["bar"] = []byte("source")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	target, err := v.OpenFile("/foo", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Write([]byte("staged-target")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/bar", "/FOO"); err != nil {
		t.Fatalf("rename over staged-only case alias target: %v", err)
	}
	mb.mu.Lock()
	upper, upperExists := mb.files["FOO"]
	_, fooExists := mb.files["foo"]
	_, barExists := mb.files["bar"]
	mb.mu.Unlock()
	if !upperExists || string(upper) != "source" || fooExists || barExists {
		t.Fatalf("backend after staged alias replace: FOO=%q(%v) foo=%v bar=%v; want only FOO=source", upper, upperExists, fooExists, barExists)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	_, fooExists = mb.files["foo"]
	upper = append([]byte(nil), mb.files["FOO"]...)
	mb.mu.Unlock()
	if fooExists || string(upper) != "source" {
		t.Fatalf("after closing replaced staged target: FOO=%q foo=%v; want FOO=source only", upper, fooExists)
	}
}

func TestVFSOverlayUsesPerDirectorySessionIndex(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["dirA"] = true
	mb.dirs["dirB"] = true
	mb.files["dirB/keep.txt"] = []byte("keep")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err := v.listDir(v.ctx, "dirB"); err != nil {
		t.Fatal(err)
	}
	warmB, err := v.listDir(v.ctx, "dirB")
	if err != nil || len(warmB) == 0 {
		t.Fatalf("warm dirB: %v, %v", warmB, err)
	}
	const sessions = 24
	var handles []File
	for i := 0; i < sessions; i++ {
		f, err := v.OpenFile(fmt.Sprintf("/dirA/staged-%02d.txt", i), os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			t.Fatalf("open staged %d: %v", i, err)
		}
		handles = append(handles, f)
	}
	defer func() {
		for _, f := range handles {
			_ = f.Close()
		}
	}()
	snap := v.writeSnapshot()
	if snap == nil || len(snap.byDir["dirA"]) != sessions || len(snap.byDir["dirB"]) != 0 {
		t.Fatalf("session index byDir: dirA=%d dirB=%d", len(snap.byDir["dirA"]), len(snap.byDir["dirB"]))
	}
	// Listing an unrelated directory with active sessions must not copy or
	// scan the cached entry slice.
	againB, err := v.listDir(v.ctx, "dirB")
	if err != nil {
		t.Fatal(err)
	}
	if len(againB) != len(warmB) || &againB[0] != &warmB[0] {
		t.Fatal("unrelated directory listing was copied/scanned despite no sessions in that directory")
	}
	entriesA, err := v.listDir(v.ctx, "dirA")
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesA) != sessions {
		t.Fatalf("overlay dirA entries = %d, want %d", len(entriesA), sessions)
	}
}

func TestVFSOverlayReplacesUnicodeEqualFoldEntry(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	writer, err := v.OpenFile("/s.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	entries := v.overlayActiveWrites(".", []Entry{{Name: "ſ.txt", Size: 1, ModTime: time.Unix(1700000000, 0)}})
	if len(entries) != 1 || entries[0].Name != "s.txt" || entries[0].Size != 3 {
		t.Fatalf("overlay Unicode EqualFold replacement = %+v; want single s.txt size 3", entries)
	}
}

func TestVFSOverlaySortsAfterCasefoldReplacement(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	writer, err := v.OpenFile("/B.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Write([]byte("bee")); err != nil {
		t.Fatal(err)
	}
	entries := v.overlayActiveWrites(".", []Entry{
		{Name: "b.txt", Size: 1, ModTime: time.Unix(1700000000, 0)},
		{Name: "A.txt", Size: 1, ModTime: time.Unix(1700000000, 0)},
	})
	if len(entries) != 2 || entries[0].Name != "A.txt" || entries[1].Name != "B.txt" {
		t.Fatalf("overlay after replacement = %+v; want sorted A.txt, B.txt", entries)
	}
}

func TestFoldNameKeyMatchesUnicodeEqualFold(t *testing.T) {
	for _, pair := range [][2]string{
		{"s.txt", "ſ.txt"},
		{"Σ.txt", "ς.txt"},
		{"Aſü", "ASÜ"},
		{"\xff.txt", "\xfe.txt"},
		{"\xff.txt", "\ufffd.txt"},
	} {
		if !strings.EqualFold(pair[0], pair[1]) {
			t.Fatalf("fixture incorrectly assumed EqualFold(%q, %q)", pair[0], pair[1])
		}
		if got, want := foldNameKey(pair[0]), foldNameKey(pair[1]); got != want {
			t.Fatalf("foldNameKey(%q)=%q != foldNameKey(%q)=%q", pair[0], got, pair[1], want)
		}
	}
	if foldNameKey("s.txt") == foldNameKey("t.txt") {
		t.Fatal("distinct names share a foldNameKey")
	}
}

func (b *blockingCreateBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	if rel == b.blockRel {
		b.once.Do(func() {
			close(b.started)
			<-b.release
		})
	}
	return b.memBackend.Create(ctx, rel, r, size, modTime, overwrite)
}

func TestVFSReadsProceedWhileAnotherUploadIsBlocked(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["other.txt"] = []byte("read me")
	bb := &blockingCreateBackend{memBackend: mb, blockRel: "upload.bin", started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	// Force cold metadata/listing lookups during the blocked upload. They must
	// not wait on the uploading session's mutex.
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// Warm metadata and make sure the upload is genuinely in progress.
	if _, err := v.Stat("/other.txt"); err != nil {
		t.Fatal(err)
	}
	upload, err := v.OpenFile("/upload.bin", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upload.Write([]byte("payload")); err != nil {
		t.Fatal(err)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- upload.Close() }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		close(bb.release)
		t.Fatal("upload did not reach backend")
	}
	opDone := make(chan error, 1)
	go func() {
		if st, err := v.Stat("/other.txt"); err != nil || st.Size() != int64(len("read me")) {
			opDone <- fmt.Errorf("stat: %v, %v", st, err)
			return
		}
		f, err := v.OpenFile("/other.txt", os.O_RDONLY, 0)
		if err != nil {
			opDone <- err
			return
		}
		data, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil || string(data) != "read me" {
			opDone <- fmt.Errorf("read = %q, %v", data, err)
			return
		}
		// Metadata of the uploading file itself stays visible; its session is
		// not locked for the whole network upload.
		if st, err := v.Stat("/upload.bin"); err != nil || st.Size() != int64(len("payload")) {
			opDone <- fmt.Errorf("stat uploading file: %v, %v", st, err)
			return
		}
		opDone <- nil
	}()
	blocked := false
	var opErr error
	select {
	case opErr = <-opDone:
	case <-time.After(500 * time.Millisecond):
		blocked = true
	}
	close(bb.release)
	if err := <-closeDone; err != nil {
		t.Fatalf("upload close: %v", err)
	}
	if blocked {
		t.Fatal("metadata/read operations on another file were blocked by an in-flight upload")
	}
	if opErr != nil {
		t.Fatal(opErr)
	}
	mb.mu.Lock()
	uploaded := string(mb.files["upload.bin"])
	mb.mu.Unlock()
	if uploaded != "payload" {
		t.Fatalf("uploaded data = %q", uploaded)
	}
}

func TestVFSWritesDuringBlockedUploadRemainDirtyForNextFlush(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["write-during-upload.txt"] = []byte("stale")
	bb := &blockingCreateBackend{memBackend: mb, blockRel: "write-during-upload.txt", started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	w1, err := v.OpenFile("/write-during-upload.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := v.OpenFile("/write-during-upload.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w1.WriteAt([]byte("first"), 0); err != nil {
		t.Fatal(err)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- w1.Close() }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		close(bb.release)
		t.Fatal("first upload did not reach backend")
	}
	// A second handle writes a newer version while the first snapshot is
	// still being uploaded. The session must remain dirty after the first
	// upload finishes so w2's Close persists the newer bytes.
	if _, err := w2.WriteAt([]byte("second"), 0); err != nil {
		t.Fatal(err)
	}
	close(bb.release)
	if err := <-closeDone; err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := w2.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	mb.mu.Lock()
	final := string(mb.files["write-during-upload.txt"])
	mb.mu.Unlock()
	if final != "second" {
		t.Fatalf("backend final after write-during-upload = %q, want second", final)
	}
}

type blockingRangeBackend struct {
	*memBackend
	blockRel string
	once     sync.Once
	started  chan struct{}
	release  chan struct{}
}

func (b *blockingRangeBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	if rel == b.blockRel {
		b.once.Do(func() {
			close(b.started)
			<-b.release
		})
	}
	return b.memBackend.OpenRange(ctx, rel, offset, length)
}

func TestVFSOpeningExistingWriterDoesNotBlockOtherPaths(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["edit-open.bin"] = []byte("hello")
	mb.files["other-open.txt"] = []byte("read me")
	bb := &blockingRangeBackend{memBackend: mb, blockRel: "edit-open.bin", started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	type openResult struct {
		f   File
		err error
	}
	openDone := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/edit-open.bin", os.O_RDWR, 0)
		openDone <- openResult{f: f, err: err}
	}()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		close(bb.release)
		t.Fatal("write materialization did not reach backend")
	}
	opDone := make(chan error, 1)
	go func() {
		if st, err := v.Stat("/other-open.txt"); err != nil || st.Size() != int64(len("read me")) {
			opDone <- fmt.Errorf("stat: %v, %v", st, err)
			return
		}
		f, err := v.OpenFile("/other-open.txt", os.O_RDONLY, 0)
		if err != nil {
			opDone <- err
			return
		}
		data, readErr := io.ReadAll(f)
		_ = f.Close()
		if readErr != nil || string(data) != "read me" {
			opDone <- fmt.Errorf("read = %q, %v", data, readErr)
			return
		}
		opDone <- nil
	}()
	blocked := false
	var opErr error
	select {
	case opErr = <-opDone:
	case <-time.After(500 * time.Millisecond):
		blocked = true
	}
	close(bb.release)
	res := <-openDone
	if res.err != nil {
		t.Fatalf("open writer: %v", res.err)
	}
	if blocked {
		t.Fatal("metadata/read of another path blocked while opening existing writer for materialization")
	}
	if opErr != nil {
		t.Fatal(opErr)
	}
	if _, err := res.f.WriteAt([]byte("HELLO"), 0); err != nil {
		t.Fatal(err)
	}
	if err := res.f.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	final := string(mb.files["edit-open.bin"])
	mb.mu.Unlock()
	if final != "HELLO" {
		t.Fatalf("edited content = %q, want HELLO", final)
	}
}

func TestVFSCloseWaitsForWriterAndRejectsLateWrite(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	bb := &blockingCreateBackend{memBackend: mb, blockRel: "closing.bin", started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	w, err := v.OpenFile("/closing.bin", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- v.Close() }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		close(bb.release)
		t.Fatal("close flush did not reach backend")
	}
	type writeResult struct {
		n   int
		err error
	}
	writeDone := make(chan writeResult, 1)
	go func() {
		n, err := w.Write([]byte("MORE"))
		writeDone <- writeResult{n: n, err: err}
	}()
	select {
	case res := <-writeDone:
		close(bb.release)
		t.Fatalf("write returned during VFS.Close before flush finished: n=%d err=%v", res.n, res.err)
	case <-time.After(50 * time.Millisecond):
	}
	close(bb.release)
	if err := <-closeDone; err != nil {
		t.Fatalf("VFS.Close: %v", err)
	}
	res := <-writeDone
	if res.n != 0 || !errors.Is(res.err, os.ErrClosed) {
		t.Fatalf("late write after VFS.Close = n=%d err=%v; want ErrClosed", res.n, res.err)
	}
	mb.mu.Lock()
	final := string(mb.files["closing.bin"])
	mb.mu.Unlock()
	if final != "first" {
		t.Fatalf("backend after close = %q, want first", final)
	}
}

func TestVFSOpenRemoveRaceDoesNotResurrectOldPath(t *testing.T) {
	for _, size := range []int{0, 5} {
		t.Run(fmt.Sprintf("size-%d", size), func(t *testing.T) {
			v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
			b.files["race-remove.txt"] = []byte("hello"[:size])
			openNamespace := v.writeOpenNamespaceEpoch()
			actual, e, err := v.lookup(v.ctx, "race-remove.txt")
			if err != nil {
				t.Fatal(err)
			}
			if err := v.Remove("/race-remove.txt"); err != nil {
				t.Fatal(err)
			}
			_, err = v.acquireWrite(writeOpenRequest{
				rel:         actual,
				entry:       e,
				materialize: size > 0,
				namespace:   openNamespace,
			})
			if !errors.Is(err, errWriteOpenStale) {
				t.Fatalf("acquireWrite after concurrent remove = %v, want errWriteOpenStale", err)
			}
			v.writeMu.RLock()
			_, published := v.writes[actual]
			v.writeMu.RUnlock()
			if published {
				t.Fatal("stale open published a session for the removed path")
			}
			b.mu.Lock()
			_, exists := b.files["race-remove.txt"]
			b.mu.Unlock()
			if exists {
				t.Fatal("removed file still exists in backend")
			}
			// The OpenFile retry path can recreate the removed path cleanly.
			f, err := v.OpenFile("/race-remove.txt", os.O_CREATE|os.O_RDWR, 0o666)
			if err != nil {
				t.Fatalf("reopen with O_CREATE: %v", err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			b.mu.Lock()
			_, recreated := b.files["race-remove.txt"]
			b.mu.Unlock()
			if !recreated {
				t.Fatal("O_CREATE retry did not recreate file")
			}
		})
	}
}

func TestVFSBufferSizeZeroUsesReadChunkSize(t *testing.T) {
	b := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	b.files["buffer.bin"] = bytes.Repeat([]byte("x"), 64<<10)
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.ReadChunkSize = 4 << 10
	eff.ReadAhead = 8 << 10
	eff.ReadChunkSizeLimit = 0
	eff.BufferSize = 0
	eff.AttrTimeout = 0
	v, err := NewVFS(b, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/buffer.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 100)
	if _, err := f.ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.reads) == 0 {
		t.Fatal("no backend range read recorded")
	}
	last := b.reads[len(b.reads)-1]
	if last.Length != 4<<10 {
		t.Fatalf("buffer-size=0 read window = %d, want ReadChunkSize %d (not chunk+read-ahead)", last.Length, 4<<10)
	}
}

func TestVFSCachePathBookkeepingPrunesEvictedKeys(t *testing.T) {
	b := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	for i := 0; i < 100; i++ {
		b.files[fmt.Sprintf("prune-%03d.bin", i)] = bytes.Repeat([]byte{byte(i)}, 16)
	}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 16
	eff.CacheMaxSize = 16
	eff.CacheMaxAge = 0
	eff.ReadAhead = 0
	eff.BufferSize = 0
	v, err := NewVFS(b, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("/prune-%03d.bin", i)
		if got := readVFSFile(t, v, name); len(got) != 16 {
			t.Fatalf("read %s length = %d", name, len(got))
		}
	}
	last := fmt.Sprintf("prune-%03d.bin", 99)
	if !v.rangeCache.HasKey(last) {
		v.rangeCache.mu.Lock()
		keyStateCount, entries, total := len(v.rangeCache.keys), 0, v.rangeCache.totalSize
		for _, ks := range v.rangeCache.keys {
			entries += len(ks.blocks)
		}
		v.rangeCache.mu.Unlock()
		v.cacheKeyMu.Lock()
		vfsKeys := len(v.cacheKeys)
		v.cacheKeyMu.Unlock()
		t.Fatalf("last read block is not cached under the tiny budget (cache keys=%d entries=%d total=%d vfsKeys=%d)", keyStateCount, entries, total, vfsKeys)
	}
	v.cacheKeyMu.Lock()
	keyCount := len(v.cacheKeys)
	v.cacheKeyMu.Unlock()
	if keyCount >= 64 {
		t.Fatalf("VFS.cacheKeys retained %d paths for %d one-block files; pruning did not run", keyCount, 100)
	}
}

func TestVFSActiveRangeReadIsNotPrunedFromCacheKeys(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeFull, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	if v.rangeCache == nil {
		t.Fatal("full cache mode did not create a range cache")
	}
	v.beginRangeCacheRead("active.bin")
	v.cacheKeyMu.Lock()
	_, tracked := v.cacheKeys["active.bin"]
	v.cacheKeyMu.Unlock()
	if !tracked {
		t.Fatal("active read was not tracked in cacheKeys")
	}
	// A concurrent upload updates metadata and invalidates the old range key;
	// the active path must remain tracked until its read ends.
	v.afterMutationWrite("active.bin", 5)
	v.cacheKeyMu.Lock()
	_, trackedAfterMutation := v.cacheKeys["active.bin"]
	v.cacheKeyMu.Unlock()
	if !trackedAfterMutation {
		t.Fatal("afterMutationWrite dropped active cache path tracking")
	}
	// Force a prune while active.bin has no range-cache key yet. Stale paths
	// with no cache key and no active read should be removed.
	v.cacheKeyMu.Lock()
	for i := 0; i < 70; i++ {
		v.cacheKeys[fmt.Sprintf("stale-%02d.bin", i)] = struct{}{}
	}
	v.cacheKeyMu.Unlock()
	v.beginRangeCacheRead("trigger.bin")
	v.endRangeCacheRead("trigger.bin")
	v.cacheKeyMu.Lock()
	_, stillTracked := v.cacheKeys["active.bin"]
	active := v.cacheKeyActive["active.bin"]
	v.cacheKeyMu.Unlock()
	if !stillTracked || active != 1 {
		t.Fatalf("active read path lost during prune: tracked=%v active=%d", stillTracked, active)
	}
	// Invalidation during the active read must still cover the path.
	v.invalidateSubtree("active.bin")
	v.cacheKeyMu.Lock()
	_, trackedAfterInvalidate := v.cacheKeys["active.bin"]
	v.cacheKeyMu.Unlock()
	if !trackedAfterInvalidate {
		t.Fatal("active read path was dropped from cacheKeys by invalidation")
	}
	v.endRangeCacheRead("active.bin")
	v.cacheKeyMu.Lock()
	_, trackedAfterEnd := v.cacheKeys["active.bin"]
	_, activeAfterEnd := v.cacheKeyActive["active.bin"]
	v.cacheKeyMu.Unlock()
	if trackedAfterEnd || activeAfterEnd {
		t.Fatalf("active read path not released after end: tracked=%v active=%v", trackedAfterEnd, activeAfterEnd)
	}
}

func TestVFSCaseCollidingNamesPreferExactSpelling(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["Report.txt"] = []byte("upper")
	b.files["report.txt"] = []byte("lower")
	if got := readVFSFile(t, v, "/Report.txt"); got != "upper" {
		t.Fatalf("exact uppercase read = %q, want upper", got)
	}
	if got := readVFSFile(t, v, "/report.txt"); got != "lower" {
		t.Fatalf("exact lowercase read = %q, want lower", got)
	}
	if st, err := v.Stat("/Report.txt"); err != nil || st.Name() != "Report.txt" || st.Size() != 5 {
		t.Fatalf("exact uppercase stat = %v, %v", st, err)
	}
	if st, err := v.Stat("/report.txt"); err != nil || st.Name() != "report.txt" || st.Size() != 5 {
		t.Fatalf("exact lowercase stat = %v, %v", st, err)
	}
}

func TestVFSCaseDistinctOverlayWritePreservesSibling(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["A"] = []byte("upper")
	b.files["a"] = []byte("lower")
	writer, err := v.OpenFile("/a", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.WriteAt([]byte("NEWLOWER"), 0); err != nil {
		t.Fatal(err)
	}
	dir, err := v.OpenFile("/", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	infos, err := dir.Readdir(-1)
	_ = dir.Close()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, info := range infos {
		if _, dup := got[info.Name()]; dup {
			t.Fatalf("duplicate directory entry %q after overlay: %v", info.Name(), infos)
		}
		got[info.Name()] = info.Size()
		if info.Name() == "A" && info.Size() != 5 {
			t.Fatalf("uppercase sibling size after overlay = %d, want 5", info.Size())
		}
	}
	if len(got) != 2 || got["A"] != 5 || got["a"] != 8 {
		t.Fatalf("overlaid directory entries = %v, want A:5 and a:8", got)
	}
	if st, err := v.Stat("/A"); err != nil || st.Name() != "A" || st.Size() != 5 {
		t.Fatalf("lookup uppercase sibling after overlay = %v, %v", st, err)
	}
}

func TestVFSReadAtRequiresReadPermission(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["write-only.bin"] = []byte("hello")
	f, err := v.OpenFile("/write-only.bin", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if n, err := f.ReadAt(buf, 0); n != 0 || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("ReadAt on write-only handle = %d, %v; want permission error", n, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVFSOpenReadOnlyTruncateRemainsReadable(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["truncate-read.bin"] = []byte("abcdef")
	f, err := v.OpenFile("/truncate-read.bin", os.O_RDONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	if n, rerr := f.Read(buf); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("read after O_RDONLY|O_TRUNC = n=%d err=%v; want 0/EOF", n, rerr)
	}
	if _, werr := f.Write([]byte("x")); !errors.Is(werr, os.ErrPermission) {
		t.Fatalf("write on O_RDONLY|O_TRUNC = %v; want os.ErrPermission", werr)
	}
	if terr := f.Truncate(1); !errors.Is(terr, os.ErrPermission) {
		t.Fatalf("truncate on O_RDONLY|O_TRUNC = %v; want os.ErrPermission", terr)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	data := append([]byte(nil), b.files["truncate-read.bin"]...)
	_, exists := b.files["truncate-read.bin"]
	b.mu.Unlock()
	if !exists || len(data) != 0 {
		t.Fatalf("backend after O_RDONLY|O_TRUNC close = %q exists=%v; want empty existing file", data, exists)
	}
}

func TestVFSOpenInvalidAccessModeBits(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["x"] = []byte("abc")
	if _, err := v.OpenFile("/x", os.O_WRONLY|os.O_RDWR, 0); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("OpenFile with WRONLY|RDWR = %v, want os.ErrInvalid", err)
	}
	if _, err := v.OpenFile("/missing-invalid", os.O_WRONLY|os.O_RDWR, 0); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("OpenFile missing with WRONLY|RDWR = %v, want os.ErrInvalid", err)
	}
}

func TestVFSAppendModifierWithoutWriteAccessIsReadOnly(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["append-read.txt"] = []byte("abc")
	f, err := v.OpenFile("/append-read.txt", os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 3)
	if n, rerr := f.Read(buf); n != 3 || rerr != nil || string(buf) != "abc" {
		t.Fatalf("read on O_RDONLY|O_APPEND = %q n=%d err=%v; want abc", buf[:n], n, rerr)
	}
	if _, werr := f.Write([]byte("z")); !errors.Is(werr, os.ErrPermission) {
		t.Fatalf("write on O_RDONLY|O_APPEND = %v; want os.ErrPermission", werr)
	}
	if terr := f.Truncate(2); !errors.Is(terr, os.ErrPermission) {
		t.Fatalf("truncate on O_RDONLY|O_APPEND = %v; want os.ErrPermission", terr)
	}
	_ = f.Close()
	ro, rob := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, ReadOnly: true})
	rob.files["ro.txt"] = []byte("abc")
	rof, err := ro.OpenFile("/ro.txt", os.O_APPEND, 0)
	if err != nil {
		t.Fatalf("read-only mount O_RDONLY|O_APPEND open: %v", err)
	}
	_ = rof.Close()
}

func TestVFSFileTruncateAndConstrainedWrite(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["trunc.bin"] = []byte("abcdefgh")
	f, err := v.OpenFile("/trunc.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(-1); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("Truncate(-1) = %v, want invalid", err)
	}
	if err := f.Truncate(4); err != nil {
		t.Fatal(err)
	}
	if n, err := f.ConstrainedWriteAt([]byte("XYZZ"), 3); err != nil || n != 1 {
		t.Fatalf("ConstrainedWriteAt within tail = %d, %v; want 1, nil", n, err)
	}
	if n, err := f.ConstrainedWriteAt([]byte("WXYZ"), 4); err != nil || n != 0 {
		t.Fatalf("ConstrainedWriteAt at EOF = %d, %v; want 0, nil", n, err)
	}
	if err := f.Truncate(8); err != nil {
		t.Fatal(err)
	}
	if n, err := f.ConstrainedWriteAt([]byte("123456"), 5); err != nil || n != 3 {
		t.Fatalf("ConstrainedWriteAt after grow = %d, %v; want 3, nil", n, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	got := string(b.files["trunc.bin"])
	b.mu.Unlock()
	want := "abcX\x00123"
	if got != want {
		t.Fatalf("truncated/constrained content = %q, want %q", got, want)
	}

	ro, err := v.OpenFile("/trunc.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.Truncate(2); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Truncate on read-only handle = %v, want permission", err)
	}
	_ = ro.Close()
}

type delayedStatBackend struct {
	*memBackend
	mu       sync.Mutex
	blockRel string
	blocked  bool
	started  chan struct{}
	release  chan struct{}
}

type countingStatBackend struct {
	*memBackend
	rootStats atomic.Int32
}

func (b *countingStatBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if rel == "." {
		b.rootStats.Add(1)
	}
	return b.memBackend.Stat(ctx, rel)
}

func TestVFSRootLookupCachesAndInvalidates(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	cb := &countingStatBackend{memBackend: mb}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if st, err := v.Stat("/"); err != nil || !st.IsDir() {
		t.Fatalf("root stat = %v, %v", st, err)
	}
	if st, err := v.Stat("/"); err != nil || !st.IsDir() {
		t.Fatalf("second root stat = %v, %v", st, err)
	}
	if got := cb.rootStats.Load(); got != 1 {
		t.Fatalf("root Stat backend calls = %d, want 1 cached", got)
	}
	if err := v.Mkdir("/newdir", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Stat("/"); err != nil {
		t.Fatal(err)
	}
	if got := cb.rootStats.Load(); got != 2 {
		t.Fatalf("root Stat backend calls after Mkdir = %d, want 2 (cache invalidated)", got)
	}
}

func TestVFSMkdirKeepsUnrelatedMetadataCaches(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["other.txt"] = []byte("keep")
	b.dirs["docs"] = true
	b.dirs["docs/sub"] = true
	b.dirs["keepdir"] = true
	if _, err := v.Stat("/other.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.listDir(v.ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.listDir(v.ctx, "keepdir"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Stat("/docs"); err != nil {
		t.Fatal(err)
	}
	if err := v.Mkdir("/docs/newdir", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.cachedAttr("other.txt"); !ok {
		t.Fatal("Mkdir wiped unrelated attribute cache")
	}
	if _, ok := v.cachedDir("keepdir"); !ok {
		t.Fatal("Mkdir wiped unrelated directory cache")
	}
	if _, ok := v.cachedAttr("docs"); ok {
		t.Fatal("Mkdir left parent directory attribute cache stale")
	}
	if _, ok := v.cachedDir("docs"); ok {
		t.Fatal("Mkdir left parent directory listing cache stale")
	}
	if _, ok := v.cachedDir("."); !ok {
		t.Fatal("Mkdir wiped the unrelated root directory listing")
	}
	if _, err := v.Stat("/docs/newdir"); err != nil {
		t.Fatalf("new directory not visible: %v", err)
	}
}

func TestVFSReadHandleFollowsRename(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["old.txt"] = []byte("0123456789abcdef")
	mb.dirs["olddir"] = true
	mb.files["olddir/child.txt"] = []byte("ABCDEFGHIJKLMNOP")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	readTailAfterRename := func(reader File, oldPath, newPath, tailWant string) {
		t.Helper()
		first := make([]byte, 4)
		if _, err := reader.ReadAt(first, 0); err != nil {
			t.Fatalf("%s initial read: %v", oldPath, err)
		}
		if err := v.Rename(oldPath, newPath); err != nil {
			t.Fatalf("rename %s -> %s: %v", oldPath, newPath, err)
		}
		if _, err := v.Stat(newPath); err != nil {
			t.Fatalf("stat renamed %s: %v", newPath, err)
		}
		tail := make([]byte, 8)
		if n, err := reader.ReadAt(tail, 8); err != nil || n != 8 || string(tail) != tailWant {
			t.Fatalf("%s after rename read = %q n=%d err=%v; want %q", oldPath, tail, n, err, tailWant)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
	}
	fileReader, err := v.OpenFile("/old.txt", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	readTailAfterRename(fileReader, "/old.txt", "/new.txt", "89abcdef")
	dirReader, err := v.OpenFile("/olddir/child.txt", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	readTailAfterRename(dirReader, "/olddir", "/newdir", "IJKLMNOP")
}

func TestVFSLateReadHandleFollowsConsecutiveRenames(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["old.txt"] = []byte("rename-chain-data")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	lookupEpoch := v.metaEpochValue()
	lookupGen := v.renameSeq.Load()
	lookupActive := v.renameActive.Load()
	actual, e, err := v.lookup(v.ctx, "old.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an open whose lookup happened before two renames and whose
	// handle registration happens only after both renames completed.
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/old.txt", "/mid.txt"); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/mid.txt", "/new.txt"); err != nil {
		t.Fatal(err)
	}
	v.trackFileHandle(f, lookupEpoch, lookupGen, lookupGen, lookupGen, lookupActive, false, false)
	defer f.Close()
	if f.rel != "new.txt" {
		t.Fatalf("late handle rel = %q, want new.txt", f.rel)
	}
	buf := make([]byte, 4)
	if n, err := f.ReadAt(buf, 0); err != nil || n != 4 || string(buf) != "rena" {
		t.Fatalf("late handle read = %q, n=%d, err=%v", buf, n, err)
	}
}

func TestVFSDirectoryHandleFollowsRename(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["olddir"] = true
	mb.files["olddir/child.txt"] = []byte("child")
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	dir, err := v.OpenFile("/olddir", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := v.Rename("/olddir", "/newdir"); err != nil {
		t.Fatal(err)
	}
	st, err := dir.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if st.Name() != "newdir" || !st.IsDir() {
		t.Fatalf("renamed directory handle stat = name %q isDir=%v", st.Name(), st.IsDir())
	}
	entries, err := dir.Readdir(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "child.txt" {
		t.Fatalf("renamed directory handle entries = %v", entries)
	}
}

func TestVFSRenameAliasGenerationHandlesRecreatedPath(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	lookupEpoch := v.metaEpochValue()
	lookupGen := v.renameSeq.Load()
	lookupActive := v.renameActive.Load()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/c"); err != nil {
		t.Fatal(err)
	}
	// A new object occupies the old path before the delayed handle registers.
	nw, err := v.OpenFile("/a", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nw.Write([]byte("NEW")); err != nil {
		t.Fatal(err)
	}
	if err := nw.Close(); err != nil {
		t.Fatal(err)
	}
	v.trackFileHandle(f, lookupEpoch, lookupGen, lookupGen, lookupGen, lookupActive, false, false)
	defer f.Close()
	if f.rel != "c" {
		t.Fatalf("handle for pre-rename object rel = %q, want c (old path was recreated)", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("handle content after recreate = %q, err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameAliasDoesNotRedirectNewRemovedOccupant(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	if err := v.Rename("/a", "/c"); err != nil {
		t.Fatal(err)
	}
	nw, err := v.OpenFile("/a", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nw.Write([]byte("NEW")); err != nil {
		t.Fatal(err)
	}
	if err := nw.Close(); err != nil {
		t.Fatal(err)
	}
	// This lookup observes the new occupant, not the old alias target.
	lookupEpoch := v.metaEpochValue()
	lookupGen := v.renameSeq.Load()
	lookupActive := v.renameActive.Load()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Remove("/a"); err != nil {
		t.Fatal(err)
	}
	v.trackFileHandle(f, lookupEpoch, lookupGen, lookupGen, lookupGen, lookupActive, false, false)
	if f.rel != "a" {
		t.Fatalf("new occupant handle rel = %q, want a (must not redirect to historical alias)", f.rel)
	}
	_ = f.Close()
}

func TestVFSReadHandleOpenedDuringRenameKeepsNewOccupant(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW")
	mb.mu.Unlock()
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	// Wait until the concurrent open has looked up the new occupant and
	// registered its handle before allowing Rename to finish.
	deadline := time.Now().Add(3 * time.Second)
	for {
		v.readMu.Lock()
		n := len(v.readHandles)
		v.readMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			close(bb.release)
			t.Fatal("concurrent open did not register a handle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(bb.release)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	res := <-opened
	if res.err != nil {
		t.Fatalf("open during rename: %v", res.err)
	}
	defer res.f.Close()
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "NEW" {
		t.Fatalf("handle opened during rename content = %q, err=%v; want NEW", buf, err)
	}
}

func TestVFSInFlightOpenObservedOldObjectFollowsRenameAfterRecreate(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// Warm the attr cache with the old object so the open below observes it.
	if _, err := v.Stat("/a"); err != nil {
		t.Fatal(err)
	}
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW")
	mb.mu.Unlock()
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v.readMu.Lock()
		n := len(v.readHandles)
		v.readMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			close(bb.release)
			t.Fatal("in-flight open did not register a handle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(bb.release)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	res := <-opened
	if res.err != nil {
		t.Fatalf("open during rename: %v", res.err)
	}
	defer res.f.Close()
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("handle that observed old object content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameAliasHistoryWhenSourceReused(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	lookupEpoch := v.metaEpochValue()
	lookupGen := v.renameSeq.Load()
	lookupActive := v.renameActive.Load()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	nw, err := v.OpenFile("/a", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nw.Write([]byte("NEW")); err != nil {
		t.Fatal(err)
	}
	if err := nw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/a", "/c"); err != nil {
		t.Fatal(err)
	}
	v.trackFileHandle(f, lookupEpoch, lookupGen, lookupGen, lookupGen, lookupActive, false, false)
	defer f.Close()
	if f.rel != "b" {
		t.Fatalf("reused source handle rel = %q, want b (earliest alias)", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("reused source handle content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameAliasPrefersEarliestNotLongest(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.dirs["a"] = true
	b.files["a/x"] = []byte("OLD")
	lookupEpoch := v.metaEpochValue()
	lookupGen := v.renameSeq.Load()
	lookupActive := v.renameActive.Load()
	actual, e, err := v.lookup(v.ctx, "a/x")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/y"); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.dirs["a"] = true
	b.files["a/x"] = []byte("NEW")
	b.mu.Unlock()
	if err := v.Rename("/a/x", "/z"); err != nil {
		t.Fatal(err)
	}
	v.trackFileHandle(f, lookupEpoch, lookupGen, lookupGen, lookupGen, lookupActive, false, false)
	defer f.Close()
	if f.rel != "y/x" {
		t.Fatalf("subpath handle rel = %q, want y/x (earliest parent rename)", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("subpath handle content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameTwiceDuringLookupFollowsAliasChain(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	lookupEpoch := v.metaEpochValue()
	preSeq := v.renameSeq.Load()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/b", "/c"); err != nil {
		t.Fatal(err)
	}
	observedSeq := v.renameSeq.Load()
	if observedSeq-preSeq != 2 {
		t.Fatalf("rename sequence advanced by %d, want 2", observedSeq-preSeq)
	}
	// Simulate a lookup that started before both renames and returned after
	// them with the old path now missing.
	v.trackFileHandle(f, lookupEpoch, preSeq, observedSeq, preSeq, true, false, false)
	defer f.Close()
	if f.rel != "c" {
		t.Fatalf("handle rel after two in-flight renames = %q, want c", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("handle content after two in-flight renames = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameAliasDoesNotReplayCompletedPreSeqAlias(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	if err := v.Rename("/a", "/c"); err != nil {
		t.Fatal(err)
	}
	nw, err := v.OpenFile("/a", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nw.Write([]byte("O2")); err != nil {
		t.Fatal(err)
	}
	if err := nw.Close(); err != nil {
		t.Fatal(err)
	}
	preState := v.renameState.Load()
	preSeq := preState.seq
	preActive := preState.active
	lookupEpoch := v.metaEpochValue()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	observedSeq := v.renameSeq.Load()
	v.trackFileHandle(f, lookupEpoch, preSeq, observedSeq, preSeq, true, false, preActive)
	defer f.Close()
	if f.rel != "b" {
		t.Fatalf("new occupant handle rel = %q, want b (not stale a->c alias)", f.rel)
	}
	buf := make([]byte, 2)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "O2" {
		t.Fatalf("new occupant content = %q err=%v; want O2", buf, err)
	}
}

func TestVFSRenameAfterFreshLookupCompletionStillFollows(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	lookupEpoch := v.metaEpochValue()
	preSeq := v.renameSeq.Load()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/c"); err != nil {
		t.Fatal(err)
	}
	nw, err := v.OpenFile("/a", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nw.Write([]byte("NEW")); err != nil {
		t.Fatal(err)
	}
	if err := nw.Close(); err != nil {
		t.Fatal(err)
	}
	observedSeq := v.renameSeq.Load()
	// The lookup result materialized before the rename (observedAtSeq=0),
	// even though observedSeq was sampled after it; the handle observed OLD.
	v.trackFileHandle(f, lookupEpoch, preSeq, observedSeq, preSeq, true, false, false)
	defer f.Close()
	if f.rel != "c" {
		t.Fatalf("handle rel = %q, want c (fresh pre-rename observation)", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("handle content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSFreshInFlightRenameObservationFollowsAlias(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	lookupEpoch := v.metaEpochValue()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	seq := v.renameSeq.Load()
	// The lookup was fresh and materialized while rename seq was active, but
	// before the backend move; preSeq == observedAtSeq == observedSeq.
	v.trackFileHandle(f, lookupEpoch, seq, seq, seq, true, false, true)
	defer f.Close()
	if f.rel != "b" {
		t.Fatalf("fresh in-flight observation rel = %q, want b", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("fresh in-flight observation content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSFreshNewOccupantRemovedBeforeRegistrationStays(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	seq := v.renameSeq.Load()
	b.mu.Lock()
	b.files["a"] = []byte("NEW!")
	b.mu.Unlock()
	lookupEpoch := v.metaEpochValue()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if e.Size != 4 {
		t.Fatalf("new occupant size = %d, want 4", e.Size)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	b.mu.Lock()
	delete(b.files, "a")
	b.mu.Unlock()
	v.clearMeta()
	// Fresh observation at the active rename sequence, but it saw the
	// recreated NEW occupant, which is then removed before registration.
	v.trackFileHandle(f, lookupEpoch, seq, seq, seq, true, false, true)
	defer f.Close()
	if f.rel != "a" {
		t.Fatalf("removed new-occupant handle rel = %q, want a (must not follow old a->b)", f.rel)
	}
}

func TestVFSNewOccupantCachedMetadataDuringActiveRenameStays(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW")
	mb.mu.Unlock()
	// Expire older metadata and cache the recreated occupant while the
	// rename is still active (blocked after its backend move).
	v.clearMeta()
	if st, err := v.Stat("/a"); err != nil || st.Size() != 3 {
		t.Fatalf("Stat new occupant = %v, %v; want size 3", st, err)
	}
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v.readMu.Lock()
		n := len(v.readHandles)
		v.readMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			close(bb.release)
			t.Fatal("open did not register handle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(bb.release)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	res := <-opened
	if res.err != nil {
		t.Fatalf("open: %v", res.err)
	}
	defer res.f.Close()
	if res.f.(*vfsFile).rel != "a" {
		t.Fatalf("cached new-occupant handle rel = %q, want a", res.f.(*vfsFile).rel)
	}
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "NEW" {
		t.Fatalf("cached new-occupant content = %q err=%v; want NEW", buf, err)
	}
}

func TestVFSNewOccupantCachedDirectoryDuringActiveRenameStays(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer release()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW")
	mb.mu.Unlock()
	v.clearMeta()
	entries, err := v.listDir(v.ctx, ".")
	foundA := false
	for _, entry := range entries {
		if entry.Name == "a" {
			foundA = true
		}
	}
	if err != nil || !foundA {
		t.Fatalf("listDir while rename active = %v, %v; want NEW occupant a", entries, err)
	}
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v.readMu.Lock()
		n := len(v.readHandles)
		v.readMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			release()
			t.Fatal("open did not register handle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	release()
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	res := <-opened
	if res.err != nil {
		t.Fatalf("open: %v", res.err)
	}
	defer res.f.Close()
	if res.f.(*vfsFile).rel != "a" {
		t.Fatalf("cached new-occupant directory handle rel = %q, want a", res.f.(*vfsFile).rel)
	}
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "NEW" {
		t.Fatalf("cached new-occupant directory content = %q err=%v; want NEW", buf, err)
	}
}

func TestVFSRenameOwnCachedOldMetadataFollowsAlias(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bb.release) }) }
	defer release()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW")
	mb.mu.Unlock()
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v.readMu.Lock()
		n := len(v.readHandles)
		v.readMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			release()
			t.Fatal("open did not register handle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	release()
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	res := <-opened
	if res.err != nil {
		t.Fatalf("open: %v", res.err)
	}
	defer res.f.Close()
	if res.f.(*vfsFile).rel != "b" {
		t.Fatalf("rename-cached old metadata handle rel = %q, want b", res.f.(*vfsFile).rel)
	}
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("rename-cached old metadata content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameClearsMovePhaseCacheFlags(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	mb.files["c"] = []byte("unrelated")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	v.clearMeta()
	if _, err := v.Stat("/c"); err != nil {
		t.Fatal(err)
	}
	v.metaMu.RLock()
	activeDuringMove := v.attrs["c"].activeRename
	v.metaMu.RUnlock()
	if !activeDuringMove {
		t.Fatal("unrelated path cached during move phase was not marked activeRename")
	}
	close(bb.release)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	v.metaMu.RLock()
	activeAfter := v.attrs["c"].activeRename
	v.metaMu.RUnlock()
	if activeAfter {
		t.Fatal("move-phase cache flag survived rename completion on unrelated path")
	}
}

func TestVFSFreshOldRenameStartedAfterPreSeqStillFollows(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["a"] = []byte("OLD")
	preSeq := v.renameSeq.Load()
	lookupEpoch := v.metaEpochValue()
	actual, e, err := v.lookup(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	f := &vfsFile{v: v, rel: actual, entry: e, info: v.infoFor(actual, e), allowRead: true,
		metaEpoch: v.metaEpochValue(), metaRefreshDeadline: v.attrExpiry(actual)}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	observedSeq := v.renameSeq.Load()
	// The rename started after preSeq was sampled, but the fresh observation
	// materialized at the rename's sequence while holding the old object.
	v.trackFileHandle(f, lookupEpoch, preSeq, observedSeq, observedSeq, true, false, false)
	defer f.Close()
	if f.rel != "b" {
		t.Fatalf("fresh old observation with late preSeq rel = %q, want b", f.rel)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("fresh old observation with late preSeq content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSRenameAliasHistoryIsBounded(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	total := maxRenameAliasHistory + 100
	for i := 0; i < total; i++ {
		v.recordRenameAliasLocked(fmt.Sprintf("old-%d", i), fmt.Sprintf("new-%d", i), uint64(i+1))
	}
	if len(v.renameAliases) != maxRenameAliasHistory {
		t.Fatalf("alias history length = %d, want %d", len(v.renameAliases), maxRenameAliasHistory)
	}
	first := v.renameAliases[0]
	last := v.renameAliases[len(v.renameAliases)-1]
	if first.oldRel != fmt.Sprintf("old-%d", total-maxRenameAliasHistory) || last.oldRel != fmt.Sprintf("old-%d", total-1) {
		t.Fatalf("alias history bounds = first %q last %q", first.oldRel, last.oldRel)
	}
	if got, ok := v.resolveRenameAliasesLocked(last.oldRel, last.seq, true); !ok || got != last.newRel {
		t.Fatalf("latest alias lookup = %q, %v; want %q", got, ok, last.newRel)
	}
}

func TestVFSInFlightNewOccupantMetadataChangeKeepsPath(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &blockingRenameBackend{memBackend: mb, started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	renameDone := make(chan error, 1)
	go func() { renameDone <- v.Rename("/a", "/b") }()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("rename did not reach backend")
	}
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW")
	mb.mu.Unlock()
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		v.readMu.Lock()
		n := len(v.readHandles)
		v.readMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			close(bb.release)
			t.Fatal("concurrent open did not register a handle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Modify the new occupant while rename is still in flight; its path-derived
	// ID stays the same while size changes.
	mb.mu.Lock()
	mb.files["a"] = []byte("NEW!")
	mb.mu.Unlock()
	close(bb.release)
	if err := <-renameDone; err != nil {
		t.Fatalf("rename: %v", err)
	}
	res := <-opened
	if res.err != nil {
		t.Fatalf("open during rename: %v", res.err)
	}
	defer res.f.Close()
	buf := make([]byte, 4)
	if n, err := res.f.ReadAt(buf, 0); err != nil || n != 4 || string(buf) != "NEW!" {
		t.Fatalf("new occupant handle after metadata change = %q n=%d err=%v; want NEW!", buf, n, err)
	}
}

func TestVFSRenameDuringBlockedLookupKeepsRecreatedObject(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.dirs["a"] = true
	mb.files["a/x"] = []byte("OLD")
	bb := &blockingListBeforeBackend{memBackend: mb, blockRel: "a", started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(bb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// Warm the root listing so the reader reaches List("a") and blocks there,
	// after it has already snapshotted the rename generation.
	if _, err := v.listDir(v.ctx, "."); err != nil {
		t.Fatal(err)
	}
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a/x", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("reader lookup did not block in List(a)")
	}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	mb.mu.Lock()
	mb.dirs["a"] = true
	mb.files["a/x"] = []byte("NEW")
	mb.mu.Unlock()
	close(bb.release)
	res := <-opened
	if res.err != nil {
		t.Fatalf("open after blocked lookup: %v", res.err)
	}
	defer res.f.Close()
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "NEW" {
		t.Fatalf("handle whose lookup observed recreated path = %q, err=%v; want NEW", buf, err)
	}
}

type failingMetaBackend struct {
	*memBackend
	fail atomic.Bool
}

func (b *failingMetaBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if b.fail.Load() {
		return Entry{}, errors.New("injected metadata failure")
	}
	return b.memBackend.Stat(ctx, rel)
}

func (b *failingMetaBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	if b.fail.Load() {
		return nil, errors.New("injected metadata failure")
	}
	return b.memBackend.List(ctx, rel)
}

func TestVFSRenamedReadHandlePreservesMetadataOnTransientFailure(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	fb := &failingMetaBackend{memBackend: mb}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/a", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	buf := make([]byte, 3)
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	fb.fail.Store(true)
	buf = make([]byte, 3)
	if n, err := reader.ReadAt(buf, 0); err != nil || n != 3 || string(buf) != "OLD" {
		t.Fatalf("read after rename with metadata failure = %q, n=%d, err=%v; want OLD", buf, n, err)
	}
	if st, err := reader.Stat(); err != nil || st.Size() != 3 {
		t.Fatalf("stat after rename with metadata failure = %v, %v; want size 3", st, err)
	}
}

type unknownSizeBackend struct {
	*memBackend
}

func (b *unknownSizeBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	e, err := b.memBackend.Stat(ctx, rel)
	if err == nil && !e.IsDir {
		actual := e.Size
		e.ID = fmt.Sprintf("%s:%d", e.ID, actual)
		e.ModTime = time.Unix(1700000000+actual, 0)
		e.Size = -1
	}
	return e, err
}

func (b *unknownSizeBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	entries, err := b.memBackend.List(ctx, rel)
	for i := range entries {
		if !entries[i].IsDir {
			actual := entries[i].Size
			entries[i].ID = fmt.Sprintf("%s:%d", entries[i].ID, actual)
			entries[i].ModTime = time.Unix(1700000000+actual, 0)
			entries[i].Size = -1
		}
	}
	return entries, err
}

func TestVFSUnknownSizePartialOverwritePreservesTail(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["unknown.bin"] = []byte("0123456789")
	v, err := NewVFS(&unknownSizeBackend{memBackend: mb}, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/unknown.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("Z"), 2); err != nil {
		t.Fatal(err)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("staging size = %v, %v; want 10", st, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	got := string(mb.files["unknown.bin"])
	mb.mu.Unlock()
	if got != "01Z3456789" {
		t.Fatalf("unknown-size partial overwrite = %q, want 01Z3456789", got)
	}
}

type eof416Backend struct {
	*unknownSizeBackend
}

func (b *eof416Backend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	b.mu.Lock()
	n := int64(len(b.files[rel]))
	b.mu.Unlock()
	if offset >= n {
		return nil, olnet.HttpStatusCodeError(http.StatusRequestedRangeNotSatisfiable)
	}
	return b.unknownSizeBackend.OpenRange(ctx, rel, offset, length)
}

func TestVFSUnknownSizeMaterializeStopsAt416EOF(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	content := bytes.Repeat([]byte("a"), 1<<20)
	mb.files["chunked.bin"] = content
	b := &eof416Backend{unknownSizeBackend: &unknownSizeBackend{memBackend: mb}}
	v, err := NewVFS(b, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/chunked.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := f.Stat(); err != nil || st.Size() != int64(len(content)) {
		t.Fatalf("staging size = %v, %v; want %d", st, err, len(content))
	}
	if _, err := f.WriteAt([]byte("Z"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	got := mb.files["chunked.bin"]
	mb.mu.Unlock()
	if len(got) != len(content) || got[0] != 'Z' || got[len(got)-1] != 'a' {
		t.Fatalf("unknown-size chunked upload size=%d first=%q last=%q", len(got), got[0], got[len(got)-1])
	}
}

func TestVFSUnknownSizeReadsAndSeekAfter416EOF(t *testing.T) {
	content := []byte("01234567")
	for _, mode := range []CacheMode{CacheModeOff, CacheModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
			mb.files["unknown-read.bin"] = append([]byte(nil), content...)
			b := &eof416Backend{unknownSizeBackend: &unknownSizeBackend{memBackend: mb}}
			eff := testEffective(mode, t.TempDir())
			eff.ReadChunkSize = 4
			v, err := NewVFS(b, eff)
			if err != nil {
				t.Fatal(err)
			}
			defer v.Close()
			f, err := v.OpenFile("/unknown-read.bin", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			// Read without calling Stat first: EOF probes return HTTP 416.
			got, err := io.ReadAll(f)
			if err != nil || !bytes.Equal(got, content) {
				t.Fatalf("unknown-size ReadAll = %q, err=%v; want %q", got, err, content)
			}
			// Stat discovers the real size and makes SeekEnd work.
			st, err := f.Stat()
			if err != nil || st.Size() != int64(len(content)) {
				t.Fatalf("unknown-size Stat = %v, %v; want size %d", st, err, len(content))
			}
			if off, err := f.Seek(0, io.SeekEnd); err != nil || off != int64(len(content)) {
				t.Fatalf("unknown-size SeekEnd = %d, %v; want %d", off, err, len(content))
			}
			if off, err := f.Seek(-2, io.SeekEnd); err != nil || off != int64(len(content)-2) {
				t.Fatalf("unknown-size Seek(-2,End) = %d, %v", off, err)
			}
			tail := make([]byte, 2)
			if n, err := f.Read(tail); err != nil || n != 2 || string(tail) != "67" {
				t.Fatalf("unknown-size tail read = %q, n=%d, err=%v", tail, n, err)
			}
			if n, err := f.ReadAt(make([]byte, 1), int64(len(content))); n != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("unknown-size ReadAt at EOF = %d, %v; want 0, EOF", n, err)
			}
		})
	}
}

func TestVFSUnknownSizeStatDetectsGrowth(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["grow.bin"] = []byte("01234567")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&unknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/grow.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if st, err := reader.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("initial unknown-size stat = %v, %v; want 8", st, err)
	}
	mb.mu.Lock()
	mb.files["grow.bin"] = []byte("0123456789ab")
	mb.mu.Unlock()
	if st, err := reader.Stat(); err != nil || st.Size() != 12 {
		t.Fatalf("stat after unknown-size growth = %v, %v; want 12", st, err)
	}
	if off, err := reader.Seek(0, io.SeekEnd); err != nil || off != 12 {
		t.Fatalf("SeekEnd after growth = %d, %v; want 12", off, err)
	}
	tail := make([]byte, 4)
	if _, err := reader.ReadAt(tail, 8); err != nil || string(tail) != "89ab" {
		t.Fatalf("tail after growth = %q, err=%v; want 89ab", tail, err)
	}
}

type switchMetaBackend struct {
	*memBackend
	mu       sync.Mutex
	override map[string]Entry
}

func (b *switchMetaBackend) setOverride(key string, e Entry) {
	b.mu.Lock()
	b.override[key] = e
	b.mu.Unlock()
}

func (b *switchMetaBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	b.mu.Lock()
	e, ok := b.override[rel]
	b.mu.Unlock()
	if ok {
		return e, nil
	}
	return b.memBackend.Stat(ctx, rel)
}

func (b *switchMetaBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	entries, err := b.memBackend.List(ctx, rel)
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range entries {
		key := entries[i].Name
		if rel != "." && rel != "" {
			key = rel + "/" + entries[i].Name
		}
		if override, ok := b.override[key]; ok {
			entries[i] = override
		}
	}
	return entries, err
}

func TestVFSUnknownSizeDiscoveryClearsAfterKnownMetadata(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("12345678")
	t1 := time.Unix(1700000000, 0)
	t2 := time.Unix(1700000100, 0)
	sb := &switchMetaBackend{memBackend: mb, override: map[string]Entry{
		"a": {Name: "a", ID: "A", Size: -1, ModTime: t1},
	}}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(sb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/a", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if st, err := reader.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("initial unknown-size stat = %v, %v; want 8", st, err)
	}
	sb.setOverride("a", Entry{Name: "a", ID: "B", Size: 12, ModTime: t2})
	if st, err := reader.Stat(); err != nil || st.Size() != 12 {
		t.Fatalf("known-size replacement stat = %v, %v; want 12", st, err)
	}
	sb.setOverride("a", Entry{Name: "a", ID: "A", Size: -1, ModTime: t1})
	if st, err := reader.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("unknown-size reversion stat = %v, %v; want rescan 8, not stale 12", st, err)
	}
}

func TestVFSUnknownSizeFullCacheInvalidatesOnReplacement(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["replace.bin"] = []byte("AAAAAAAA")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&unknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/replace.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got, err := io.ReadAll(reader); err != nil || string(got) != "AAAAAAAA" {
		t.Fatalf("initial unknown-size cached read = %q, err=%v", got, err)
	}
	mb.mu.Lock()
	mb.files["replace.bin"] = []byte("BBBBBBBBBBBB")
	mb.mu.Unlock()
	if _, err := reader.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "BBBBBBBBBBBB" {
		t.Fatalf("existing reader after replacement = %q, err=%v; want BBBBBBBBBBBB", got, err)
	}
	fresh, err := v.OpenFile("/replace.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if got, err := io.ReadAll(fresh); err != nil || string(got) != "BBBBBBBBBBBB" {
		t.Fatalf("fresh reader after replacement = %q, err=%v; want BBBBBBBBBBBB", got, err)
	}
	mb.mu.Lock()
	mb.files["replace.bin"] = []byte("XYZ")
	mb.mu.Unlock()
	if _, err := reader.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "XYZ" {
		t.Fatalf("existing reader after truncation = %q, err=%v; want XYZ", got, err)
	}
}

type countingRangeBackend struct {
	Backend
	mu      sync.Mutex
	offsets []int64
}

func (b *countingRangeBackend) OpenRange(ctx context.Context, rel string, offset, length int64) (io.ReadCloser, error) {
	b.mu.Lock()
	b.offsets = append(b.offsets, offset)
	b.mu.Unlock()
	return b.Backend.OpenRange(ctx, rel, offset, length)
}

func (b *countingRangeBackend) fetchCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.offsets)
}

func TestVFSUnknownSizeCacheReusedAcrossHandles(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["shared.bin"] = []byte("AAAAAAAA")
	cb := &countingRangeBackend{Backend: &unknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	readBlock := func(f File) string {
		t.Helper()
		buf := make([]byte, 4)
		if n, err := f.ReadAt(buf, 0); err != nil || n != 4 {
			t.Fatalf("ReadAt = %d, %v", n, err)
		}
		return string(buf)
	}
	a, err := v.OpenFile("/shared.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if got := readBlock(a); got != "AAAA" {
		t.Fatalf("first read = %q", got)
	}
	if got := readBlock(a); got != "AAAA" {
		t.Fatalf("cached read = %q", got)
	}
	if n := cb.fetchCount(); n != 1 {
		t.Fatalf("backend fetches after cached read = %d, want 1", n)
	}
	b, err := v.OpenFile("/shared.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if got := readBlock(b); got != "AAAA" {
		t.Fatalf("second handle read = %q", got)
	}
	if n := cb.fetchCount(); n != 1 {
		t.Fatalf("opening unchanged second handle invalidated cache: fetches=%d, want 1", n)
	}
	mb.mu.Lock()
	mb.files["shared.bin"] = []byte("BBBBBBBBBBBB")
	mb.mu.Unlock()
	c, err := v.OpenFile("/shared.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if got := readBlock(c); got != "BBBB" {
		t.Fatalf("read after replacement = %q, want BBBB", got)
	}
	if n := cb.fetchCount(); n != 2 {
		t.Fatalf("fetches after replacement = %d, want 2 (one refetch)", n)
	}
}

func TestVFSUnknownSizeFullBlockReusesWithinLongTTL(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["long-ttl.bin"] = []byte("01234567")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/long-ttl.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	v.rangeCache.mu.Lock()
	for _, ks := range v.rangeCache.keys {
		for _, e := range ks.blocks {
			e.cachedAt = time.Now().Add(-500 * time.Millisecond)
		}
	}
	v.rangeCache.mu.Unlock()
	before := cb.fetchCount()
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("aged read = %q, %v", buf, err)
	}
	if after := cb.fetchCount(); after != before {
		t.Fatalf("full block was revalidated inside 1s TTL: fetches before=%d after=%d", before, after)
	}
}

func TestVFSUnknownSizeShortInteriorReusesWithinLongTTL(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["short-long-ttl.bin"] = []byte("abc")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/short-long-ttl.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 1)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "a" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	v.rangeCache.mu.Lock()
	for _, ks := range v.rangeCache.keys {
		for _, e := range ks.blocks {
			e.cachedAt = time.Now().Add(-500 * time.Millisecond)
		}
	}
	v.rangeCache.mu.Unlock()
	before := cb.fetchCount()
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "a" {
		t.Fatalf("aged interior read = %q, %v", buf, err)
	}
	if after := cb.fetchCount(); after != before {
		t.Fatalf("short terminal interior read was revalidated inside 1s TTL: fetches before=%d after=%d", before, after)
	}
}

func TestVFSUnknownSizeReadAheadDoesNotProbePastEOF(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["short.bin"] = []byte("ABCDEF")
	cb := &countingRangeBackend{Backend: &unknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 12
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/short.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 2)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "AB" {
		t.Fatalf("first read = %q, %v", buf, err)
	}
	if _, err := f.ReadAt(buf, 2); err != nil || string(buf) != "CD" {
		t.Fatalf("second read = %q, %v", buf, err)
	}
	cb.mu.Lock()
	offsets := append([]int64(nil), cb.offsets...)
	cb.mu.Unlock()
	for _, off := range offsets {
		if off >= int64(len("ABCDEF")) {
			t.Fatalf("unknown-size read-ahead fetched past EOF at offset %d; all=%v", off, offsets)
		}
	}
}

func TestVFSInvalidateSubtreeDropsUnknownRangeIdentity(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeFull, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	entry := Entry{Name: "file", ID: "id", Size: -1, ModTime: time.Unix(1700000000, 0)}
	v.noteUnknownRangeIdentity("dir/file", entry)
	v.noteUnknownRangeIdentity("keep/file", entry)
	v.invalidateSubtree("dir")
	v.cacheKeyMu.Lock()
	_, removed := v.unknownRangeIdent["dir/file"]
	_, kept := v.unknownRangeIdent["keep/file"]
	v.cacheKeyMu.Unlock()
	if removed {
		t.Fatal("unknown range identity for removed subtree survived invalidation")
	}
	if !kept {
		t.Fatal("unknown range identity for unrelated path was dropped")
	}
}

func TestVFSEmptyFileReadsDoNotLeakCacheKeyState(t *testing.T) {
	b := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	for i := 0; i < 50; i++ {
		b.files[fmt.Sprintf("empty-%d", i)] = []byte{}
	}
	v, err := NewVFS(b, testEffective(CacheModeFull, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	for i := 0; i < 50; i++ {
		if got := readVFSFile(t, v, fmt.Sprintf("/empty-%d", i)); got != "" {
			t.Fatalf("empty file read returned %q", got)
		}
	}
	v.rangeCache.mu.Lock()
	rangeKeys := len(v.rangeCache.keys)
	v.rangeCache.mu.Unlock()
	v.cacheKeyMu.Lock()
	vfsKeys := len(v.cacheKeys)
	v.cacheKeyMu.Unlock()
	if rangeKeys != 0 || vfsKeys != 0 {
		t.Fatalf("empty file reads leaked cache key state: range=%d vfs=%d", rangeKeys, vfsKeys)
	}
}

func TestVFSInvalidateSubtreeDropsFileEpoch(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	v.metaMu.Lock()
	v.fileEpoch["dir/gone"] = 3
	v.fileEpoch["keep/live"] = 1
	v.metaMu.Unlock()
	v.invalidateSubtree("dir")
	v.metaMu.RLock()
	_, gone := v.fileEpoch["dir/gone"]
	_, kept := v.fileEpoch["keep/live"]
	v.metaMu.RUnlock()
	if gone {
		t.Fatal("fileEpoch entry for invalidated subtree survived")
	}
	if !kept {
		t.Fatal("fileEpoch entry for unrelated path was dropped")
	}
}

func TestVFSUnknownRangeIdentityPrunedWhenNoCacheKey(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeFull, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	v.cacheKeyMu.Lock()
	// Simulate a cache-key prune threshold that has grown large: unknown
	// identity cleanup must not starve behind the other map's threshold.
	v.cacheKeyPruneAt = 1 << 20
	v.cacheKeyMu.Unlock()
	for i := 0; i < 100; i++ {
		rel := fmt.Sprintf("evicted-%d", i)
		v.noteUnknownRangeIdentity(rel, Entry{Name: rel, ID: rel, Size: -1, ModTime: time.Unix(1700000000, 0)})
	}
	v.cacheKeyMu.Lock()
	remaining := len(v.unknownRangeIdent)
	v.cacheKeyMu.Unlock()
	if remaining >= 64 {
		t.Fatalf("unknown range identities not pruned below threshold: %d", remaining)
	}
}

func TestUnknownScanBufferSizeBounded(t *testing.T) {
	const maxSize = int64(32 << 20)
	cases := []struct {
		chunk, ahead, want int64
	}{
		{0, 0, 1 << 20},
		{4 << 20, 0, 4 << 20},
		{8 << 20, 32 << 20, maxSize},
		{math.MaxInt64 - 1, math.MaxInt64 - 1, maxSize},
		{math.MaxInt64 - 1, 0, maxSize},
	}
	for _, tc := range cases {
		if got := unknownScanBufferSize(tc.chunk, tc.ahead); got != tc.want {
			t.Errorf("unknownScanBufferSize(%d,%d) = %d, want %d", tc.chunk, tc.ahead, got, tc.want)
		}
	}
}

func TestVFSUnknownSizeTailBlockCached(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["tail.bin"] = []byte("0123456789")
	cb := &countingRangeBackend{Backend: &unknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/tail.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	for attempt := 0; attempt < 2; attempt++ {
		n, rerr := f.ReadAt(buf[:2], 8)
		if n != 2 || rerr != nil || string(buf[:n]) != "89" {
			t.Fatalf("tail prefix read #%d = %q, n=%d, err=%v; want 89/nil", attempt, buf[:n], n, rerr)
		}
	}
	n, rerr := f.ReadAt(buf[:1], 9)
	if n != 1 || rerr != nil || string(buf[:1]) != "9" {
		t.Fatalf("cached tail byte = %q, n=%d, err=%v", buf[:1], n, rerr)
	}
	cb.mu.Lock()
	fetches := append([]int64(nil), cb.offsets...)
	cb.mu.Unlock()
	if len(fetches) != 1 || fetches[0] != 8 {
		t.Fatalf("tail fetches = %v, want one fetch at offset 8", fetches)
	}
	// A request crossing the cached short end revalidates EOF with one new
	// fetch after the revalidation window.
	n, rerr = f.ReadAt(buf, 8)
	if n != 2 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "89" {
		t.Fatalf("crossing tail read = %q, n=%d, err=%v; want 89/EOF", buf[:n], n, rerr)
	}
	cb.mu.Lock()
	fetches = append([]int64(nil), cb.offsets...)
	cb.mu.Unlock()
	if len(fetches) != 1 {
		t.Fatalf("tail fetches within revalidation window = %v, want 1", fetches)
	}
	expireRangeCacheEOFMarkers(v)
	n, rerr = f.ReadAt(buf, 8)
	if n != 2 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "89" {
		t.Fatalf("revalidated crossing tail read = %q, n=%d, err=%v; want 89/EOF", buf[:n], n, rerr)
	}
	cb.mu.Lock()
	fetches = append([]int64(nil), cb.offsets...)
	cb.mu.Unlock()
	if len(fetches) != 2 || fetches[1] != 8 {
		t.Fatalf("tail revalidation fetches = %v, want second fetch at offset 8", fetches)
	}
}

func TestVFSUnknownSizeStatThenShrink(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["shrink.bin"] = []byte("0123456789")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/shrink.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("initial Stat = %v, %v; want 10", st, err)
	}
	mb.mu.Lock()
	mb.files["shrink.bin"] = []byte("01234567")
	mb.mu.Unlock()
	buf := make([]byte, 4)
	if n, rerr := f.ReadAt(buf, 8); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("read past shrunk EOF = n=%d err=%v; want 0/EOF", n, rerr)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("Stat after shrink = %v, %v; want 8", st, err)
	}
	if off, err := f.Seek(0, io.SeekEnd); err != nil || off != 8 {
		t.Fatalf("SeekEnd after shrink = %d, %v; want 8", off, err)
	}
}

func TestVFSUnknownSizeStatRevalidatesOnTTL(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["stat-ttl.bin"] = []byte("0123456789")
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	opened, err := v.OpenFile("/stat-ttl.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	f := opened.(*vfsFile)
	if st, err := f.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("initial Stat = %v, %v; want 10", st, err)
	}
	mb.mu.Lock()
	mb.files["stat-ttl.bin"] = []byte("0123456789ab")
	mb.mu.Unlock()
	f.sizeDiscoveredAt = time.Now().Add(-time.Second)
	if st, err := f.Stat(); err != nil || st.Size() != 12 {
		t.Fatalf("Stat after TTL growth = %v, %v; want 12", st, err)
	}
	if off, err := f.Seek(0, io.SeekEnd); err != nil || off != 12 {
		t.Fatalf("SeekEnd after TTL growth = %d, %v; want 12", off, err)
	}
	mb.mu.Lock()
	mb.files["stat-ttl.bin"] = []byte("01234567")
	mb.mu.Unlock()
	f.sizeDiscoveredAt = time.Now().Add(-time.Second)
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("Stat after TTL shrink = %v, %v; want 8", st, err)
	}
	if off, err := f.Seek(0, io.SeekEnd); err != nil || off != 8 {
		t.Fatalf("SeekEnd after TTL shrink = %d, %v; want 8", off, err)
	}
}

func TestVFSUnknownSizeStatAttachesToWriterSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["session-stat.bin"] = []byte("01234")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/session-stat.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	rf := reader.(*vfsFile)
	if st, err := rf.Stat(); err != nil || st.Size() != 5 {
		t.Fatalf("initial reader Stat = %v, %v; want 5", st, err)
	}
	writer, err := v.OpenFile("/session-stat.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteAt([]byte("ABCDE"), 5); err != nil {
		t.Fatal(err)
	}
	rf.sizeDiscoveredAt = time.Now().Add(-time.Second)
	if st, err := rf.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("reader Stat while writer session active = %v, %v; want live size 10", st, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVFSUnknownSizeStatShrinkClearsDirectBuffer(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["direct-shrink.bin"] = []byte("0123456789")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.ReadChunkSize = 8
	eff.ReadAhead = 0
	eff.BufferSize = 64
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	opened, err := v.OpenFile("/direct-shrink.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	f := opened.(*vfsFile)
	if st, err := f.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("initial Stat = %v, %v; want 10", st, err)
	}
	buf := make([]byte, 10)
	if n, rerr := f.ReadAt(buf, 0); n != 10 || rerr != nil || string(buf) != "0123456789" {
		t.Fatalf("initial full read = %q n=%d err=%v", buf[:n], n, rerr)
	}
	mb.mu.Lock()
	mb.files["direct-shrink.bin"] = []byte("01234")
	mb.mu.Unlock()
	f.sizeDiscoveredAt = time.Now().Add(-time.Second)
	if st, err := f.Stat(); err != nil || st.Size() != 5 {
		t.Fatalf("Stat after shrink = %v, %v; want 5", st, err)
	}
	if n, rerr := f.ReadAt(buf, 0); n != 5 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "01234" {
		t.Fatalf("read after shrink = %q n=%d err=%v; want 01234/EOF", buf[:n], n, rerr)
	}
}

func TestVFSMinimalReadOnlyRangeBackendSkipsCacheDir(t *testing.T) {
	dir := t.TempDir()
	cacheFile := stdpath.Join(dir, "cache-file")
	if err := os.WriteFile(cacheFile, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	mb := newMemBackend(Capabilities{RangeReads: true})
	mb.files["readonly.bin"] = []byte("abc")
	eff := testEffective(CacheModeMinimal, cacheFile)
	eff.ReadOnly = true
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatalf("read-only minimal range backend rejected unused cache dir: %v", err)
	}
	defer v.Close()
	if v.rangeCache != nil {
		t.Fatal("minimal range-capable read-only VFS unexpectedly created a range cache")
	}
	if got := readVFSFile(t, v, "/readonly.bin"); got != "abc" {
		t.Fatalf("read through minimal read-only VFS = %q, want abc", got)
	}
}

func TestVFSUnknownSizeCachedFullBlocksInvalidatedOnTTLShrink(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["shrink-cache.bin"] = []byte("0123456789ab")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	opened, err := v.OpenFile("/shrink-cache.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	f := opened.(*vfsFile)
	if st, err := f.Stat(); err != nil || st.Size() != 12 {
		t.Fatalf("initial Stat = %v, %v; want 12", st, err)
	}
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("initial block0 = %q, %v", buf, err)
	}
	if _, err := f.ReadAt(buf, 4); err != nil || string(buf) != "4567" {
		t.Fatalf("initial block1 = %q, %v", buf, err)
	}
	if n, rerr := f.ReadAt(buf, 12); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("initial EOF probe = n=%d err=%v; want 0/EOF", n, rerr)
	}
	mb.mu.Lock()
	mb.files["shrink-cache.bin"] = []byte("01234")
	mb.mu.Unlock()
	if st, err := f.Stat(); err != nil || st.Size() != 5 {
		t.Fatalf("Stat after shrink = %v, %v; want 5", st, err)
	}
	n, rerr := f.ReadAt(buf, 4)
	if n != 1 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "4" {
		t.Fatalf("tail read after cached-block invalidation = %q n=%d err=%v; want 4/EOF", buf[:n], n, rerr)
	}
}

func TestVFSUnknownSizeCachedFullBlockTailRevalidatesShrink(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["shrink-tail.bin"] = []byte("0123456789ab")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/shrink-tail.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("initial block0 = %q, %v", buf, err)
	}
	if _, err := f.ReadAt(buf, 4); err != nil || string(buf) != "4567" {
		t.Fatalf("initial block1 = %q, %v", buf, err)
	}
	mb.mu.Lock()
	mb.files["shrink-tail.bin"] = []byte("01234")
	mb.mu.Unlock()
	expireRangeCacheEOFMarkers(v)
	n, rerr := f.ReadAt(buf, 4)
	if n != 1 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "4" {
		t.Fatalf("tail revalidation after full-block shrink = %q n=%d err=%v; want 4/EOF", buf[:n], n, rerr)
	}
}

func TestVFSUnknownSizeCachedLowerFullBlockRevalidatesShrink(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["shrink-lower.bin"] = []byte("01234567")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/shrink-lower.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("initial block0 = %q, %v", buf, err)
	}
	if _, err := f.ReadAt(buf, 4); err != nil || string(buf) != "4567" {
		t.Fatalf("initial block1 = %q, %v", buf, err)
	}
	mb.mu.Lock()
	mb.files["shrink-lower.bin"] = []byte("01")
	mb.mu.Unlock()
	expireRangeCacheEOFMarkers(v)
	n, rerr := f.ReadAt(buf, 0)
	if n != 2 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "01" {
		t.Fatalf("lower block after shrink = %q n=%d err=%v; want 01/EOF", buf[:n], n, rerr)
	}
}

func TestVFSUnknownSizeFirstStatAfterCachedReadsShrink(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["first-stat-shrink.bin"] = []byte("0123456789ab")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/first-stat-shrink.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	for off := int64(0); off < 12; off += 4 {
		if _, err := f.ReadAt(buf, off); err != nil {
			t.Fatalf("initial read at %d: %v", off, err)
		}
	}
	mb.mu.Lock()
	mb.files["first-stat-shrink.bin"] = []byte("01234")
	mb.mu.Unlock()
	if st, err := f.Stat(); err != nil || st.Size() != 5 {
		t.Fatalf("first Stat after cached reads and shrink = %v, %v; want 5", st, err)
	}
	n, rerr := f.ReadAt(buf, 4)
	if n != 1 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "4" {
		t.Fatalf("read after first-scan shrink = %q n=%d err=%v; want 4/EOF", buf[:n], n, rerr)
	}
}

func TestVFSUnknownSizeFirstStatRevalidatesCompatibleCacheBlocks(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["first-stat-keep.bin"] = []byte("01234567")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/first-stat-keep.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("initial block0 = %q, %v", buf, err)
	}
	if _, err := f.ReadAt(buf, 4); err != nil || string(buf) != "4567" {
		t.Fatalf("initial block1 = %q, %v", buf, err)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("first Stat = %v, %v; want 8", st, err)
	}
	before := cb.fetchCount()
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("read after first Stat = %q, %v", buf, err)
	}
	afterFirst := cb.fetchCount()
	if afterFirst != before+1 {
		t.Fatalf("first read after scan should revalidate retained block once: before=%d after=%d", before, afterFirst)
	}
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("repeat read after revalidation = %q, %v", buf, err)
	}
	if after := cb.fetchCount(); after != afterFirst {
		t.Fatalf("retained block was not reusable after one revalidation: before=%d after=%d", afterFirst, after)
	}
}

func TestVFSUnknownSizeEOFPreservesDiscoveredSize(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["eof-keep.bin"] = []byte("01234567")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/eof-keep.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("initial Stat = %v, %v; want 8", st, err)
	}
	buf := make([]byte, 10)
	n, rerr := f.ReadAt(buf, 0)
	if n != 8 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "01234567" {
		t.Fatalf("EOF read = %q n=%d err=%v; want 8 bytes + EOF", buf[:n], n, rerr)
	}
	vf := f.(*vfsFile)
	vf.mu.Lock()
	vf.sizeDiscoveredAt = time.Now().Add(time.Minute)
	vf.mu.Unlock()
	before := cb.fetchCount()
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("Stat after ordinary EOF = %v, %v; want 8", st, err)
	}
	if after := cb.fetchCount(); after != before {
		t.Fatalf("Stat after ordinary EOF rescanned the object: fetches before=%d after=%d", before, after)
	}
}

func TestVFSUnknownSizeZeroLengthReadPastEndKeepsDiscovery(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["zero-read.bin"] = []byte("01234567")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/zero-read.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("initial Stat = %v, %v; want 8", st, err)
	}
	vf := f.(*vfsFile)
	vf.mu.Lock()
	vf.sizeDiscoveredAt = time.Now().Add(time.Minute)
	vf.mu.Unlock()
	before := cb.fetchCount()
	if n, rerr := f.ReadAt(nil, 9); n != 0 || rerr != nil {
		t.Fatalf("zero-length read past end = n=%d err=%v", n, rerr)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("Stat after zero-length read = %v, %v; want 8", st, err)
	}
	if after := cb.fetchCount(); after != before {
		t.Fatalf("zero-length read caused rescan: fetches before=%d after=%d", before, after)
	}
}

func TestVFSUnknownSizeStatThenUnknownReadKeepsRetainedBlocks(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["stat-retain.bin"] = []byte("0123456789")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/stat-retain.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 10)
	if n, rerr := f.ReadAt(buf, 0); n != 10 || rerr != nil || string(buf) != "0123456789" {
		t.Fatalf("initial unknown read = %q n=%d err=%v", buf[:n], n, rerr)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("Stat = %v, %v; want 10", st, err)
	}
	hash := rangeCacheKeyHash("stat-retain.bin")
	blockCount := func() int {
		v.rangeCache.mu.Lock()
		defer v.rangeCache.mu.Unlock()
		return len(v.rangeCache.keys[hash].blocks)
	}
	if got := blockCount(); got != 3 {
		t.Fatalf("blocks retained by Stat trim = %d, want 3", got)
	}
	before := cb.fetchCount()
	if n, rerr := f.ReadAt(buf[:4], 0); n != 4 || rerr != nil || string(buf[:4]) != "0123" {
		t.Fatalf("read after Stat = %q n=%d err=%v", buf[:4], n, rerr)
	}
	if got := blockCount(); got != 3 {
		t.Fatalf("unknown-size read after Stat purged retained prefix blocks: remaining=%d", got)
	}
	if got := cb.fetchCount(); got != before+1 {
		t.Fatalf("read after Stat fetch calls = %d, want one revalidation", got-before)
	}
}

func TestVFSUnknownSizeShortTerminalExactTailRevalidatesShrink(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["short-shrink.bin"] = []byte("0123456789")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/short-shrink.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 2)
	if n, rerr := f.ReadAt(buf, 8); n != 2 || rerr != nil || string(buf) != "89" {
		t.Fatalf("initial short tail = %q n=%d err=%v", buf, n, rerr)
	}
	mb.mu.Lock()
	mb.files["short-shrink.bin"] = []byte("012345678")
	mb.mu.Unlock()
	expireRangeCacheEOFMarkers(v)
	if n, rerr := f.ReadAt(buf, 8); n != 1 || !errors.Is(rerr, io.EOF) || string(buf[:n]) != "8" {
		t.Fatalf("tail read after shrink = %q n=%d err=%v; want 8/EOF", buf[:n], n, rerr)
	}
	if n, rerr := f.ReadAt(buf[:1], 9); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("exact tail read after shrink = %q n=%d err=%v; want 0/EOF", buf[:1], n, rerr)
	}
}

func TestVFSUnknownSizeFirstStatRevalidatesSameSizeRewrite(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["rewrite.bin"] = []byte("abc")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/rewrite.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 1)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "a" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	mb.mu.Lock()
	mb.files["rewrite.bin"] = []byte("xyz")
	mb.mu.Unlock()
	if st, err := f.Stat(); err != nil || st.Size() != 3 {
		t.Fatalf("first Stat = %v, %v; want 3", st, err)
	}
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "x" {
		t.Fatalf("read after same-size rewrite + Stat = %q, %v; want x", buf, err)
	}
}

func TestVFSUnknownSizeRepeatedStatRevalidatesSameSizeRewrite(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["rewrite-repeat.bin"] = []byte("0123")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	opened, err := v.OpenFile("/rewrite-repeat.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	f := opened.(*vfsFile)
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 4 {
		t.Fatalf("first Stat = %v, %v; want 4", st, err)
	}
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("post-scan read = %q, %v", buf, err)
	}
	mb.mu.Lock()
	mb.files["rewrite-repeat.bin"] = []byte("4567")
	mb.mu.Unlock()
	f.sizeDiscoveredAt = time.Now().Add(-time.Second)
	if st, err := f.Stat(); err != nil || st.Size() != 4 {
		t.Fatalf("second Stat = %v, %v; want 4", st, err)
	}
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "4567" {
		t.Fatalf("read after repeated Stat same-size rewrite = %q, %v; want 4567", buf, err)
	}
}

func TestVFSUnknownSizeAgedTerminalRevalidatesSameSizeRewrite(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["rewrite-aged.bin"] = []byte("abc")
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(&stableUnknownSizeBackend{memBackend: mb}, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/rewrite-aged.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 1)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "a" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	mb.mu.Lock()
	mb.files["rewrite-aged.bin"] = []byte("xyz")
	mb.mu.Unlock()
	expireRangeCacheEOFMarkers(v)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "x" {
		t.Fatalf("aged terminal read after same-size rewrite = %q, %v; want x", buf, err)
	}
}

type stableUnknownSizeBackend struct {
	*memBackend
}

func (b *stableUnknownSizeBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	e, err := b.memBackend.Stat(ctx, rel)
	if err == nil && !e.IsDir {
		e.Size = -1
		e.ID = "stable:" + rel
		e.ModTime = time.Unix(1700000000, 0)
	}
	return e, err
}

func (b *stableUnknownSizeBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	entries, err := b.memBackend.List(ctx, rel)
	for i := range entries {
		if !entries[i].IsDir {
			key := entries[i].Name
			if rel != "." && rel != "" {
				key = rel + "/" + entries[i].Name
			}
			entries[i].Size = -1
			entries[i].ID = "stable:" + key
			entries[i].ModTime = time.Unix(1700000000, 0)
		}
	}
	return entries, err
}

func TestVFSUnknownSizeTailRevalidatesGrowth(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["grow-tail.bin"] = []byte("0123456789")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/grow-tail.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4)
	n, rerr := f.ReadAt(buf[:2], 8)
	if n != 2 || rerr != nil || string(buf[:n]) != "89" {
		t.Fatalf("initial tail read = %q, n=%d, err=%v", buf[:n], n, rerr)
	}
	mb.mu.Lock()
	mb.files["grow-tail.bin"] = []byte("0123456789ab")
	mb.mu.Unlock()
	expireRangeCacheEOFMarkers(v)
	n, rerr = f.ReadAt(buf, 8)
	if n != 4 || rerr != nil || string(buf[:n]) != "89ab" {
		t.Fatalf("tail read after same-identity growth = %q, n=%d, err=%v; want 89ab", buf[:n], n, rerr)
	}
}

func TestVFSUnknownSizeStatThenTailGrowth(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["stat-grow.bin"] = []byte("0123456789")
	cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/stat-grow.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != 10 {
		t.Fatalf("initial Stat = %v, %v; want 10", st, err)
	}
	mb.mu.Lock()
	mb.files["stat-grow.bin"] = []byte("0123456789ab")
	mb.mu.Unlock()
	buf := make([]byte, 4)
	n, rerr := f.ReadAt(buf, 8)
	if n != 4 || rerr != nil || string(buf[:n]) != "89ab" {
		t.Fatalf("tail read after Stat+growth = %q, n=%d, err=%v; want 89ab", buf[:n], n, rerr)
	}
	if st, err := f.Stat(); err != nil || st.Size() != 12 {
		t.Fatalf("Stat after growth read = %v, %v; want 12", st, err)
	}
}

func TestVFSUnknownSizeStatKeepsCacheReuse(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["stat-cache.bin"] = []byte("01234567")
	cb := &countingRangeBackend{Backend: &unknownSizeBackend{memBackend: mb}}
	eff := testEffective(CacheModeFull, t.TempDir())
	eff.ReadChunkSize = 4
	eff.ReadAhead = 0
	eff.AttrTimeout = 0
	eff.DirCacheTime = 0
	v, err := NewVFS(cb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	f, err := v.OpenFile("/stat-cache.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() != 8 {
		t.Fatalf("Stat = %v, %v; want 8", st, err)
	}
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("post-Stat block read = %q, %v", buf, err)
	}
	before := cb.fetchCount()
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "0123" {
		t.Fatalf("repeated post-Stat block read = %q, %v", buf, err)
	}
	if after := cb.fetchCount(); after != before {
		t.Fatalf("discovered-size read changed range-cache key and refetched: fetches before=%d after=%d", before, after)
	}
}

func expireRangeCacheEOFMarkers(v *VFS) {
	v.rangeCache.mu.Lock()
	for _, ks := range v.rangeCache.keys {
		for _, e := range ks.blocks {
			e.cachedAt = time.Now().Add(-5 * time.Second)
		}
	}
	v.rangeCache.mu.Unlock()
}

func TestVFSUnknownSizeEmptyEOFMarkerCached(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial []byte
		offset  int64
		grown   []byte
		want    string
	}{
		{name: "empty-file", initial: nil, offset: 0, grown: []byte("Z"), want: "Z"},
		{name: "block-aligned", initial: []byte("01234567"), offset: 8, grown: []byte("0123456789ab"), want: "89ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
			mb.files["eof.bin"] = append([]byte(nil), tc.initial...)
			cb := &countingRangeBackend{Backend: &stableUnknownSizeBackend{memBackend: mb}}
			eff := testEffective(CacheModeFull, t.TempDir())
			eff.ReadChunkSize = 4
			eff.ReadAhead = 0
			eff.AttrTimeout = 0
			eff.DirCacheTime = 0
			v, err := NewVFS(cb, eff)
			if err != nil {
				t.Fatal(err)
			}
			defer v.Close()
			f, err := v.OpenFile("/eof.bin", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			buf := make([]byte, 4)
			for i := 0; i < 2; i++ {
				if n, rerr := f.ReadAt(buf[:1], tc.offset); n != 0 || !errors.Is(rerr, io.EOF) {
					t.Fatalf("EOF probe #%d = n=%d err=%v; want 0/EOF", i, n, rerr)
				}
			}
			if n := cb.fetchCount(); n != 1 {
				t.Fatalf("repeated EOF probes fetched %d times, want 1", n)
			}
			mb.mu.Lock()
			mb.files["eof.bin"] = append([]byte(nil), tc.grown...)
			mb.mu.Unlock()
			// Within the revalidation interval the cached EOF marker may serve.
			if n, rerr := f.ReadAt(buf[:1], tc.offset); n != 0 || !errors.Is(rerr, io.EOF) {
				t.Fatalf("cached EOF probe = n=%d err=%v; want 0/EOF", n, rerr)
			}
			expireRangeCacheEOFMarkers(v)
			n, rerr := f.ReadAt(buf[:len(tc.want)], tc.offset)
			if n != len(tc.want) || rerr != nil || string(buf[:n]) != tc.want {
				t.Fatalf("revalidated EOF read = %q n=%d err=%v; want %q", buf[:n], n, rerr, tc.want)
			}
		})
	}
}

func (b *delayedStatBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if rel == b.blockRel {
		b.mu.Lock()
		if !b.blocked {
			b.blocked = true
			b.mu.Unlock()
			close(b.started)
			<-b.release
			return b.memBackend.Stat(ctx, rel)
		}
		b.mu.Unlock()
	}
	return b.memBackend.Stat(ctx, rel)
}

type snapshotDelayedStatBackend struct {
	*memBackend
	mu       sync.Mutex
	blockRel string
	blocked  bool
	started  chan struct{}
	release  chan struct{}
	entry    Entry
	err      error
}

func (b *snapshotDelayedStatBackend) List(ctx context.Context, rel string) ([]Entry, error) {
	if rel == "." {
		// Force leaf lookup through the fallback backend.Stat path.
		return nil, nil
	}
	return b.memBackend.List(ctx, rel)
}

func (b *snapshotDelayedStatBackend) Stat(ctx context.Context, rel string) (Entry, error) {
	if rel == b.blockRel {
		b.mu.Lock()
		if !b.blocked {
			b.blocked = true
			e, err := b.memBackend.Stat(ctx, rel)
			b.entry, b.err = e, err
			b.mu.Unlock()
			close(b.started)
			<-b.release
			return b.entry, b.err
		}
		b.mu.Unlock()
	}
	return b.memBackend.Stat(ctx, rel)
}

func TestVFSFreshLookupOldEntryAcrossRenameResultSeq(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	bb := &snapshotDelayedStatBackend{memBackend: mb, blockRel: "a", started: make(chan struct{}), release: make(chan struct{})}
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = time.Hour
	eff.DirCacheTime = time.Hour
	v, err := NewVFS(bb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	type openResult struct {
		f   File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/a", os.O_RDONLY, 0)
		opened <- openResult{f: f, err: err}
	}()
	select {
	case <-bb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("open did not block in fallback Stat")
	}
	oldEntry, err := mb.Stat(v.ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	// Let Rename resolve the old source from cache while the open still holds
	// its pre-rename Stat snapshot.
	v.rememberEntryAt("a", oldEntry, v.metaEpochValue())
	if err := v.Rename("/a", "/b"); err != nil {
		t.Fatalf("rename while open Stat blocked: %v", err)
	}
	close(bb.release)
	res := <-opened
	if res.err != nil {
		t.Fatalf("open after blocked Stat: %v", res.err)
	}
	defer res.f.Close()
	if res.f.(*vfsFile).rel != "b" {
		t.Fatalf("handle rel = %q, want b", res.f.(*vfsFile).rel)
	}
	buf := make([]byte, 3)
	if _, err := res.f.ReadAt(buf, 0); err != nil || string(buf) != "OLD" {
		t.Fatalf("handle content = %q err=%v; want OLD", buf, err)
	}
}

func TestVFSOpenCreateTruncMeetsConcurrentCreatedSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	db := &delayedStatBackend{memBackend: mb, blockRel: "race-trunc.txt", started: make(chan struct{}), release: make(chan struct{})}
	v, err := NewVFS(db, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	type openResult struct {
		f   File
		err error
	}
	truncOpen := make(chan openResult, 1)
	go func() {
		f, err := v.OpenFile("/race-trunc.txt", os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o666)
		truncOpen <- openResult{f: f, err: err}
	}()
	select {
	case <-db.started:
	case <-time.After(5 * time.Second):
		close(db.release)
		t.Fatal("initial lookup did not reach delayed Stat")
	}
	// Create a staging session directly (not yet uploaded) while the O_TRUNC
	// open has already observed the path as missing. A regular OpenFile or
	// acquireWrite would join the same in-flight Stat via singleflight and
	// block.
	session, err := v.createWriteSession("race-trunc.txt", Entry{Name: "race-trunc.txt"}, false, true)
	if err != nil {
		close(db.release)
		t.Fatal(err)
	}
	v.writeMu.Lock()
	v.writes["race-trunc.txt"] = session
	v.writeMu.Unlock()
	session.mu.Lock()
	_, err = session.f.Write([]byte("old"))
	session.mu.Unlock()
	if err != nil {
		close(db.release)
		t.Fatal(err)
	}
	close(db.release)
	res := <-truncOpen
	if res.err != nil {
		t.Fatalf("O_CREATE|O_TRUNC open: %v", res.err)
	}
	if st, err := res.f.Stat(); err != nil || st.Size() != 0 {
		t.Fatalf("O_CREATE|O_TRUNC race open size = %v, %v; want 0", st, err)
	}
	if _, err := res.f.WriteAt([]byte("A"), 0); err != nil {
		t.Fatal(err)
	}
	if err := res.f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := v.releaseWrite(session, true); err != nil {
		t.Fatal(err)
	}
	mb.mu.Lock()
	final := string(mb.files["race-trunc.txt"])
	mb.mu.Unlock()
	if final != "A" {
		t.Fatalf("backend after O_CREATE|O_TRUNC race = %q, want A", final)
	}
}

type countingCreateBackend struct {
	*memBackend
	creates atomic.Int32
}

func (b *countingCreateBackend) Create(ctx context.Context, rel string, r io.Reader, size int64, modTime time.Time, overwrite bool) error {
	b.creates.Add(1)
	return b.memBackend.Create(ctx, rel, r, size, modTime, overwrite)
}

func TestVFSNoOpWriteOpenDoesNotUpload(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["noop.bin"] = []byte("payload")
	cb := &countingCreateBackend{memBackend: mb}
	v, err := NewVFS(cb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// Opening O_RDWR and reading without modifying must not upload the file back.
	f, err := v.OpenFile("/noop.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 3)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "pay" {
		t.Fatalf("read before close = %q, %v", buf, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := cb.creates.Load(); got != 0 {
		t.Fatalf("untouched O_RDWR open uploaded file: creates=%d", got)
	}
	mb.mu.Lock()
	if got := string(mb.files["noop.bin"]); got != "payload" {
		mb.mu.Unlock()
		t.Fatalf("content changed after no-op open: %q", got)
	}
	mb.mu.Unlock()
	// A real write still uploads; O_TRUNC and new-file creation also upload.
	f, _ = v.OpenFile("/noop.bin", os.O_RDWR, 0)
	if _, err := f.WriteAt([]byte("P"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil || cb.creates.Load() != 1 {
		t.Fatalf("write upload: creates=%d err=%v", cb.creates.Load(), err)
	}
	f, _ = v.OpenFile("/noop.bin", os.O_RDWR|os.O_TRUNC, 0)
	if err := f.Close(); err != nil || cb.creates.Load() != 2 {
		t.Fatalf("truncate upload: creates=%d err=%v", cb.creates.Load(), err)
	}
	f, _ = v.OpenFile("/noop.bin", os.O_WRONLY|os.O_APPEND, 0)
	if _, err := f.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil || cb.creates.Load() != 3 {
		t.Fatalf("append upload: creates=%d err=%v", cb.creates.Load(), err)
	}
	nf, _ := v.OpenFile("/new-empty.bin", os.O_CREATE|os.O_RDWR, 0o666)
	if err := nf.Close(); err != nil || cb.creates.Load() != 4 {
		t.Fatalf("new-file upload: creates=%d err=%v", cb.creates.Load(), err)
	}
}

func TestVFSCachedDirCandidateIndex(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.dirs["docs"] = true
	b.files["docs/Alpha.txt"] = []byte("a")
	b.files["docs/alpha.txt"] = []byte("b")
	if _, err := v.listDir(v.ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	if e, ok := v.cachedDirCandidate("docs", "Alpha.txt"); !ok || e.Name != "Alpha.txt" {
		t.Fatalf("exact candidate = %v, %v", e, ok)
	}
	if e, ok := v.cachedDirCandidate("docs", "alpha.txt"); !ok || e.Name != "alpha.txt" {
		t.Fatalf("folded candidate = %v, %v", e, ok)
	}
	if _, ok := v.cachedDirCandidate("docs", "missing.txt"); ok {
		t.Fatal("missing leaf resolved from dir index")
	}
	if got := readVFSFile(t, v, "/docs/Alpha.txt"); got != "a" {
		t.Fatalf("exact read = %q", got)
	}
	if got := readVFSFile(t, v, "/docs/alpha.txt"); got != "b" {
		t.Fatalf("lowercase read = %q", got)
	}
}

func TestVFSReadMetadataFastPathHonorsTTL(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["ttl.bin"] = []byte("abcd")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 40 * time.Millisecond
	eff.DirCacheTime = 40 * time.Millisecond
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	reader, err := v.OpenFile("/ttl.bin", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	buf := make([]byte, 4)
	if _, err := reader.ReadAt(buf, 0); err != nil || string(buf) != "abcd" {
		t.Fatalf("initial read = %q, %v", buf, err)
	}
	// External same-path update while all caches are still within TTL.
	mb.mu.Lock()
	mb.files["ttl.bin"] = []byte("abcdefgh")
	mb.mu.Unlock()
	time.Sleep(60 * time.Millisecond)
	tail := make([]byte, 4)
	if n, err := reader.ReadAt(tail, 4); err != nil || n != 4 || string(tail) != "efgh" {
		t.Fatalf("read after metadata TTL = %q, n=%d, err=%v", tail, n, err)
	}
}

func TestVFSReadHandleOperationsFailAfterVFSClose(t *testing.T) {
	for _, mode := range []CacheMode{CacheModeOff, CacheModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			v, b := newTestVFS(t, mode, Capabilities{RangeReads: true, RandomWrites: true})
			b.files["closed.bin"] = []byte("content")
			reader, err := v.OpenFile("/closed.bin", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if _, err := reader.ReadAt(buf, 0); err != nil {
				t.Fatal(err)
			}
			if err := v.Close(); err != nil {
				t.Fatal(err)
			}
			if n, err := reader.ReadAt(buf, 0); n != 0 || !errors.Is(err, os.ErrClosed) {
				t.Fatalf("ReadAt after VFS.Close = %d, %v; want ErrClosed", n, err)
			}
			if _, err := reader.Read(buf); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("Read after VFS.Close = %v; want ErrClosed", err)
			}
			if _, err := reader.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("Stat after VFS.Close = %v; want ErrClosed", err)
			}
			if _, err := reader.Seek(0, io.SeekStart); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("Seek after VFS.Close = %v; want ErrClosed", err)
			}
			if err := reader.Sync(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("Sync after VFS.Close = %v; want ErrClosed", err)
			}
		})
	}
}

func TestVFSWriterSyncAfterSuccessfulCloseIsNoop(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	w, err := v.OpenFile("/written.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync after successful Close = %v; want nil", err)
	}
	b.mu.Lock()
	got := string(b.files["written.txt"])
	b.mu.Unlock()
	if got != "data" {
		t.Fatalf("backend after close+sync = %q, want data", got)
	}
}

func TestVFSWriterSyncRetryAfterFailedCloseRetiresSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	w, err := v.OpenFile("/retry.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("retry data")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("Close should fail while backend create is failing")
	}
	v.writeMu.Lock()
	session := v.writes["retry.txt"]
	v.writeMu.Unlock()
	if session == nil {
		t.Fatal("failed Close did not retain staging session")
	}
	session.mu.Lock()
	stagingPath := session.path
	session.mu.Unlock()
	fb.setFail(false)
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync retry after failed Close: %v", err)
	}
	mb.mu.Lock()
	got := string(mb.files["retry.txt"])
	mb.mu.Unlock()
	if got != "retry data" {
		t.Fatalf("backend after Sync retry = %q", got)
	}
	v.writeMu.Lock()
	stillIndexed := v.writes["retry.txt"] != nil
	v.writeMu.Unlock()
	if stillIndexed {
		t.Fatal("clean session remained in write overlay after Sync retry")
	}
	if _, err := os.Stat(stagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging file after Sync retry: %v; want not exist", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("second Sync after retired session = %v", err)
	}
}

func TestFileInfoFileIDUsesFNV1a(t *testing.T) {
	const helloFNV1a = uint64(0xa430d84680aabd0b)
	if got := (&fileInfo{entry: Entry{ID: "hello"}}).FileID(); got != helloFNV1a {
		t.Fatalf("FileID(id)=%x, want %x", got, helloFNV1a)
	}
	if got := (&fileInfo{entry: Entry{ID: "hello"}, path: "ignored"}).FileID(); got != helloFNV1a {
		t.Fatalf("FileID with ID=%x, want %x", got, helloFNV1a)
	}
	if got := (&fileInfo{path: "hello"}).FileID(); got != helloFNV1a {
		t.Fatalf("FileID(path)=%x, want %x", got, helloFNV1a)
	}
	if got := (&fileInfo{}).FileID(); got != 14695981039346656037 {
		t.Fatalf("FileID(empty)=%x", got)
	}
}

func TestCachedObservationIdentityRequiresUnchangedMetadata(t *testing.T) {
	old := Entry{ID: "a", Name: "a", Size: 3, ModTime: time.Unix(1700000000, 0)}
	newOccupant := Entry{ID: "a", Name: "a", Size: 5, ModTime: time.Unix(1700000100, 0)}
	if !sameObservedEntry(old, newOccupant) {
		t.Fatal("same non-empty ID should be authoritative for live-entry comparison")
	}
	if sameCachedObservation(old, newOccupant) {
		t.Fatal("cached observation matched despite changed size/modtime")
	}
	recreatedSameMetadata := Entry{ID: "a", Name: "a", Size: 3, ModTime: time.Unix(1700000000, 0)}
	if !sameCachedObservation(old, recreatedSameMetadata) {
		t.Fatal("identical cached metadata should match")
	}
	noID := Entry{Name: "a", Size: 3, ModTime: time.Unix(1700000000, 0)}
	if !sameCachedObservation(noID, Entry{Name: "a", Size: 3, ModTime: time.Unix(1700000000, 0)}) {
		t.Fatal("identical metadata without IDs should match")
	}
	if sameCachedObservation(noID, Entry{Name: "a", Size: 4, ModTime: time.Unix(1700000000, 0)}) {
		t.Fatal("different size without IDs should not match")
	}
}

func TestVFSLookupSourcedReportsCacheOrigin(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	defer v.Close()
	b.files["origin.txt"] = []byte("abc")
	if _, _, hit, _, err := v.lookupSourced(v.ctx, "origin.txt"); err != nil || hit {
		t.Fatalf("initial lookupSourced = hit=%v err=%v; want fresh miss", hit, err)
	}
	if _, _, hit, _, err := v.lookupSourced(v.ctx, "origin.txt"); err != nil || !hit {
		t.Fatalf("second lookupSourced = hit=%v err=%v; want cache hit", hit, err)
	}
	v.clearMeta()
	if _, _, hit, _, err := v.lookupSourced(v.ctx, "origin.txt"); err != nil || hit {
		t.Fatalf("post-invalidation lookupSourced = hit=%v err=%v; want fresh miss", hit, err)
	}
}

func TestVFSLookupSourcedCachedDirectoryWithActiveWriteSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	mb.files["a"] = []byte("OLD")
	mb.files["other.txt"] = []byte("other")
	eff := testEffective(CacheModeOff, t.TempDir())
	eff.AttrTimeout = 0
	eff.DirCacheTime = time.Minute
	v, err := NewVFS(mb, eff)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err := v.listDir(v.ctx, "."); err != nil {
		t.Fatal(err)
	}
	writer, err := v.OpenFile("/other.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	actual, _, hit, _, err := v.lookupSourced(v.ctx, "a")
	if err != nil || actual != "a" {
		t.Fatalf("lookupSourced with active writer = %q, %v", actual, err)
	}
	if !hit {
		t.Fatal("cached directory candidate reported as fresh while write session is active")
	}
}

func TestVFSHasActiveWriteSessionsInDir(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	v, err := NewVFS(mb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	root, err := v.OpenFile("/other.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if !v.hasActiveWriteSessionsInDir(".") {
		t.Fatal("root session not indexed for root directory")
	}
	if v.hasActiveWriteSessionsInDir("big") {
		t.Fatal("unrelated directory reported as having active sessions")
	}
	if err := v.Mkdir("/big", 0o755); err != nil {
		t.Fatal(err)
	}
	nested, err := v.OpenFile("/big/new.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	defer nested.Close()
	if !v.hasActiveWriteSessionsInDir("big") {
		t.Fatal("nested session not indexed for /big")
	}
}

func TestVFSRenameRetiresCleanZeroRefSourceSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	v, err := NewVFS(fb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	w, err := v.OpenFile("/a.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("staged content")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("initial upload Close should fail")
	}
	fb.setFail(false)
	if err := v.Rename("/a.txt", "/b.txt"); err != nil {
		t.Fatal(err)
	}
	if v.hasActiveWriteSessions() {
		t.Fatal("clean zero-ref source session remained after Rename sync")
	}
	mb.mu.Lock()
	mb.files["b.txt"] = []byte("new backend content")
	mb.mu.Unlock()
	v.clearMeta()
	if st, err := v.Stat("/b.txt"); err != nil || st.Size() != int64(len("new backend content")) {
		t.Fatalf("Stat after backend change = %+v, %v; stale overlay remained", st, err)
	}
	if got := readVFSFile(t, v, "/b.txt"); got != "new backend content" {
		t.Fatalf("read after backend change = %q", got)
	}
}

func TestVFSRenameFailureRetiresSyncedZeroRefSourceSession(t *testing.T) {
	mb := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	fb := &failCreateBackend{memBackend: mb, fail: true}
	rb := &failRenameBackend{failCreateBackend: fb}
	v, err := NewVFS(rb, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	w, err := v.OpenFile("/a.txt", os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("staged content")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err == nil {
		t.Fatal("initial upload Close should fail")
	}
	fb.setFail(false)
	rb.fail = true
	if err := v.Rename("/a.txt", "/b.txt"); !errors.Is(err, errRenameSource) {
		t.Fatalf("Rename error = %v, want injected rename failure", err)
	}
	if v.hasActiveWriteSessions() {
		t.Fatal("synced clean zero-ref source session remained after failed Rename")
	}
	mb.mu.Lock()
	mb.files["a.txt"] = []byte("new backend content")
	mb.mu.Unlock()
	v.clearMeta()
	if st, err := v.Stat("/a.txt"); err != nil || st.Size() != int64(len("new backend content")) {
		t.Fatalf("Stat after failed Rename + backend change = %+v, %v", st, err)
	}
	if got := readVFSFile(t, v, "/a.txt"); got != "new backend content" {
		t.Fatalf("read after failed Rename + backend change = %q", got)
	}
}

func TestVFSOpenExclusiveConcurrentCreates(t *testing.T) {
	v, _ := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	const n = 8
	type result struct {
		f   File
		err error
	}
	start := make(chan struct{})
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			f, err := v.OpenFile("/exclusive-race.txt", os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o666)
			results <- result{f: f, err: err}
		}()
	}
	close(start)
	var winners []File
	for i := 0; i < n; i++ {
		res := <-results
		if res.err == nil {
			winners = append(winners, res.f)
		} else if !errors.Is(res.err, os.ErrExist) {
			t.Fatalf("unexpected O_EXCL error: %v", res.err)
		}
	}
	if len(winners) != 1 {
		for _, f := range winners {
			_ = f.Close()
		}
		t.Fatalf("concurrent O_CREATE|O_EXCL winners = %d, want 1", len(winners))
	}
	if err := winners[0].Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVFSWriteOpenRevalidatesEntryAfterConcurrentUpload(t *testing.T) {
	v, b := newTestVFS(t, CacheModeOff, Capabilities{RangeReads: true, RandomWrites: true})
	b.files["stale-open.bin"] = []byte("abcd")
	openNamespace := v.writeOpenNamespaceEpoch()
	actual, staleEntry, err := v.lookup(v.ctx, "stale-open.bin")
	if err != nil {
		t.Fatal(err)
	}
	// Another writer appends data and uploads before this stale OpenFile
	// reaches acquireWrite. Its fileEpoch changes while namespaceEpoch does not.
	w, err := v.OpenFile("/stale-open.bin", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("abcdefgh"), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := v.acquireWrite(writeOpenRequest{
		rel:         actual,
		entry:       staleEntry,
		materialize: true,
		namespace:   openNamespace,
	})
	if err != nil {
		t.Fatalf("acquireWrite after concurrent upload: %v", err)
	}
	s.mu.Lock()
	tempPath := s.path
	s.mu.Unlock()
	if data, err := os.ReadFile(tempPath); err != nil || string(data) != "abcdefgh" {
		t.Fatalf("new session materialized stale bytes %q, %v; want abcdefgh", data, err)
	}
	if err := v.releaseWrite(s, true); err != nil {
		t.Fatalf("release session: %v", err)
	}
}

func TestVFSWriteOpenRetriesWhenDirectoryAppears(t *testing.T) {
	b := newMemBackend(Capabilities{RangeReads: true, RandomWrites: true})
	b.dirs["appeared-dir"] = true
	v, err := NewVFS(b, testEffective(CacheModeOff, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	_, err = v.acquireWrite(writeOpenRequest{
		rel:       "appeared-dir",
		create:    true,
		exclusive: true,
		namespace: v.writeOpenNamespaceEpoch(),
	})
	if !errors.Is(err, errWriteOpenStale) {
		t.Fatalf("acquireWrite on concurrently appeared directory = %v, want errWriteOpenStale", err)
	}
	// A retried OpenFile handles the directory normally and still enforces
	// O_EXCL for plain files.
	if _, err := v.OpenFile("/appeared-dir", os.O_CREATE|os.O_EXCL, 0o666); !errors.Is(err, os.ErrExist) {
		t.Fatalf("O_CREATE|O_EXCL on directory = %v, want ErrExist", err)
	}
}
