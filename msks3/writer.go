package msks3

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Writer stores an object that is written as it is made, without its size being
// known and without a file to hold it. What is written goes to the store in parts
// as they fill; the store shows the object when [Writer.Close] has put them
// together, and never a piece of it.
//
// The first part is kept in memory until the end, so that the beginning of the
// object can be written last: [Writer.WriteAt] rewrites it. That is what a format
// whose header says things about what follows needs. A Writer therefore holds two
// parts in memory, whatever the size of the object, and one more for each part
// that [Config].Parallel has on its way beyond the first.
//
// It is not safe for concurrent use.
type Writer struct {
	up     *upload
	cancel context.CancelFunc // stops the parts on their way
	part   int
	first  []byte // part 1: sent last
	buf    []byte // the part being filled, from the second on
	id     string // of the upload in parts, once there is one
	next   int    // the number of the next part to go
	total  int64
	etag   string
	err    error
	done   bool

	// With parts going at once: a slot for each, and what they leave behind.
	slots  chan struct{}
	wg     sync.WaitGroup
	mu     sync.Mutex
	parts  []completedPart
	spare  [][]byte // buffers of parts that arrived, to fill again
	stored int64
	failed error

	// With [Config].Resume: the upload is left in the store when given up, and
	// these are the parts it had when it was taken up again.
	keep    bool
	had     map[int]storedPart
	resumed atomic.Int32 // those that did not have to be sent
}

// Create begins an object that will be written through the [Writer] it returns,
// replacing the one of that name if there is one once it is closed.
//
// head is how much of the beginning will be rewritten at the end: the first part is
// made large enough to hold it. expect is the size the object is expected to have,
// 0 when there is no telling: parts are made larger for an object that would not
// fit in the 10000 there can be, and it is the size [Config].Progress is told.
// Nothing is sent until a part is full.
func Create(ctx context.Context, cfg Config, bucket, key string, head, expect int64) (*Writer, error) {
	client, u, err := prepare(cfg, bucket, key)
	if err != nil {
		return nil, err
	}
	if head < 0 || expect < 0 || expect > maxObject {
		return nil, fmt.Errorf("msks3: an object cannot have %d bytes, %d of them rewritten: the limit is %d (5 TiB)", expect, head, int64(maxObject))
	}
	if cfg.PartSize < 0 {
		return nil, errors.New("msks3: negative part size")
	}
	if cfg.Parallel < 0 {
		return nil, errors.New("msks3: negative number of parts at once")
	}
	part := partSize(cfg.PartSize, expect)
	if head > part {
		const mib = 1 << 20
		part = (head + mib - 1) / mib * mib
	}
	if int64(int(part)) != part {
		return nil, fmt.Errorf("msks3: parts of %d bytes do not fit in memory here", part)
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &Writer{
		up:     &upload{ctx: ctx, cfg: cfg, client: client, url: u, size: expect},
		cancel: cancel,
		part:   int(part),
		next:   2, // the first one goes last
		slots:  make(chan struct{}, parallel(cfg.Parallel)),
	}
	if r := cfg.Resume; r != nil {
		w.keep = true
		if r.UploadID != "" {
			had, known, err := w.up.stored(r.UploadID)
			if err != nil {
				cancel()
				return nil, err
			}
			if known { // else another one is begun when the first part goes
				w.id, w.had = r.UploadID, had
			}
		}
	}
	return w, nil
}

// Write adds p to the object. When it fills a part, the part is sent: before Write
// returns when they go one after another, and on its own when several go at once —
// Write then waits only if all of them are busy, and a part that fails is told by a
// later Write or by [Writer.Close]. After an error the Writer is of no more use:
// [Writer.Abort] it.
func (w *Writer) Write(p []byte) (n int, err error) {
	if err := w.usable(); err != nil {
		return 0, err
	}
	for len(p) > 0 {
		into := &w.first
		if len(w.first) == w.part {
			into = &w.buf
		}
		take := min(len(p), w.part-len(*into))
		*into = append(*into, p[:take]...)
		p, n, w.total = p[take:], n+take, w.total+int64(take)
		if len(w.buf) == w.part {
			if err := w.flush(); err != nil {
				w.err = err
				return n, err
			}
		}
	}
	return n, nil
}

// WriteAt rewrites bytes already written. Only the first part can be rewritten:
// the rest is in the store by then.
func (w *Writer) WriteAt(p []byte, off int64) (int, error) {
	if err := w.usable(); err != nil {
		return 0, err
	}
	if off < 0 || off+int64(len(p)) > int64(len(w.first)) {
		return 0, fmt.Errorf("msks3: cannot rewrite %d bytes at %d: only the first %d of the object can be", len(p), off, len(w.first))
	}
	return copy(w.first[off:], p), nil
}

func (w *Writer) usable() error {
	if w.err != nil {
		return w.err
	}
	if w.done {
		return errors.New("msks3: the object is already closed")
	}
	return nil
}

// flush sends the part being filled, starting the upload in parts if this is the
// first to go.
func (w *Writer) flush() error {
	if w.total > maxObject {
		return fmt.Errorf("msks3: the object is past %d bytes (5 TiB), the most a store takes", int64(maxObject))
	}
	if w.id == "" {
		id, err := w.up.begin()
		if err != nil {
			return err
		}
		if r := w.up.cfg.Resume; r != nil && r.Began != nil {
			if err := r.Began(id); err != nil {
				// Nobody will know of it to go on with it.
				if e := w.up.discard(id); e != nil {
					return fmt.Errorf("%w (and the upload just begun could not be discarded: %v)", err, e)
				}
				return err
			}
		}
		w.id = id
	}
	n := w.next
	if n > maxParts {
		return fmt.Errorf("msks3: the object needs more than %d parts of %d bytes: it was expected to have %d", maxParts, w.part, w.up.size)
	}
	w.next++
	if cap(w.slots) == 1 { // one after another: nothing to hand over
		etag, err := w.send(n, w.buf)
		if err != nil {
			return err
		}
		w.parts = append(w.parts, completedPart{n, etag})
		w.stored += int64(len(w.buf))
		w.buf = w.buf[:0]
		w.up.progress(w.stored)
		return nil
	}
	// The part goes on its own and another buffer takes what is written next.
	w.slots <- struct{}{}
	w.mu.Lock()
	err := w.failed
	data := w.buf
	if k := len(w.spare); k > 0 {
		w.buf, w.spare = w.spare[k-1][:0], w.spare[:k-1]
	} else {
		w.buf = make([]byte, 0, w.part)
	}
	w.mu.Unlock()
	if err != nil {
		<-w.slots
		return err
	}
	w.wg.Add(1)
	go func() {
		defer func() { <-w.slots; w.wg.Done() }()
		etag, err := w.send(n, data)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.spare = append(w.spare, data)
		if err != nil {
			if w.failed == nil {
				w.failed = err
			}
			return
		}
		w.parts = append(w.parts, completedPart{n, etag})
		w.stored += int64(len(data))
		w.up.progress(w.stored)
	}()
	return nil
}

// arrived waits for the parts on their way and says how they went.
func (w *Writer) arrived() error {
	w.wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

func (w *Writer) send(n int, data []byte) (etag string, err error) {
	if p, ok := w.had[n]; ok && p.size == int64(len(data)) {
		sum := md5.Sum(data)
		if strings.EqualFold(strings.Trim(p.etag, `"`), hex.EncodeToString(sum[:])) {
			w.resumed.Add(1)
			return p.etag, nil
		}
	}
	one := *w.up
	one.r = bytes.NewReader(data)
	resp, err := one.data([]string{"partNumber", strconv.Itoa(n), "uploadId", w.id}, 0, int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("part %d: %w", n, err)
	}
	return resp.etag, nil
}

// Close sends what is left, the first part last, and has the store put the object
// together: only then does it replace the one that was there. If that fails, or
// the Writer had failed before, everything sent is discarded and the error
// returned. Closing twice does nothing the second time.
func (w *Writer) Close() error {
	if w.done {
		return w.err
	}
	if w.err == nil {
		w.err = w.finish()
	}
	if w.err != nil {
		err := w.err
		if e := w.Abort(); e != nil {
			err = fmt.Errorf("%w (and %v)", err, e)
		}
		w.err = err
		return err
	}
	w.done, w.first, w.buf, w.spare = true, nil, nil, nil
	w.cancel()
	w.up.progress(w.total)
	return nil
}

func (w *Writer) finish() error {
	if w.id == "" && len(w.buf) == 0 { // it all fits in one request
		one := *w.up
		one.r = bytes.NewReader(w.first)
		resp, err := one.data(nil, 0, int64(len(w.first)))
		w.etag = resp.etag
		return err
	}
	if len(w.buf) > 0 {
		if err := w.flush(); err != nil {
			return err
		}
	}
	if err := w.arrived(); err != nil {
		return err
	}
	etag, err := w.send(1, w.first)
	if err != nil {
		return err
	}
	sort.Slice(w.parts, func(i, j int) bool { return w.parts[i].PartNumber < w.parts[j].PartNumber })
	w.etag, err = w.up.finish(w.id, append([]completedPart{{1, etag}}, w.parts...))
	return err
}

// Abort gives the object up: what was sent is discarded and the store keeps what
// it had. After [Writer.Close] it does nothing, so it can be deferred. With
// [Config].Resume the parts sent are not discarded: they stay to be gone on with.
func (w *Writer) Abort() error {
	if w.done {
		return nil
	}
	w.done, w.first, w.buf = true, nil, nil
	if w.err == nil {
		w.err = errors.New("msks3: the object was given up")
	}
	// The parts on their way are stopped and waited for: one that arrived after
	// the upload was discarded would stay in the store.
	w.cancel()
	w.wg.Wait()
	w.spare = nil
	if w.id == "" || w.keep { // kept: to be gone on with
		return nil
	}
	id := w.id
	w.id = ""
	if err := w.up.discard(id); err != nil {
		return fmt.Errorf("msks3: the parts already stored could not be discarded: %w", err)
	}
	return nil
}

// ETag is the one the store gave the object, once closed.
func (w *Writer) ETag() string { return w.etag }

// Parts is in how many pieces the object went to the store, once closed: one when
// it fitted in a single request.
func (w *Writer) Parts() int {
	if !w.done || w.etag == "" {
		return 0
	}
	return len(w.parts) + 1
}

// Resumed is how many parts did not have to be sent, because the store had them
// from the upload that was gone on with.
func (w *Writer) Resumed() int { return int(w.resumed.Load()) }

// Size is how many bytes have been written.
func (w *Writer) Size() int64 { return w.total }
