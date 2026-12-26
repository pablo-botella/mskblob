package msks3_test

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob/msks3"
)

// busy counts the parts a store is taking at the same time.
type busy struct {
	mu        sync.Mutex
	now, most int
	order     []string
}

// hook holds every part for a moment, so that those sent at once are seen together.
func (b *busy) hook(n int, w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Query().Get("partNumber")
	if p == "" {
		return false
	}
	b.mu.Lock()
	b.order = append(b.order, p)
	if b.now++; b.now > b.most {
		b.most = b.now
	}
	b.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	b.mu.Lock()
	b.now--
	b.mu.Unlock()
	return false
}

// With several parts at once the object is still the bytes given, the store is
// never asked for more at a time than was said, and the progress only grows.
func TestPartsAtOnce(t *testing.T) {
	const size, parts = 12345, 13
	data := randomBytes(size)
	for _, parallel := range []int{0, 1, 3, 8} {
		for _, kind := range []string{"Put", "Writer"} {
			b := &busy{}
			s := &store{data: []byte("what was there"), hook: b.hook}
			cfg := start(t, s)
			cfg.PartSize, cfg.Parallel = 1000, parallel
			var seen []int64
			cfg.Progress = func(stored, size int64) { seen = append(seen, stored) } // one goroutine at a time
			var etag string
			if kind == "Put" {
				var err error
				if etag, err = msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(data), size); err != nil {
					t.Fatalf("%s, %d at once: %v", kind, parallel, err)
				}
			} else {
				w, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				wrong := append(bytes.Repeat([]byte{0}, 300), data[300:]...)
				for off := 0; off < size; off += 333 {
					if _, err := w.Write(wrong[off:min(off+333, size)]); err != nil {
						t.Fatalf("%s, %d at once: %v", kind, parallel, err)
					}
				}
				if _, err := w.WriteAt(data[:300], 0); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatalf("%s, %d at once: %v", kind, parallel, err)
				}
				if etag = w.ETag(); w.Parts() != parts {
					t.Errorf("%s, %d at once: %d parts, want %d", kind, parallel, w.Parts(), parts)
				}
				if b.order[len(b.order)-1] != "1" {
					t.Errorf("%s, %d at once: parts went in the order %v: the first must go last", kind, parallel, b.order)
				}
			}
			if !bytes.Equal(s.data, data) || etag != s.etag || len(s.uploads) != 0 {
				t.Errorf("%s, %d at once: %d bytes stored, etag %s for %s, %d uploads left", kind, parallel, len(s.data), etag, s.etag, len(s.uploads))
			}
			if s.count() != 1+parts+1 {
				t.Errorf("%s, %d at once: %d requests, want %d", kind, parallel, s.count(), 1+parts+1)
			}
			if most := max(parallel, 1); b.most > most || parallel > 1 && b.most < 2 {
				t.Errorf("%s, %d at once: the store had %d parts at the same time", kind, parallel, b.most)
			}
			if !slices.IsSorted(seen) || seen[len(seen)-1] != size {
				t.Errorf("%s, %d at once: progress %v", kind, parallel, seen)
			}
		}
	}
}

// A part that fails among several gives the whole object up: nothing stays in the
// store and the object that was there is the one that remains.
func TestPartsAtOnceFail(t *testing.T) {
	data := randomBytes(12345)
	for _, kind := range []string{"Put", "Writer"} {
		s := &store{data: []byte("what was there")}
		s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("partNumber") != "5" {
				return false
			}
			w.WriteHeader(403)
			return true
		}
		cfg := start(t, s)
		cfg.PartSize, cfg.Parallel = 1000, 4
		var err error
		if kind == "Put" {
			_, err = msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(data), int64(len(data)))
		} else {
			w, e := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
			if e != nil {
				t.Fatal(e)
			}
			if _, err = w.Write(data); err == nil {
				err = w.Close()
			} else if w.Close() == nil {
				t.Errorf("%s: Close after a failed Write said nothing", kind)
			}
		}
		if err == nil || !strings.Contains(err.Error(), "part 5") {
			t.Errorf("%s: err = %v, want it to name part 5", kind, err)
		}
		s.mu.Lock()
		if len(s.uploads) != 0 || string(s.data) != "what was there" {
			t.Errorf("%s: %d uploads left, object %q", kind, len(s.uploads), s.data)
		}
		s.mu.Unlock()
	}
}

func TestPartsAtOnceRefused(t *testing.T) {
	cfg := start(t, &store{})
	cfg.Parallel = -1
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(nil), 0); err == nil {
		t.Error("Put took a negative number of parts at once")
	}
	if _, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0); err == nil {
		t.Error("Create took a negative number of parts at once")
	}
}
