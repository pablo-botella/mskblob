package msks3_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/msks3"
)

const (
	testAccess = "AKIAIOSFODNN7EXAMPLE" // the example pair of the AWS documentation
	testSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	testRegion = "us-east-1"
)

// signature works out the Signature Version 4 a request should carry, from the
// request as it arrived: the store's side of the protocol, sharing no code with
// the package.
func signature(r *http.Request, host, region, secret string) (string, error) {
	auth := r.Header.Get("Authorization")
	_, rest, ok := strings.Cut(auth, "SignedHeaders=")
	if !ok {
		return "", fmt.Errorf("no SignedHeaders in %q", auth)
	}
	signed := strings.TrimSpace(strings.FieldsFunc(rest, func(c rune) bool { return c == ',' })[0])
	canonical := r.Method + "\n" + r.URL.EscapedPath() + "\n" + r.URL.RawQuery + "\n"
	for _, h := range strings.Split(signed, ";") {
		v := r.Header.Get(h)
		if h == "host" {
			v = host
		}
		canonical += h + ":" + v + "\n"
	}
	canonical += "\n" + signed + "\n" + r.Header.Get("X-Amz-Content-Sha256")
	date := r.Header.Get("X-Amz-Date")
	if len(date) != 16 {
		return "", fmt.Errorf("X-Amz-Date %q", date)
	}
	sum := sha256.Sum256([]byte(canonical))
	toSign := fmt.Sprintf("AWS4-HMAC-SHA256\n%s\n%s/%s/s3/aws4_request\n%x", date, date[:8], region, sum)
	hm := func(k []byte, s string) []byte { m := hmac.New(sha256.New, k); m.Write([]byte(s)); return m.Sum(nil) }
	k := hm(hm(hm(hm([]byte("AWS4"+secret), date[:8]), region), "s3"), "aws4_request")
	return hex.EncodeToString(hm(k, toSign)), nil
}

// The verifier itself is checked against the worked example of the AWS
// documentation ("GET Object"), so that the tests do not merely agree with
// themselves.
func TestVerifierAgainstPublishedExample(t *testing.T) {
	r := httptest.NewRequest("GET", "/test.txt", nil)
	r.Header.Set("Range", "bytes=0-9")
	r.Header.Set("X-Amz-Content-Sha256", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	r.Header.Set("X-Amz-Date", "20130524T000000Z")
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 SignedHeaders=host;range;x-amz-content-sha256;x-amz-date,Signature=x")
	got, err := signature(r, "examplebucket.s3.amazonaws.com", "us-east-1", testSecret)
	if err != nil {
		t.Fatal(err)
	}
	if want := "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"; got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
}

// store is an S3-compatible store of one object.
type store struct {
	mu       sync.Mutex
	path     string // the escaped path the object answers at
	host     string // the Host it must be asked with; empty = any
	data     []byte
	etag     string
	open     bool // unsigned requests are welcome
	requests []string
	bytes    int
	uploads  map[string]map[int][]byte                                // the unfinished ones: id → parts
	hook     func(n int, w http.ResponseWriter, r *http.Request) bool // true = it answered; n counts from 1
}

func (s *store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Header.Get("Range"))
	n, data, etag := len(s.requests), s.data, s.etag
	s.mu.Unlock()
	fail := func(status int, code string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `<?xml version="1.0"?><Error><Code>%s</Code><Message>about %s</Message><StringToSign>private</StringToSign></Error>`, code, code)
	}
	if s.hook != nil && s.hook(n, w, r) {
		return
	}
	if r.Header.Get("Authorization") == "" {
		if !s.open {
			fail(403, "AccessDenied")
			return
		}
	} else if want, err := signature(r, r.Host, testRegion, testSecret); err != nil ||
		!strings.HasSuffix(r.Header.Get("Authorization"), "Signature="+want) ||
		!strings.Contains(r.Header.Get("Authorization"), "Credential="+testAccess+"/") {
		fail(403, "SignatureDoesNotMatch")
		return
	}
	if r.URL.EscapedPath() != s.path || s.host != "" && r.Host != s.host {
		fail(404, "NoSuchKey")
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Has("uploadId") {
		s.multipart(w, r, nil)
		return
	}
	if r.Method != http.MethodGet {
		body, err := io.ReadAll(r.Body)
		if err != nil || int64(len(body)) != r.ContentLength {
			fail(400, "IncompleteBody")
			return
		}
		if fmt.Sprintf("%x", sha256.Sum256(body)) != r.Header.Get("X-Amz-Content-Sha256") {
			fail(400, "XAmzContentSHA256Mismatch")
			return
		}
		if s.multipart(w, r, body) {
			return
		}
		s.mu.Lock()
		s.data, s.etag = body, fmt.Sprintf(`"put%d"`, n)
		w.Header().Set("ETag", s.etag)
		s.mu.Unlock()
		return
	}
	w.Header().Set("ETag", etag)
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, "", time.Time{}, bytes.NewReader(data))
	s.mu.Lock()
	s.bytes += cw.n
	s.mu.Unlock()
}

func (s *store) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.requests) }

type countingWriter struct {
	http.ResponseWriter
	n int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.n += n
	return n, err
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	return b
}

// start runs a store and gives the config to reach it, path style.
func start(t *testing.T, s *store) msks3.Config {
	t.Helper()
	if s.path == "" {
		s.path = "/bucket/site.blob"
	}
	if s.etag == "" {
		s.etag = `"v1"`
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return msks3.Config{Endpoint: srv.URL, Region: testRegion, PathStyle: true, AccessKey: testAccess, SecretKey: testSecret}
}

func TestReadAt(t *testing.T) {
	for _, size := range []int{1, 99, 100, 101, 1000, 5050} {
		s := &store{data: randomBytes(size)}
		cfg := start(t, s)
		cfg.BlockSize, cfg.CacheBlocks = 100, 3
		o, err := msks3.Open(cfg, "bucket", "site.blob")
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if o.Size() != int64(size) || o.ETag() != `"v1"` {
			t.Fatalf("size %d: Size = %d, ETag = %s", size, o.Size(), o.ETag())
		}
		if err := iotest.TestReader(io.NewSectionReader(o, 0, o.Size()), s.data); err != nil {
			t.Errorf("size %d: %v", size, err)
		}
		want := bytes.NewReader(s.data)
		rnd := rand.New(rand.NewSource(2))
		for i := 0; i < 300; i++ {
			off, n := int64(rnd.Intn(size+20)), rnd.Intn(700)
			got, exp := make([]byte, n), make([]byte, n)
			gn, gerr := o.ReadAt(got, off)
			en, eerr := want.ReadAt(exp, off)
			if n == 0 {
				continue // both readings of an empty read are allowed
			}
			if gn != en || gerr != eerr || !bytes.Equal(got[:gn], exp[:en]) {
				t.Fatalf("size %d: ReadAt(%d bytes, %d) = %d, %v; want %d, %v", size, n, off, gn, gerr, en, eerr)
			}
		}
		if _, err := o.ReadAt(make([]byte, 1), -1); err == nil {
			t.Error("a negative offset was accepted")
		}
	}
}

// How many requests it takes is the point of the cache.
func TestRequests(t *testing.T) {
	s := &store{data: randomBytes(10000)}
	cfg := start(t, s)
	cfg.BlockSize, cfg.CacheBlocks = 1000, 4
	o, err := msks3.Open(cfg, "bucket", "site.blob")
	if err != nil {
		t.Fatal(err)
	}
	read := func(off, n, requests int) {
		t.Helper()
		before := s.count()
		p := make([]byte, n)
		if _, err := o.ReadAt(p, int64(off)); err != nil || !bytes.Equal(p, s.data[off:off+n]) {
			t.Fatalf("ReadAt(%d, %d): %v", off, n, err)
		}
		if got := s.count() - before; got != requests {
			t.Errorf("ReadAt(%d, %d) took %d requests, want %d", off, n, got, requests)
		}
	}
	if s.count() != 1 {
		t.Errorf("opening took %d requests, want 1", s.count())
	}
	read(0, 1000, 0)    // came with the opening
	read(1000, 10, 1)   // a block
	read(1500, 500, 0)  // the same one
	read(1990, 20, 1)   // across two, one of them new
	read(3000, 7000, 1) // a long read is one request, and is not cached
	read(3000, 1, 1)
	read(0, 1, 0)    // 0 1 2 3 in memory
	read(9000, 1, 1) // pushes out 1, the least recently used
	read(0, 1, 0)
	read(1000, 1, 1)

	// Copying a whole object in small pieces: one request per block.
	before := s.count()
	if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, io.NewSectionReader(o, 4000, 5000), make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if got := s.count() - before; got > 5 {
		t.Errorf("copying 5 blocks took %d requests", got)
	}
}

// Readers that want the same block at once share one request.
func TestConcurrentReads(t *testing.T) {
	s := &store{data: randomBytes(50000)}
	s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		time.Sleep(5 * time.Millisecond)
		return false
	}
	cfg := start(t, s)
	cfg.BlockSize, cfg.CacheBlocks = 1000, 100
	o, err := msks3.Open(cfg, "bucket", "site.blob")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 30; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf bytes.Buffer
			io.CopyBuffer(struct{ io.Writer }{&buf}, struct{ io.Reader }{io.NewSectionReader(o, 0, o.Size())}, make([]byte, 333))
			if !bytes.Equal(buf.Bytes(), s.data) {
				t.Error("a concurrent reader got other bytes")
			}
		}()
	}
	wg.Wait()
	if s.count() != 50 {
		t.Errorf("30 readers of 50 blocks took %d requests, want 50", s.count())
	}
}

// An object that is replaced is never mixed with the one that was opened, whether
// the store honours If-Match or not.
func TestObjectChanges(t *testing.T) {
	for _, honoursIfMatch := range []bool{true, false} {
		s := &store{data: randomBytes(5000)}
		s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
			if n > 1 && r.Header.Get("If-Match") != `"v1"` {
				t.Errorf("If-Match = %q", r.Header.Get("If-Match"))
			}
			return false
		}
		cfg := start(t, s)
		cfg.BlockSize = 1000
		if !honoursIfMatch {
			s.open, cfg.AccessKey, cfg.SecretKey = true, "", ""
			inner := s.hook
			s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
				inner(n, w, r)
				r.Header.Del("If-Match")
				return false
			}
		}
		o, err := msks3.Open(cfg, "bucket", "site.blob")
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.data, s.etag = randomBytes(6000), `"v2"`
		s.mu.Unlock()
		if _, err := o.ReadAt(make([]byte, 10), 2000); !errors.Is(err, msks3.ErrChanged) {
			t.Errorf("If-Match honoured %v: err = %v, want ErrChanged", honoursIfMatch, err)
		}
		if s.count() != 2 {
			t.Errorf("a changed object was asked for %d times", s.count()-1)
		}
	}
}

func TestRetries(t *testing.T) {
	s := &store{data: randomBytes(3000)}
	s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		switch n {
		case 1:
			w.WriteHeader(503)
		case 3: // dies half way
			w.Header().Set("Content-Range", "bytes 1000-1999/3000")
			w.Header().Set("Content-Length", "1000")
			w.Header().Set("ETag", `"v1"`)
			w.WriteHeader(206)
			w.Write(make([]byte, 400))
		default:
			return false
		}
		return true
	}
	cfg := start(t, s)
	cfg.BlockSize = 1000
	o, err := msks3.Open(cfg, "bucket", "site.blob")
	if err != nil {
		t.Fatal(err)
	}
	p := make([]byte, 1000)
	if _, err := o.ReadAt(p, 1000); err != nil || !bytes.Equal(p, s.data[1000:2000]) {
		t.Fatalf("after a cut connection: %v", err)
	}
	if s.count() != 4 {
		t.Errorf("%d requests, want 4", s.count())
	}

	// It gives up in the end, and a failure is not remembered.
	down := true
	s.hook = func(n int, w http.ResponseWriter, r *http.Request) bool {
		if down {
			w.WriteHeader(500)
		}
		return down
	}
	var e *msks3.Error
	if _, err := o.ReadAt(p, 2000); !errors.As(err, &e) || e.Status != 500 {
		t.Fatalf("err = %v, want a 500", err)
	}
	down = false
	if _, err := o.ReadAt(p, 2000); err != nil || !bytes.Equal(p, s.data[2000:]) {
		t.Fatalf("after the store came back: %v", err)
	}
}

func TestOpenErrors(t *testing.T) {
	s := &store{data: randomBytes(500)}
	good := start(t, s)
	with := func(f func(*msks3.Config)) msks3.Config { c := good; f(&c); return c }
	empty200 := start(t, &store{})
	empty416 := start(t, &store{hook: func(n int, w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(416); return true }})
	noRange := start(t, &store{hook: func(n int, w http.ResponseWriter, r *http.Request) bool { w.Write([]byte("all of it")); return true }})
	noTag := start(t, &store{hook: func(n int, w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Range", "bytes 0-1/2")
		w.WriteHeader(206)
		w.Write([]byte("ab"))
		return true
	}})
	moved := start(t, &store{hook: func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n > 1 {
			t.Error("a redirect was followed")
		}
		http.Redirect(w, r, "/elsewhere", 307)
		return true
	}})
	for _, c := range []struct {
		name        string
		cfg         msks3.Config
		bucket, key string
		want        string
	}{
		{"missing key", good, "bucket", "other.blob", "404 Not Found: NoSuchKey: about NoSuchKey"},
		{"wrong secret", with(func(c *msks3.Config) { c.SecretKey = "nope" }), "bucket", "site.blob", "403 Forbidden: SignatureDoesNotMatch"},
		{"wrong region", with(func(c *msks3.Config) { c.Region = "auto" }), "bucket", "site.blob", "SignatureDoesNotMatch"},
		{"unsigned", with(func(c *msks3.Config) { c.AccessKey, c.SecretKey = "", "" }), "bucket", "site.blob", "AccessDenied"},
		{"half a pair", with(func(c *msks3.Config) { c.SecretKey = "" }), "bucket", "site.blob", "go together"},
		{"no region", with(func(c *msks3.Config) { c.Region = "" }), "bucket", "site.blob", "region"},
		{"no endpoint", with(func(c *msks3.Config) { c.Endpoint = "" }), "bucket", "site.blob", "endpoint"},
		{"no scheme", with(func(c *msks3.Config) { c.Endpoint = "s3.example.com" }), "bucket", "site.blob", "endpoint"},
		{"no bucket", good, "", "site.blob", "bucket"},
		{"bad bucket", good, "a/b", "site.blob", "bucket"},
		{"no key", good, "bucket", "", "key is empty"},
		{"empty object", empty416, "bucket", "site.blob", "the object is empty"},
		{"empty object, 200", empty200, "bucket", "site.blob", "the object is empty"},
		{"range ignored", noRange, "bucket", "site.blob", "ignored the Range"},
		{"no etag", noTag, "bucket", "site.blob", "no ETag"},
		{"redirect", moved, "bucket", "site.blob", "307"},
	} {
		_, err := msks3.Open(c.cfg, c.bucket, c.key)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", c.name, err, c.want)
			continue
		}
		for _, secret := range []string{testSecret, "private"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error shows %q: %v", c.name, secret, err)
			}
		}
	}
}

// Keys are sent percent-encoded the way the signature demands, in both styles.
func TestKeysAndStyles(t *testing.T) {
	for key, path := range map[string]string{
		"site.blob":              "/site.blob",
		"a/b/site.blob":          "/a/b/site.blob",
		"my site+v1 (2).blob":    "/my%20site%2Bv1%20%282%29.blob",
		"100%/ñ=&$@:,;'!*~.blob": "/100%25/%C3%B1%3D%26%24%40%3A%2C%3B%27%21%2A~.blob",
	} {
		s := &store{data: []byte("hello"), path: "/bucket" + path}
		cfg := start(t, s)
		if _, err := msks3.Open(cfg, "bucket", key); err != nil {
			t.Errorf("path style, %q: %v", key, err)
		}

		// bucket.endpoint: the name is not resolved, the transport goes to the store.
		s = &store{data: []byte("hello"), path: path, host: "bucket.s3.example.com"}
		cfg = start(t, s)
		target := strings.TrimPrefix(cfg.Endpoint, "http://")
		cfg.Endpoint, cfg.PathStyle = "http://s3.example.com:80/", false
		cfg.Client = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.Host, r.URL.Host = r.URL.Host, target
			return http.DefaultTransport.RoundTrip(r)
		})}
		if _, err := msks3.Open(cfg, "bucket", key); err != nil {
			t.Errorf("host style, %q: %v", key, err)
		}
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The whole point: a blob in a store opens, serves and nests like one on disk.
func TestBlobInAStore(t *testing.T) {
	dir := t.TempDir()
	child, site := filepath.Join(dir, "child.blob"), filepath.Join(dir, "site.blob")
	big := randomBytes(300000)
	write := func(path string, items ...mskblob.Item) {
		if _, err := mskblob.Write(path, items, mskblob.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	write(child, mskblob.Item{URL: "deep.txt", Key: "/deep", RestType: mskblob.Static, Content: strings.NewReader("deep down")})
	write(site,
		mskblob.Item{URL: "big.bin", RestType: mskblob.Static, Content: bytes.NewReader(big)},
		mskblob.Item{Key: "/child", RestType: mskblob.Mskblob | mskblob.Nomux, Src: child})
	s := &store{data: mustRead(t, site)}
	cfg := start(t, s)
	cfg.BlockSize = 64 << 10
	o, err := msks3.Open(cfg, "bucket", "site.blob")
	if err != nil {
		t.Fatal(err)
	}
	b, err := mskblob.OpenReaderAt(o, o.Size())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if s.count() != 1 {
		t.Errorf("opening the blob took %d requests, want 1", s.count())
	}

	srv := httptest.NewServer(b.Handler("/", nil))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/big.bin", nil)
	req.Header.Set("Range", "bytes=200000-200009")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || !bytes.Equal(got, big[200000:200010]) {
		t.Errorf("range through the store: %d, %d bytes", resp.StatusCode, len(got))
	}
	if s.count() != 2 || s.bytes > 2*64<<10 {
		t.Errorf("a 10-byte range took %d requests and %d bytes", s.count()-1, s.bytes)
	}
	if resp, err = http.Get(srv.URL + "/big.bin"); err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, big) {
		t.Error("the whole entry came back different")
	}
	c, err := b.OpenBlob("/child")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := c.Bytes(c.GetByKey("/deep")); err != nil || string(data) != "deep down" {
		t.Errorf("nested: %q, %v", data, err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
