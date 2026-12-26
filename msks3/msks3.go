// Package msks3 reads one object of an S3-compatible store in pieces, as an
// [io.ReaderAt]: what mskblob.OpenReaderAt needs to open a blob that lives there
// without downloading it.
//
//	obj, err := msks3.Open(cfg, "bucket", "site.blob")
//	b, err := mskblob.OpenReaderAt(obj, obj.Size())
//
// It speaks the protocol directly — GET with a Range, signed with AWS Signature
// Version 4 — over the standard library alone, so any store that implements it
// will do: none is assumed, and [Config] always names the endpoint. [Put] stores an
// object; there is nothing to list or delete them with.
//
// An object is read in blocks, kept in memory and shared by concurrent readers, so
// a consumer that copies in small pieces does not turn each one into a request.
//
// The object is pinned when opened: every later read demands the same ETag, and
// fails with [ErrChanged] if the object was replaced. A reader never mixes the
// bytes of two versions.
package msks3

import (
	"container/list"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultBlockSize   = 1 << 20
	defaultCacheBlocks = 64

	// maxDirect bounds a single request when a read is large enough to skip the
	// cache, so that one lost connection does not lose much.
	maxDirect = 16 << 20

	attempts       = 4
	firstDelay     = 200 * time.Millisecond
	attemptTimeout = 2 * time.Minute
)

// Config says where the store is and who is asking. The credentials are the
// caller's business: this package never looks for them anywhere.
type Config struct {
	Endpoint string // scheme and host, "https://s3.example.com"; required
	Region   string // the store's region name; required to sign

	// PathStyle asks for endpoint/bucket/key instead of bucket.endpoint/key.
	// Which of the two works depends on the store.
	PathStyle bool

	// The key pair. Both empty means unsigned requests, for a public object.
	AccessKey string
	SecretKey string

	Client *http.Client // nil = http.DefaultClient; redirects are never followed

	BlockSize   int // bytes per cached block; 0 = 1 MiB
	CacheBlocks int // blocks kept in memory; 0 = 64

	// PartSize is how much [Put] sends in one request; 0 = 16 MiB. Stores refuse
	// parts under 5 MiB or over 5 GiB.
	PartSize int64

	// Parallel is how many parts [Put] and a [Writer] send at once; 0 = 1, one
	// after another. Each one in flight is a connection and, in a [Writer], a part
	// held in memory.
	Parallel int

	// Resume, when set, makes the upload in parts of a [Writer] one that can be gone
	// on with: see [Resume].
	Resume *Resume

	// Progress, when set, is told by [Put] and a [Writer] how much of the object is
	// stored, after each part. It is called by one goroutine at a time.
	Progress func(stored, size int64)
}

// Resume makes what a [Writer] sends in parts something to go on with after a
// failure, an interruption or the death of the process, instead of something to
// send again from the start.
//
// The parts of the upload are then left in the store when the Writer fails or is
// given up, and the next Writer of that object, told its UploadID, asks the store
// which parts it has and sends only those it lacks. A part is taken as had when the
// store holds one of that number and size whose ETag is the MD5 of the bytes about
// to be sent, which is what stores give for a part: one that changed is sent again,
// and so is every part in a store whose ETags are something else. Nothing is taken
// on trust, and what is written must only be the same for the parts to be spared.
//
// Until the object is closed the parts take up space in the store, unseen: a
// lifecycle rule of the bucket that removes old unfinished uploads clears those
// nobody goes on with.
type Resume struct {
	// UploadID is the upload to go on with, as Began was told it. Empty, or one the
	// store no longer knows, begins another.
	UploadID string

	// Began, when set, is told the id of an upload as it begins, before any part is
	// sent, so that it can be kept for the next time. Its error gives the object up.
	Began func(uploadID string) error
}

// ErrChanged is returned by a read when the object is no longer the one that was
// opened. Open it again to read the new one.
var ErrChanged = errors.New("msks3: the object changed since it was opened")

// Error is an answer of the store that is not the data asked for.
type Error struct {
	Status  int    // HTTP status
	Code    string // the store's own code, "NoSuchKey"; may be empty
	Message string // the store's explanation; may be empty
}

func (e *Error) Error() string {
	s := fmt.Sprintf("msks3: the store answered %d", e.Status)
	if t := http.StatusText(e.Status); t != "" {
		s += " " + t
	}
	if e.Code != "" {
		s += ": " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// Object is an opened object. It is safe for concurrent use and holds nothing
// that has to be closed.
type Object struct {
	cfg    Config
	client *http.Client
	url    *url.URL
	size   int64
	etag   string

	mu     sync.Mutex
	blocks map[int64]*list.Element // block number → its element in lru
	lru    *list.List              // of *block, the most recently used first
}

// block is a piece of the object, present or on its way: data and err may be read
// once ready is closed.
type block struct {
	n     int64
	ready chan struct{}
	data  []byte
	err   error
}

// prepare checks a config and gives what a request needs: a client and the address.
func prepare(cfg Config, bucket, key string) (*http.Client, *url.URL, error) {
	if (cfg.AccessKey == "") != (cfg.SecretKey == "") {
		return nil, nil, errors.New("msks3: access key and secret key go together: one of them is empty")
	}
	if cfg.AccessKey != "" && cfg.Region == "" {
		return nil, nil, errors.New("msks3: a region is needed to sign requests")
	}
	u, err := objectURL(cfg, bucket, key)
	if err != nil {
		return nil, nil, err
	}
	client := http.Client{}
	if cfg.Client != nil {
		client = *cfg.Client
	}
	// A signature is good for one host only, and a store that redirects is being
	// asked at the wrong endpoint or region: better said than followed.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client, u, nil
}

// Open finds the object and reads its first block, in one request.
func Open(cfg Config, bucket, key string) (*Object, error) {
	if cfg.BlockSize < 0 || cfg.CacheBlocks < 0 {
		return nil, errors.New("msks3: negative block size or cache")
	}
	if cfg.BlockSize == 0 {
		cfg.BlockSize = defaultBlockSize
	}
	if cfg.CacheBlocks == 0 {
		cfg.CacheBlocks = defaultCacheBlocks
	}
	client, u, err := prepare(cfg, bucket, key)
	if err != nil {
		return nil, err
	}

	o := &Object{cfg: cfg, client: client, url: u, size: -1, blocks: map[int64]*list.Element{}, lru: list.New()}
	first := make([]byte, cfg.BlockSize)
	n, err := o.fetch(first, 0)
	if err != nil {
		return nil, err
	}
	b := &block{ready: make(chan struct{}), data: first[:n:n]}
	close(b.ready)
	o.blocks[0] = o.lru.PushFront(b)
	return o, nil
}

// Size is the object's length in bytes.
func (o *Object) Size() int64 { return o.size }

// ETag is the object's entity tag, as the store gave it when it was opened.
func (o *Object) ETag() string { return o.etag }

// ReadAt implements [io.ReaderAt].
func (o *Object) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("msks3: negative offset")
	}
	if off >= o.size {
		return 0, io.EOF
	}
	var atEnd error
	if int64(len(p)) > o.size-off {
		p, atEnd = p[:o.size-off], io.EOF
	}
	bs := int64(o.cfg.BlockSize)
	done := 0
	for done < len(p) {
		at := off + int64(done)
		rest := p[done:]
		// A read of whole blocks goes straight to its destination: caching it would
		// only push out everything else.
		if int64(len(rest)) >= 2*bs && !o.cached(at/bs) {
			if len(rest) > maxDirect {
				rest = rest[:maxDirect]
			}
			n, err := o.fetch(rest, at)
			done += n
			if err != nil {
				return done, err
			}
			continue
		}
		data, err := o.block(at / bs)
		if err != nil {
			return done, err
		}
		done += copy(rest, data[at%bs:])
	}
	return done, atEnd
}

func (o *Object) cached(n int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.blocks[n] != nil
}

// block returns block n, from memory or from the store. Whoever asks for a block
// that is already on its way waits for it instead of asking again.
func (o *Object) block(n int64) ([]byte, error) {
	o.mu.Lock()
	if el := o.blocks[n]; el != nil {
		o.lru.MoveToFront(el)
		o.mu.Unlock()
		b := el.Value.(*block)
		<-b.ready
		return b.data, b.err
	}
	b := &block{n: n, ready: make(chan struct{})}
	el := o.lru.PushFront(b)
	o.blocks[n] = el
	for o.lru.Len() > o.cfg.CacheBlocks {
		last := o.lru.Back()
		o.lru.Remove(last)
		delete(o.blocks, last.Value.(*block).n)
	}
	o.mu.Unlock()

	off := n * int64(o.cfg.BlockSize)
	buf := make([]byte, min(int64(o.cfg.BlockSize), o.size-off))
	if _, b.err = o.fetch(buf, off); b.err == nil {
		b.data = buf
	} else {
		o.mu.Lock() // a failure is not remembered: the next read tries again
		if o.blocks[n] == el {
			o.lru.Remove(el)
			delete(o.blocks, n)
		}
		o.mu.Unlock()
	}
	close(b.ready)
	return b.data, b.err
}

// fetch fills p with the object's bytes from off on, trying again what may be a
// passing failure. Only the first one, which does not know the size yet, may
// return less than it was asked for.
func (o *Object) fetch(p []byte, off int64) (int, error) {
	n := 0
	err := retrying(context.Background(), func() (retry bool, err error) {
		n, retry, err = o.fetchOnce(p, off)
		return retry, err
	})
	return n, err
}

// retrying calls f until it works, it fails for good, the attempts run out or ctx ends.
func retrying(ctx context.Context, f func() (retry bool, err error)) error {
	delay := firstDelay
	for try := 1; ; try++ {
		retry, err := f()
		if err == nil || !retry || try == attempts || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// passing tells the statuses worth asking again after.
func passing(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests
}

func (o *Object) fetchOnce(p []byte, off int64) (n int, retry bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.url.String(), nil)
	if err != nil {
		return 0, false, fmt.Errorf("msks3: %w", err)
	}
	req.URL = o.url // as it was encoded: what is signed is what is sent
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+int64(len(p))-1))
	if o.etag != "" && !strings.HasPrefix(o.etag, "W/") { // a weak tag never matches
		req.Header.Set("If-Match", o.etag)
	}
	if o.cfg.AccessKey != "" {
		sign(req, o.cfg, emptySHA256, time.Now())
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, true, fmt.Errorf("msks3: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusPartialContent:
	case resp.StatusCode == http.StatusPreconditionFailed && o.etag != "":
		return 0, false, ErrChanged
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && o.size < 0,
		resp.StatusCode == http.StatusOK && resp.ContentLength == 0:
		return 0, false, errors.New("msks3: the object is empty")
	case resp.StatusCode == http.StatusOK:
		return 0, false, errors.New("msks3: the store ignored the Range and sent the whole object")
	default:
		return 0, passing(resp.StatusCode), storeError(resp)
	}

	first, last, size, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil {
		return 0, false, err
	}
	etag := resp.Header.Get("ETag")
	if o.size < 0 { // opening
		if etag == "" {
			return 0, false, errors.New("msks3: the store sent no ETag: a change of the object could not be noticed")
		}
	} else if etag != o.etag || size != o.size { // a store that does not look at If-Match
		return 0, false, ErrChanged
	}
	want := min(int64(len(p)), size-off)
	if first != off || last-first+1 != want {
		return 0, false, fmt.Errorf("msks3: asked for %d bytes at %d, the store sent %d-%d", want, off, first, last)
	}
	if _, err := io.ReadFull(resp.Body, p[:want]); err != nil {
		return 0, true, fmt.Errorf("msks3: reading the object: %w", err)
	}
	if o.size < 0 {
		o.size, o.etag = size, etag
	}
	return int(want), false, nil
}

// parseContentRange reads "bytes first-last/size".
func parseContentRange(s string) (first, last, size int64, err error) {
	bad := fmt.Errorf("msks3: the store sent a partial answer with an unusable Content-Range %q", s)
	rng, total, ok := strings.Cut(strings.TrimPrefix(s, "bytes "), "/")
	from, to, ok2 := strings.Cut(rng, "-")
	if !ok || !ok2 {
		return 0, 0, 0, bad
	}
	first, err1 := strconv.ParseInt(from, 10, 64)
	last, err2 := strconv.ParseInt(to, 10, 64)
	size, err3 := strconv.ParseInt(total, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || first < 0 || last < first || size <= last {
		return 0, 0, 0, bad
	}
	return first, last, size, nil
}

// storeError reads the XML a store explains itself with. Only its code and message
// are kept: the rest may repeat the access key and what was signed.
func storeError(resp *http.Response) error {
	e := &Error{Status: resp.StatusCode}
	var doc struct {
		XMLName xml.Name `xml:"Error"`
		Code    string   `xml:"Code"`
		Message string   `xml:"Message"`
	}
	if xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc) == nil {
		e.Code, e.Message = doc.Code, doc.Message
	}
	return e
}

// objectURL composes the address of an object, in the style the config asks for.
func objectURL(cfg Config, bucket, key string) (*url.URL, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("msks3: the endpoint must be like https://s3.example.com, not %q", cfg.Endpoint)
	}
	if bucket == "" || strings.Trim(bucket, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_") != "" {
		return nil, fmt.Errorf("msks3: %q is not a bucket name", bucket)
	}
	if key == "" {
		return nil, errors.New("msks3: the object key is empty")
	}
	// The port a scheme implies is not part of the host that gets signed.
	if p := u.Port(); p == "443" && u.Scheme == "https" || p == "80" && u.Scheme == "http" {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	path := strings.TrimSuffix(u.Path, "/")
	if cfg.PathStyle {
		path += "/" + bucket
	} else {
		u.Host = bucket + "." + u.Host
	}
	path += "/" + key
	return &url.URL{Scheme: u.Scheme, Host: u.Host, Path: path, RawPath: escapePath(path)}, nil
}
