package mskblob_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
)

// remote is a blob held somewhere that is not a local file: it counts what is
// asked of it, can be made to fail, and knows whether somebody closed it.
type remote struct {
	data   []byte
	reads  atomic.Int32
	fail   error
	closed atomic.Bool
}

func (r *remote) ReadAt(p []byte, off int64) (int, error) {
	r.reads.Add(1)
	if r.fail != nil {
		return 0, r.fail
	}
	return bytes.NewReader(r.data).ReadAt(p, off)
}

// Close makes remote an io.Closer, the kind of reader a careless Blob.Close
// would be tempted to close.
func (r *remote) Close() error {
	r.closed.Store(true)
	return nil
}

// remoteBlob writes a blob holding a dated nested blob and returns its path and
// its bytes.
func remoteBlob(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	child := filepath.Join(dir, "child.blob")
	if _, err := mskblob.Write(child, []mskblob.Item{
		mem("deep.txt", "/deep", "", "deep down", mskblob.Static),
	}, mskblob.Options{ID: "child-id", Time: time.Unix(1700000000, 0)}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "site.blob")
	if _, err := mskblob.Write(path, []mskblob.Item{
		mem("data.bin", "", "", rangeBody, mskblob.Static),
		mem("clip", "/clip", "video/mp4", strings.Repeat("v", 5000), mskblob.Static),
		mem("", "/tpl", "", "hello {{.}}", mskblob.HTMLTemplate),
		{Key: "/child", Src: child, RestType: mskblob.Mskblob | mskblob.Nomux},
	}, mskblob.Options{ID: "site-id", NoCase: true, Time: time.Unix(1800000000, 0)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, data
}

// A blob opened over a reader is the blob Open gives for the same bytes: header,
// entries, lookups, contents, nested blobs and serving.
func TestOpenReaderAtMatchesOpen(t *testing.T) {
	path, data := remoteBlob(t)
	fromFile, err := mskblob.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fromFile.Close()
	b, err := mskblob.OpenReaderAt(&remote{data: data}, int64(len(data)))
	if err != nil {
		t.Fatalf("OpenReaderAt: %v", err)
	}
	defer b.Close()

	if !reflect.DeepEqual(b.Header(), fromFile.Header()) {
		t.Errorf("Header = %+v, want %+v", b.Header(), fromFile.Header())
	}
	if !reflect.DeepEqual(b.Items(), fromFile.Items()) {
		t.Errorf("Items differ:\n%+v\n%+v", b.Items(), fromFile.Items())
	}
	for _, it := range fromFile.Items() {
		want, err := fromFile.Bytes(&it)
		if err != nil {
			t.Fatal(err)
		}
		got, err := b.Bytes(&it)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("Bytes(%s%s): %d bytes, %v; want %d", it.URL, it.Key, len(got), err, len(want))
		}
		streamed, err := io.ReadAll(b.Reader(&it))
		if err != nil || !bytes.Equal(streamed, want) {
			t.Errorf("Reader(%s%s): %d bytes, %v; want %d", it.URL, it.Key, len(streamed), err, len(want))
		}
	}
	// The blob folds case, over a reader as over a file.
	if b.GetByURL("DATA.BIN") == nil || b.GetByKey("/CLIP") == nil {
		t.Error("lookups do not fold case on a nocase blob opened over a reader")
	}

	// Nested, in place, through the same reader.
	child, err := b.LoadBlob("/child", "child-id")
	if err != nil {
		t.Fatalf("LoadBlob: %v", err)
	}
	if got, err := child.Bytes(child.GetByKey("/deep")); err != nil || string(got) != "deep down" {
		t.Errorf("nested entry = %q, %v", got, err)
	}
	if got := child.Header().Time; got.Unix() != 1700000000 {
		t.Errorf("nested blob time = %v", got)
	}

	// Served, whole and in parts.
	h := b.Handler("/", nil)
	if rec := do(h, http.MethodGet, "/data.bin"); rec.Code != http.StatusOK || rec.Body.String() != rangeBody {
		t.Errorf("GET = %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(h, http.MethodGet, "/clip", "Range", "bytes=4990-"); rec.Code != http.StatusPartialContent || rec.Body.String() != strings.Repeat("v", 10) {
		t.Errorf("range = %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

// Opening costs two reads — the header, then the whole index — and nothing of the
// data; an entry read whole is one read more, and a range touches only its part.
func TestOpenReaderAtReads(t *testing.T) {
	_, data := remoteBlob(t)
	r := &remote{data: data}
	b, err := mskblob.OpenReaderAt(r, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if n := r.reads.Load(); n != 2 {
		t.Errorf("opening made %d reads, want 2 (header, index)", n)
	}
	if _, err := b.Bytes(b.GetByKey("/clip")); err != nil {
		t.Fatal(err)
	}
	if n := r.reads.Load(); n != 3 {
		t.Errorf("after one Bytes: %d reads, want 3", n)
	}
	// Lookups and listings are in memory.
	b.GetByURL("data.bin")
	b.Items()
	b.Manifest()
	if n := r.reads.Load(); n != 3 {
		t.Errorf("lookups read from the origin: %d reads, want still 3", n)
	}
	// A 10-byte range of a 5000-byte entry asks the origin for about that much.
	limited := &sizeRecorder{remote: r}
	lb, err := mskblob.OpenReaderAt(limited, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer lb.Close()
	limited.asked.Store(0)
	if rec := do(lb.Handler("/", nil), http.MethodGet, "/clip", "Range", "bytes=100-109"); rec.Code != http.StatusPartialContent || rec.Body.Len() != 10 {
		t.Fatalf("range = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	if n := limited.asked.Load(); n != 10 {
		t.Errorf("a 10-byte range took %d bytes from the origin, want 10", n)
	}
}

// sizeRecorder adds up the bytes delivered by the reader it wraps.
type sizeRecorder struct {
	*remote
	asked atomic.Int64
}

func (s *sizeRecorder) ReadAt(p []byte, off int64) (int, error) {
	n, err := s.remote.ReadAt(p, off)
	s.asked.Add(int64(n))
	return n, err
}

// The reader is the caller's: Close ends the blob — and whatever is nested in it —
// without closing what it was given.
func TestOpenReaderAtCloseLeavesTheReader(t *testing.T) {
	_, data := remoteBlob(t)
	r := &remote{data: data}
	b, err := mskblob.OpenReaderAt(r, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	child, err := b.OpenBlob("/child")
	if err != nil {
		t.Fatal(err)
	}
	it, deep := b.GetByURL("data.bin"), child.GetByKey("/deep")
	if err := child.Close(); err != nil { // a nested blob owns nothing
		t.Fatal(err)
	}
	if _, err := b.Bytes(it); err != nil {
		t.Fatalf("closing a nested blob ended its parent: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil { // twice is fine
		t.Fatal(err)
	}
	if r.closed.Load() {
		t.Error("Close closed the reader it was given")
	}
	before := r.reads.Load()
	if _, err := b.Bytes(it); !errors.Is(err, mskblob.ErrClosed) {
		t.Errorf("read after Close: %v, want ErrClosed", err)
	}
	if _, err := child.Bytes(deep); !errors.Is(err, mskblob.ErrClosed) {
		t.Errorf("nested read after Close: %v, want ErrClosed", err)
	}
	if _, err := io.ReadAll(b.Reader(it)); !errors.Is(err, mskblob.ErrClosed) {
		t.Errorf("stream after Close: %v, want ErrClosed", err)
	}
	if r.reads.Load() != before {
		t.Error("a closed blob still read from its origin")
	}
	// The reader itself is still good for another blob.
	again, err := mskblob.OpenReaderAt(r, int64(len(data)))
	if err != nil {
		t.Fatalf("reopening over the same reader: %v", err)
	}
	again.Close()
}

// What is not a blob, or not all of one, is refused — and an origin that fails
// says so through the blob.
func TestOpenReaderAtRejects(t *testing.T) {
	_, data := remoteBlob(t)
	size := int64(len(data))
	if _, err := mskblob.OpenReaderAt(nil, size); err == nil {
		t.Error("a nil reader was accepted")
	}
	for _, n := range []int64{-1, 0, 127} {
		r := &remote{data: data}
		if _, err := mskblob.OpenReaderAt(r, n); err == nil || !strings.Contains(err.Error(), "too short") {
			t.Errorf("size %d: err = %v, want a refusal for being too short", n, err)
		}
		if r.reads.Load() != 0 {
			t.Errorf("size %d: the origin was read before the size was checked", n)
		}
	}
	// A size that stops before the data does: the header says more than there is.
	if _, err := mskblob.OpenReaderAt(&remote{data: data}, 128); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("a blob cut at its header: err = %v, want truncated", err)
	}
	junk := bytes.Repeat([]byte("not a blob. "), 40)
	if _, err := mskblob.OpenReaderAt(bytes.NewReader(junk), int64(len(junk))); err == nil || !strings.Contains(err.Error(), "magic") {
		t.Errorf("junk: err = %v, want bad magic", err)
	}
	// A header claiming an index of gigabytes over a few bytes is not believed.
	huge := append([]byte(nil), data[:200]...)
	copy(huge[16:20], []byte{0xff, 0xff, 0xff, 0xff})
	if _, err := mskblob.OpenReaderAt(bytes.NewReader(huge), int64(len(huge))); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("a data offset past the end: err = %v, want truncated", err)
	}

	down := errors.New("origin is down")
	if _, err := mskblob.OpenReaderAt(&remote{data: data, fail: down}, size); !errors.Is(err, down) {
		t.Errorf("failing origin on open: err = %v, want it to wrap the origin's", err)
	}
	r := &remote{data: data}
	b, err := mskblob.OpenReaderAt(r, size)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	r.fail = down
	if _, err := b.Bytes(b.GetByURL("data.bin")); !errors.Is(err, down) {
		t.Errorf("failing origin on read: err = %v, want the origin's", err)
	}
	if rec := do(b.Handler("/", nil), http.MethodGet, "/data.bin"); rec.Body.String() == rangeBody {
		t.Error("an entry was served whole from an origin that fails")
	}
}

// LoadReaderAt is OpenReaderAt with the guid checked, like Load.
func TestLoadReaderAt(t *testing.T) {
	_, data := remoteBlob(t)
	for _, id := range []string{"", "site-id"} {
		b, err := mskblob.LoadReaderAt(bytes.NewReader(data), int64(len(data)), id)
		if err != nil {
			t.Fatalf("LoadReaderAt(%q): %v", id, err)
		}
		b.Close()
	}
	if _, err := mskblob.LoadReaderAt(bytes.NewReader(data), int64(len(data)), "another-id"); err == nil || !strings.Contains(err.Error(), "id mismatch") {
		t.Errorf("wrong id: err = %v, want id mismatch", err)
	}
}
