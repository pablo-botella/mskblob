package msks3_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/msks3"
)

// An object written as it is made ends up being the bytes written, with its
// beginning as it was rewritten last, whatever the number of parts.
func TestWriter(t *testing.T) {
	for _, c := range []struct{ size, requests int }{
		{0, 1},
		{700, 1},          // fits in one request
		{1000, 1},         // exactly a part
		{1001, 1 + 2 + 1}, // start, two parts, finish
		{5000, 1 + 5 + 1}, // no empty part at the end
		{12345, 1 + 13 + 1},
	} {
		data := randomBytes(c.size)
		s := &store{data: []byte("what was there")}
		var order []string
		s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
			if p := r.URL.Query().Get("partNumber"); p != "" {
				order = append(order, p)
			}
			return false
		}
		cfg := start(t, s)
		cfg.PartSize = 1000
		var seen []int64
		cfg.Progress = func(stored, size int64) { seen = append(seen, stored) }
		w, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Written in pieces of an odd size, with a wrong beginning put right at the end.
		head := min(c.size, 300)
		wrong := append(bytes.Repeat([]byte{0}, head), data[head:]...)
		for off := 0; off < len(wrong); off += 333 {
			if _, err := w.Write(wrong[off:min(off+333, len(wrong))]); err != nil {
				t.Fatalf("size %d: %v", c.size, err)
			}
		}
		if string(s.data) != "what was there" {
			t.Errorf("size %d: the object changed before Close", c.size)
		}
		if _, err := w.WriteAt(data[:head], 0); err != nil {
			t.Fatalf("size %d: %v", c.size, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("size %d: %v", c.size, err)
		}
		if !bytes.Equal(s.data, data) || w.ETag() != s.etag || len(s.uploads) != 0 || w.Size() != int64(c.size) {
			t.Errorf("size %d: %d bytes stored, etag %s for %s, %d uploads left", c.size, len(s.data), w.ETag(), s.etag, len(s.uploads))
		}
		if s.count() != c.requests {
			t.Errorf("size %d: %d requests, want %d", c.size, s.count(), c.requests)
		}
		if len(order) > 0 && order[len(order)-1] != "1" {
			t.Errorf("size %d: parts went in the order %v: the first must go last", c.size, order)
		}
		if !slices.IsSorted(seen) || seen[len(seen)-1] != int64(c.size) {
			t.Errorf("size %d: progress %v", c.size, seen)
		}
		if err := w.Close(); err != nil || w.Abort() != nil || s.count() != c.requests {
			t.Errorf("size %d: closing again did something", c.size)
		}
		if _, err := w.Write([]byte("more")); err == nil {
			t.Errorf("size %d: a closed object took more", c.size)
		}
	}
}

// Only the first part can be written again, and it is made to hold what will be.
func TestWriterRewrites(t *testing.T) {
	s := &store{}
	cfg := start(t, s)
	cfg.PartSize = 1000
	w, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(randomBytes(2500))
	for _, at := range []int64{-1, 990, 1000, 2400} {
		if _, err := w.WriteAt(make([]byte, 20), at); err == nil {
			t.Errorf("rewrote 20 bytes at %d, past the first part", at)
		}
	}
	if _, err := w.WriteAt(make([]byte, 20), 980); err != nil {
		t.Error(err)
	}
	if err := w.Abort(); err != nil || len(s.uploads) != 0 || s.data != nil {
		t.Errorf("Abort: %v, %d uploads left, %d bytes stored", err, len(s.uploads), len(s.data))
	}

	// A head larger than a part makes the parts larger: here the whole object fits.
	s = &store{}
	cfg = start(t, s)
	cfg.PartSize = 1000
	w, err = msks3.Create(context.Background(), cfg, "bucket", "site.blob", 2500, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(randomBytes(3000))
	if _, err := w.WriteAt(make([]byte, 100), 2400); err != nil {
		t.Error(err)
	}
	if err := w.Close(); err != nil || s.count() != 1 {
		t.Errorf("Close: %v, %d requests", err, s.count())
	}
}

// Whatever ends it half way, its parts are discarded and the object stays.
func TestWriterFails(t *testing.T) {
	for _, c := range []struct {
		name string
		want string
		hook func(cancel func(), w http.ResponseWriter, r *http.Request) bool
	}{
		{"a part refused", "part 3", func(_ func(), w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("partNumber") != "3" {
				return false
			}
			w.WriteHeader(403)
			return true
		}},
		{"the first part refused", "part 1", func(_ func(), w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("partNumber") != "1" {
				return false
			}
			w.WriteHeader(403)
			return true
		}},
		{"cancelled", context.Canceled.Error(), func(cancel func(), w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("partNumber") == "2" {
				cancel()
			}
			return false
		}},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		s := &store{data: []byte("what was there")}
		s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool { return c.hook(cancel, w, r) }
		cfg := start(t, s)
		cfg.PartSize = 1000
		w, err := msks3.Create(ctx, cfg, "bucket", "site.blob", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = w.Write(randomBytes(5000))
		if err == nil {
			err = w.Close()
		} else if again := w.Close(); again == nil {
			t.Errorf("%s: Close after a failed Write said nothing", c.name)
		}
		cancel()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if c.name == "cancelled" && !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled: %v is not context.Canceled", err)
		}
		s.mu.Lock()
		if len(s.uploads) != 0 || string(s.data) != "what was there" {
			t.Errorf("%s: %d uploads left, object %q", c.name, len(s.uploads), s.data)
		}
		s.mu.Unlock()
	}
}

// A blob written straight to a store is, byte for byte, the one written to a file,
// and it is read back from there.
func TestBlobWrittenToAStore(t *testing.T) {
	big := randomBytes(40000)
	items := func() []mskblob.Item {
		return []mskblob.Item{
			{URL: "b.bin", Key: "/b", Content: bytes.NewReader(big)},
			{URL: "a.txt", Key: "/a", Mime: "text/plain", Content: strings.NewReader("hello")},
			{URL: "empty", Content: strings.NewReader("")},
		}
	}
	opts := mskblob.Options{ID: "the-id", NoCase: true}
	file := t.TempDir() + "/site.blob"
	if _, err := mskblob.Write(file, items(), opts); err != nil {
		t.Fatal(err)
	}
	s := &store{}
	cfg := start(t, s)
	cfg.PartSize = 7000
	w, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", mskblob.HeadSize(items()), 0)
	if err != nil {
		t.Fatal(err)
	}
	h, err := mskblob.WriteTo(w, items(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.data, mustRead(t, file)) {
		t.Fatal("the blob in the store is not the one written to a file")
	}
	want, err := mskblob.ReadHeader(file)
	if err != nil {
		t.Fatal(err)
	}
	if h != want {
		t.Errorf("WriteTo's header is %+v, the file's %+v", h, want)
	}
	o, err := msks3.Open(cfg, "bucket", "site.blob")
	if err != nil {
		t.Fatal(err)
	}
	b, err := mskblob.OpenReaderAt(o, o.Size())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if got := b.Header(); got != want {
		t.Errorf("read back, the header is %+v, want %+v", got, want)
	}
}
