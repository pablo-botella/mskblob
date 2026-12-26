package msks3_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob/msks3"
)

// untouchable is a reader that must not be read.
type untouchable struct{ t *testing.T }

func (u untouchable) ReadAt(p []byte, off int64) (int, error) {
	u.t.Error("it was read")
	return 0, io.EOF
}

// What is stored is what is read back, whatever its size, and replaces what was there.
func TestPut(t *testing.T) {
	s := &store{}
	cfg := start(t, s)
	for _, size := range []int{300000, 1, 5 << 20} {
		data := randomBytes(size)
		etag, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(data), int64(size))
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		o, err := msks3.Open(cfg, "bucket", "site.blob")
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if o.ETag() != etag || o.Size() != int64(size) {
			t.Errorf("size %d: stored %s, opened %s of %d bytes", size, etag, o.ETag(), o.Size())
		}
		got, err := io.ReadAll(io.NewSectionReader(o, 0, o.Size()))
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("size %d: read back something else: %v", size, err)
		}
	}
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", strings.NewReader(""), 0); err != nil || len(s.data) != 0 {
		t.Errorf("an empty object: %v", err)
	}
}

// An object opened before it was replaced is not mixed with the new one.
func TestPutWhileOpen(t *testing.T) {
	s := &store{data: randomBytes(5000)}
	cfg := start(t, s)
	cfg.BlockSize = 1000
	o, err := msks3.Open(cfg, "bucket", "site.blob")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", strings.NewReader("new"), 3); err != nil {
		t.Fatal(err)
	}
	if _, err := o.ReadAt(make([]byte, 10), 3000); !errors.Is(err, msks3.ErrChanged) {
		t.Errorf("err = %v, want ErrChanged", err)
	}
}

func TestPutRetries(t *testing.T) {
	data := randomBytes(100000)
	s := &store{}
	s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n < 3 { // refused after taking part of it: it has to be sent again from the start
			io.CopyN(io.Discard, r.Body, 5000)
			w.WriteHeader(503)
		}
		return n < 3
	}
	cfg := start(t, s)
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.data, data) || s.count() != 3 {
		t.Errorf("%d requests, %d bytes stored", s.count(), len(s.data))
	}
}

func TestPutErrors(t *testing.T) {
	s := &store{data: []byte("what was there")}
	cfg := start(t, s)
	wrong := cfg
	wrong.SecretKey = "nope"
	var e *msks3.Error
	if _, err := msks3.Put(context.Background(), wrong, "bucket", "site.blob", strings.NewReader("x"), 1); !errors.As(err, &e) || e.Status != 403 || e.Code != "SignatureDoesNotMatch" {
		t.Errorf("wrong secret: %v", err)
	}
	if s.count() != 1 {
		t.Errorf("a refusal was tried %d times", s.count())
	}
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", strings.NewReader("short"), 10); err == nil {
		t.Error("a reader shorter than its size was stored")
	}
	for _, size := range []int64{-1, 5<<40 + 1} {
		if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", untouchable{t}, size); err == nil {
			t.Errorf("size %d was accepted", size)
		}
	}
	if string(s.data) != "what was there" {
		t.Errorf("a failed upload changed the object: %q", s.data)
	}
}
