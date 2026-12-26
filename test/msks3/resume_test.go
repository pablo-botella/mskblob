package msks3_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/pablo-botella/mskblob/msks3"
)

// partsSent counts the parts a store is sent, and refuses one of them.
type partsSent struct {
	refuse string
	sent   []string
}

func (p *partsSent) hook(n int, w http.ResponseWriter, r *http.Request) bool {
	part := r.URL.Query().Get("partNumber")
	if part == "" || r.Method != http.MethodPut {
		return false
	}
	if part == p.refuse {
		w.WriteHeader(403)
		return true
	}
	p.sent = append(p.sent, part)
	return false
}

// An upload that was cut is gone on with: the parts the store has are not sent
// again, unless what they hold is no longer what is written.
func TestWriterResumes(t *testing.T) {
	const size, parts = 12345, 13
	data := randomBytes(size)
	changed := bytes.Clone(data)
	changed[3500]++ // in part 4
	for _, c := range []struct {
		name     string
		again    []byte
		parallel int
		forget   bool // the store no longer knows the upload
		sent     int
		resumed  int
	}{
		{"the same bytes", data, 1, false, parts - 5, 5}, // 2 to 6 were there
		{"the same bytes, several at once", data, 4, false, parts - 5, 5},
		{"a part that changed", changed, 1, false, parts - 4, 4},
		{"an upload the store forgot", data, 1, true, parts, 0},
	} {
		p := &partsSent{refuse: "7"}
		s := &store{data: []byte("what was there"), hook: p.hook}
		cfg := start(t, s)
		cfg.PartSize = 1000
		var kept []string
		cfg.Resume = &msks3.Resume{Began: func(id string) error { kept = append(kept, id); return nil }}
		w, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err == nil {
			err = w.Close()
		}
		if err == nil || w.Abort() != nil {
			t.Fatalf("%s: the part refused went unnoticed", c.name)
		}
		s.mu.Lock()
		left := len(s.uploads)
		if c.forget {
			s.uploads = nil
		}
		s.mu.Unlock()
		if left != 1 || len(kept) != 1 || string(s.data) != "what was there" {
			t.Fatalf("%s: %d uploads left and %d ids told after the failure, object %q", c.name, left, len(kept), s.data)
		}

		// Again, with the id that was kept.
		p.refuse, p.sent = "", nil
		cfg.Parallel = c.parallel
		cfg.Resume = &msks3.Resume{UploadID: kept[0], Began: func(id string) error { kept = append(kept, id); return nil }}
		w, err = msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if _, err := w.Write(c.again); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !bytes.Equal(s.data, c.again) || len(s.uploads) != 0 || w.Parts() != parts {
			t.Errorf("%s: %d bytes stored, %d uploads left, %d parts", c.name, len(s.data), len(s.uploads), w.Parts())
		}
		if len(p.sent) != c.sent || w.Resumed() != c.resumed {
			t.Errorf("%s: %d parts sent and %d spared, want %d and %d (sent %v)", c.name, len(p.sent), w.Resumed(), c.sent, c.resumed, p.sent)
		}
		if told := len(kept) - 1; told != 0 && !c.forget || told != 1 && c.forget {
			t.Errorf("%s: %d more ids told", c.name, told)
		}
	}
}

// An id that cannot be kept gives the object up, and the upload just begun with it.
func TestWriterResumeNotKept(t *testing.T) {
	s := &store{data: []byte("what was there")}
	cfg := start(t, s)
	cfg.PartSize = 1000
	lost := errors.New("nowhere to keep it")
	cfg.Resume = &msks3.Resume{Began: func(string) error { return lost }}
	w, err := msks3.Create(context.Background(), cfg, "bucket", "site.blob", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(randomBytes(5000)); err == nil {
		err = w.Close()
	}
	if !errors.Is(err, lost) || len(s.uploads) != 0 {
		t.Errorf("err = %v, %d uploads left", err, len(s.uploads))
	}
}
