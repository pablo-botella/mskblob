package msks3

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	defaultPartSize = 16 << 20

	// The protocol's limits: parts of one upload, and bytes of one object.
	maxParts  = 10000
	maxObject = 5 << 40

	// slowestUpload is the pace, in bytes per second, under which a request that
	// sends data is given up.
	slowestUpload = 64 << 10

	// finishTimeout bounds the request that puts the parts together, which a store
	// may take its time to answer when they are many.
	finishTimeout = 15 * time.Minute
)

// Put stores size bytes of r as an object, replacing the one of that name if there
// is one, and returns its ETag. The store shows the object whole or not at all: a
// failed upload leaves what was there before.
//
// Up to [Config].PartSize it goes in a single request; what is larger goes in parts
// of that size, [Config].Parallel of them at once, each with its own retries, and
// the store puts them together at the end. Every piece is read twice: the store
// checks what it receives against its sha256. With more than one part at once, r is
// read from several goroutines.
//
// If it fails, or ctx is cancelled, the parts already stored are discarded. A
// process that dies half way cannot do that: they stay in the store, unseen but
// taking up space, until something removes them — a lifecycle rule of the bucket.
func Put(ctx context.Context, cfg Config, bucket, key string, r io.ReaderAt, size int64) (etag string, err error) {
	client, u, err := prepare(cfg, bucket, key)
	if err != nil {
		return "", err
	}
	if size < 0 || size > maxObject {
		return "", fmt.Errorf("msks3: an object cannot have %d bytes: the limit is %d (5 TiB)", size, int64(maxObject))
	}
	if cfg.PartSize < 0 {
		return "", errors.New("msks3: negative part size")
	}
	if cfg.Parallel < 0 {
		return "", errors.New("msks3: negative number of parts at once")
	}
	up := &upload{ctx: ctx, cfg: cfg, client: client, url: u, r: r, size: size}
	if part := partSize(cfg.PartSize, size); size > part {
		return up.inParts(part)
	}
	resp, err := up.data(nil, 0, size)
	if err != nil {
		return "", err
	}
	up.progress(size)
	return resp.etag, nil
}

// partSize is the size asked for, or the default, made larger when the object would
// not fit in the parts there can be.
func partSize(want, size int64) int64 {
	if want == 0 {
		want = defaultPartSize
	}
	if least := (size + maxParts - 1) / maxParts; want < least {
		const mib = 1 << 20
		want = (least + mib - 1) / mib * mib
	}
	return want
}

type upload struct {
	ctx    context.Context
	cfg    Config
	client *http.Client
	url    *url.URL
	r      io.ReaderAt
	size   int64
}

func (up *upload) progress(sent int64) {
	if up.cfg.Progress != nil {
		up.cfg.Progress(sent, up.size)
	}
}

type completedPart struct {
	PartNumber int
	ETag       string
}

// begin starts an upload in parts and returns its id.
func (up *upload) begin() (string, error) {
	started, err := up.document(http.MethodPost, []string{"uploads", ""}, nil, attemptTimeout)
	if err != nil {
		return "", fmt.Errorf("starting the upload: %w", err)
	}
	if started.UploadID == "" {
		return "", errors.New("msks3: the store started an upload without giving its id")
	}
	return started.UploadID, nil
}

// discard throws away the parts of an upload that will not be finished.
func (up *upload) discard(id string) error {
	// ctx may be what ended the upload: discarding it needs one of its own.
	clean := *up
	clean.ctx = context.WithoutCancel(up.ctx)
	_, err := clean.document(http.MethodDelete, []string{"uploadId", id}, nil, attemptTimeout)
	return err
}

// finish has the store put the parts together, which must come in order.
func (up *upload) finish(id string, parts []completedPart) (etag string, err error) {
	done := struct {
		XMLName xml.Name        `xml:"CompleteMultipartUpload"`
		Parts   []completedPart `xml:"Part"`
	}{Parts: parts}
	body, err := xml.Marshal(done)
	if err != nil {
		return "", fmt.Errorf("msks3: %w", err)
	}
	finished, err := up.document(http.MethodPost, []string{"uploadId", id}, body, finishTimeout)
	if err != nil {
		return "", fmt.Errorf("putting the parts together: %w", err)
	}
	if finished.ETag == "" {
		return "", errors.New("msks3: the store put the parts together but sent no ETag")
	}
	return finished.ETag, nil
}

func (up *upload) inParts(part int64) (etag string, err error) {
	id, err := up.begin()
	if err != nil {
		return "", err
	}
	defer func() {
		if err == nil {
			return
		}
		if e := up.discard(id); e != nil {
			err = fmt.Errorf("%w (and the parts already stored could not be discarded: %v)", err, e)
		}
	}()

	// The parts go several at once, and the first that fails stops the others.
	ctx, cancel := context.WithCancel(up.ctx)
	defer cancel()
	each := *up
	each.ctx = ctx
	var (
		parts  = make([]completedPart, (up.size+part-1)/part)
		slots  = make(chan struct{}, parallel(up.cfg.Parallel))
		wg     sync.WaitGroup
		mu     sync.Mutex
		stored int64
		failed error
	)
	for i := range parts {
		slots <- struct{}{}
		mu.Lock()
		stop := failed != nil
		mu.Unlock()
		if stop {
			<-slots
			break
		}
		wg.Add(1)
		go func(n int, off, length int64) {
			defer func() { <-slots; wg.Done() }()
			resp, err := each.data([]string{"partNumber", strconv.Itoa(n), "uploadId", id}, off, length)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if failed == nil {
					failed = fmt.Errorf("part %d: %w", n, err)
					cancel()
				}
				return
			}
			parts[n-1] = completedPart{n, resp.etag}
			stored += length
			up.progress(stored)
		}(i+1, int64(i)*part, min(part, up.size-int64(i)*part))
	}
	wg.Wait()
	if failed != nil {
		return "", failed
	}
	return up.finish(id, parts)
}

// parallel is how many parts go at once: the number asked for, or one.
func parallel(want int) int {
	if want < 1 {
		return 1
	}
	return want
}

// answer is what the responses to an upload may bring, in a header or a document.
type answer struct {
	etag string

	XMLName  xml.Name
	UploadID string `xml:"UploadId"`
	ETag     string `xml:"ETag"`
	Code     string `xml:"Code"`
	Message  string `xml:"Message"`

	// The parts of an upload, as the store lists them.
	Truncated bool   `xml:"IsTruncated"`
	Next      string `xml:"NextPartNumberMarker"`
	Parts     []struct {
		PartNumber int
		ETag       string
		Size       int64
	} `xml:"Part"`
}

// storedPart is a part the store already has of an upload.
type storedPart struct {
	etag string
	size int64
}

// stored asks the store for the parts it has of an upload. known is false when the
// store does not know the upload: it was finished, discarded or cleared away.
func (up *upload) stored(id string) (parts map[int]storedPart, known bool, err error) {
	parts = map[int]storedPart{}
	query := []string{"uploadId", id}
	for {
		a, err := up.document(http.MethodGet, query, nil, attemptTimeout)
		if err != nil {
			var e *Error
			if errors.As(err, &e) && (e.Code == "NoSuchUpload" || e.Status == http.StatusNotFound) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("asking for the parts already stored: %w", err)
		}
		for _, p := range a.Parts {
			parts[p.PartNumber] = storedPart{p.ETag, p.Size}
		}
		if !a.Truncated || a.Next == "" || len(a.Parts) == 0 {
			return parts, true, nil
		}
		query = []string{"part-number-marker", a.Next, "uploadId", id}
	}
}

// data sends length bytes of the source: a whole object, or one part of it.
func (up *upload) data(query []string, off, length int64) (answer, error) {
	h := sha256.New()
	if n, err := io.Copy(h, io.NewSectionReader(up.r, off, length)); err != nil {
		return answer{}, fmt.Errorf("msks3: reading what is to be stored: %w", err)
	} else if n != length {
		return answer{}, fmt.Errorf("msks3: reading what is to be stored: %d bytes at %d, %d expected: %w", n, off, length, io.ErrUnexpectedEOF)
	}
	hash := hex.EncodeToString(h.Sum(nil))
	limit := attemptTimeout + time.Duration(length/slowestUpload)*time.Second
	return up.send(http.MethodPut, query, hash, limit, length, func() io.Reader { return io.NewSectionReader(up.r, off, length) })
}

// document sends a small request: those that start, finish and discard an upload.
func (up *upload) document(method string, query []string, body []byte, limit time.Duration) (answer, error) {
	sum := sha256.Sum256(body)
	return up.send(method, query, hex.EncodeToString(sum[:]), limit, int64(len(body)), func() io.Reader { return strings.NewReader(string(body)) })
}

func (up *upload) send(method string, query []string, hash string, limit time.Duration, length int64, body func() io.Reader) (a answer, err error) {
	err = retrying(up.ctx, func() (retry bool, err error) {
		a, retry, err = up.sendOnce(method, query, hash, limit, length, body())
		return retry, err
	})
	return a, err
}

func (up *upload) sendOnce(method string, query []string, hash string, limit time.Duration, length int64, body io.Reader) (a answer, retry bool, err error) {
	ctx, cancel := context.WithTimeout(up.ctx, limit)
	defer cancel()
	u := *up.url
	for i := 0; i < len(query); i += 2 { // already in the order the signature wants
		if i > 0 {
			u.RawQuery += "&"
		}
		u.RawQuery += query[i] + "=" + escapeValue(query[i+1])
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return a, false, fmt.Errorf("msks3: %w", err)
	}
	req.URL = &u
	if length > 0 {
		req.Body = io.NopCloser(body)
	}
	req.ContentLength = length
	if method == http.MethodPut && query == nil || method == http.MethodPost && length == 0 {
		req.Header.Set("Content-Type", "application/octet-stream") // the object's own
	}
	if up.cfg.AccessKey != "" {
		sign(req, up.cfg, hash, time.Now())
	}
	if method == http.MethodPut {
		// Let the store refuse before everything is sent. Not signed: it is for the
		// next hop, which may take it away.
		req.Header.Set("Expect", "100-continue")
	}
	resp, err := up.client.Do(req)
	if err != nil {
		return a, true, fmt.Errorf("msks3: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && !(method == http.MethodDelete && resp.StatusCode == http.StatusNoContent) {
		return a, passing(resp.StatusCode), storeError(resp)
	}
	switch method {
	case http.MethodPut:
		if a.etag = resp.Header.Get("ETag"); a.etag == "" {
			return a, false, errors.New("msks3: the store took the data but sent no ETag")
		}
	case http.MethodPost, http.MethodGet:
		if err := xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&a); err != nil {
			return a, true, fmt.Errorf("msks3: reading the store's answer: %w", err)
		}
		// Putting the parts together can fail after the 200 was sent.
		if a.XMLName.Local == "Error" {
			return a, a.Code == "InternalError" || a.Code == "SlowDown", &Error{Status: resp.StatusCode, Code: a.Code, Message: a.Message}
		}
	}
	return a, false, nil
}
