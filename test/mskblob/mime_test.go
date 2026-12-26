package mskblob_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
)

// mem is an entry whose bytes come from a string.
func mem(url, key, mime, data string, rt mskblob.RestType) mskblob.Item {
	return mskblob.Item{URL: url, Key: key, Filename: url, Mime: mime, RestType: rt, Content: strings.NewReader(data)}
}

// mimeBlob writes a blob from items and opens it.
func mimeBlob(t *testing.T, items ...mskblob.Item) (*mskblob.Blob, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "m.blob")
	if _, err := mskblob.Write(path, items, mskblob.Options{ID: "mime-test"}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	b, err := mskblob.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	return b, path
}

// The mime is optional per entry: what is declared comes back, what is not stays
// empty, and the entries around a declared one read exactly as they were written.
func TestMimeRoundTrip(t *testing.T) {
	b, _ := mimeBlob(t,
		mem("site.webmanifest", "", "application/manifest+json", `{"name":"x"}`, mskblob.Static),
		mem("about", "/about", "text/html; charset=utf-8", "<p>about</p>", mskblob.Static),
		mem("plain.css", "/plain", "", "body{}", mskblob.Static),
		mem("", "/feed", "application/xml", "<feed/>", mskblob.HTMLTemplate),
	)
	want := []struct{ url, key, mime, data string }{
		{"site.webmanifest", "", "application/manifest+json", `{"name":"x"}`},
		{"about", "/about", "text/html; charset=utf-8", "<p>about</p>"},
		{"plain.css", "/plain", "", "body{}"},
		{"", "/feed", "application/xml", "<feed/>"},
	}
	if len(b.Items()) != len(want) {
		t.Fatalf("items = %d, want %d", len(b.Items()), len(want))
	}
	for _, w := range want {
		it := b.GetByURL(w.url)
		if w.url == "" {
			it = b.GetByKey(w.key)
		}
		if it == nil {
			t.Fatalf("missing entry url %q key %q", w.url, w.key)
		}
		if it.Mime != w.mime || it.Key != w.key || it.URL != w.url || it.Filename != w.url {
			t.Errorf("entry %q/%q = %+v, want mime %q", w.url, w.key, *it, w.mime)
		}
		got, err := b.Bytes(it)
		if err != nil || string(got) != w.data {
			t.Errorf("entry %q/%q bytes = %q (%v), want %q", w.url, w.key, got, err, w.data)
		}
	}
}

// Index entries are padded to 16 bytes, so every length is tried: wherever the
// mime's last byte falls, it and its neighbours must read back whole.
func TestMimeEveryLength(t *testing.T) {
	for n := 1; n <= 48; n++ {
		mime := strings.Repeat("m", n)
		b, _ := mimeBlob(t,
			mem("a-before", "/a", "", "A", mskblob.Static),
			mem("b-declared", "/b", mime, "BB", mskblob.Static),
			mem("c-after", "/c", "", "CCC", mskblob.Static|mskblob.Parse),
		)
		for _, w := range []struct {
			url, key, mime, data string
			rt                   mskblob.RestType
		}{
			{"a-before", "/a", "", "A", mskblob.Static},
			{"b-declared", "/b", mime, "BB", mskblob.Static},
			{"c-after", "/c", "", "CCC", mskblob.Static | mskblob.Parse},
		} {
			it := b.GetByURL(w.url)
			if it == nil {
				t.Fatalf("len %d: missing %q", n, w.url)
			}
			if it.Mime != w.mime || it.Key != w.key || it.Filename != w.url || it.RestType != w.rt {
				t.Fatalf("len %d: %q = %+v", n, w.url, *it)
			}
			if got, err := b.Bytes(it); err != nil || string(got) != w.data {
				t.Fatalf("len %d: %q bytes = %q (%v)", n, w.url, got, err)
			}
		}
	}
}

// The handler serves an entry with the mime it declares, and falls back to the
// URL's extension only when it declares none.
func TestHandlerUsesMime(t *testing.T) {
	b, _ := mimeBlob(t,
		mem("site.json", "", "application/manifest+json", "{}", mskblob.Static), // declared beats the extension
		mem("about", "", "text/html; charset=utf-8", "<p>", mskblob.Static),     // no extension at all
		mem("model.glb", "", "model/gltf-binary", "G", mskblob.Static),          // an extension the table lacks
		mem("logo.png", "", "", "P", mskblob.Static),                            // undeclared: by extension
		mem("notes.txt", "", "", "T", mskblob.Static),                           // undeclared: by extension
		mem("notes.xyz", "", "", "X", mskblob.Static),                           // undeclared and unknown
	)
	srv := httptest.NewServer(b.Handler("/", nil))
	defer srv.Close()
	for _, c := range []struct{ path, want string }{
		{"/site.json", "application/manifest+json"},
		{"/about", "text/html; charset=utf-8"},
		{"/model.glb", "model/gltf-binary"},
		{"/logo.png", "image/png"},
		{"/notes.txt", "text/plain; charset=utf-8"},
		{"/notes.xyz", "application/octet-stream"},
	} {
		resp, err := http.Get(srv.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d", c.path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != c.want {
			t.Errorf("GET %s Content-Type = %q, want %q", c.path, ct, c.want)
		}
	}
}

// Every extension the table knows, whatever the case and the path around it, and
// what it answers to the ones it does not.
func TestMimeByExt(t *testing.T) {
	for ext, want := range map[string]string{
		".html":        "text/html; charset=utf-8",
		".htm":         "text/html; charset=utf-8",
		".css":         "text/css; charset=utf-8",
		".js":          "application/javascript",
		".mjs":         "application/javascript",
		".json":        "application/json",
		".map":         "application/json",
		".webmanifest": "application/manifest+json",
		".xml":         "application/xml",
		".txt":         "text/plain; charset=utf-8",
		".md":          "text/markdown; charset=utf-8",
		".csv":         "text/csv; charset=utf-8",
		".ico":         "image/x-icon",
		".png":         "image/png",
		".jpg":         "image/jpeg",
		".jpeg":        "image/jpeg",
		".svg":         "image/svg+xml",
		".gif":         "image/gif",
		".webp":        "image/webp",
		".avif":        "image/avif",
		".bmp":         "image/bmp",
		".ttf":         "font/ttf",
		".woff":        "font/woff",
		".woff2":       "font/woff2",
		".otf":         "font/otf",
		".eot":         "application/vnd.ms-fontobject",
		".mp3":         "audio/mpeg",
		".wav":         "audio/wav",
		".ogg":         "audio/ogg",
		".mp4":         "video/mp4",
		".webm":        "video/webm",
		".pdf":         "application/pdf",
		".wasm":        "application/wasm",
		".zip":         "application/zip",
		".xyz":         "application/octet-stream",
		"":             "application/octet-stream",
	} {
		for _, name := range []string{"a" + ext, "/dir.css/a" + ext, "A" + strings.ToUpper(ext)} {
			if got := mskblob.MimeByExt(name); got != want {
				t.Errorf("MimeByExt(%q) = %q, want %q", name, got, want)
			}
		}
	}
}

// A blob that declares no mime is, byte for byte, the blob that was written
// before the field existed. The sha256 below is of the file v0.5.5 produced for
// these same three entries; it must never change.
func TestBlobWithoutMimeIsUnchanged(t *testing.T) {
	const v055 = "09155ce16a3f629cc73f9da89712e637d7be0b0051663af7d5cca33b3fd529b2"
	plain := func(mime string) []mskblob.Item {
		return []mskblob.Item{
			mem("a.txt", "", "", "hello", mskblob.Static),
			mem("site.webmanifest", "", mime, `{"x":1}`, mskblob.Static),
			mem("index.html", "/index", "", "<p>hi</p>", mskblob.Static),
		}
	}
	dir := t.TempDir()
	write := func(name, mime string) (string, int64) {
		p := filepath.Join(dir, name)
		if _, err := mskblob.Write(p, plain(mime), mskblob.Options{ID: "00000000-0000-4000-8000-0000000000aa"}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:]), int64(len(data))
	}
	sum, size := write("plain.blob", "")
	if sum != v055 {
		t.Errorf("a blob with no mime changed: sha256 %s, want %s", sum, v055)
	}
	// Declaring one costs only that entry its string, rounded up to the alignment.
	sum2, size2 := write("declared.blob", "application/manifest+json")
	if sum2 == sum {
		t.Error("declaring a mime left the blob unchanged")
	}
	if grew := size2 - size; grew <= 0 || grew%16 != 0 || grew > 48 {
		t.Errorf("declaring a 25-byte mime grew the blob by %d bytes", grew)
	}
}

// A control character would cut the mime short in the index (NUL) or break the
// header it is sent in (CR/LF): refused before the file is created.
func TestWriteRejectsMimeControlChar(t *testing.T) {
	for _, bad := range []string{"text/html\x00", "text/html\r\nX-Evil: 1", "text/\thtml", "a\x7fb"} {
		path := filepath.Join(t.TempDir(), "bad.blob")
		_, err := mskblob.Write(path, []mskblob.Item{mem("x", "", bad, "x", mskblob.Static)}, mskblob.Options{})
		if err == nil || !strings.Contains(err.Error(), "control character") {
			t.Errorf("mime %q: err = %v, want a control-character error", bad, err)
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Errorf("mime %q: the output was created (%v)", bad, statErr)
		}
	}
}

// In a manifest the mime is one more optional field: written when the entry has
// one, absent when it has none — a type worked out from the extension is never
// written down — and read back on the way in.
func TestMimeInManifestJSON(t *testing.T) {
	b, _ := mimeBlob(t,
		mem("site.webmanifest", "", "application/manifest+json", "{}", mskblob.Static),
		mem("logo.png", "", "", "P", mskblob.Static),
	)
	raw, err := json.Marshal(b.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), `"mime"`); n != 1 {
		t.Errorf("manifest has %d mime fields, want 1 (only the declared one):\n%s", n, raw)
	}
	if !strings.Contains(string(raw), `"mime":"application/manifest+json"`) {
		t.Errorf("declared mime missing from the manifest:\n%s", raw)
	}
	var m mskblob.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range m.Items {
		got[it.URL] = it.Mime
	}
	if fmt.Sprint(got) != fmt.Sprint(map[string]string{"site.webmanifest": "application/manifest+json", "logo.png": ""}) {
		t.Errorf("mimes read back = %v", got)
	}
}

// A Content-Type the middleware set before handing the entry back is kept: that
// is how the type is decided from outside, over the declared mime and over the
// extension alike. One it does not set falls back to them as usual.
func TestHandlerKeepsContentTypeFromMiddleware(t *testing.T) {
	b, _ := mimeBlob(t,
		mem("declared.bin", "", "application/x-declared", "d", mskblob.Static),
		mem("plain.css", "", "", "c", mskblob.Static),
		mem("left.css", "", "", "l", mskblob.Static),
	)
	h := b.Handler("/", func(w http.ResponseWriter, r *http.Request, it *mskblob.Item) int {
		if it != nil && it.URL != "left.css" {
			w.Header().Set("Content-Type", "application/x-hook")
		}
		return mskblob.DispatchAuto
	})
	for _, c := range []struct{ path, ct, body string }{
		{"/declared.bin", "application/x-hook", "d"},
		{"/plain.css", "application/x-hook", "c"},
		{"/left.css", "text/css; charset=utf-8", "l"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != c.body {
			t.Errorf("GET %s = %d %q", c.path, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != c.ct {
			t.Errorf("GET %s Content-Type = %q, want %q", c.path, ct, c.ct)
		}
	}
}
