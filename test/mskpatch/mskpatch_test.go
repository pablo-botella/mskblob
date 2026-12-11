package mskpatch_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/mskpatch"
)

// entry describes one entry of a test blob.
type entry struct {
	url, key string
	rt       mskblob.RestType
	data     string
}

// build writes a blob from entries, with a pinned id.
func build(t *testing.T, path, id string, nocase bool, entries ...entry) {
	t.Helper()
	var items []mskblob.Item
	for _, e := range entries {
		items = append(items, mskblob.Item{URL: e.url, Key: e.key, Filename: e.url + e.key, RestType: e.rt, Content: strings.NewReader(e.data)})
	}
	if _, err := mskblob.Write(path, items, mskblob.Options{ID: id, NoCase: nocase}); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// keys lists a blob's keys.
func keys(t *testing.T, path string) []string {
	t.Helper()
	b, err := mskblob.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var ks []string
	for _, it := range b.Items() {
		ks = append(ks, it.Key)
	}
	return ks
}

// nested writes a small blob and returns its bytes, to pack as a nested entry.
func nested(t *testing.T, dir, name, data string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	build(t, p, "00000000-0000-4000-8000-0000000000c0", false, entry{url: "in.txt", rt: mskblob.Static, data: data})
	return string(read(t, p))
}

func TestDiffApplyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	oldA, newB := filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob")
	nested1, nested2 := nested(t, dir, "n1.blob", "inside v1"), nested(t, dir, "n2.blob", "inside v2")
	build(t, oldA, "00000000-0000-4000-8000-00000000000a", false,
		entry{url: "same.css", rt: mskblob.Static, data: "body{}"},
		entry{url: "page.html", key: "/page.html", rt: mskblob.Static, data: "<p>v1</p>"},
		entry{url: "moved.txt", rt: mskblob.Static, data: "moved bytes"},
		entry{url: "gone.txt", rt: mskblob.Static, data: "only in A"},
		entry{key: "/sub", rt: mskblob.Mskblob | mskblob.Nomux, data: nested1},
	)
	build(t, newB, "00000000-0000-4000-8000-00000000000b", true,
		entry{url: "same.css", rt: mskblob.Static, data: "body{}"},                        // unchanged
		entry{url: "page.html", key: "/page.html", rt: mskblob.Static, data: "<p>v2</p>"}, // changed
		entry{key: "/internal/moved", rt: mskblob.HTMLTemplate, data: "moved bytes"},      // url in A, key-only in B
		entry{url: "new.js", rt: mskblob.Static, data: "dup"},                             // new
		entry{url: "new-too.js", rt: mskblob.Static, data: "dup"},                         // new, same bytes
		entry{key: "/sub", rt: mskblob.Mskblob | mskblob.Nomux, data: nested2},            // one byte inside: travels whole
		entry{key: "/raw", rt: 0x00700000, data: "unnamed flags"},                         // exact restype, unnamed bits
	)

	patch := filepath.Join(dir, "c.blob")
	id, err := mskpatch.Diff(oldA, newB, patch, mskpatch.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		t.Error("Diff returned no id")
	}

	// The patch carries the control entry plus one data entry per distinct new
	// content: page v2, "dup" once, the nested blob v2, the unnamed-flags entry.
	ks := keys(t, patch)
	if len(ks) != 5 {
		t.Errorf("patch keys = %q, want the control entry and 4 data entries", ks)
	}
	p, err := mskblob.Open(patch)
	if err != nil {
		t.Fatal(err)
	}
	ci := p.GetByKey(mskpatch.ControlKey)
	if ci == nil || ci.RestType != mskblob.MskBlobPatch|mskblob.Nomux || ci.URL != "" {
		t.Fatalf("control entry = %+v, want key-only and flagged mskblobpatch,nomux", ci)
	}
	p.Close()

	out := filepath.Join(dir, "rebuilt.blob")
	if err := mskpatch.Apply(oldA, patch, out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, out), read(t, newB)) {
		t.Fatal("the rebuilt blob differs from the target")
	}
}

func TestDiffIdenticalBlobs(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.blob")
	build(t, a, "00000000-0000-4000-8000-00000000000a", false, entry{url: "x", rt: mskblob.Static, data: "x"})
	b := filepath.Join(dir, "b.blob")
	if err := os.WriteFile(b, read(t, a), 0o644); err != nil {
		t.Fatal(err)
	}
	patch := filepath.Join(dir, "c.blob")
	if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{ID: "pinned"}); err != nil {
		t.Fatal(err)
	}
	if ks := keys(t, patch); len(ks) != 1 || ks[0] != mskpatch.ControlKey {
		t.Errorf("patch between identical blobs = %q, want only the control entry", ks)
	}
	if h, _ := mskblob.ReadHeader(patch); h.ID != "pinned" {
		t.Errorf("patch id = %q, want the pinned one", h.ID)
	}
	out := filepath.Join(dir, "out.blob")
	if err := mskpatch.Apply(a, patch, out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, out), read(t, b)) {
		t.Fatal("the rebuilt blob differs from the target")
	}
}

// setup writes A, B and the patch between them.
func setup(t *testing.T) (dir, a, b, patch string) {
	t.Helper()
	dir = t.TempDir()
	a, b, patch = filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob"), filepath.Join(dir, "c.blob")
	build(t, a, "00000000-0000-4000-8000-00000000000a", false, entry{url: "x", rt: mskblob.Static, data: "v1"})
	build(t, b, "00000000-0000-4000-8000-00000000000b", false, entry{url: "x", rt: mskblob.Static, data: "v2"})
	if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{}); err != nil {
		t.Fatal(err)
	}
	return dir, a, b, patch
}

// mustFail applies and expects an error containing want, with out left untouched.
func mustFail(t *testing.T, old, patch, out, want string) {
	t.Helper()
	before, statErr := os.ReadFile(out)
	err := mskpatch.Apply(old, patch, out)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Apply: got %v, want an error containing %q", err, want)
	}
	after, err := os.ReadFile(out)
	if statErr != nil {
		if err == nil {
			t.Fatal("a failed Apply created the output")
		}
	} else if !bytes.Equal(before, after) {
		t.Fatal("a failed Apply changed the output")
	}
	matches, _ := filepath.Glob(out + ".*.tmp")
	if len(matches) != 0 {
		t.Fatalf("a failed Apply left temporary files: %q", matches)
	}
}

func TestApplyRejectsAnotherOldBlob(t *testing.T) {
	dir, _, _, patch := setup(t)
	other := filepath.Join(dir, "other.blob")
	build(t, other, "00000000-0000-4000-8000-0000000000ff", false, entry{url: "x", rt: mskblob.Static, data: "v1"})
	mustFail(t, other, patch, filepath.Join(dir, "out.blob"), "the patch is for blob")
}

func TestApplyRejectsSameIDOtherContents(t *testing.T) {
	dir, a, _, patch := setup(t)
	// Same guid as A, different bytes: the id alone does not vouch for it.
	build(t, a, "00000000-0000-4000-8000-00000000000a", false, entry{url: "x", rt: mskblob.Static, data: "v9"})
	mustFail(t, a, patch, filepath.Join(dir, "out.blob"), "not the expected contents")
}

func TestApplyRejectsPlainBlob(t *testing.T) {
	dir, a, b, _ := setup(t)
	mustFail(t, a, b, filepath.Join(dir, "out.blob"), "is not a patch")
}

// A rebuilt file that is not the target never lands at the output: here the
// patch announces a target sha256 its contents cannot produce.
func TestApplyVerifiesResult(t *testing.T) {
	dir, a, _, patch := setup(t)
	p, err := mskblob.Open(patch)
	if err != nil {
		t.Fatal(err)
	}
	var items []mskblob.Item
	for _, it := range p.Items() {
		data, err := p.Bytes(&it)
		if err != nil {
			t.Fatal(err)
		}
		if it.Key == mskpatch.ControlKey {
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			doc["to"].(map[string]any)["sha256"] = strings.Repeat("0", 64)
			if data, err = json.Marshal(doc); err != nil {
				t.Fatal(err)
			}
		}
		items = append(items, mskblob.Item{Key: it.Key, RestType: it.RestType, Content: bytes.NewReader(data)})
	}
	p.Close()
	forged := filepath.Join(dir, "forged.blob")
	if _, err := mskblob.Write(forged, items, mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.blob")
	if err := os.WriteFile(out, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustFail(t, a, forged, out, "is not the target")
}

func TestOutputCannotBeAnInput(t *testing.T) {
	_, a, b, patch := setup(t)
	if _, err := mskpatch.Diff(a, b, a, mskpatch.Options{}); err == nil || !strings.Contains(err.Error(), "also an input") {
		t.Errorf("Diff onto the old blob: got %v", err)
	}
	if _, err := mskpatch.Diff(a, b, b, mskpatch.Options{}); err == nil || !strings.Contains(err.Error(), "also an input") {
		t.Errorf("Diff onto the new blob: got %v", err)
	}
	mustFail(t, a, patch, a, "also an input")
	mustFail(t, a, patch, patch, "also an input")
}

// The control entry is never served: it has no url and is flagged nomux.
func TestControlEntryNotServed(t *testing.T) {
	_, _, _, patch := setup(t)
	p, err := mskblob.Open(patch)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, it := range p.Items() {
		if it.URL != "" {
			t.Errorf("patch entry %q has url %q: patch entries are reached by key only", it.Key, it.URL)
		}
	}
}
