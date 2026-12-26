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
	"time"

	"github.com/pablo-botella/mskblob"
)

// timeProject writes two source files and a manifest for them, with the given
// extra top-level JSON (a "time", or nothing), and returns the manifest's path.
func timeProject(t *testing.T, dir, extra string) string {
	t.Helper()
	for name, data := range map[string]string{"a.txt": "hello", "logo.png": "PNG"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mf := filepath.Join(dir, "in"+strings.NewReplacer(`"`, "", ":", "", " ", "", ",", "").Replace(extra)+".json")
	if err := os.WriteFile(mf, []byte(`{"id": "00000000-0000-4000-8000-0000000000e1", `+extra+`"items": [
		{"url": "a.txt", "src": "a.txt"},
		{"url": "logo.png", "src": "logo.png"}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return mf
}

// headerTime reads a blob's date.
func headerTime(t *testing.T, blob string) time.Time {
	t.Helper()
	h, err := mskblob.ReadHeader(blob)
	if err != nil {
		t.Fatal(err)
	}
	return h.Time
}

// create dates a blob only when told to: by the manifest's "time", or by -time,
// which wins. With neither the blob has no date and is the file it always was.
func TestCreateTime(t *testing.T) {
	dir := t.TempDir()
	plainMf := timeProject(t, dir, "")
	datedMf := timeProject(t, dir, `"time": "2026-12-11T11:30:05+01:00", `)
	inManifest := time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC)
	forced := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)

	blob := func(name string) string { return filepath.Join(dir, name) }
	for _, c := range []struct {
		name string
		args []string
		want time.Time
	}{
		{"none.blob", []string{"-manifest", plainMf}, time.Time{}},
		{"manifest.blob", []string{"-manifest", datedMf}, inManifest},
		{"flag.blob", []string{"-manifest", plainMf, "-time", "2031-02-03T04:05:06Z"}, forced},
		{"flag-offset.blob", []string{"-manifest", plainMf, "-time", "2031-02-03T05:05:06.75+01:00"}, forced},
		{"flag-wins.blob", []string{"-manifest", datedMf, "-time", "2031-02-03T04:05:06Z"}, forced},
	} {
		if err := cmdCreate(append(c.args, "-out", blob(c.name))); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := headerTime(t, blob(c.name)); !got.Equal(c.want) || got.IsZero() != c.want.IsZero() {
			t.Errorf("%s: time = %v, want %v", c.name, got, c.want)
		}
	}
	// The same date by either road is the same blob.
	one, _ := os.ReadFile(blob("flag.blob"))
	two, _ := os.ReadFile(blob("flag-wins.blob"))
	if !bytes.Equal(one, two) {
		t.Error("-time over a dated manifest differs from -time over an undated one")
	}
	// No date, twice: identical, whatever the clock says.
	if err := cmdCreate([]string{"-manifest", plainMf, "-out", blob("none2.blob")}); err != nil {
		t.Fatal(err)
	}
	one, _ = os.ReadFile(blob("none.blob"))
	two, _ = os.ReadFile(blob("none2.blob"))
	if !bytes.Equal(one, two) {
		t.Error("two creates with no date gave different blobs")
	}

	// -time now takes the clock, to the second.
	before := time.Now().UTC().Truncate(time.Second)
	if err := cmdCreate([]string{"-manifest", plainMf, "-out", blob("now.blob"), "-time", "now"}); err != nil {
		t.Fatal(err)
	}
	if got := headerTime(t, blob("now.blob")); got.Before(before) || got.After(time.Now().UTC()) {
		t.Errorf("-time now = %v, want between %v and now", got, before)
	}

	// What is not a date stops the build before anything is written.
	for _, bad := range []string{"tomorrow", "2031-02-03", "1927336706", "1969-12-31T23:59:59Z", "1970-01-01T00:00:00Z"} {
		out := blob("bad.blob")
		if err := cmdCreate([]string{"-manifest", plainMf, "-out", out, "-time", bad}); err == nil {
			t.Errorf("-time %q was accepted", bad)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("-time %q left a blob behind", bad)
			os.Remove(out)
		}
	}
	// And so does a manifest whose time is not one.
	if err := cmdCreate([]string{"-manifest", timeProject(t, dir, `"time": "now", `), "-out", blob("bad.blob")}); err == nil || !strings.Contains(err.Error(), "RFC 3339") {
		t.Errorf("a manifest with time \"now\": err = %v, want a refusal naming RFC 3339", err)
	}
}

// The date shows only where there is one — list's header, list -json and the
// dumped manifest — and travels through dump → create back into the same blob.
func TestTimeThroughListAndDump(t *testing.T) {
	dir := t.TempDir()
	mf := timeProject(t, dir, "")
	plain, dated := filepath.Join(dir, "plain.blob"), filepath.Join(dir, "dated.blob")
	if err := cmdCreate([]string{"-manifest", mf, "-out", plain}); err != nil {
		t.Fatal(err)
	}
	if err := cmdCreate([]string{"-manifest", mf, "-out", dated, "-time", "2026-12-11T10:30:05Z"}); err != nil {
		t.Fatal(err)
	}
	read := func(args ...string) string {
		t.Helper()
		out := filepath.Join(dir, "listing.txt")
		if err := cmdListing(append(args, "-o", out)); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if md := read("-blob", plain); strings.Contains(md, "time") {
		t.Errorf("list of a blob with no date mentions a time:\n%s", md)
	}
	if md := read("-blob", dated); !strings.Contains(md, "- time: 2026-12-11T10:30:05Z\n") {
		t.Errorf("list of a dated blob lacks its time line:\n%s", md)
	}
	if js := read("-blob", plain, "-json"); strings.Contains(js, `"time"`) {
		t.Errorf("list -json of a blob with no date has a time field:\n%s", js)
	}
	if js := read("-blob", dated, "-json"); !strings.Contains(js, `"time": "2026-12-11T10:30:05Z"`) {
		t.Errorf("list -json of a dated blob lacks its time:\n%s", js)
	}

	for _, src := range []string{plain, dated} {
		out := filepath.Join(dir, "out-"+filepath.Base(src))
		dumped := filepath.Join(out, "manifest.json")
		if err := cmdDump([]string{"-blob", src, "-baseout", out, "-manifest", dumped}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(dumped)
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(raw), `"time"`); has != (src == dated) {
			t.Errorf("dump -manifest of %s: time field present = %v", filepath.Base(src), has)
		}
		again := filepath.Join(dir, "again-"+filepath.Base(src))
		if err := cmdCreate([]string{"-manifest", dumped, "-out", again, "-strict"}); err != nil {
			t.Fatal(err)
		}
		a, _ := os.ReadFile(src)
		b, _ := os.ReadFile(again)
		if !bytes.Equal(a, b) {
			t.Errorf("dump -manifest → create of %s did not give back the same blob", filepath.Base(src))
		}
	}
}

// serve sends a blob's date as Last-Modified only on a mount that asks for it
// with last_modified, only with static entries, and only when the blob finally
// mounted has a date — a nested blob answers with its own.
func TestServeLastModified(t *testing.T) {
	dir := t.TempDir()
	src := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	childTime := time.Date(2025, 5, 5, 5, 5, 5, 0, time.UTC)
	siteTime := time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC)
	child := filepath.Join(dir, "child.blob")
	if _, err := mskblob.Write(child, []mskblob.Item{
		{URL: "c.txt", Src: src("c", "child"), RestType: mskblob.Static},
	}, mskblob.Options{Time: childTime}); err != nil {
		t.Fatal(err)
	}
	items := []mskblob.Item{
		{URL: "logo.png", Src: src("a", "0123456789"), RestType: mskblob.Static},
		{URL: "hi.html", Src: src("b", "hello"), RestType: mskblob.HTMLTemplate},
		{Key: "/child", Src: child, RestType: mskblob.Mskblob | mskblob.Nomux},
	}
	site, bare := filepath.Join(dir, "site.blob"), filepath.Join(dir, "bare.blob")
	if _, err := mskblob.Write(site, items, mskblob.Options{Time: siteTime}); err != nil {
		t.Fatal(err)
	}
	if _, err := mskblob.Write(bare, items[:2], mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	var cfg serveConfig
	raw := strings.NewReplacer("SITE", filepath.ToSlash(site), "BARE", filepath.ToSlash(bare)).Replace(`{"blobs": [
		{"file": "SITE", "base": "/on/", "last_modified": true},
		{"file": "SITE", "base": "/off/"},
		{"file": "SITE", "base": "/child/", "internal_path": ["/child"], "last_modified": true},
		{"file": "BARE", "base": "/bare/", "last_modified": true},
		{"file": "SITE", "base": "/fixed/", "last_modified": true,
			"headers": [{"name": "Last-Modified", "value": "Mon, 02 Jan 2006 15:04:05 GMT"}]}]}`)
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	mux, closeBlobs, err := mountBlobs(cfg, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBlobs()
	get := func(path string, headers ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	siteStamp, childStamp := siteTime.Format(http.TimeFormat), childTime.Format(http.TimeFormat)
	for _, c := range []struct{ path, want string }{
		{"/on/logo.png", siteStamp},
		{"/on/hi.html", ""},     // rendered, not a file with a date
		{"/on/missing.png", ""}, // a 404 has none
		{"/off/logo.png", ""},   // not asked for
		{"/child/c.txt", childStamp},
		{"/bare/logo.png", ""},                               // asked for, but the blob has no date
		{"/fixed/logo.png", "Mon, 02 Jan 2006 15:04:05 GMT"}, // the config's own header wins
	} {
		if got := get(c.path).Header().Get("Last-Modified"); got != c.want {
			t.Errorf("GET %s Last-Modified = %q, want %q", c.path, got, c.want)
		}
	}
	if rec := get("/on/logo.png", "If-Modified-Since", siteStamp); rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since the blob's date = %d, want 304", rec.Code)
	}
	// Ranges reach the entries of a mounted blob.
	if rec := get("/on/logo.png", "Range", "bytes=2-4"); rec.Code != http.StatusPartialContent || rec.Body.String() != "234" {
		t.Errorf("range through serve = %d %q", rec.Code, rec.Body.String())
	}
}
