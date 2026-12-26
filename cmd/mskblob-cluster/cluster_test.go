package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
)

// tree writes files under a new folder and returns it.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// pack makes a blob out of a folder, the way mskblob create does out of one.
func pack(t *testing.T, folder, out string, nocase bool) string {
	t.Helper()
	m := mskblob.NewManifest("")
	if _, err := m.AddFolder(folder, mskblob.FolderOptions{Recurse: true}); err != nil {
		t.Fatal(err)
	}
	for i := range m.Items {
		m.Items[i].Src = filepath.Join(folder, filepath.FromSlash(m.Items[i].Src))
	}
	id, err := mskblob.Write(out, m.Items, mskblob.Options{NoCase: nocase})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// clusterFile writes a cluster file and returns where.
func clusterFile(t *testing.T, dir string, g map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "cluster.json")
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// run runs a command and returns what it wrote to the standard output.
func run(t *testing.T, cmd func(*cluster, *store, []string) error, file string, args ...string) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	got := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		got <- string(b)
	}()
	err = work(cmd, file, args)
	w.Close()
	os.Stdout = old
	return <-got, err
}

func mustRun(t *testing.T, cmd func(*cluster, *store, []string) error, file string, args ...string) string {
	t.Helper()
	out, err := run(t, cmd, file, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

var (
	january  = map[string]string{"a.txt": "alpha", "sub/b.pdf": "beta beta", "Big.bin": strings.Repeat("0123456789", 5000)}
	february = map[string]string{"a.txt": "another alpha", "c.txt": "gamma"}
)

func TestQueries(t *testing.T) {
	dir := t.TempDir()
	id1 := pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), true)
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	file := clusterFile(t, dir, map[string]any{"routes": map[string]any{
		"/data/2401": map[string]any{"location": "jan.blob"},
		"/data/2402": map[string]any{"location": []string{"feb.blob"}},
	}})

	info := mustRun(t, cmdInfo, file)
	for _, want := range []string{"/data/2401", "id " + id1, "3 files", "nocase", "2 routes, 5 files"} {
		if !strings.Contains(info, want) {
			t.Errorf("info lacks %q:\n%s", want, info)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "cluster.db")); err != nil {
		t.Errorf("the index was not made beside the cluster file: %v", err)
	}

	list := mustRun(t, cmdList, file, "/data/2402")
	if strings.Count(list, "\n") != 3 || !strings.Contains(list, "/data/2402;c.txt;5;") || strings.Contains(list, "2401") {
		t.Errorf("list of one route:\n%s", list)
	}
	if all := mustRun(t, cmdList, file); strings.Count(all, "\n") != 6 {
		t.Errorf("list of all:\n%s", all)
	}
	found := mustRun(t, cmdFind, file, "A.*")
	if !strings.Contains(found, "/data/2401;a.txt;5;") || !strings.Contains(found, "/data/2402;a.txt;13;") || strings.Count(found, "\n") != 3 {
		t.Errorf("find:\n%s", found)
	}

	// A blob that does not tell case finds a name however it is written; one that
	// does, only as it is.
	if got := mustRun(t, cmdGet, file, "/data/2401/SUB/B.PDF"); got != "beta beta" {
		t.Errorf("get = %q", got)
	}
	if _, err := run(t, cmdGet, file, "/data/2402/A.TXT"); err == nil {
		t.Error("a blob that tells case gave a name in another case")
	}
	out := filepath.Join(dir, "got.bin")
	mustRun(t, cmdGet, file, "/data/2401/big.bin", out)
	if read(t, out) != january["Big.bin"] {
		t.Error("get wrote something else")
	}
	if _, err := run(t, cmdGet, file, "/elsewhere/a.txt"); err == nil {
		t.Error("a path under no route was found")
	}
}

func TestClusterRefused(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	for name, g := range map[string]map[string]any{
		"no routes":        {},
		"unknown field":    {"routes": map[string]any{"/a": map[string]any{"location": "feb.blob"}}, "port": 1},
		"route":            {"routes": map[string]any{"a": map[string]any{"location": "feb.blob"}}},
		"trailing slash":   {"routes": map[string]any{"/a/": map[string]any{"location": "feb.blob"}}},
		"no location":      {"routes": map[string]any{"/a": map[string]any{}}},
		"source is a blob": {"routes": map[string]any{"/a": map[string]any{"location": "feb.blob", "source_original": "feb.blob"}}},
		"source is remote": {"routes": map[string]any{"/a": map[string]any{"location": "feb.blob", "source_original": "s3://web/x"}}},
		"no credentials":   {"routes": map[string]any{"/a": map[string]any{"location": "s3://web/x.blob"}}},
		"half tls":         {"routes": map[string]any{"/a": map[string]any{"location": "feb.blob"}}, "tls": map[string]any{"cert": "c.pem"}},
	} {
		t.Setenv("MSKBLOB_CREDENTIALS", "")
		if _, err := loadCluster(clusterFile(t, dir, g)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// fakeStore is an S3-compatible store that only gives objects, by ranges.
func fakeStore(t *testing.T, objects map[string][]byte, down *bool) (endpoint string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := objects[r.URL.Path]
		if !ok || (down != nil && *down) {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"tag"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestServe(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), true)
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	down := false
	endpoint := fakeStore(t, map[string][]byte{"/bucket/feb.blob": []byte(read(t, filepath.Join(dir, "feb.blob")))}, &down)
	creds, _ := json.Marshal(map[string]any{"web": map[string]any{"endpoint": endpoint, "region": "r", "bucket": "bucket", "path_style": true}})
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), creds, 0o644); err != nil {
		t.Fatal(err)
	}
	file := clusterFile(t, dir, map[string]any{
		"credentials": "credentials.json",
		"routes": map[string]any{
			"/data/2401": map[string]any{"location": []string{"gone.blob", "jan.blob"}}, // the first copy is not there
			"/data/2402": map[string]any{"location": []string{"s3://web/feb.blob", "feb.blob"}},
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
	h := newServer(g, st)
	defer h.Close()
	srv := httptest.NewServer(h)
	defer srv.Close()

	get := func(path, rng string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	if code, body, h := get("/data/2401/sub/b.pdf", ""); code != 200 || body != "beta beta" || h.Get("Content-Type") != "application/pdf" || h.Get("ETag") == "" {
		t.Errorf("a file: %d %q %v", code, body, h)
	}
	if code, body, _ := get("/data/2401/BIG.BIN", "bytes=10-19"); code != 206 || body != "0123456789" {
		t.Errorf("a range: %d %q", code, body)
	}
	if code, body, _ := get("/data/2402/c.txt", ""); code != 200 || body != "gamma" {
		t.Errorf("a file of a blob in a store: %d %q", code, body)
	}
	for _, path := range []string{"/data/2402/C.TXT", "/data/2402/none", "/data/2402", "/data/2402/", "/other/a.txt", "/"} {
		if code, _, _ := get(path, ""); code != 404 {
			t.Errorf("%s: %d, not 404", path, code)
		}
	}
	// The store goes away: the copy on disk is read instead.
	down = true
	if code, body, _ := get("/data/2402/a.txt", ""); code != 200 || body != "another alpha" {
		t.Errorf("after the store went away: %d %q", code, body)
	}
	resp, err := http.Post(srv.URL+"/data/2401/a.txt", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

// A blob replaced by another is noticed and indexed again; a copy that is not the
// same blob as the rest is not read.
func TestReplaced(t *testing.T) {
	dir := t.TempDir()
	blob := filepath.Join(dir, "x.blob")
	pack(t, tree(t, january), blob, false)
	file := clusterFile(t, dir, map[string]any{"routes": map[string]any{"/x": map[string]any{"location": "x.blob"}}})
	if got := mustRun(t, cmdGet, file, "/x/a.txt"); got != "alpha" {
		t.Fatalf("get = %q", got)
	}
	pack(t, tree(t, february), blob, false)
	if got := mustRun(t, cmdGet, file, "/x/c.txt"); got != "gamma" {
		t.Errorf("after the blob was replaced, get = %q", got)
	}
	if out := mustRun(t, cmdIndex, file); !strings.Contains(out, "as it was") {
		t.Errorf("index of a cluster that did not change:\n%s", out)
	}
	if out := mustRun(t, cmdIndex, file, "-force"); !strings.Contains(out, "indexed, 2 files") {
		t.Errorf("index -force:\n%s", out)
	}

	c := newCopies("/x", []string{blob}, "", "another-id")
	defer c.Close()
	if _, err := c.ReadAt(make([]byte, 4), 0); err == nil || !strings.Contains(err.Error(), "another blob") {
		t.Errorf("a copy that is another blob was read: %v", err)
	}
}

func TestReport(t *testing.T) {
	dir := t.TempDir()
	jan, feb := tree(t, january), tree(t, february)
	pack(t, jan, filepath.Join(dir, "jan.blob"), true)
	pack(t, feb, filepath.Join(dir, "feb.blob"), false)
	file := clusterFile(t, dir, map[string]any{
		"recurse": true,
		"routes": map[string]any{
			"/data/2401": map[string]any{"location": "jan.blob", "source_original": jan},
			"/data/2402": map[string]any{"location": "feb.blob", "source_original": feb},
			"/data/2403": map[string]any{"location": "feb.blob"}, // no folder: listed, not compared
		}})
	out := filepath.Join(dir, "rep")

	// Listing alone reads no data: no sums.
	mustRun(t, cmdReport, file, "-out", out)
	if blobs := read(t, out+"_blobs.csv"); !strings.Contains(blobs, "/data/2401;a.txt;5;") || strings.Contains(blobs, sum("alpha")) {
		t.Errorf("blobs:\n%s", blobs)
	}
	if _, err := os.Stat(out + "_diff.csv"); err == nil {
		t.Error("a diff was written without -source")
	}

	said := mustRun(t, cmdReport, file, "-out", out, "-sha256", "-source", "-parallel", "3")
	if !strings.Contains(said, "nothing wrong") {
		t.Errorf("report said:\n%s", said)
	}
	blobs, sources := read(t, out+"_blobs.csv"), read(t, out+"_sources.csv")
	for _, want := range []string{
		"/data/2401;a.txt;5;", sum("alpha") + ";ok",
		"/data/2401;Big.bin;50000;", sum(january["Big.bin"]) + ";ok",
		"/data/2403;c.txt;5;",
	} {
		if !strings.Contains(blobs, want) {
			t.Errorf("blobs lacks %q:\n%s", want, blobs)
		}
	}
	if !strings.Contains(sources, "/data/2402;c.txt;5;") || !strings.Contains(sources, sum("gamma")) || strings.Contains(sources, "2403") {
		t.Errorf("sources:\n%s", sources)
	}
	if diff := read(t, out+"_diff.csv"); strings.Count(diff, "\n") != 1 {
		t.Errorf("diff of what is the same:\n%s", diff)
	}
	summary := read(t, out+"_summary.csv")
	for _, want := range []string{"/data/2401;blob;", "/data/2401;folder;" + jan, ";3;50014;3;0", "/data/2403;blob;"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary lacks %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "/data/2403;folder") {
		t.Errorf("a route without a folder has one in the summary:\n%s", summary)
	}

	// The folders change: one file altered, one added, one removed.
	os.WriteFile(filepath.Join(jan, "a.txt"), []byte("ALPHA"), 0o644)
	os.WriteFile(filepath.Join(jan, "new.txt"), []byte("new"), 0o644)
	os.Remove(filepath.Join(feb, "c.txt"))
	_, err := run(t, cmdReport, file, "-out", out, "-sha256", "-source")
	if err == nil || !strings.Contains(err.Error(), "3 problems") {
		t.Errorf("report of folders that changed: %v", err)
	}
	diff := read(t, out+"_diff.csv")
	for _, want := range []string{
		"/data/2401;a.txt;crc32 differs;5;5;",
		"/data/2401;new.txt;missing in blob;;3;",
		"/data/2402;c.txt;missing in source;5;;",
	} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff lacks %q:\n%s", want, diff)
		}
	}
	if strings.Count(diff, "\n") != 4 {
		t.Errorf("diff:\n%s", diff)
	}
}

// A blob whose bytes are not the ones it was made with is told by -sha256.
func TestReportDamaged(t *testing.T) {
	dir := t.TempDir()
	blob := filepath.Join(dir, "x.blob")
	pack(t, tree(t, january), blob, false)
	raw := []byte(read(t, blob))
	at := bytes.Index(raw, []byte("beta beta"))
	if at < 0 {
		t.Fatal("the data is not where it was looked for")
	}
	raw[at] = 'B'
	if err := os.WriteFile(blob, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	file := clusterFile(t, dir, map[string]any{"routes": map[string]any{"/x": map[string]any{"location": "x.blob"}}})
	out := filepath.Join(dir, "rep")
	mustRun(t, cmdReport, file, "-out", out) // the index alone sees nothing
	_, err := run(t, cmdReport, file, "-out", out, "-sha256")
	if err == nil || !strings.Contains(err.Error(), "1 problems") {
		t.Errorf("report of a damaged blob: %v", err)
	}
	if blobs := read(t, out+"_blobs.csv"); !strings.Contains(blobs, "sub/b.pdf;9;") || !strings.Contains(blobs, ";crc32 differs") || strings.Count(blobs, ";ok") != 2 {
		t.Errorf("blobs:\n%s", blobs)
	}

	for _, args := range [][]string{{}, {"-out", out, "-parallel", "0"}, {"-out", out, "-source"}, {"-out", out, "extra"}} {
		if _, err := run(t, cmdReport, file, args...); err == nil {
			t.Errorf("report %v: taken", args)
		}
	}
}

func TestReadAhead(t *testing.T) {
	data := make([]byte, 100_003)
	for i := range data {
		data[i] = byte(i * 7)
	}
	for _, c := range []struct{ from, to, size, parallel int }{{0, len(data), 1000, 4}, {17, 99_000, 4096, 1}, {5, 5, 10, 2}, {0, len(data), 1 << 20, 3}} {
		a := readAhead(bytes.NewReader(data), int64(c.from), int64(c.to), c.size, c.parallel)
		got, err := io.ReadAll(a)
		a.Close()
		if err != nil || !bytes.Equal(got, data[c.from:c.to]) {
			t.Errorf("%v: %d bytes, %v", c, len(got), err)
		}
	}
	a := readAhead(bytes.NewReader(data), 0, int64(len(data)), 100, 8)
	io.ReadFull(a, make([]byte, 250))
	a.Close() // given up halfway: must not hang
	fmt.Fprint(io.Discard, a)
}

func TestTokens(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	routes := map[string]any{
		"/data/2401": map[string]any{"location": "jan.blob"},
		"/data/2402": map[string]any{"location": "feb.blob"},
	}
	file := clusterFile(t, dir, map[string]any{"routes": routes, "tokens": []any{
		map[string]any{"name": "all", "token_sha256": sum("every-route")},
		map[string]any{"name": "one", "token_sha256": strings.ToUpper(sum("one-route")), "routes": []string{"/data/2402"}},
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
	h := newServer(g, st)
	defer h.Close()
	if h.gate, err = g.openGate(); err != nil || h.gate == nil {
		t.Fatalf("gate: %v", err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	for _, c := range []struct {
		auth, path string
		want       int
	}{
		{"", "/data/2401/a.txt", 401},
		{"", "/nowhere", 401}, // nothing is told to who has no token
		{"Bearer wrong", "/data/2401/a.txt", 401},
		{"Basic every-route", "/data/2401/a.txt", 401},
		{"Bearer every-route", "/data/2401/a.txt", 200},
		{"bearer every-route", "/data/2402/c.txt", 200},
		{"Bearer every-route", "/data/2401/none", 404},
		{"Bearer one-route", "/data/2402/c.txt", 200},
		{"Bearer one-route", "/data/2401/a.txt", 403},
	} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+c.path, nil)
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%q asking for %s: %d, not %d", c.auth, c.path, resp.StatusCode, c.want)
		}
	}

	// The commands run by whoever has the cluster file ask for no token.
	if got := mustRun(t, cmdGet, file, "/data/2401/a.txt"); got != "alpha" {
		t.Errorf("get = %q", got)
	}

	for name, tokens := range map[string][]any{
		"empty":         {},
		"no name":       {map[string]any{"token_sha256": sum("x")}},
		"not a sum":     {map[string]any{"name": "a", "token_sha256": "the-token-itself"}},
		"unknown route": {map[string]any{"name": "a", "token_sha256": sum("x"), "routes": []string{"/data/9999"}}},
		"same name":     {map[string]any{"name": "a", "token_sha256": sum("x")}, map[string]any{"name": "a", "token_sha256": sum("y")}},
		"same token":    {map[string]any{"name": "a", "token_sha256": sum("x")}, map[string]any{"name": "b", "token_sha256": sum("x")}},
	} {
		if _, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes, "tokens": tokens})); err == nil {
			t.Errorf("tokens, %s: taken", name)
		}
	}
}

// Tokens kept in a table of keys and values that something else fills.
func TestTokensInTable(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	pack(t, tree(t, february), filepath.Join(dir, "feb.blob"), false)
	routes := map[string]any{
		"/data/2401": map[string]any{"location": "jan.blob"},
		"/data/2402": map[string]any{"location": "feb.blob"},
	}
	db, err := sql.Open("sqlite3", filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE settings (name TEXT PRIMARY KEY, value TEXT, other INTEGER)`,
		`INSERT INTO settings VALUES ('every-route', '', 1)`,
		`INSERT INTO settings VALUES ('null-value', NULL, 1)`,
		`INSERT INTO settings VALUES ('one-route', '{"name":"one","routes":["/data/2402"],"something":"of theirs"}', 1)`,
		`INSERT INTO settings VALUES ('not-json', 'whatever', 1)`,
		`INSERT INTO settings VALUES ('` + sum("hashed-one") + `', '{"routes":["/data/2401"]}', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	serve := func(tokens map[string]any) (ask func(token, path string) int) {
		t.Helper()
		g, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes, "tokens": tokens}))
		if err != nil {
			t.Fatal(err)
		}
		st, err := openStore(g.DB)
		if err != nil {
			t.Fatal(err)
		}
		h := newServer(g, st)
		if h.gate, err = g.openGate(); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(h)
		t.Cleanup(func() { srv.Close(); h.gate.close(); h.Close(); st.Close() })
		return func(token, path string) int {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp.StatusCode
		}
	}

	ask := serve(map[string]any{"sqlite": "app.db", "table": "settings", "k": "name", "v": "value"})
	for _, c := range []struct {
		token, path string
		want        int
	}{
		{"", "/data/2401/a.txt", 401},
		{"nobody", "/data/2401/a.txt", 401},
		{"every-route", "/data/2401/a.txt", 200},
		{"null-value", "/data/2402/c.txt", 200},
		{"one-route", "/data/2402/c.txt", 200},
		{"one-route", "/data/2401/a.txt", 403},
		{"not-json", "/data/2401/a.txt", 503},
		{"hashed-one", "/data/2401/a.txt", 401}, // here the key is the token, not its sum
	} {
		if got := ask(c.token, c.path); got != c.want {
			t.Errorf("%q asking for %s: %d, not %d", c.token, c.path, got, c.want)
		}
	}

	// A token given later is taken; one taken away goes on for as long as it is
	// remembered, which is what keeps the table from being read for every file.
	if _, err := db.Exec(`INSERT INTO settings VALUES ('late', '{}', 1)`); err != nil {
		t.Fatal(err)
	}
	if got := ask("late", "/data/2401/a.txt"); got != 200 {
		t.Errorf("a token given later: %d", got)
	}
	if _, err := db.Exec(`DELETE FROM settings WHERE name = 'every-route'`); err != nil {
		t.Fatal(err)
	}
	if got := ask("every-route", "/data/2401/a.txt"); got != 200 {
		t.Errorf("a token just taken away: %d", got)
	}

	ask = serve(map[string]any{"sqlite": "app.db", "table": "settings", "k": "name", "v": "value", "hashed": true})
	if got := ask("hashed-one", "/data/2401/a.txt"); got != 200 {
		t.Errorf("a token kept by its sum: %d", got)
	}
	if got := ask("hashed-one", "/data/2402/c.txt"); got != 403 {
		t.Errorf("a token kept by its sum, out of its routes: %d", got)
	}
	if got := ask("one-route", "/data/2402/c.txt"); got != 401 {
		t.Errorf("a token kept as it is, where sums are looked for: %d", got)
	}

	// What cannot work is said when the server starts.
	for name, tokens := range map[string]map[string]any{
		"no table there": {"sqlite": "app.db", "table": "nothing", "k": "name", "v": "value"},
		"no column":      {"sqlite": "app.db", "table": "settings", "k": "name", "v": "nothing"},
		"no file":        {"sqlite": "none.db", "table": "settings", "k": "name", "v": "value"},
		"no password":    {"mysql": map[string]any{"addr": "127.0.0.1:1", "db": "d", "user": "u", "password_env": "MSKBLOB_CLUSTER_TEST_UNSET"}, "table": "t", "k": "k", "v": "v"},
	} {
		g, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes, "tokens": tokens}))
		if err != nil {
			t.Errorf("%s: refused as a cluster file: %v", name, err)
			continue
		}
		if gt, err := g.openGate(); err == nil {
			gt.close()
			t.Errorf("%s: taken", name)
		}
	}
	for name, tokens := range map[string]map[string]any{
		"nowhere":       {"table": "settings", "k": "name", "v": "value"},
		"two databases": {"sqlite": "app.db", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "t", "k": "k", "v": "v"},
		"no table":      {"sqlite": "app.db", "k": "name", "v": "value"},
		"a query":       {"sqlite": "app.db", "table": "settings; DROP TABLE settings", "k": "name", "v": "value"},
		"half mysql":    {"mysql": map[string]any{"addr": "h:3306"}, "table": "t", "k": "k", "v": "v"},
		"unknown field": {"sqlite": "app.db", "table": "settings", "k": "name", "v": "value", "ttl": 5},
	} {
		if _, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes, "tokens": tokens})); err == nil {
			t.Errorf("tokens, %s: taken", name)
		}
	}
}

// Addresses made up by an application: a table that says what each stands for, for
// whom, until when and how many times. The table is MySQL's; here its queries run
// on SQLite, which takes them as they are.
func TestLinks(t *testing.T) {
	dir := t.TempDir()
	pack(t, tree(t, january), filepath.Join(dir, "jan.blob"), false)
	routes := map[string]any{"/data/2401": map[string]any{"location": "jan.blob"}}
	g, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes,
		"tokens": []any{map[string]any{"name": "all", "token_sha256": sum("tok")}}}))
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
	past, future := time.Now().Unix()-10, time.Now().Unix()+3600
	for _, q := range []string{
		`CREATE TABLE links (num INTEGER PRIMARY KEY AUTOINCREMENT, k TEXT, file TEXT, active INTEGER DEFAULT 1,
			cookie TEXT, tsexpire INTEGER, maxserve INTEGER, served INTEGER NOT NULL DEFAULT 0, log TEXT)`,
		`INSERT INTO links (k, file) VALUES ('open', '/data/2401/a.txt')`,
		`INSERT INTO links (k, file, cookie, tsexpire, maxserve) VALUES ('mine', '/data/2401/sub/b.pdf', 'sid=one', ` + fmt.Sprint(future) + `, 2)`,
		`INSERT INTO links (k, file, cookie, tsexpire, maxserve) VALUES ('mine', '/data/2401/a.txt', 'sid=two', ` + fmt.Sprint(future) + `, 1)`,
		`INSERT INTO links (k, file, tsexpire) VALUES ('old', '/data/2401/a.txt', ` + fmt.Sprint(past) + `)`,
		`INSERT INTO links (k, file, active) VALUES ('off', '/data/2401/a.txt', 0)`,
		`INSERT INTO links (k, file) VALUES ('lost', '/data/2401/none.txt')`,
		`INSERT INTO links (k, file) VALUES ('astray', '/elsewhere/a.txt')`,
		`INSERT INTO links (k, file, maxserve) VALUES ('big', '/data/2401/Big.bin', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	h := newServer(g, st)
	defer h.Close()
	if h.gate, err = g.openGate(); err != nil {
		t.Fatal(err)
	}
	h.links = newLinks(db, "/d/", "links", map[string]string{"id": "num", "v": "file"})
	if _, err := h.links.rows(""); err != nil {
		t.Fatalf("the queries do not run: %v", err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	ask := func(path, cookie, rng string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	col := func(k, cookie, what string) string {
		t.Helper()
		var v sql.NullString
		q := "SELECT " + what + " FROM links WHERE k = ? AND COALESCE(cookie, '') = ?"
		if err := db.QueryRow(q, k, cookie).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v.String
	}

	// An address needs no token, and its file is kept under its own name.
	code, body, hd := ask("/d/open", "", "")
	if code != 200 || body != "alpha" || hd.Get("Content-Disposition") != `attachment; filename="a.txt"` || hd.Get("Cache-Control") == "" {
		t.Errorf("an address: %d %q %v", code, body, hd)
	}
	if got := col("open", "", "served"); got != "1" {
		t.Errorf("served = %s", got)
	}
	if log := col("open", "", "log"); !strings.Contains(log, " served\n") || !strings.Contains(log, "127.0.0.1") {
		t.Errorf("log = %q", log)
	}
	// The routes themselves still ask for one.
	if code, _, _ := ask("/data/2401/a.txt", "", ""); code != 401 {
		t.Errorf("a route without a token: %d", code)
	}

	// The same address is a file for one session and another for another, and
	// nothing for who has neither cookie.
	if code, body, _ := ask("/d/mine", "sid=one; other=1", ""); code != 200 || body != "beta beta" {
		t.Errorf("the first session: %d %q", code, body)
	}
	if code, body, _ := ask("/d/mine", "sid=two", ""); code != 200 || body != "alpha" {
		t.Errorf("the second session: %d %q", code, body)
	}
	for _, cookie := range []string{"", "sid=three", "other=one"} {
		if code, _, _ := ask("/d/mine", cookie, ""); code != 404 {
			t.Errorf("%q asking for another's address: %d", cookie, code)
		}
	}
	// As many times as it was said, and no more.
	if code, _, _ := ask("/d/mine", "sid=one", ""); code != 200 {
		t.Errorf("the second time of two: %d", code)
	}
	if code, _, _ := ask("/d/mine", "sid=one", ""); code != 404 {
		t.Errorf("the third time of two: %d", code)
	}
	if code, _, _ := ask("/d/mine", "sid=two", ""); code != 404 {
		t.Errorf("the second time of one: %d", code)
	}
	if got := col("mine", "sid=one", "served"); got != "2" {
		t.Errorf("served = %s", got)
	}
	if log := col("mine", "sid=one", "log"); strings.Count(log, " served\n") != 2 || strings.Count(log, " exhausted\n") != 1 {
		t.Errorf("log = %q", log)
	}

	for _, k := range []string{"old", "off", "lost", "astray", "nothing", ""} {
		if code, _, _ := ask("/d/"+k, "", ""); code != 404 {
			t.Errorf("/d/%s: %d, not 404", k, code)
		}
	}
	if log := col("old", "", "log"); !strings.Contains(log, " expired\n") {
		t.Errorf("log of an address past its time = %q", log)
	}

	// A later stretch of a file goes on with a download that was counted: it is not
	// counted again, and is not given before the file was begun.
	if req, _ := http.NewRequest(http.MethodHead, srv.URL+"/d/big", nil); true {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || col("big", "", "served") != "0" {
			t.Errorf("a HEAD: %d, counted %s", resp.StatusCode, col("big", "", "served"))
		}
	}
	if code, _, _ := ask("/d/big", "", "bytes=10-19"); code != 404 {
		t.Errorf("a later stretch of what was never begun: %d", code)
	}
	if code, body, _ := ask("/d/big", "", "bytes=0-9"); code != 206 || body != "0123456789" {
		t.Errorf("the beginning: %d %q", code, body)
	}
	if code, body, _ := ask("/d/big", "", "bytes=10-12"); code != 206 || body != "012" {
		t.Errorf("a later stretch: %d %q", code, body)
	}
	if code, _, _ := ask("/d/big", "", ""); code != 404 {
		t.Errorf("a second download of one: %d", code)
	}
	if got := col("big", "", "served"); got != "1" {
		t.Errorf("served = %s", got)
	}

	// Many at once for the last time: one gets it.
	if _, err := db.Exec(`INSERT INTO links (k, file, maxserve) VALUES ('race', '/data/2401/a.txt', 1)`); err != nil {
		t.Fatal(err)
	}
	got := make(chan int)
	for range 12 {
		go func() {
			code, _, _ := ask("/d/race", "", "")
			got <- code
		}()
	}
	served := 0
	for range 12 {
		if <-got == 200 {
			served++
		}
	}
	if served != 1 || col("race", "", "served") != "1" {
		t.Errorf("12 at once for one time: %d served, counted %s", served, col("race", "", "served"))
	}

	for name, urls := range map[string]map[string]any{
		"no base":        {"mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "links"},
		"base":           {"base": "d", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "links"},
		"no database":    {"base": "/d/", "table": "links"},
		"no table":       {"base": "/d/", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}},
		"over a route":   {"base": "/data/", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "links"},
		"unknown column": {"base": "/d/", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "links", "columns": map[string]string{"name": "x"}},
		"a query":        {"base": "/d/", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "links", "columns": map[string]string{"k": "k; --"}},
		"sqlite":         {"base": "/d/", "sqlite": "app.db", "table": "links"},
	} {
		if _, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes, "urls": urls})); err == nil {
			t.Errorf("urls, %s: taken", name)
		}
	}
	if _, err := loadCluster(clusterFile(t, dir, map[string]any{"routes": routes,
		"urls": map[string]any{"base": "/d/", "mysql": map[string]any{"addr": "h:3306", "db": "d", "user": "u"}, "table": "links", "columns": map[string]string{"v": "file"}}})); err != nil {
		t.Errorf("urls: %v", err)
	}
}

func TestStarts(t *testing.T) {
	for rng, want := range map[string]bool{"": true, "bytes=0-": true, "bytes=0-99": true, "bytes=000-5": true, "bytes=5-9, 0-1": true,
		"bytes=1-": false, "bytes=100-200": false, "bytes=-500": false, "lines=3-4": true} {
		r, _ := http.NewRequest(http.MethodGet, "/x", nil)
		if rng != "" {
			r.Header.Set("Range", rng)
		}
		if got := starts(r); got != want {
			t.Errorf("starts(%q) = %v", rng, got)
		}
	}
	r, _ := http.NewRequest(http.MethodHead, "/x", nil)
	if starts(r) {
		t.Error("a HEAD counts as a download")
	}
}
