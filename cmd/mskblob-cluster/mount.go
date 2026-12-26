package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/internal/remote"
	"github.com/pablo-botella/mskblob/msks3"
)

// copies reads the blob of a route from whichever of its locations answers. They
// are all the same blob, so a read that fails on one is made again on the next,
// and the one that worked is the one asked first from then on.
type copies struct {
	route string
	locs  []string
	creds string
	block int // bytes asked of a store at once; 0 = what msks3 takes

	mu   sync.Mutex
	id   string     // the blob every copy must be; "" until one has been opened
	open []*replica // by location; nil = not opened, or dropped
	cur  int        // the location read first
}

// replica is one location, opened.
type replica struct {
	at    io.ReaderAt
	size  int64
	hdr   mskblob.Header
	close func()
}

func newCopies(route string, locs []string, creds, id string) *copies {
	return &copies{route: route, locs: locs, creds: creds, id: id, open: make([]*replica, len(locs))}
}

// get returns location k opened, opening it when it is not. One that holds another
// blob than the rest is refused: reading it would give the bytes of other files.
func (c *copies) get(k int) (*replica, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open[k] != nil {
		return c.open[k], nil
	}
	cp, err := openCopy(c.locs[k], c.creds, c.block)
	if err != nil {
		return nil, err
	}
	if c.id != "" && cp.hdr.ID != c.id {
		cp.close()
		return nil, fmt.Errorf("it holds another blob, %s, and the route is indexed as %s: run index, or restart the server", cp.hdr.ID, c.id)
	}
	c.id = cp.hdr.ID
	c.open[k] = cp
	return cp, nil
}

// drop forgets location k, so that it is opened again the next time.
func (c *copies) drop(k int, cp *replica) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open[k] == cp {
		cp.close()
		c.open[k] = nil
	}
}

// first returns the first location that opens, and which one it is.
func (c *copies) first() (*replica, string, error) {
	c.mu.Lock()
	start := c.cur
	c.mu.Unlock()
	var failed []error
	for i := range c.locs {
		k := (start + i) % len(c.locs)
		cp, err := c.get(k)
		if err == nil {
			c.prefer(k)
			return cp, c.locs[k], nil
		}
		failed = append(failed, fmt.Errorf("%s: %w", c.locs[k], err))
	}
	return nil, "", errors.Join(failed...)
}

func (c *copies) prefer(k int) {
	c.mu.Lock()
	c.cur = k
	c.mu.Unlock()
}

// ReadAt implements [io.ReaderAt] over the copies.
func (c *copies) ReadAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	start := c.cur
	c.mu.Unlock()
	var failed []error
	for i := range c.locs {
		k := (start + i) % len(c.locs)
		cp, err := c.get(k)
		if err == nil {
			var n int
			if n, err = cp.at.ReadAt(p, off); err == nil || err == io.EOF {
				if k != start {
					c.prefer(k)
					fmt.Fprintf(os.Stderr, "%s: reading from %s now\n", c.route, c.locs[k])
				}
				return n, err
			}
			c.drop(k, cp) // an object that changed stays changed until opened again
		}
		fmt.Fprintf(os.Stderr, "%s: %s: %v\n", c.route, c.locs[k], err)
		failed = append(failed, fmt.Errorf("%s: %w", c.locs[k], err))
	}
	return 0, errors.Join(failed...)
}

// Close releases what is open.
func (c *copies) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, cp := range c.open {
		if cp != nil {
			cp.close()
			c.open[k] = nil
		}
	}
}

// openCopy opens a blob where it is, a file or s3://id/key, and reads its header.
func openCopy(loc, creds string, block int) (*replica, error) {
	cp := &replica{close: func() {}}
	if remote.IsRemote(loc) {
		cfg, bucket, key, err := remote.Locate(loc, creds)
		if err != nil {
			return nil, err
		}
		cfg.BlockSize = block
		obj, err := msks3.Open(cfg, bucket, key)
		if err != nil {
			return nil, err
		}
		cp.at, cp.size = obj, obj.Size()
	} else {
		f, err := os.Open(loc)
		if err != nil {
			return nil, err
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		cp.at, cp.size, cp.close = f, fi.Size(), func() { f.Close() }
	}
	var err error
	if cp.hdr, err = mskblob.ReadHeaderAt(cp.at, cp.size); err != nil {
		cp.close()
		return nil, err
	}
	return cp, nil
}

// indexRoute makes the index of a route match the blob that is there now. A route
// whose blob is the one already indexed is left as it is, unless force.
func indexRoute(g *cluster, st *store, name string, force bool) (changed bool, err error) {
	c := newCopies(name, g.Routes[name].Location, g.Credentials, "")
	defer c.Close()
	return indexFrom(st, c, force)
}

// indexFrom is indexRoute over copies already made, which are left open.
func indexFrom(st *store, c *copies, force bool) (changed bool, err error) {
	cp, loc, err := c.first()
	if err != nil {
		return false, err
	}
	have, ok, err := st.blob(c.route)
	if err != nil {
		return false, err
	}
	if ok && have.ID == cp.hdr.ID && !force {
		return false, nil
	}
	b, err := mskblob.OpenReaderAt(cp.at, cp.size)
	if err != nil {
		return false, fmt.Errorf("%s: %w", loc, err)
	}
	defer b.Close()
	if err := st.index(c.route, loc, b.Header(), b.Items()); err != nil {
		return false, fmt.Errorf("%s: %w", loc, err)
	}
	return true, nil
}

// settle leaves the index with the routes of the cluster and no others: those that
// left the cluster are forgotten, and those never indexed are indexed now. With all,
// every route is looked at, and one whose blob was replaced is indexed again.
//
// A route that cannot be read is told and left for later: the rest of the cluster is
// not held up by it.
func settle(g *cluster, st *store, all, force bool, say func(format string, a ...any)) (failed int, err error) {
	had, err := st.routes()
	if err != nil {
		return 0, err
	}
	known := map[string]bool{}
	for _, r := range had {
		if _, ok := g.Routes[r]; !ok {
			if err := st.forget(r); err != nil {
				return 0, err
			}
			say("%s: no longer in the cluster, forgotten", r)
			continue
		}
		known[r] = true
	}
	for _, r := range g.sorted() {
		if known[r] && !all {
			continue
		}
		changed, err := indexRoute(g, st, r, force)
		switch {
		case err != nil:
			failed++
			say("%s: cannot be indexed: %v", r, err)
		case changed:
			b, _, _ := st.blob(r)
			say("%s: indexed, %d files, %s, id %s", r, b.Files, mib(b.Bytes), b.ID)
		case all:
			say("%s: as it was", r)
		}
	}
	return failed, nil
}

// mib writes a number of bytes as MiB, or as bytes when it is under one.
func mib(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}
