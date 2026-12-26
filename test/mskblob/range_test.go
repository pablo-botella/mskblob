package mskblob_test

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
)

const rangeBody = "0123456789abcdefghijklmnopqrstuvwxyz" // 36 bytes

// do sends one request to h, with the given headers as name, value pairs.
func do(h http.Handler, method, path string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// rangeBlob is a blob with one entry to cut ranges from, one without an
// extension, and an empty one.
func rangeBlob(t *testing.T) *mskblob.Blob {
	t.Helper()
	b, _ := mimeBlob(t,
		mem("data.bin", "", "", rangeBody, mskblob.Static),
		mem("clip", "", "video/mp4", rangeBody, mskblob.Static),
		mem("empty.css", "", "", "", mskblob.Static),
	)
	return b
}

// A whole entry is served as before, and now says how long it is and that it
// can be asked for in parts.
func TestHandlerFullResponse(t *testing.T) {
	h := rangeBlob(t).Handler("/", nil)
	rec := do(h, http.MethodGet, "/data.bin")
	if rec.Code != http.StatusOK || rec.Body.String() != rangeBody {
		t.Fatalf("GET = %d %q", rec.Code, rec.Body.String())
	}
	for name, want := range map[string]string{
		"Content-Length": strconv.Itoa(len(rangeBody)),
		"Accept-Ranges":  "bytes",
		"Content-Type":   "application/octet-stream",
		"Last-Modified":  "", // never sent on its own
	} {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if rec.Header().Get("ETag") == "" {
		t.Error("no ETag")
	}
	// An empty entry is a 200 with nothing in it.
	if rec := do(h, http.MethodGet, "/empty.css"); rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Errorf("GET empty = %d, %d bytes, %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Type"))
	}
}

// Range gives the part asked for, with the entry's own type: the declared one
// or the one by extension, never one guessed from the bytes.
func TestHandlerServesRanges(t *testing.T) {
	h := rangeBlob(t).Handler("/", nil)
	n := len(rangeBody)
	for _, c := range []struct {
		path, rng, body, contentRange, ct string
	}{
		{"/data.bin", "bytes=0-0", "0", "bytes 0-0/36", "application/octet-stream"},
		{"/data.bin", "bytes=2-5", "2345", "bytes 2-5/36", "application/octet-stream"},
		{"/data.bin", "bytes=10-", rangeBody[10:], "bytes 10-35/36", "application/octet-stream"},
		{"/data.bin", "bytes=-3", "xyz", "bytes 33-35/36", "application/octet-stream"},
		{"/data.bin", "bytes=30-999", rangeBody[30:], "bytes 30-35/36", "application/octet-stream"}, // clipped to the entry
		{"/clip", "bytes=4-7", "4567", "bytes 4-7/36", "video/mp4"},
	} {
		rec := do(h, http.MethodGet, c.path, "Range", c.rng)
		if rec.Code != http.StatusPartialContent {
			t.Errorf("%s %s = %d, want 206", c.path, c.rng, rec.Code)
			continue
		}
		if got := rec.Body.String(); got != c.body {
			t.Errorf("%s %s body = %q, want %q", c.path, c.rng, got, c.body)
		}
		if got := rec.Header().Get("Content-Range"); got != c.contentRange {
			t.Errorf("%s %s Content-Range = %q, want %q", c.path, c.rng, got, c.contentRange)
		}
		if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(c.body)) {
			t.Errorf("%s %s Content-Length = %q, want %d", c.path, c.rng, got, len(c.body))
		}
		if got := rec.Header().Get("Content-Type"); got != c.ct {
			t.Errorf("%s %s Content-Type = %q, want %q", c.path, c.rng, got, c.ct)
		}
	}

	// Past the end: 416, saying how long the entry is.
	rec := do(h, http.MethodGet, "/data.bin", "Range", "bytes=36-")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable || rec.Header().Get("Content-Range") != "bytes */36" {
		t.Errorf("range past the end = %d, Content-Range %q", rec.Code, rec.Header().Get("Content-Range"))
	}

	// A download cut short and resumed gives the entry, whatever the cut.
	for cut := 1; cut < n; cut += 7 {
		first := do(h, http.MethodGet, "/data.bin", "Range", "bytes=0-"+strconv.Itoa(cut-1))
		rest := do(h, http.MethodGet, "/data.bin", "Range", "bytes="+strconv.Itoa(cut)+"-", "If-Range", first.Header().Get("ETag"))
		if rest.Code != http.StatusPartialContent || first.Body.String()+rest.Body.String() != rangeBody {
			t.Errorf("resume at %d: %d, %q + %q", cut, rest.Code, first.Body.String(), rest.Body.String())
		}
	}
}

// Several ranges in one request come back as multipart/byteranges, each part
// with the entry's type.
func TestHandlerServesSeveralRanges(t *testing.T) {
	h := rangeBlob(t).Handler("/", nil)
	rec := do(h, http.MethodGet, "/clip", "Range", "bytes=0-1,10-12")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	mt, params, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	if err != nil || mt != "multipart/byteranges" {
		t.Fatalf("Content-Type = %q (%v), want multipart/byteranges", rec.Header().Get("Content-Type"), err)
	}
	mr := multipart.NewReader(rec.Body, params["boundary"])
	want := []struct{ body, contentRange string }{{"01", "bytes 0-1/36"}, {"abc", "bytes 10-12/36"}}
	for i, w := range want {
		part, err := mr.NextPart()
		if err != nil {
			t.Fatalf("part %d: %v", i, err)
		}
		body, _ := io.ReadAll(part)
		if string(body) != w.body || part.Header.Get("Content-Range") != w.contentRange || part.Header.Get("Content-Type") != "video/mp4" {
			t.Errorf("part %d = %q, %q, %q", i, body, part.Header.Get("Content-Range"), part.Header.Get("Content-Type"))
		}
	}
	if _, err := mr.NextPart(); err != io.EOF {
		t.Errorf("more than two parts (%v)", err)
	}
}

// HEAD answers like GET without the body.
func TestHandlerHead(t *testing.T) {
	h := rangeBlob(t).Handler("/", nil)
	rec := do(h, http.MethodHead, "/clip")
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d, %d body bytes", rec.Code, rec.Body.Len())
	}
	if cl, ct := rec.Header().Get("Content-Length"), rec.Header().Get("Content-Type"); cl != "36" || ct != "video/mp4" {
		t.Errorf("HEAD Content-Length = %q, Content-Type = %q", cl, ct)
	}
	if rec := do(h, http.MethodHead, "/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("HEAD of an absent url = %d", rec.Code)
	}
}

// The ETag validates as it did — and now also decides whether a range still
// applies: If-Range with a tag that is no longer the entry's gets the whole of it.
func TestHandlerConditionals(t *testing.T) {
	h := rangeBlob(t).Handler("/", nil)
	etag := do(h, http.MethodGet, "/data.bin").Header().Get("ETag")

	rec := do(h, http.MethodGet, "/data.bin", "If-None-Match", etag)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Errorf("If-None-Match = %d, %d body bytes", rec.Code, rec.Body.Len())
	}
	if rec.Header().Get("ETag") != etag {
		t.Errorf("304 ETag = %q, want %q", rec.Header().Get("ETag"), etag)
	}
	// Among several tags, and the wildcard.
	for _, inm := range []string{`"nope", ` + etag, "*"} {
		if rec := do(h, http.MethodGet, "/data.bin", "If-None-Match", inm); rec.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %s = %d, want 304", inm, rec.Code)
		}
	}
	if rec := do(h, http.MethodGet, "/data.bin", "If-None-Match", `"nope"`); rec.Code != http.StatusOK || rec.Body.String() != rangeBody {
		t.Errorf("If-None-Match with another tag = %d", rec.Code)
	}

	if rec := do(h, http.MethodGet, "/data.bin", "Range", "bytes=1-2", "If-Range", etag); rec.Code != http.StatusPartialContent || rec.Body.String() != "12" {
		t.Errorf("If-Range with the entry's tag = %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(h, http.MethodGet, "/data.bin", "Range", "bytes=1-2", "If-Range", `"stale"`); rec.Code != http.StatusOK || rec.Body.String() != rangeBody {
		t.Errorf("If-Range with a stale tag = %d %q, want the whole entry", rec.Code, rec.Body.String())
	}
}

// Ranges work the same on an entry of a nested blob, which reads through its
// parent's file.
func TestHandlerRangesInNestedBlob(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "child.blob")
	if _, err := mskblob.Write(child, []mskblob.Item{
		mem("pad.bin", "", "", strings.Repeat("-", 100), mskblob.Static),
		mem("song.mp3", "", "audio/mpeg", rangeBody, mskblob.Static),
	}, mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(dir, "parent.blob")
	if _, err := mskblob.Write(parent, []mskblob.Item{
		mem("first.bin", "", "", strings.Repeat("+", 77), mskblob.Static),
		{Key: "/child", Src: child, RestType: mskblob.Mskblob | mskblob.Nomux},
	}, mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	p, err := mskblob.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, err := p.OpenBlob("/child")
	if err != nil {
		t.Fatal(err)
	}
	h := c.Handler("/media/", nil)
	rec := do(h, http.MethodGet, "/media/song.mp3", "Range", "bytes=10-15")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "abcdef" || rec.Header().Get("Content-Type") != "audio/mpeg" {
		t.Errorf("range in a nested blob = %d %q %q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
	}
}

// What the handler never served it still does not serve, in parts either.
func TestHandlerRangeOnlyOnStatics(t *testing.T) {
	b, _ := mimeBlob(t,
		mem("page.html", "", "", rangeBody, mskblob.HTMLTemplate),
		mem("hidden.bin", "/hidden", "", rangeBody, mskblob.Static|mskblob.Nomux),
	)
	h := b.Handler("/", nil)
	for _, p := range []string{"/page.html", "/hidden.bin", "/absent"} {
		if rec := do(h, http.MethodGet, p, "Range", "bytes=0-3"); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s with a range = %d, want 404", p, rec.Code)
		}
	}
}

// Last-Modified is the middleware's to give, like the Content-Type: set on the
// response, the handler serves with it and answers If-Modified-Since. The blob's
// own date is there to take from the header.
func TestHandlerLastModifiedFromMiddleware(t *testing.T) {
	when := time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "dated.blob")
	if _, err := mskblob.Write(path, []mskblob.Item{mem("data.bin", "", "", rangeBody, mskblob.Static)}, mskblob.Options{Time: when}); err != nil {
		t.Fatal(err)
	}
	b, err := mskblob.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	// The blob has a date, yet the handler alone does not send it.
	if lm := do(b.Handler("/", nil), http.MethodGet, "/data.bin").Header().Get("Last-Modified"); lm != "" {
		t.Errorf("Last-Modified sent without being asked: %q", lm)
	}

	stamp := when.Format(http.TimeFormat)
	h := b.Handler("/", func(w http.ResponseWriter, r *http.Request, it *mskblob.Item) int {
		w.Header().Set("Last-Modified", b.Header().Time.Format(http.TimeFormat))
		return mskblob.DispatchAuto
	})
	rec := do(h, http.MethodGet, "/data.bin")
	if rec.Code != http.StatusOK || rec.Header().Get("Last-Modified") != stamp {
		t.Fatalf("GET = %d, Last-Modified %q, want %q", rec.Code, rec.Header().Get("Last-Modified"), stamp)
	}
	if rec := do(h, http.MethodGet, "/data.bin", "If-Modified-Since", stamp); rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since the blob's date = %d, want 304", rec.Code)
	}
	if rec := do(h, http.MethodGet, "/data.bin", "If-Modified-Since", when.Add(-time.Hour).Format(http.TimeFormat)); rec.Code != http.StatusOK {
		t.Errorf("If-Modified-Since an hour earlier = %d, want 200", rec.Code)
	}
	// A date validates a range too.
	if rec := do(h, http.MethodGet, "/data.bin", "Range", "bytes=0-1", "If-Range", stamp); rec.Code != http.StatusPartialContent {
		t.Errorf("If-Range the blob's date = %d, want 206", rec.Code)
	}
	if rec := do(h, http.MethodGet, "/data.bin", "Range", "bytes=0-1", "If-Range", when.Add(-time.Hour).Format(http.TimeFormat)); rec.Code != http.StatusOK {
		t.Errorf("If-Range an older date = %d, want the whole entry", rec.Code)
	}
}
