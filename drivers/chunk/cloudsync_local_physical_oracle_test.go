// Test-only CS interoperability oracle against the exact upstream native
// OpenList Local + Chunk drivers. No server, login, external remote or HTTP
// fallback; the generated owned scratch is retained for independent readback.
package chunk_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/OpenListTeam/OpenList/v4/drivers/chunk"
	_ "github.com/OpenListTeam/OpenList/v4/drivers/local"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

const partSize = 64 * 1024
const prefix = "[openlist_chunk]"
const suffix = ".jpg"

type fixture struct {
	ctx      context.Context
	root     string
	physical string
	chunk    driver.Driver
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func jstr(t *testing.T, v any) string {
	t.Helper()
	b, e := json.Marshal(v)
	must(t, e)
	return string(b)
}
func sha(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func md(data []byte) string  { h := md5.Sum(data); return hex.EncodeToString(h[:]) }
func sh(data []byte) string  { h := sha1.Sum(data); return hex.EncodeToString(h[:]) }
func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*17 + 11) % 251)
	}
	return b
}
func physicalWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	must(t, e)
	_, e = f.Write(data)
	must(t, e)
	must(t, f.Sync())
	must(t, f.Close())
}
func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	v, e := os.ReadFile(path)
	must(t, e)
	return v
}
func names(t *testing.T, p string) []string {
	t.Helper()
	es, e := os.ReadDir(p)
	must(t, e)
	list := make([]string, 0, len(es))
	for _, x := range es {
		list = append(list, x.Name())
	}
	sort.Strings(list)
	return list
}
func exactNames(t *testing.T, p string, want []string) {
	t.Helper()
	sort.Strings(want)
	got := names(t, p)
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("physical names got=%q want=%q", got, want)
	}
}
func setup(t *testing.T, largeOnly bool, seed func(*testing.T, string)) fixture {
	t.Helper()
	root, e := os.MkdirTemp(os.TempDir(), "cs-openlist-chunk-oracle-")
	must(t, e)
	canonical, e := filepath.EvalSymlinks(root)
	must(t, e)
	parent, e := filepath.EvalSymlinks(os.TempDir())
	must(t, e)
	if !filepath.IsAbs(canonical) || !strings.HasPrefix(filepath.Base(canonical), "cs-openlist-chunk-oracle-") || !strings.EqualFold(filepath.Dir(canonical), parent) {
		t.Fatal("unexpected scratch identity")
	}
	physical := filepath.Join(canonical, "physical")
	must(t, os.Mkdir(physical, 0700))
	cfg := filepath.Join(canonical, "config")
	must(t, os.Mkdir(cfg, 0700))
	if seed != nil {
		seed(t, physical)
	}
	// Exact native op test pattern: a process-local named in-memory SQLite DB.
	// Fresh config, no production data dir or configured storage.
	conf.Conf = conf.DefaultConfig(cfg)
	const dsn = "file:cs_chunk_local_fixture?mode=memory&cache=shared"
	g, e := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	must(t, e)
	sql, e := g.DB()
	must(t, e)
	sql.SetMaxOpenConns(1)
	db.Init(g)
	ctx := context.Background()
	_, e = op.CreateStorage(ctx, model.Storage{Driver: "Local", MountPath: "/cs-chunk-physical", Addition: jstr(t, map[string]any{
		"root_folder_path": physical, "thumbnail": false, "pdf_thumbnail": false, "directory_size": false, "thumb_cache_folder": "", "show_hidden": true, "mkdir_perm": "700",
	})})
	must(t, e)
	_, e = op.CreateStorage(ctx, model.Storage{Driver: "Chunk", MountPath: "/cs-chunk-logical", Addition: jstr(t, map[string]any{
		"remote_path": "/cs-chunk-physical", "part_size": partSize, "chunk_large_file_only": largeOnly, "chunk_prefix": prefix, "custom_ext": suffix, "store_hash": true, "num_list_workers": 1, "thumbnail": false, "show_hidden": true,
	})})
	must(t, e)
	d, e := op.GetStorageByMountPath("/cs-chunk-logical")
	must(t, e)
	if d.GetStorage().Driver != "Chunk" || len(op.GetAllStorages()) != 2 {
		t.Fatal("unexpected registered storage set")
	}
	// No t.TempDir cleanup: exact synthetic fixture retained for readback.
	t.Logf("CS_OPENLIST_CHUNK_OWNED_ROOT %s", canonical)
	return fixture{ctx: ctx, root: canonical, physical: physical, chunk: d}
}
func (f fixture) put(t *testing.T, name string, data []byte) {
	t.Helper()
	h := utils.NewHashInfoByMap(map[*utils.HashType]string{utils.MD5: md(data), utils.SHA1: sh(data)})
	s := &stream.FileStream{Ctx: f.ctx, Obj: &model.Object{Name: name, Size: int64(len(data)), Modified: time.Unix(1700000000, 0), HashInfo: h}, Reader: bytes.NewReader(data), Mimetype: "application/octet-stream"}
	must(t, op.Put(f.ctx, f.chunk, "/", s, func(float64) {}))
}
func (f fixture) get(t *testing.T, name string) model.Obj {
	t.Helper()
	o, e := op.Get(f.ctx, f.chunk, "/"+name)
	must(t, e)
	if o.IsDir() || o.GetName() != name {
		t.Fatalf("not logical file %q", name)
	}
	return o
}
func (f fixture) rangeRead(t *testing.T, name string, start, length int64) []byte {
	t.Helper()
	link, o, e := op.Link(f.ctx, f.chunk, "/"+name, model.LinkArgs{})
	must(t, e)
	if link == nil || link.RangeReader == nil || link.URL != "" || o.IsDir() {
		t.Fatal("nonlocal/invalid range link")
	}
	rc, e := link.RangeReader.RangeRead(f.ctx, http_range.Range{Start: start, Length: length})
	must(t, e)
	// Bound the oracle output (including possible upstream excess range bytes).
	got, e := io.ReadAll(io.LimitReader(rc, 3*partSize+1))
	must(t, e)
	must(t, rc.Close())
	must(t, link.Close())
	return got
}
func (f fixture) whole(t *testing.T, name string, data []byte) {
	t.Helper()
	o := f.get(t, name)
	if o.GetSize() != int64(len(data)) {
		t.Fatalf("logical size %s", name)
	}
	got := f.rangeRead(t, name, 0, -1)
	if !bytes.Equal(got, data) {
		t.Fatalf("whole readback %s bytes=%d/%d sha=%s/%s", name, len(got), len(data), sha(got), sha(data))
	}
	t.Logf("CS_OPENLIST_CHUNK_WHOLE %s bytes=%d sha256=%s", name, len(data), sha(got))
}
func logicalNames(t *testing.T, f fixture, want []string) {
	t.Helper()
	rows, e := op.List(f.ctx, f.chunk, "/", model.ListArgs{Refresh: true})
	must(t, e)
	got := []string{}
	for _, o := range rows {
		if o.IsDir() {
			t.Fatalf("unexpected logical directory %s", o.GetName())
		}
		got = append(got, o.GetName())
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("logical listing got=%q want=%q", got, want)
	}
}
func checkParts(t *testing.T, physical, name string, data []byte, count int) {
	t.Helper()
	d := filepath.Join(physical, prefix+name)
	es := []string{fmt.Sprintf("hash_md5_%s%s", md(data), suffix), fmt.Sprintf("hash_sha1_%s%s", sh(data), suffix)}
	for i := 0; i < count; i++ {
		es = append(es, fmt.Sprintf("%d%s", i, suffix))
	}
	exactNames(t, d, es)
	if !bytes.Equal(fileBytes(t, filepath.Join(d, fmt.Sprintf("hash_md5_%s%s", md(data), suffix))), []byte{0}) {
		t.Fatal("hash marker is not one zero byte")
	}
	if !bytes.Equal(fileBytes(t, filepath.Join(d, fmt.Sprintf("hash_sha1_%s%s", sh(data), suffix))), []byte{0}) {
		t.Fatal("hash marker SHA1 payload")
	}
	var whole []byte
	for i := 0; i < count; i++ {
		part := fileBytes(t, filepath.Join(d, fmt.Sprintf("%d%s", i, suffix)))
		offset := i * partSize
		end := offset + partSize
		if end > len(data) {
			end = len(data)
		}
		if !bytes.Equal(part, data[offset:end]) {
			t.Fatalf("part %d differs", i)
		}
		whole = append(whole, part...)
	}
	if !bytes.Equal(whole, data) {
		t.Fatal("manual concatenation differs")
	}
	t.Logf("CS_OPENLIST_CHUNK_PHYSICAL %s parts=%d sha256=%s", name, count, sha(whole))
}
func writeStandardGroup(t *testing.T, physical, name string, data []byte, omitIndex int) {
	t.Helper()
	d := filepath.Join(physical, prefix+name)
	must(t, os.Mkdir(d, 0700))
	physicalWrite(t, filepath.Join(d, fmt.Sprintf("hash_md5_%s%s", md(data), suffix)), []byte{0})
	physicalWrite(t, filepath.Join(d, fmt.Sprintf("hash_sha1_%s%s", sh(data), suffix)), []byte{0})
	for offset, i := 0, 0; offset < len(data); offset, i = offset+partSize, i+1 {
		if i == omitIndex {
			continue
		}
		end := offset + partSize
		if end > len(data) {
			end = len(data)
		}
		physicalWrite(t, filepath.Join(d, fmt.Sprintf("%d%s", i, suffix)), data[offset:end])
	}
}

func TestCloudSyncChunkLocalPhysicalWriteOracle(t *testing.T) {
	f := setup(t, true, nil)
	rows := []struct {
		name string
		data []byte
	}{{"empty.bin", payload(0)}, {"below.bin", payload(partSize - 1)}, {"equal.bin", payload(partSize)}, {"large.bin", payload(2*partSize + 17)}}
	for _, r := range rows {
		f.put(t, r.name, r.data)
		f.whole(t, r.name, r.data)
	}
	exactNames(t, f.physical, []string{"empty.bin", "below.bin", "equal.bin", prefix + "large.bin"})
	for _, r := range rows[:3] {
		if !bytes.Equal(fileBytes(t, filepath.Join(f.physical, r.name)), r.data) {
			t.Fatal("plain pass-through differs")
		}
	}
	checkParts(t, f.physical, "large.bin", rows[3].data, 3)
	logicalNames(t, f, []string{"empty.bin", "below.bin", "equal.bin", "large.bin"})
}

func TestCloudSyncChunkLocalAllEmptyOracle(t *testing.T) {
	f := setup(t, false, nil)
	data := payload(0)
	f.put(t, "empty.bin", data)
	f.whole(t, "empty.bin", data)
	exactNames(t, f.physical, []string{prefix + "empty.bin"})
	checkParts(t, f.physical, "empty.bin", data, 1)
}

func TestCloudSyncChunkLocalPhysicalReadOracle(t *testing.T) {
	data := payload(2*partSize + 17)
	f := setup(t, true, func(t *testing.T, p string) {
		writeStandardGroup(t, p, "from-cs.bin", data, -1)
		physicalWrite(t, filepath.Join(p, "plain.bin"), []byte("owned plain"))
		writeStandardGroup(t, p, "gap.bin", data, 1)
		writeStandardGroup(t, p, "tail.bin", data, 2)
	})
	f.whole(t, "from-cs.bin", data)
	f.whole(t, "plain.bin", []byte("owned plain"))
	checkParts(t, f.physical, "from-cs.bin", data, 3)
	// Missing middle shall not be admitted as a complete file. This is distinct
	// from a missing tail, which this standard layout cannot prove without an
	// independent extent/hash.
	o, e := op.Get(f.ctx, f.chunk, "/gap.bin")
	if e == nil && !o.IsDir() {
		t.Fatal("incomplete middle admitted as file")
	}
	// Actual upstream layout cannot infer a lost last part: observe the
	// exposed shorter prefix, not a successful complete-file integrity proof.
	tail := f.get(t, "tail.bin")
	if tail.GetSize() != 2*partSize {
		t.Fatalf("unexpected tail limitation size=%d", tail.GetSize())
	}
	prefixBytes := f.rangeRead(t, "tail.bin", 0, -1)
	if !bytes.Equal(prefixBytes, data[:2*partSize]) || sha(prefixBytes) == sha(data) {
		t.Fatal("unexpected missing-tail observation")
	}
	t.Logf("CS_OPENLIST_CHUNK_MISSING_TAIL_UNVERIFIED got=%d expected=%d", len(prefixBytes), len(data))
	if !bytes.Equal(fileBytes(t, filepath.Join(f.physical, prefix+"gap.bin", "2"+suffix)), data[2*partSize:]) {
		t.Fatal("foreign incomplete group changed")
	}
}

func TestCloudSyncChunkLocalRangeOracle(t *testing.T) {
	data := payload(2*partSize + 17)
	f := setup(t, true, func(t *testing.T, p string) { writeStandardGroup(t, p, "range.bin", data, -1) })
	for _, r := range []struct{ start, len, end int64 }{
		{partSize - 2, 5, partSize + 3},
		{partSize + 3, 2, partSize + 5}, // actual previous intra-part RED
		{2*partSize + 15, 2, 2*partSize + 17},
		{partSize, partSize, 2 * partSize},
		{2 * partSize, -1, int64(len(data))},
		{2*partSize + 15, 20, int64(len(data))},
		{2*partSize + 15, int64(1<<63 - 1), int64(len(data))},
		{int64(len(data)), 0, int64(len(data))},
		{int64(len(data)), -1, int64(len(data))},
		{0, 0, 0},
	} {
		got := f.rangeRead(t, "range.bin", r.start, r.len)
		want := data[int(r.start):int(r.end)]
		if !bytes.Equal(got, want) {
			t.Errorf("standard range mismatch start=%d len=%d actual=%d sha=%s expected=%s", r.start, r.len, len(got), sha(got), sha(want))
		}
	}
	for _, r := range []http_range.Range{{Start: -1, Length: 1}, {Start: int64(len(data)) + 1, Length: 0}, {Start: 0, Length: -2}} {
		link, _, err := op.Link(f.ctx, f.chunk, "/range.bin", model.LinkArgs{})
		must(t, err)
		rc, err := link.RangeReader.RangeRead(f.ctx, r)
		if rc != nil {
			must(t, rc.Close())
		}
		must(t, link.Close())
		if err == nil {
			t.Errorf("invalid logical range admitted: %+v", r)
		}
	}
}
