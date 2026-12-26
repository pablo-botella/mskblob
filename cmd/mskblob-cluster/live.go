package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// grace is how long what was being served is kept open after the cluster is read
// again, for the requests that were being answered with it.
var grace = 30 * time.Second

// live is a cluster being served that can be read again without stopping: what
// answers is changed for what the cluster says now, all at once.
type live struct {
	file string
	st   *store
	cur  atomic.Pointer[server]

	mu sync.Mutex // one reading at a time
}

func (l *live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s := l.cur.Load()
	if s.g.Reload != "" && r.URL.Path == s.g.Reload {
		l.reload(w, r, s)
		return
	}
	s.ServeHTTP(w, r)
}

// local tells whether a request was made on this machine, and not handed over by
// a proxy that is on it.
func local(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return false
	}
	for _, h := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	return true
}

// reload reads the cluster again: its file and the tables it names. What is new
// is indexed, what left is forgotten, and a blob that was replaced is indexed
// again. A cluster that cannot be read changes nothing.
//
// It is answered only to this machine; anybody else is told there is no such
// address.
func (l *live) reload(w http.ResponseWriter, r *http.Request, s *server) {
	if !local(r) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.asks(w, r); !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(err error) {
		fmt.Fprintf(os.Stderr, "reload: not applied: %v\n", err)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "not applied, what was being served goes on: %v\n", err)
	}
	g, err := loadCluster(l.file)
	if err != nil {
		refuse(err)
		return
	}
	var said strings.Builder
	failed, err := settle(g, l.st, true, false, func(format string, a ...any) {
		fmt.Fprintf(&said, format+"\n", a...)
	})
	if err != nil {
		refuse(err)
		return
	}
	next, access, err := open(g, l.st)
	if err != nil {
		refuse(err)
		return
	}
	old := l.cur.Swap(next)
	time.AfterFunc(grace, old.shut)
	if (old.certs == nil) != (next.certs == nil) || old.g.Addr != g.Addr {
		fmt.Fprintln(&said, `"addr", and whether there are certificates at all, are taken only when serve starts`)
	}
	fmt.Fprintf(&said, "%d routes, %d hosts, %d that could not be read; %s\n", len(g.Routes), len(g.Hosts), failed, access)
	fmt.Fprintf(os.Stderr, "reload:\n%s", said.String())
	fmt.Fprint(w, said.String())
}
