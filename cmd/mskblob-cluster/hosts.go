package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"
)

// host is a virtual server: what one domain is answered with. It has three kinds
// of paths, and a path is of one kind only.
//
// A cluster with no hosts answers the same whatever the domain asked for; one with
// hosts answers each domain with its own, the domain "*" standing for every other.
type host struct {
	Cert   string            `json:"cert"`   // its certificate, PEM; with "key"
	Key    string            `json:"key"`    // the key of the certificate, PEM, not encrypted
	URLs   *hostURLs         `json:"urls"`   // addresses made up by an application
	Static map[string]static `json:"static"` // paths read from a blob
	Router map[string]target `json:"router"` // paths handed to another server

	paths []string // those of static and router, the longest first
}

// hostURLs is the addresses made up by an application that a domain answers. The
// database is that of the "urls" of the cluster, and so are the table and the
// names of its columns unless said here.
type hostURLs struct {
	Base    string            `json:"base"`
	Table   string            `json:"table"`
	Columns map[string]string `json:"columns"`
}

// static is a path of a domain read from a blob: a route, and how a path that
// names no file is answered.
type static struct {
	route

	// Default is what is served for a folder: "/" and "/folder/".
	Default []string `json:"default_document"`

	// Strip is the endings a path may leave out: with ".html", /about finds
	// about.html.
	Strip []string `json:"remove_extensions"`
}

// target is where the requests under a path of a domain are handed to: another
// server, and what the path begins with there. /api/login, under the path /api
// handed to http://127.0.0.1:3000/internal, is asked there as /internal/login.
type target struct {
	To      string   `json:"to"`
	Methods []string `json:"methods"` // the only ones handed over; none said = all of them

	url *url.URL
}

func (t *target) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &t.To); err == nil {
		return nil
	}
	type plain target
	if err := strictJSON(b, (*plain)(t)); err != nil {
		return errors.New(`a path of "router" is where it is handed to, "http://host:port/path", or {"to": "..", "methods": [".."]}`)
	}
	return nil
}

// kvTable is a table of keys and values in a database, SQLite or MySQL, that
// something else keeps: what the routes or the hosts of a cluster are read from
// when they are not written in its file.
type kvTable struct {
	SQLite string       `json:"sqlite"`
	MySQL  *mysqlConfig `json:"mysql"`
	Table  string       `json:"table"`
	K      string       `json:"k"` // the route, or the domain
	V      string       `json:"v"` // text with JSON: what would be written in the file for it
}

// asTable tells whether what a cluster file has for its routes or its hosts is the
// table they are in, and not they themselves: neither a route nor a host is text.
func asTable(raw json.RawMessage) (*kvTable, bool, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, false, err
	}
	if v := bytes.TrimSpace(keys["table"]); len(v) == 0 || v[0] != '"' {
		return nil, false, nil
	}
	t := &kvTable{}
	if err := strictJSON(raw, t); err != nil {
		return nil, true, err
	}
	return t, true, nil
}

// read returns every key of the table with its value.
func (t *kvTable) read(g *cluster) (map[string]string, error) {
	switch {
	case (t.SQLite == "") == (t.MySQL == nil):
		return nil, errors.New(`a table is in one database: "sqlite" or "mysql"`)
	case !identifier.MatchString(t.Table) || !identifier.MatchString(t.K) || !identifier.MatchString(t.V):
		return nil, errors.New(`a table takes "table", "k" and "v": the table and its columns of keys and values, named with letters, digits and _`)
	}
	var (
		db  *sql.DB
		err error
	)
	if t.SQLite != "" {
		file := g.beside(t.SQLite)
		if _, err := os.Stat(file); err != nil {
			return nil, err
		}
		db, err = sql.Open("sqlite3", file+"?_busy_timeout=5000&_query_only=1")
	} else {
		if t.MySQL.Addr == "" || t.MySQL.DB == "" || t.MySQL.User == "" {
			return nil, errors.New(`"mysql" takes "addr" (host:port), "db" and "user"`)
		}
		db, err = openMySQL(t.MySQL)
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(fmt.Sprintf("SELECT `%s`, `%s` FROM `%s`", t.K, t.V, t.Table))
	if err != nil {
		return nil, fmt.Errorf("the table %s: %w", t.Table, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v sql.NullString
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("the table %s: %w", t.Table, err)
		}
		if _, twice := out[k.String]; twice {
			return nil, fmt.Errorf("the table %s has %q twice", t.Table, k.String)
		}
		out[k.String] = v.String
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("the table %s: %w", t.Table, err)
	}
	return out, nil
}

// readRoutes takes the routes of the cluster from its file, or from the table the
// file names.
func (g *cluster) readRoutes() error {
	g.Routes = map[string]route{}
	if len(g.RawRoutes) == 0 || string(bytes.TrimSpace(g.RawRoutes)) == "null" {
		return nil
	}
	t, is, err := asTable(g.RawRoutes)
	switch {
	case err != nil:
		return fmt.Errorf(`"routes": %w`, err)
	case !is:
		if err := strictJSON(g.RawRoutes, &g.Routes); err != nil {
			return fmt.Errorf(`"routes": %w`, err)
		}
		return nil
	}
	rows, err := t.read(g)
	if err != nil {
		return fmt.Errorf(`"routes": %w`, err)
	}
	for k, v := range rows {
		var r route
		if err := strictJSON([]byte(v), &r); err != nil {
			return fmt.Errorf(`"routes": the value of %q in the table %s is not JSON like {"location": ".."}: %w`, k, t.Table, err)
		}
		g.Routes[k] = r
	}
	return nil
}

// readHosts takes the virtual servers of the cluster from its file, or from the
// table the file names.
func (g *cluster) readHosts() error {
	g.Hosts = map[string]*host{}
	if len(g.RawHosts) == 0 || string(bytes.TrimSpace(g.RawHosts)) == "null" {
		return nil
	}
	t, is, err := asTable(g.RawHosts)
	switch {
	case err != nil:
		return fmt.Errorf(`"hosts": %w`, err)
	case !is:
		if err := strictJSON(g.RawHosts, &g.Hosts); err != nil {
			return fmt.Errorf(`"hosts": %w`, err)
		}
		return nil
	}
	rows, err := t.read(g)
	if err != nil {
		return fmt.Errorf(`"hosts": %w`, err)
	}
	for k, v := range rows {
		h := &host{}
		if err := strictJSON([]byte(v), h); err != nil {
			return fmt.Errorf(`"hosts": the value of %q in the table %s is not JSON like {"static": {"/": {"location": ".."}}}: %w`, k, t.Table, err)
		}
		g.Hosts[k] = h
	}
	return nil
}

// staticRoute is the name the index knows a static path of a domain by.
func staticRoute(domain, path string) string {
	if path == "/" {
		return "//" + domain
	}
	return "//" + domain + path
}

// checkHosts checks the virtual servers, and adds the blobs of their static paths
// to the routes of the cluster.
func (g *cluster) checkHosts() error {
	for domain, h := range g.Hosts {
		fail := func(format string, a ...any) error {
			return fmt.Errorf("host %q: %s", domain, fmt.Sprintf(format, a...))
		}
		switch {
		case h == nil:
			return fail("it says nothing")
		case domain == "*":
		case domain == "" || domain != strings.ToLower(domain) || strings.ContainsAny(domain, "/:* \t"):
			return fail(`a host is a domain in small letters, without port, like www.example.com, or "*" for every other`)
		}
		if (h.Cert == "") != (h.Key == "") {
			return fail(`its certificate takes both "cert" and "key"`)
		}
		h.Cert, h.Key = g.beside(h.Cert), g.beside(h.Key)
		if len(h.Static)+len(h.Router) == 0 && h.URLs == nil {
			return fail(`it has nothing to answer with: "static", "router" or "urls"`)
		}
		checkPath := func(kind, p string) error {
			switch {
			case !strings.HasPrefix(p, "/") || strings.Contains(p, "//") || (p != "/" && strings.HasSuffix(p, "/")):
				return fail(`%s %q: a path begins with a slash, has no empty parts and does not end in one; "/" is all of the domain`, kind, p)
			case kind == "router" && h.Static != nil:
				if _, both := h.Static[p]; both {
					return fail(`the path %q is in "static" and in "router"`, p)
				}
			}
			return nil
		}
		for p, s := range h.Static {
			if err := checkPath("static", p); err != nil {
				return err
			}
			if err := g.checkRoute(&s.route); err != nil {
				return fail("static %q %v", p, err)
			}
			for _, d := range s.Default {
				if d == "" || strings.ContainsAny(d, `/\`) {
					return fail(`static %q: "default_document" is names of files, like "index.html"`, p)
				}
			}
			for _, e := range s.Strip {
				if !strings.HasPrefix(e, ".") || len(e) < 2 || strings.ContainsAny(e, `/\`) {
					return fail(`static %q: "remove_extensions" is endings of names, like ".html"`, p)
				}
			}
			h.Static[p] = s
			g.Routes[staticRoute(domain, p)] = s.route
			h.paths = append(h.paths, p)
		}
		for p, t := range h.Router {
			if err := checkPath("router", p); err != nil {
				return err
			}
			u, err := url.Parse(t.To)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" {
				return fail(`router %q: it is handed to another server, "http://host:port/path", not %q`, p, t.To)
			}
			for i, m := range t.Methods {
				if m == "" || m != strings.ToUpper(m) {
					return fail(`router %q: "methods" are written in capitals: "GET", "POST"`, p)
				}
				t.Methods[i] = m
			}
			t.url = u
			h.Router[p] = t
			h.paths = append(h.paths, p)
		}
		sort.Slice(h.paths, func(i, j int) bool {
			if len(h.paths[i]) != len(h.paths[j]) {
				return len(h.paths[i]) > len(h.paths[j])
			}
			return h.paths[i] < h.paths[j]
		})
		if u := h.URLs; u != nil {
			switch {
			case !strings.HasPrefix(u.Base, "/") || !strings.HasSuffix(u.Base, "/") || len(u.Base) < 3 || strings.Contains(u.Base, "//"):
				return fail(`"urls" takes "base", what its addresses begin with, between slashes: "/files/"`)
			case g.URLs == nil || g.URLs.MySQL == nil:
				return fail(`"urls" takes the "urls" of the cluster, with "mysql": the database its table is in`)
			case u.Table == "" && g.URLs.Table == "":
				return fail(`"urls" takes "table", here or in the "urls" of the cluster`)
			case u.Table != "" && !identifier.MatchString(u.Table):
				return fail(`"urls" takes "table", named with letters, digits and _`)
			}
			if err := checkColumns(u.Columns); err != nil {
				return fail("%v", err)
			}
		}
	}
	return nil
}

// host returns the virtual server that answers a request for a domain, as the
// request names it: the one of that domain, or the one of every other.
func (g *cluster) host(asked string) (*host, string) {
	if len(g.Hosts) == 0 {
		return nil, ""
	}
	name := asked
	if h, _, err := net.SplitHostPort(asked); err == nil {
		name = h
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if h := g.Hosts[name]; h != nil {
		return h, name
	}
	if h := g.Hosts["*"]; h != nil {
		return h, "*"
	}
	return nil, ""
}

// match finds the path of the domain a request is under and what is left of it.
func (h *host) match(path string) (p, rest string, ok bool) {
	for _, p := range h.paths {
		switch {
		case p == "/":
			return p, strings.TrimPrefix(path, "/"), true
		case path == p:
			return p, "", true
		case strings.HasPrefix(path, p) && path[len(p)] == '/':
			return p, path[len(p)+1:], true
		}
	}
	return "", "", false
}
