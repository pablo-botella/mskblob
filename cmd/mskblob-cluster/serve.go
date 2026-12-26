package main

import (
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pablo-botella/mskblob"
)

// server answers GET and HEAD for the files of a cluster: the route of the path says
// which blob, the index says where in it, and only those bytes are read.
type server struct {
	g  *cluster
	st *store

	mu     sync.Mutex
	mounts map[string]*mount
	gate   gate   // who may ask; nil = whoever asks
	links  *links // the addresses made up by an application; nil = none

	hostLinks map[string]*links // those of the virtual servers, by domain
	linksDB   *sql.DB           // the database all of them are asked of
	proxies   map[string]*proxy // the paths handed to another server, by domain and path
	certs     *certs            // the certificates, by domain; nil = plain HTTP
}

// mount is a route in use: its blob, and how its names are looked up.
type mount struct {
	once   sync.Once
	err    error
	c      *copies
	nocase bool
}

func newServer(g *cluster, st *store) *server {
	return &server{g: g, st: st, mounts: map[string]*mount{}}
}

// open gets a cluster ready to be served, with all it says: its tokens, its
// addresses, the servers its paths are handed to and its certificates. access says
// who it answers.
func open(g *cluster, st *store) (s *server, access string, err error) {
	s = newServer(g, st)
	defer func() {
		if err != nil {
			s.shut()
		}
	}()
	access = "to whoever asks"
	if s.gate, err = g.openGate(); err != nil {
		return nil, "", err
	} else if s.gate != nil {
		access = s.gate.what()
	}
	if s.links, s.hostLinks, s.linksDB, err = g.openLinks(); err != nil {
		return nil, "", err
	}
	if s.links != nil {
		access += fmt.Sprintf("; addresses under %s from %s", s.links.base, s.links.where)
	}
	for domain, l := range s.hostLinks {
		access += fmt.Sprintf("; %s: addresses under %s from %s", domain, l.base, l.where)
	}
	s.proxies = map[string]*proxy{}
	for domain, h := range g.Hosts {
		for p, t := range h.Router {
			s.proxies[domain+p] = newProxy(domain, p, t)
		}
	}
	if s.certs, err = g.openCerts(); err != nil {
		return nil, "", err
	}
	return s, access, nil
}

// shut releases everything a served cluster holds.
func (s *server) shut() {
	s.Close()
	if s.gate != nil {
		s.gate.close()
	}
	if s.linksDB != nil {
		s.linksDB.Close()
	}
}

// mount returns a route ready to be read. The first time it is asked for, the blob
// is opened and compared with the index, which is made again when the blob is not
// the one it was made from. A route that failed is tried again the next time.
func (s *server) mount(name string) (*mount, error) {
	s.mu.Lock()
	m := s.mounts[name]
	if m == nil {
		m = &mount{}
		s.mounts[name] = m
	}
	s.mu.Unlock()
	m.once.Do(func() {
		c := newCopies(name, s.g.Routes[name].Location, s.g.Credentials, "")
		changed, err := indexFrom(s.st, c, false)
		if err == nil {
			var b blobRow
			if b, _, err = s.st.blob(name); err == nil {
				m.c, m.nocase = c, b.NoCase
				if changed {
					fmt.Fprintf(os.Stderr, "%s: indexed, %d files, id %s\n", name, b.Files, b.ID)
				}
				return
			}
		}
		c.Close()
		m.err = err
	})
	if m.err != nil {
		s.mu.Lock()
		if s.mounts[name] == m {
			delete(s.mounts, name)
		}
		s.mu.Unlock()
		return nil, m.err
	}
	return m, nil
}

// Close releases the blobs that were opened.
func (s *server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, m := range s.mounts {
		if m.c != nil {
			m.c.Close()
		}
		delete(s.mounts, name)
	}
}

// readOnly tells whether a request only reads, and answers it when it does not.
func readOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	return false
}

// asks tells who a request comes from, when the cluster takes tokens, and answers
// it when that is nobody it knows. Who asks is told before anything is said about
// what there is.
func (s *server) asks(w http.ResponseWriter, r *http.Request) (who *grant, ok bool) {
	if s.gate == nil {
		return nil, true
	}
	if token, ok := bearer(r); ok {
		var err error
		if who, err = s.gate.who(token); err != nil {
			fmt.Fprintf(os.Stderr, "tokens: %v\n", err)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return nil, false
		}
	}
	if who == nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return nil, false
	}
	return who, true
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h, domain := s.g.host(r.Host); h != nil {
		s.serveHost(w, r, domain, h)
		return
	}
	// An address made up by an application is its own leave to ask: no token.
	if s.links != nil {
		if k, ok := strings.CutPrefix(r.URL.Path, s.links.base); ok {
			s.serveLink(w, r, s.links, k, s.g.match)
			return
		}
	}
	if !s.g.plain {
		http.NotFound(w, r) // a domain that is none of the virtual servers
		return
	}
	if !readOnly(w, r) {
		return
	}
	who, ok := s.asks(w, r)
	if !ok {
		return
	}
	route, name, ok := s.g.match(r.URL.Path)
	if !ok || name == "" {
		http.NotFound(w, r)
		return
	}
	if who != nil && !who.may(route) {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	s.serveFile(w, r, route, name)
}

// serveHost answers a request for a domain that is a virtual server: with an
// address made up by an application, with a file of one of its blobs, or with what
// another server says, whichever the path is of.
func (s *server) serveHost(w http.ResponseWriter, r *http.Request, domain string, h *host) {
	if l := s.hostLinks[domain]; l != nil {
		if k, ok := strings.CutPrefix(r.URL.Path, l.base); ok {
			s.serveLink(w, r, l, k, func(file string) (string, string, bool) {
				if p, rest, ok := h.match(file); ok {
					if _, is := h.Static[p]; is {
						return staticRoute(domain, p), rest, true
					}
				}
				return s.g.match(file)
			})
			return
		}
	}
	p, rest, ok := h.match(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// What is handed to another server is that server's to let in or not: no
	// token of the cluster is asked for.
	if px := s.proxies[domain+p]; px != nil {
		px.ServeHTTP(w, r)
		return
	}
	if !readOnly(w, r) {
		return
	}
	who, ok := s.asks(w, r)
	if !ok {
		return
	}
	route := staticRoute(domain, p)
	if who != nil && !who.may(route) {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	s.serveStatic(w, r, route, rest, h.Static[p])
}

// serveStatic writes a file of a static path of a domain. A path that names a
// folder is answered with its default document, and one that names no file, with
// the file that has one of the endings that may be left out.
func (s *server) serveStatic(w http.ResponseWriter, r *http.Request, route, name string, how static) {
	m, err := s.mount(route)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", route, err)
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	failed := false
	find := func(name string) (entry, bool) {
		e, ok, err := s.st.entry(route, fold(name, m.nocase))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", route, err)
			failed = true
			return e, false
		}
		return e, ok && e.Served
	}
	document := func(folder string) (entry, bool) {
		for _, d := range how.Default {
			if e, ok := find(folder + d); ok {
				return e, true
			}
		}
		return entry{}, false
	}
	var (
		e  entry
		ok bool
	)
	switch folder := name == "" || strings.HasSuffix(name, "/"); {
	case folder && strings.HasSuffix(r.URL.Path, "/"):
		e, ok = document(name)
	case folder: // the path itself, without the slash that makes it a folder
		if _, is := document(name); is {
			s.toFolder(w, r)
			return
		}
	default:
		if e, ok = find(name); !ok {
			for _, ext := range how.Strip {
				if e, ok = find(name + ext); ok {
					break
				}
			}
		}
		if !ok && !failed {
			if _, is := document(name + "/"); is {
				s.toFolder(w, r)
				return
			}
		}
	}
	switch {
	case failed:
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	case !ok:
		http.NotFound(w, r)
	default:
		s.send(w, r, m, e)
	}
}

// toFolder sends who asked for a folder without its last slash to ask for it with
// it, so that what its document names beside itself is looked for inside it.
func (s *server) toFolder(w http.ResponseWriter, r *http.Request) {
	to := r.URL.EscapedPath() + "/"
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusMovedPermanently)
}

// serveFile writes a file of a route, or the stretch of it that was asked for.
func (s *server) serveFile(w http.ResponseWriter, r *http.Request, route, name string) {
	m, err := s.mount(route)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", route, err)
		http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		return
	}
	e, ok, err := s.st.entry(route, fold(name, m.nocase))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", route, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if !ok || !e.Served {
		http.NotFound(w, r)
		return
	}
	s.send(w, r, m, e)
}

// send writes an entry of a blob, or the stretch of it that was asked for.
func (s *server) send(w http.ResponseWriter, r *http.Request, m *mount, e entry) {
	w.Header().Set("ETag", `"`+strconv.FormatUint(uint64(e.CRC32), 16)+`"`)
	ct := e.Mime
	if ct == "" {
		ct = mskblob.MimeByExt(e.Name)
	}
	w.Header().Set("Content-Type", ct)
	http.ServeContent(w, r, "", time.Time{}, io.NewSectionReader(m.c, e.Offset, e.Size))
}

// listen opens the address of the cluster, over HTTPS when it has certificates:
// the one to answer with is asked of what is being served at the time, by the
// domain the connection is for.
func listen(g *cluster, l *live) (net.Listener, string, error) {
	ln, err := net.Listen("tcp", g.Addr)
	if err != nil {
		return nil, "", err
	}
	if l.cur.Load().certs == nil {
		return ln, "http://" + ln.Addr().String(), nil
	}
	cfg := &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		c := l.cur.Load().certs
		if c == nil {
			return nil, errors.New("the cluster has no certificates any more")
		}
		return c.get(hello.ServerName)
	}}
	return tls.NewListener(ln, cfg), "https://" + ln.Addr().String(), nil
}

func cmdServe(g *cluster, st *store, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("serve takes the cluster file and nothing else: where it listens is its \"addr\"")
	}
	say := func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }
	if _, err := settle(g, st, false, false, say); err != nil {
		return err
	}
	h, access, err := open(g, st)
	if err != nil {
		return err
	}
	l := &live{file: g.file, st: st}
	l.cur.Store(h)
	defer func() { l.cur.Load().shut() }()
	ln, url, err := listen(g, l)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("%d routes", len(g.Routes))
	if len(g.Hosts) > 0 {
		what += fmt.Sprintf(" and %d hosts", len(g.Hosts))
	}
	fmt.Fprintf(os.Stderr, "serving %s at %s, %s\n", what, url, access)
	srv := &http.Server{Handler: l, ReadHeaderTimeout: 30 * time.Second}
	return srv.Serve(ln)

}
