package msks3_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob/msks3"
)

// partTag is the ETag a store gives a part: the MD5 of its bytes.
func partTag(body []byte) string { return fmt.Sprintf(`"%x"`, md5.Sum(body)) }

// multipart answers the requests of an upload in parts; false = r is not one.
func (s *store) multipart(w http.ResponseWriter, r *http.Request, body []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	id := q.Get("uploadId")
	if r.Method == http.MethodPost && q.Has("uploads") {
		if s.uploads == nil {
			s.uploads = map[string]map[int][]byte{}
		}
		id = fmt.Sprintf("2~up/load+%d=", len(s.requests)) // to be escaped in a query
		s.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, `<?xml version="1.0"?><InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
		return true
	}
	if id == "" {
		return false
	}
	parts, ok := s.uploads[id]
	if !ok {
		w.WriteHeader(404)
		io.WriteString(w, `<Error><Code>NoSuchUpload</Code></Error>`)
		return true
	}
	switch r.Method {
	case http.MethodPut:
		n, _ := strconv.Atoi(q.Get("partNumber"))
		parts[n] = body
		w.Header().Set("ETag", partTag(body))
	case http.MethodGet: // the parts it has, five at a time
		after, _ := strconv.Atoi(q.Get("part-number-marker"))
		var numbers []int
		for n := range parts {
			if n > after {
				numbers = append(numbers, n)
			}
		}
		slices.Sort(numbers)
		more := len(numbers) > 5
		if more {
			numbers = numbers[:5]
		}
		fmt.Fprintf(w, `<?xml version="1.0"?><ListPartsResult><IsTruncated>%t</IsTruncated>`, more)
		for _, n := range numbers {
			fmt.Fprintf(w, `<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><Size>%d</Size></Part>`, n, strings.ReplaceAll(partTag(parts[n]), `"`, "&quot;"), len(parts[n]))
		}
		if more {
			fmt.Fprintf(w, `<NextPartNumberMarker>%d</NextPartNumberMarker>`, numbers[len(numbers)-1])
		}
		io.WriteString(w, `</ListPartsResult>`)
	case http.MethodDelete:
		delete(s.uploads, id)
		w.WriteHeader(204)
	case http.MethodPost:
		var doc struct {
			Part []struct {
				PartNumber int
				ETag       string
			}
		}
		if err := xml.Unmarshal(body, &doc); err != nil || len(doc.Part) > len(parts) {
			w.WriteHeader(400)
			return true
		}
		var whole []byte
		for i, p := range doc.Part {
			if p.PartNumber != i+1 || p.ETag != partTag(parts[p.PartNumber]) {
				w.WriteHeader(400)
				return true
			}
			whole = append(whole, parts[p.PartNumber]...)
		}
		s.data, s.etag = whole, fmt.Sprintf(`"whole-%d"`, len(parts))
		delete(s.uploads, id)
		// Blanks come first while a store works on it.
		fmt.Fprintf(w, "  \n<?xml version=\"1.0\"?>\n<CompleteMultipartUploadResult><ETag>&quot;whole-%d&quot;</ETag></CompleteMultipartUploadResult>", len(parts))
	}
	return true
}

func TestPutInParts(t *testing.T) {
	for _, c := range []struct{ size, requests int }{
		{1000, 1},         // fits in one
		{1001, 1 + 2 + 1}, // start, two parts, finish
		{5000, 1 + 5 + 1}, // no empty part at the end
		{12345, 1 + 13 + 1},
	} {
		data := randomBytes(c.size)
		s := &store{}
		cfg := start(t, s)
		cfg.PartSize = 1000
		var seen []int64
		cfg.Progress = func(stored, size int64) {
			if size != int64(c.size) {
				t.Errorf("size %d reported as %d", c.size, size)
			}
			seen = append(seen, stored)
		}
		etag, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(data), int64(c.size))
		if err != nil {
			t.Fatalf("size %d: %v", c.size, err)
		}
		if !bytes.Equal(s.data, data) || etag != s.etag || len(s.uploads) != 0 {
			t.Errorf("size %d: %d bytes stored, etag %s for %s, %d uploads left", c.size, len(s.data), etag, s.etag, len(s.uploads))
		}
		if s.count() != c.requests {
			t.Errorf("size %d: %d requests, want %d", c.size, s.count(), c.requests)
		}
		if !slices.IsSorted(seen) || seen[len(seen)-1] != int64(c.size) {
			t.Errorf("size %d: progress %v", c.size, seen)
		}
	}
}

// Only the part that failed is sent again.
func TestPutPartRetried(t *testing.T) {
	data := randomBytes(5000)
	s := &store{}
	s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 4 { // the third part
			w.WriteHeader(503)
		}
		return n == 4
	}
	cfg := start(t, s)
	cfg.PartSize = 1000
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", bytes.NewReader(data), 5000); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.data, data) || s.count() != 1+5+1+1 {
		t.Errorf("%d requests, %d bytes stored", s.count(), len(s.data))
	}
}

// Whatever ends an upload half way, its parts are discarded and the object stays.
func TestPutInPartsFails(t *testing.T) {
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
		{"the end fails inside a 200", "EntityTooSmall", func(_ func(), w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPost || r.URL.Query().Has("uploads") {
				return false
			}
			io.WriteString(w, "\n<Error><Code>EntityTooSmall</Code><Message>m</Message></Error>")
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
		_, err := msks3.Put(ctx, cfg, "bucket", "site.blob", bytes.NewReader(randomBytes(5000)), 5000)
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

// A huge object gets larger parts, so that there are never more than 10000. Only the
// first request is let through: the size of the first part tells.
func TestPutPartsOfAHugeObject(t *testing.T) {
	const size = 1 << 40 // 1 TiB, at 16 MiB it would be 65536 parts
	stop := errors.New("enough")
	r := &measuring{stop: stop}
	s := &store{}
	cfg := start(t, s)
	cfg.PartSize = 16 << 20
	if _, err := msks3.Put(context.Background(), cfg, "bucket", "site.blob", r, size); !errors.Is(err, stop) {
		t.Fatalf("err = %v", err)
	}
	if len(s.uploads) != 0 {
		t.Error("the upload was left open")
	}
	if part := int64(105 << 20); r.last != part { // 1 TiB / 10000, rounded up to a MiB
		t.Errorf("the first part is %d bytes, want %d", r.last, part)
	}
}

// measuring gives zeros for the first part and fails as soon as the second is asked
// for, remembering where it began.
type measuring struct {
	max, last int64
	stop      error
}

func (m *measuring) ReadAt(p []byte, off int64) (int, error) {
	if off < m.max && off == 0 { // the first part is read again, to be sent: refuse
		m.last = m.max
		return 0, m.stop
	}
	clear(p)
	m.max = max(m.max, off+int64(len(p)))
	return len(p), nil
}
