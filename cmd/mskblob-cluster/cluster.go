package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pablo-botella/mskblob/internal/remote"
)

// defaultAddr is where the cluster is served when its file does not say: this machine
// only, since what asks is expected to be another server on it.
const defaultAddr = "127.0.0.1:8080"

// cluster is the file every command works from, and the only thing they are given:
// routes, and the blob each one is read from.
//
// A route is the beginning of a path, "/data/2401", and whatever follows it is looked
// up in its blob: "/data/2401/a/b.pdf" is the entry "a/b.pdf" of the blob of
// "/data/2401". What asks knows nothing of blobs or of where they are.
type cluster struct {
	Credentials string          `json:"credentials"` // for s3:// locations; empty = the file MSKBLOB_CREDENTIALS names
	DB          string          `json:"db"`          // the index of the cluster; empty = the cluster file, ended in .db
	Addr        string          `json:"addr"`        // where serve listens; empty = defaultAddr
	TLS         *tlsConfig      `json:"tls"`         // HTTPS, as in mskblob serve
	Recurse     bool            `json:"recurse"`     // the folders of source_original are read with what is under them
	RawRoutes   json.RawMessage `json:"routes"`      // the routes, written here or the table they are in
	RawHosts    json.RawMessage `json:"hosts"`       // the virtual servers, by domain: written here or the table they are in
	Tokens      *tokens         `json:"tokens"`      // who may ask serve; left out = whoever asks
	URLs        *urlsConfig     `json:"urls"`        // addresses made up by an application, in MySQL
	Reload      string          `json:"reload"`      // the address that makes serve read all this again; empty = none
	Certs       string          `json:"certs"`       // a folder of PKCS#12 files: the certificates, whatever domains they are for

	// Routes is every blob of the cluster by the name its index knows it by: the
	// routes as they are written, and the static paths of each virtual server as
	// //domain/path.
	Routes map[string]route `json:"-"`
	Hosts  map[string]*host `json:"-"`

	file  string   // where it was read from
	names []string // the routes, the longest first
	plain bool     // it has routes of its own, for whatever domain asks
}

// tlsConfig turns HTTPS on, with the names mskblob serve gives the same thing.
type tlsConfig struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

// route is where the files under one path are.
type route struct {
	// Location is the blob, a file or s3://id/key. It is always a blob. Several are
	// copies of the same one, and the next is read when one fails.
	Location locations `json:"location"`

	// Source is the folder the blob was made from, when it was made straight out of
	// one and that folder is still there. It is never a blob and nothing is ever
	// served from it: it is only what `report -source` compares the blob with.
	Source string `json:"source_original"`
}

// locations is one location or a list of them.
type locations []string

func (l *locations) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*l = locations{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New(`"location" is a blob, or a list of copies of it`)
	}
	*l = many
	return nil
}

// loadCluster reads the cluster file and checks all of it, so that nothing is found
// wrong halfway through. Paths in it are relative to where it is.
func loadCluster(file string) (*cluster, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read the cluster file: %w", err)
	}
	g := &cluster{file: file}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelt field would otherwise be a setting left out
	if err := dec.Decode(g); err != nil {
		return nil, fmt.Errorf("cluster file %q: %w", file, err)
	}
	fail := func(format string, a ...any) (*cluster, error) {
		return nil, fmt.Errorf("cluster file %q: %s", file, fmt.Sprintf(format, a...))
	}
	g.Credentials = g.beside(g.Credentials)
	if err := g.readRoutes(); err != nil {
		return fail("%v", err)
	}
	if err := g.readHosts(); err != nil {
		return fail("%v", err)
	}
	g.plain = len(g.Routes) > 0
	if !g.plain && len(g.Hosts) == 0 {
		return fail(`it has no routes: "routes":{"/path":{"location":"file.blob"}}, or "hosts"`)
	}
	if g.DB == "" {
		g.DB = strings.TrimSuffix(file, filepath.Ext(file)) + ".db"
	} else {
		g.DB = g.beside(g.DB)
	}
	if g.Addr == "" {
		g.Addr = defaultAddr
	}
	if g.TLS != nil {
		if g.TLS.Cert == "" || g.TLS.Key == "" {
			return fail(`"tls" takes both "cert" and "key"`)
		}
		g.TLS.Cert, g.TLS.Key = g.beside(g.TLS.Cert), g.beside(g.TLS.Key)
	}
	for name, r := range g.Routes {
		switch {
		case !strings.HasPrefix(name, "/") || name == "/":
			return fail("route %q: a route is a path that begins with a slash and names something, like /data/2401", name)
		case strings.HasSuffix(name, "/") || strings.Contains(name, "//"):
			return fail("route %q: a route has no empty parts and does not end in a slash", name)
		}
		if err := g.checkRoute(&r); err != nil {
			return fail("route %q %v", name, err)
		}
		g.Routes[name] = r
	}
	if err := g.checkHosts(); err != nil {
		return fail("%v", err)
	}
	for name := range g.Routes {
		g.names = append(g.names, name)
	}
	if g.Certs != "" {
		g.Certs = g.beside(g.Certs)
		if fi, err := os.Stat(g.Certs); err != nil || !fi.IsDir() {
			return fail(`"certs" is a folder of .pfx files, and %q is not one`, g.Certs)
		}
	}
	if g.Reload != "" && (!strings.HasPrefix(g.Reload, "/") || len(g.Reload) < 2) {
		return fail(`"reload" is the address that makes serve read the cluster again, a path: "/-/reload"`)
	}
	if err := g.checkTokens(); err != nil {
		return fail("%v", err)
	}
	if err := g.checkURLs(); err != nil {
		return fail("%v", err)
	}
	// The longest first, so that of two routes one inside the other the inner wins.
	sort.Slice(g.names, func(i, j int) bool {
		if len(g.names[i]) != len(g.names[j]) {
			return len(g.names[i]) > len(g.names[j])
		}
		return g.names[i] < g.names[j]
	})
	return g, nil
}

// checkRoute checks where a route is read from, and leaves its paths ready to be
// opened from anywhere.
func (g *cluster) checkRoute(r *route) error {
	if len(r.Location) == 0 {
		return errors.New(`has no "location": the blob it is read from`)
	}
	for i, loc := range r.Location {
		if loc == "" {
			return errors.New(`has an empty "location"`)
		}
		if remote.IsRemote(loc) {
			if _, _, _, err := remote.Locate(loc, g.Credentials); err != nil {
				return err
			}
			continue
		}
		r.Location[i] = g.beside(loc)
	}
	if r.Source != "" {
		if remote.IsRemote(r.Source) {
			return fmt.Errorf(`"source_original" is the folder on disk the blob was made from, not %q`, r.Source)
		}
		r.Source = g.beside(r.Source)
		if fi, err := os.Stat(r.Source); err == nil && !fi.IsDir() {
			return fmt.Errorf(`"source_original" is a folder, and %q is a file: a blob goes in "location"`, r.Source)
		}
	}
	return nil
}

// beside makes a path of the cluster file one that can be opened from anywhere.

func (g *cluster) beside(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(filepath.Dir(g.file), p)
}

// sorted returns the routes in the order they are listed in.
func (g *cluster) sorted() []string {
	names := append([]string(nil), g.names...)
	sort.Strings(names)
	return names
}

// match finds the route a path is under and what is left of the path after it.
func (g *cluster) match(path string) (name, rest string, ok bool) {
	for _, n := range g.names {
		if strings.HasPrefix(path, n) && len(path) > len(n) && path[len(n)] == '/' {
			return n, path[len(n)+1:], true
		}
	}
	return "", "", false
}
