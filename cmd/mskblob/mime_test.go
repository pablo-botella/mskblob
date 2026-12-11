package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
)

// list shows a MIME column only when some entry declares one: a blob that
// declares none lists exactly as it did before the field existed.
func TestListShowsMimeOnlyWhenDeclared(t *testing.T) {
	plain := []mskblob.Item{{URL: "a.css", Filename: "a.css", RestType: mskblob.Static}}
	if out := renderMarkdown(mskblob.Header{}, plain); strings.Contains(out, "MIME") {
		t.Errorf("a blob with no mime lists a MIME column:\n%s", out)
	}
	declared := append(plain, mskblob.Item{URL: "site.json", Filename: "site.json", RestType: mskblob.Static, Mime: "application/manifest+json"})
	out := renderMarkdown(mskblob.Header{}, declared)
	if !strings.Contains(out, "| MIME") || !strings.Contains(out, "application/manifest+json") {
		t.Errorf("the declared mime is not listed:\n%s", out)
	}
	// every row has the same number of cells, declared or not
	var cells []int
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "|") {
			cells = append(cells, strings.Count(line, "|"))
		}
	}
	for _, n := range cells {
		if n != cells[0] {
			t.Errorf("uneven table, cells per row = %v:\n%s", cells, out)
			break
		}
	}
}

// A mime declared in a manifest is packed by create, shown by list -json, and
// written back by dump -manifest — so dump → create gives the very same blob. An
// entry that declares none never gets one written down along the way.
func TestMimeThroughManifestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"site.json": `{"name":"x"}`, "about": "<p>about</p>", "logo.png": "PNG"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mf := filepath.Join(dir, "in.json")
	if err := os.WriteFile(mf, []byte(`{"id": "00000000-0000-4000-8000-0000000000d1", "items": [
		{"url": "site.json", "src": "site.json", "mime": "application/manifest+json"},
		{"url": "about", "src": "about", "mime": "text/html; charset=utf-8"},
		{"url": "logo.png", "src": "logo.png"}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "first.blob")
	if err := cmdCreate([]string{"-manifest", mf, "-out", first}); err != nil {
		t.Fatal(err)
	}

	// list -json
	listed := filepath.Join(dir, "list.json")
	if err := cmdListing([]string{"-blob", first, "-json", "-o", listed}); err != nil {
		t.Fatal(err)
	}
	wantMimes := map[string]string{"site.json": "application/manifest+json", "about": "text/html; charset=utf-8", "logo.png": ""}
	checkManifest := func(path string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(raw), `"mime"`); n != 2 {
			t.Errorf("%s has %d mime fields, want 2 (the undeclared one must stay out):\n%s", filepath.Base(path), n, raw)
		}
		var m mskblob.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		for _, it := range m.Items {
			if it.Mime != wantMimes[it.URL] {
				t.Errorf("%s: %q mime = %q, want %q", filepath.Base(path), it.URL, it.Mime, wantMimes[it.URL])
			}
		}
	}
	checkManifest(listed)

	// dump -manifest → create
	out := filepath.Join(dir, "out")
	dumped := filepath.Join(out, "manifest.json")
	if err := cmdDump([]string{"-blob", first, "-baseout", out, "-manifest", dumped}); err != nil {
		t.Fatal(err)
	}
	checkManifest(dumped)
	second := filepath.Join(dir, "second.blob")
	if err := cmdCreate([]string{"-manifest", dumped, "-out", second, "-strict"}); err != nil {
		t.Fatal(err)
	}
	a, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("dump -manifest → create did not give back the same blob")
	}
}

// serve sends the mime an entry declares — a static one through the handler, a
// template one from the renderer — and keeps its defaults for those that declare
// none: by extension for statics, text/html for templates.
func TestServeMime(t *testing.T) {
	dir := t.TempDir()
	n := 0
	src := func(content string) string {
		n++
		p := filepath.Join(dir, "src"+string(rune('a'+n)))
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	site := filepath.Join(dir, "site.blob")
	if _, err := mskblob.Write(site, []mskblob.Item{
		{URL: "site.json", Src: src("{}"), RestType: mskblob.Static, Mime: "application/manifest+json"},
		{URL: "about.html", Src: src("<p>"), RestType: mskblob.Static, Mime: "application/xhtml+xml"},
		{URL: "logo.png", Src: src("P"), RestType: mskblob.Static},
		{URL: "feed.xml", Src: src("<feed>{{.who}}</feed>"), RestType: mskblob.HTMLTemplate, Mime: "application/atom+xml"},
		{URL: "hi.html", Src: src("hello {{.who}}"), RestType: mskblob.HTMLTemplate},
	}, mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	var cfg serveConfig
	raw := strings.ReplaceAll(`{"vars": {"who": "you"}, "blobs": [
		{"file": "SITE", "base": "/", "remove_extensions": [".html"]}]}`, "SITE", filepath.ToSlash(site))
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	mux, closeBlobs, err := mountBlobs(cfg, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBlobs()

	for _, c := range []struct{ path, ct, body string }{
		{"/site.json", "application/manifest+json", "{}"},
		{"/about.html", "application/xhtml+xml", "<p>"},
		{"/about", "application/xhtml+xml", "<p>"}, // found through remove_extensions: the entry's mime all the same
		{"/logo.png", "image/png", "P"},
		{"/feed.xml", "application/atom+xml", "<feed>you</feed>"},
		{"/hi.html", "text/html; charset=utf-8", "hello you"},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", c.path, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); ct != c.ct {
			t.Errorf("GET %s Content-Type = %q, want %q", c.path, ct, c.ct)
		}
		if body := rec.Body.String(); body != c.body {
			t.Errorf("GET %s body = %q, want %q", c.path, body, c.body)
		}
	}
}

// A Content-Type among a mount's headers wins over the declared mime and over
// the defaults, for statics and templates alike.
func TestServeHeadersOverrideMime(t *testing.T) {
	dir := t.TempDir()
	src := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	site := filepath.Join(dir, "site.blob")
	if _, err := mskblob.Write(site, []mskblob.Item{
		{URL: "site.json", Src: src("a", "{}"), RestType: mskblob.Static, Mime: "application/manifest+json"},
		{URL: "logo.png", Src: src("b", "P"), RestType: mskblob.Static},
		{URL: "hi.html", Src: src("c", "hello"), RestType: mskblob.HTMLTemplate},
	}, mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	var cfg serveConfig
	raw := strings.ReplaceAll(`{"blobs": [{"file": "SITE", "base": "/",
		"headers": [{"name": "Content-Type", "value": "text/plain; charset=utf-8"}]}]}`, "SITE", filepath.ToSlash(site))
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	mux, closeBlobs, err := mountBlobs(cfg, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBlobs()
	for _, p := range []string{"/site.json", "/logo.png", "/hi.html"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if ct := rec.Header().Get("Content-Type"); rec.Code != http.StatusOK || ct != "text/plain; charset=utf-8" {
			t.Errorf("GET %s = %d, Content-Type %q", p, rec.Code, ct)
		}
	}
}

// manifest -mime declares a type on the scanned files a rule matches: by file
// name, first rule first, following -nocase, and nothing on the rest.
func TestManifestMimeRules(t *testing.T) {
	dir := t.TempDir()
	site := filepath.Join(dir, "site")
	if err := os.MkdirAll(filepath.Join(site, "fonts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"site.webmanifest", "LICENSE", "index.html", "fonts/a.woff2", "fonts/B.WOFF2", "fonts/LICENSE"} {
		if err := os.WriteFile(filepath.Join(site, filepath.FromSlash(name)), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rules := filepath.Join(dir, "types.json")
	if err := os.WriteFile(rules, []byte(`[
		{"mask": "*.webmanifest", "mime": "application/manifest+json"},
		{"mask": "*.woff2", "mime": "font/woff2"},
		{"mask": "LICENSE", "mime": "text/plain; charset=utf-8"},
		{"mask": "*", "mime": ""}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}
	scan := func(extra ...string) (map[string]string, error) {
		out := filepath.Join(dir, "out.json")
		args := append([]string{"-dir", site, "-recurse", "-o", out, "-mime", rules}, extra...)
		if err := cmdManifest(args); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		var m mskblob.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, it := range m.Items {
			got[it.URL] = it.Mime
		}
		return got, nil
	}

	// a rule with no mime is refused before anything is written
	if _, err := scan(); err == nil || !strings.Contains(err.Error(), "rule 3") {
		t.Fatalf("a rule without mime: err = %v, want one naming rule 3", err)
	}
	if err := os.WriteFile(rules, []byte(`[
		{"mask": "*.webmanifest", "mime": "application/manifest+json"},
		{"mask": "*.woff2", "mime": "font/woff2"},
		{"mask": "LICENSE", "mime": "text/plain; charset=utf-8"},
		{"mask": "*.WOFF2", "mime": "never/reached"}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := scan()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"site.webmanifest": "application/manifest+json",
		"LICENSE":          "text/plain; charset=utf-8",
		"index.html":       "",
		"fonts/a.woff2":    "font/woff2",
		"fonts/B.WOFF2":    "never/reached", // case-sensitive: only the later rule matches
		"fonts/LICENSE":    "text/plain; charset=utf-8",
	}
	for url, w := range want {
		if got[url] != w {
			t.Errorf("%s mime = %q, want %q", url, got[url], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("scanned %d files, want %d: the rules must not filter", len(got), len(want))
	}

	// -nocase: the earlier rule now matches B.WOFF2 too
	got, err = scan("-nocase")
	if err != nil {
		t.Fatal(err)
	}
	if got["fonts/B.WOFF2"] != "font/woff2" {
		t.Errorf("-nocase: B.WOFF2 mime = %q, want font/woff2", got["fonts/B.WOFF2"])
	}

	// a manifest scanned this way builds, and the blob carries the types
	out := filepath.Join(dir, "out.json")
	blob := filepath.Join(dir, "site.blob")
	if err := cmdCreate([]string{"-manifest", out, "-out", blob, "-base", site}); err != nil {
		t.Fatal(err)
	}
	b, err := mskblob.Open(blob)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if it := b.GetByURL("site.webmanifest"); it == nil || it.Mime != "application/manifest+json" {
		t.Errorf("blob entry site.webmanifest = %+v", it)
	}

	// bad files
	for name, body := range map[string]string{
		"bad mask":      `[{"mask": "[", "mime": "x/y"}]`,
		"unknown field": `[{"mask": "*", "mime": "x/y", "ext": ".x"}]`,
		"not a list":    `{"mask": "*", "mime": "x/y"}`,
	} {
		if err := os.WriteFile(rules, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := scan(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// list shows a KEY column, right after URL, only when some entry has a key: a
// key-only entry is then listed by its key instead of nameless, and a blob with
// no keys lists exactly as it did before.
func TestListShowsKeyOnlyWhenPresent(t *testing.T) {
	plain := []mskblob.Item{{URL: "a.css", Filename: "a.css", RestType: mskblob.Static}}
	if out := renderMarkdown(mskblob.Header{}, plain); strings.Contains(out, "KEY") {
		t.Errorf("a blob with no key lists a KEY column:\n%s", out)
	}
	keyed := append(plain,
		mskblob.Item{Key: "/inner", RestType: mskblob.Mskblob | mskblob.Nomux},
		mskblob.Item{URL: "site.json", Key: "/site", Filename: "site.json", RestType: mskblob.Static, Mime: "application/manifest+json"})
	out := renderMarkdown(mskblob.Header{}, keyed)
	var header string
	var cells []int
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "|") {
			if header == "" {
				header = line
			}
			cells = append(cells, strings.Count(line, "|"))
		}
	}
	var cols []string
	for _, c := range strings.Split(strings.Trim(header, "|"), "|") {
		cols = append(cols, strings.TrimSpace(c))
	}
	if got := strings.Join(cols, ","); got != "URL,KEY,SIZE,CRC32,TYPE,FILENAME,MIME" {
		t.Errorf("columns = %s", got)
	}
	if !strings.Contains(out, "/inner") || !strings.Contains(out, "/site") {
		t.Errorf("the keys are not listed:\n%s", out)
	}
	for _, n := range cells {
		if n != cells[0] {
			t.Errorf("uneven table, cells per row = %v:\n%s", cells, out)
			break
		}
	}
}
