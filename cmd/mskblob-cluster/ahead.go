package main

import (
	"io"
)

// ahead reads a stretch of something in pieces, several at once, and gives them in
// their order: what a store sends slowly over one connection comes fast over many,
// and whoever reads sees one stream.
type ahead struct {
	queue chan chan piece
	stop  chan struct{}
	cur   []byte
	err   error
}

type piece struct {
	data []byte
	err  error
}

// readAhead starts reading r from byte from up to byte to, in pieces of size bytes,
// parallel of them at a time. Close it when done with it.
func readAhead(r io.ReaderAt, from, to int64, size, parallel int) *ahead {
	a := &ahead{queue: make(chan chan piece, parallel), stop: make(chan struct{})}
	go func() {
		defer close(a.queue)
		for off := from; off < to; off += int64(size) {
			n := min(int64(size), to-off)
			got := make(chan piece, 1)
			select {
			case a.queue <- got: // waits while as many as parallel are not yet taken
			case <-a.stop:
				return
			}
			go func(off, n int64) {
				buf := make([]byte, n)
				_, err := r.ReadAt(buf, off)
				if err == io.EOF {
					err = nil // a piece that ends where the whole ends
				}
				got <- piece{buf, err}
			}(off, n)
		}
	}()
	return a
}

func (a *ahead) Read(p []byte) (int, error) {
	for len(a.cur) == 0 {
		if a.err != nil {
			return 0, a.err
		}
		got, ok := <-a.queue
		if !ok {
			a.err = io.EOF
			return 0, io.EOF
		}
		pc := <-got
		if pc.err != nil {
			a.err = pc.err
			return 0, pc.err
		}
		a.cur = pc.data
	}
	n := copy(p, a.cur)
	a.cur = a.cur[n:]
	return n, nil
}

// Close gives up what was not read.
func (a *ahead) Close() {
	close(a.stop)
	for range a.queue { // lets the pieces on their way be dropped
	}
}
