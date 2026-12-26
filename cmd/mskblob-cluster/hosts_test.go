package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/upinpfx"
)

var site = map[string]string{
	"index.html":      "home",
	"about.html":      "about",
	"docs/index.html": "docs",
	"img/x.png":       "png",
}

// asker makes requests of a server as if they were for a domain.
func askAs(t *testing.T, base string) func(method, domain, path, body string, header ...string) (int, string, http.Header) {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(method, domain, path, body string, header ...string) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = domain
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
}

// Virtual servers: each domain with its static paths, read from blobs, and the
// paths it hands to another server.
func TestHosts(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	var got struct{ method, path, query, body, host, forwarded string }
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.path, got.query, got.body = r.Method, r.URL.Path, r.URL.RawQuery, string(b)
		got.host, got.forwarded = r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-For")
		w.Header().Set("X-Inner", "yes")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, "from inside")
	}))
	defer inner.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	file := clusterFile(t, dir, map[string]any{"hosts": map[string]any{
		"www.example.com": map[string]any{
			"static": map[string]any{
				"/": map[string]any{"location": "site.blob",
					"default_document": []string{"index.htm", "index.html"}, "remove_extensions": []string{".html"}},
				"/download": map[string]any{"location": "jan.blob"},
			},
			"router": map[string]any{
				"/api":  inner.URL + "/internal",
				"/form": map[string]any{"to": inner.URL, "methods": []string{"POST"}},
				"/gone": gone.URL,
			},
		},
		"*": map[string]any{"static": map[string]any{"/": map[string]any{"location": "feb.blob"}}},
	}})
	g, err := loadCluster(file)
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(g.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _, err := open(g, st)
	if err != nil {
		t.Fatal(err)
	}
	defer h.shut()
	srv := httptest.NewServer(h)
	defer srv.Close()
	ask := askAs(t, srv.URL)
	const www = "www.example.com"

	for _, c := range []struct {
		domain, path string
		code         int
		body         string
	}{
		{www, "/", 200, "home"},
		{www + ":8443", "/", 200, "home"},
		{"WWW.Example.COM", "/index.html", 200, "home"},
		{www, "/about", 200, "about"},
		{www, "/about.html", 200, "about"},
		{www, "/docs/", 200, "docs"},
		{www, "/img/x.png", 200, "png"},
		{www, "/img/", 404, ""},
		{www, "/none", 404, ""},
		{www, "/download/a.txt", 200, "alpha"},
		{www, "/download/sub/b.pdf", 200, "beta beta"},
		{www, "/download", 404, ""},
		{www, "/download/", 404, ""},
		{www, "/downloads/a.txt", 404, ""},
		{"other.example.net", "/a.txt", 200, "another alpha"},
		{"other.example.net", "/index.html", 404, ""},
	} {
		if code, body, _ := ask("GET", c.domain, c.path, ""); code != c.code || (c.code == 200 && body != c.body) {
			t.Errorf("%s%s: %d %q, not %d %q", c.domain, c.path, code, body, c.code, c.body)
		}
	}
	if code, _, hd := ask("GET", www, "/docs?x=1", ""); code != 301 || hd.Get("Location") != "/docs/?x=1" {
		t.Errorf("a folder without its slash: %d %q", code, hd.Get("Location"))
	}
	if code, _, _ := ask("POST", www, "/about", "x"); code != 405 {
		t.Errorf("a POST of a static path: %d, not 405", code)
	}

	code, body, hd := ask("POST", www, "/api/login?page=2", "name=x", "X-Forwarded-For", "203.0.113.9")
	if code != 201 || body != "from inside" || hd.Get("X-Inner") != "yes" {
		t.Errorf("handed over: %d %q %v", code, body, hd)
	}
	if got.method != "POST" || got.path != "/internal/login" || got.query != "page=2" || got.body != "name=x" || got.host != www {
		t.Errorf("what the other server was asked: %+v", got)
	}
	if strings.Contains(got.forwarded, "203.0.113.9") {
		t.Errorf("what whoever asked said of itself was passed on: %q", got.forwarded)
	}
	if ask("GET", www, "/api", ""); got.path != "/internal" {
		t.Errorf("the path itself was asked as %q", got.path)
	}
	if code, _, _ := ask("GET", www, "/form/x", ""); code != 405 {
		t.Errorf("a method the path does not hand over: %d, not 405", code)
	}
	if code, _, _ := ask("POST", www, "/form/x", ""); code != 201 || got.path != "/x" {
		t.Errorf("a method the path hands over: %d, asked as %q", code, got.path)
	}
	if code, _, _ := ask("GET", www, "/gone/x", ""); code != 502 {
		t.Errorf("a server that is not there: %d, not 502", code)
	}

	// The blobs of the virtual servers are routes like any other for the queries.
	out := filepath.Join(dir, "out.txt")
	mustRun(t, cmdGet, file, "//www.example.com/download/a.txt", out)
	if read(t, out) != "alpha" {
		t.Errorf("get of a file of a domain: %q", read(t, out))
	}
	if list := mustRun(t, cmdList, file, "//www.example.com"); !strings.Contains(list, "about.html") {
		t.Errorf("list of a domain:\n%s", list)
	}
}

// A cluster with routes of its own and virtual servers answers with the routes
// whatever domain is none of the servers.
func TestHostsAndRoutes(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	g, err := loadCluster(clusterFile(t, dir, map[string]any{
		"routes": map[string]any{"/data/2401": map[string]any{"location": "jan.blob"}},
		"hosts": map[string]any{"www.example.com": map[string]any{
			"static": map[string]any{"/": map[string]any{"location": "site.blob"}}}},
		"tokens": []any{map[string]any{"name": "site", "token_sha256": sum("tok"), "routes": []string{"//www.example.com"}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(g.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h, _, err := open(g, st)
	if err != nil {
		t.Fatal(err)
	}
	defer h.shut()
	srv := httptest.NewServer(h)
	defer srv.Close()
	ask := askAs(t, srv.URL)
	bearer := []string{"Authorization", "Bearer tok"}
	if code, body, _ := ask("GET", "www.example.com", "/index.html", "", bearer...); code != 200 || body != "home" {
		t.Errorf("the domain: %d %q", code, body)
	}
	if code, _, _ := ask("GET", "www.example.com", "/index.html", ""); code != 401 {
		t.Errorf("the domain without a token: %d, not 401", code)
	}
	if code, _, _ := ask("GET", "www.example.com", "/data/2401/a.txt", "", bearer...); code != 404 {
		t.Errorf("a route of the cluster asked of the domain: %d, not 404", code)
	}
	if code, _, _ := ask("GET", "else.example.net", "/data/2401/a.txt", "", bearer...); code != 403 {
		t.Errorf("a route the token does not reach: %d, not 403", code)
	}
}

func TestHostsRefused(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	blob := map[string]any{"location": "site.blob"}
	for name, hosts := range map[string]map[string]any{
		"a port":              {"www.example.com:443": map[string]any{"static": map[string]any{"/": blob}}},
		"capitals":            {"WWW.example.com": map[string]any{"static": map[string]any{"/": blob}}},
		"nothing":             {"www.example.com": map[string]any{}},
		"a path with a slash": {"www.example.com": map[string]any{"static": map[string]any{"/x/": blob}}},
		"no blob":             {"www.example.com": map[string]any{"static": map[string]any{"/": map[string]any{}}}},
		"twice":               {"www.example.com": map[string]any{"static": map[string]any{"/x": blob}, "router": map[string]any{"/x": "http://127.0.0.1:1"}}},
		"no server":           {"www.example.com": map[string]any{"router": map[string]any{"/x": "127.0.0.1:3000"}}},
		"small methods":       {"www.example.com": map[string]any{"router": map[string]any{"/x": map[string]any{"to": "http://127.0.0.1:1", "methods": []string{"post"}}}}},
		"half a certificate":  {"www.example.com": map[string]any{"cert": "c.pem", "static": map[string]any{"/": blob}}},
		"urls without mysql":  {"www.example.com": map[string]any{"urls": map[string]any{"base": "/files/", "table": "t"}}},
		"a document in a dir": {"www.example.com": map[string]any{"static": map[string]any{"/": map[string]any{"location": "site.blob", "default_document": []string{"a/index.html"}}}}},
		"unknown":             {"www.example.com": map[string]any{"static": map[string]any{"/": blob}, "rewrite": true}},
	} {
		if _, err := loadCluster(clusterFile(t, dir, map[string]any{"hosts": hosts})); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := loadCluster(clusterFile(t, dir, map[string]any{"reload": "reload",
		"hosts": map[string]any{"www.example.com": map[string]any{"static": map[string]any{"/": blob}}}})); err == nil {
		t.Error("a reload address that is no path: taken")
	}
}

// The routes and the hosts in a table, and the cluster read again while served.
func TestTablesAndReload(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	db, err := sql.Open("sqlite3", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE routes (id INTEGER PRIMARY KEY, k TEXT, v TEXT)`)
	exec(`CREATE TABLE hosts (id INTEGER PRIMARY KEY, name TEXT, conf TEXT)`)
	exec(`INSERT INTO routes (k, v) VALUES ('/data/2401', '{"location": "jan.blob"}')`)
	exec(`INSERT INTO hosts (name, conf) VALUES ('www.example.com', '{"static": {"/": {"location": "site.blob"}}}')`)
	file := clusterFile(t, dir, map[string]any{
		"reload": "/-/reload",
		"routes": map[string]any{"sqlite": "app.db", "table": "routes", "k": "k", "v": "v"},
		"hosts":  map[string]any{"sqlite": "app.db", "table": "hosts", "k": "name", "v": "conf"},
	})
	g, err := loadCluster(file)
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(g.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := settle(g, st, false, false, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	h, _, err := open(g, st)
	if err != nil {
		t.Fatal(err)
	}
	was := grace
	grace = 10 * time.Millisecond
	l := &live{file: file, st: st}
	l.cur.Store(h)
	defer func() {
		time.Sleep(200 * time.Millisecond) // what was being served before each reading is let go
		l.cur.Load().shut()
		grace = was
	}()

	srv := httptest.NewServer(l)
	defer srv.Close()
	ask := askAs(t, srv.URL)
	want := func(domain, path string, code int, body string) {
		t.Helper()
		if c, b, _ := ask("GET", domain, path, ""); c != code || (code == 200 && b != body) {
			t.Errorf("%s%s: %d %q, not %d %q", domain, path, c, b, code, body)
		}
	}
	want("www.example.com", "/index.html", 200, "home")
	want("any.example.net", "/data/2401/a.txt", 200, "alpha")
	want("any.example.net", "/data/2402/c.txt", 404, "")

	// What the tables say now is not taken until the cluster is read again.
	exec(`INSERT INTO routes (k, v) VALUES ('/data/2402', '{"location": "feb.blob"}')`)
	exec(`UPDATE hosts SET conf = '{"static": {"/": {"location": "feb.blob"}}}'`)
	want("any.example.net", "/data/2402/c.txt", 404, "")
	if code, _, _ := ask("GET", "any.example.net", "/-/reload", "", "X-Forwarded-For", "203.0.113.9"); code != 404 {
		t.Errorf("reload asked through a proxy: %d, not 404", code)
	}
	if code, _, _ := ask("DELETE", "any.example.net", "/-/reload", ""); code != 405 {
		t.Errorf("reload with another method: %d, not 405", code)
	}
	code, said, _ := ask("POST", "any.example.net", "/-/reload", "")
	if code != 200 || !strings.Contains(said, "/data/2402: indexed") || !strings.Contains(said, "2 routes") && !strings.Contains(said, "3 routes") {
		t.Errorf("reload: %d\n%s", code, said)
	}
	want("any.example.net", "/data/2402/c.txt", 200, "gamma")
	want("www.example.com", "/c.txt", 200, "gamma")
	want("www.example.com", "/index.html", 404, "")

	// A cluster that cannot be read changes nothing.
	exec(`UPDATE routes SET v = 'not json' WHERE k = '/data/2401'`)
	if code, said, _ := ask("GET", "any.example.net", "/-/reload", ""); code != 500 || !strings.Contains(said, "not applied") {
		t.Errorf("reload of a cluster that cannot be read: %d\n%s", code, said)
	}
	want("any.example.net", "/data/2401/a.txt", 200, "alpha")

	// A route that leaves is no longer served.
	exec(`DELETE FROM routes WHERE k = '/data/2401'`)
	if code, said, _ := ask("GET", "any.example.net", "/-/reload", ""); code != 200 || !strings.Contains(said, "/data/2401: no longer in the cluster") {
		t.Errorf("reload: %d\n%s", code, said)
	}
	want("any.example.net", "/data/2401/a.txt", 404, "")
}

// certFiles writes a certificate for a domain, and its key, and returns where.
func certFiles(t *testing.T, dir, name, domain string) (cert, key string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: domain},
		DNSNames: []string{domain}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, key = filepath.Join(dir, name+".pem"), filepath.Join(dir, name+".key")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// The certificate of each domain, by the domain a connection is for, and read
// again when its files change.
func TestCerts(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	certFiles(t, dir, "a", "a.example.com")
	certFiles(t, dir, "b", "b.example.com")
	certFiles(t, dir, "any", "any.example.com")
	static := map[string]any{"/": map[string]any{"location": "site.blob"}}
	g, err := loadCluster(clusterFile(t, dir, map[string]any{
		"tls": map[string]any{"cert": "any.pem", "key": "any.key"},
		"hosts": map[string]any{
			"a.example.com": map[string]any{"cert": "a.pem", "key": "a.key", "static": static},
			"b.example.com": map[string]any{"cert": "b.pem", "key": "b.key", "static": static},
			"c.example.com": map[string]any{"static": static},
		}}))
	if err != nil {
		t.Fatal(err)
	}
	c, err := g.openCerts()
	if err != nil || c == nil {
		t.Fatalf("the certificates: %v %v", c, err)
	}
	named := func(domain string) string {
		t.Helper()
		cert, err := c.get(domain)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return leaf.Subject.CommonName
	}
	for domain, want := range map[string]string{"a.example.com": "a.example.com", "B.Example.com": "b.example.com",
		"c.example.com": "any.example.com", "": "any.example.com"} {
		if got := named(domain); got != want {
			t.Errorf("for %q: the certificate of %s, not of %s", domain, got, want)
		}
	}
	// Renewed: the files change, and it is the new one from the next look on.
	time.Sleep(20 * time.Millisecond)
	certFiles(t, dir, "a", "renewed.example.com")
	if got := named("a.example.com"); got != "a.example.com" {
		t.Errorf("looked at again before its time: %s", got)
	}
	c.byDomain["a.example.com"].looked = time.Time{}
	if got := named("a.example.com"); got != "renewed.example.com" {
		t.Errorf("after the renewal: the certificate of %s", got)
	}
	// Half written: the one there was goes on.
	if err := os.WriteFile(filepath.Join(dir, "a.pem"), []byte("-----BEGIN"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.byDomain["a.example.com"].looked = time.Time{}
	if got := named("a.example.com"); got != "renewed.example.com" {
		t.Errorf("with a file that cannot be read: the certificate of %s", got)
	}
	// One that cannot be read at all is told when the cluster is opened.
	if _, err := g.openCerts(); err == nil {
		t.Error("a certificate that cannot be read: taken")
	}
}

// The addresses made up by an application, of a domain: the file one stands for
// is looked for among the static paths of the domain.
func TestHostLinks(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	g, err := loadCluster(clusterFile(t, dir, map[string]any{"hosts": map[string]any{"www.example.com": map[string]any{
		"static": map[string]any{"/": map[string]any{"location": "site.blob"}, "/download": map[string]any{"location": "jan.blob"}}}}}))
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(g.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE links (id INTEGER PRIMARY KEY AUTOINCREMENT, k TEXT, v TEXT, active INTEGER DEFAULT 1,
			cookie TEXT, tsexpire INTEGER, maxserve INTEGER, served INTEGER NOT NULL DEFAULT 0, log TEXT)`,
		`INSERT INTO links (k, v, maxserve) VALUES ('one', '/download/sub/b.pdf', 1)`,
		`INSERT INTO links (k, v) VALUES ('page', '/about.html')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	h := newServer(g, st)
	defer h.Close()
	h.hostLinks = map[string]*links{"www.example.com": newLinks(db, "/files/", "links", nil)}
	srv := httptest.NewServer(h)
	defer srv.Close()
	ask := askAs(t, srv.URL)
	if code, body, hd := ask("GET", "www.example.com", "/files/one", ""); code != 200 || body != "beta beta" || !strings.Contains(hd.Get("Content-Disposition"), "b.pdf") {
		t.Errorf("an address of the domain: %d %q %v", code, body, hd)
	}
	if code, _, _ := ask("GET", "www.example.com", "/files/one", ""); code != 404 {
		t.Errorf("served more times than it could be: %d", code)
	}
	if code, body, _ := ask("GET", "www.example.com", "/files/page", ""); code != 200 || body != "about" {
		t.Errorf("an address for a file of the root of the domain: %d %q", code, body)
	}
	if code, _, _ := ask("GET", "else.example.net", "/files/page", ""); code != 404 {
		t.Errorf("an address of the domain asked of another: %d", code)
	}
	if code, _, _ := ask("POST", "www.example.com", "/files/page", ""); code != 405 {
		t.Errorf("a POST of an address: %d, not 405", code)
	}
}

// pfxFile writes a PKCS#12 file with a certificate for some domains, good until
// a time, and its key.
func pfxFile(t *testing.T, file, password string, until time.Time, domains ...string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: until.Format(time.RFC3339)},
		DNSNames: domains, NotBefore: time.Now().Add(-time.Hour), NotAfter: until}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p := upinpfx.NewPFX()
	if err := p.Add(upinpfx.Entry{Kind: upinpfx.EntryKey, Key: priv}); err != nil {
		t.Fatal(err)
	}
	if err := p.Add(upinpfx.Entry{Kind: upinpfx.EntryCert, Cert: cert}); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(file, password, nil); err != nil {
		t.Fatal(err)
	}
}

// A folder of PKCS#12 files: the certificate for a domain is the one that says it
// is for it, and the folder is read again when it changes.
func TestCertsFolder(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, site), filepath.Join(dir, "site.blob"), false)
	folder := filepath.Join(dir, "certs")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	soon, later, past := time.Now().Add(time.Hour), time.Now().Add(48*time.Hour), time.Now().Add(-time.Minute)
	t.Setenv("TEST_PFX_PASSWORD", "one")
	pfxFile(t, filepath.Join(folder, "a.pfx"), "one", soon, "a.example.com", "www.a.example.com")
	pfxFile(t, filepath.Join(folder, "wild.pfx"), "two", later, "*.example.com")
	pfxFile(t, filepath.Join(folder, "old.pfx"), "one", past, "b.example.com")
	settings := `{"password_env": "TEST_PFX_PASSWORD", "files": {"wild.pfx": {"password": "two"}}}`
	if err := os.WriteFile(filepath.Join(folder, "certs.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	certFiles(t, dir, "any", "any.example.com")
	g, err := loadCluster(clusterFile(t, dir, map[string]any{
		"certs": "certs",
		"tls":   map[string]any{"cert": "any.pem", "key": "any.key"},
		"hosts": map[string]any{"*": map[string]any{"static": map[string]any{"/": map[string]any{"location": "site.blob"}}}}}))
	if err != nil {
		t.Fatal(err)
	}
	c, err := g.openCerts()
	if err != nil || c == nil {
		t.Fatalf("the certificates: %v %v", c, err)
	}
	named := func(domain string) string {
		t.Helper()
		cert, err := c.get(domain)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if len(leaf.DNSNames) == 0 {
			return leaf.Subject.CommonName
		}
		return strings.Join(leaf.DNSNames, ",")
	}
	for domain, want := range map[string]string{
		"a.example.com":      "a.example.com,www.a.example.com", // named, before the one for all of its kind
		"A.Example.COM":      "a.example.com,www.a.example.com",
		"www.a.example.com":  "a.example.com,www.a.example.com",
		"c.example.com":      "*.example.com",
		"b.example.com":      "*.example.com",   // the one that names it is past its time
		"deep.c.example.com": "any.example.com", // one part only
		"example.com":        "any.example.com",
		"other.example.net":  "any.example.com",
	} {
		if got := named(domain); got != want {
			t.Errorf("for %q: the certificate of %s, not of %s", domain, got, want)
		}
	}
	// Renewed: of two that name the domain, the one that is good for longer.
	time.Sleep(20 * time.Millisecond)
	pfxFile(t, filepath.Join(folder, "a2.pfx"), "one", later, "a.example.com")
	c.folder.looked = time.Time{}
	if got := named("a.example.com"); got != "a.example.com" {
		t.Errorf("after the renewal: the certificate of %s", got)
	}
	// A file that cannot be opened: those there were go on.
	pfxFile(t, filepath.Join(folder, "bad.pfx"), "three", later, "a.example.com")
	c.folder.looked = time.Time{}
	if got := named("a.example.com"); got != "a.example.com" {
		t.Errorf("with a file that cannot be opened: the certificate of %s", got)
	}
	if _, err := g.openCerts(); err == nil {
		t.Error("a folder with a file that cannot be opened: taken")
	}
}
