package mskpatch_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/mskpatch"
)

// roundTrip diffs a against b, applies the patch to a and checks the result is
// b byte for byte. It returns the patch's path.
func roundTrip(t *testing.T, dir, a, b string) string {
	t.Helper()
	patch := filepath.Join(dir, "patch-"+filepath.Base(a)+"-"+filepath.Base(b))
	if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{}); err != nil {
		t.Fatalf("Diff %s → %s: %v", filepath.Base(a), filepath.Base(b), err)
	}
	out := filepath.Join(dir, "out-"+filepath.Base(a)+"-"+filepath.Base(b))
	if err := mskpatch.Apply(a, patch, out); err != nil {
		t.Fatalf("Apply %s → %s: %v", filepath.Base(a), filepath.Base(b), err)
	}
	if !bytes.Equal(read(t, out), read(t, b)) {
		t.Fatalf("%s → %s: the rebuilt blob differs from the target", filepath.Base(a), filepath.Base(b))
	}
	return patch
}

// Apply replaces an output file that already exists when the patch goes through,
// and leaves it exactly as it was when it does not.
func TestApplyOverExistingOutput(t *testing.T) {
	dir := t.TempDir()
	a, b, other := filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob"), filepath.Join(dir, "other.blob")
	build(t, a, "00000000-0000-4000-8000-00000000000a", false, entry{url: "x.txt", rt: mskblob.Static, data: "v1"})
	build(t, b, "00000000-0000-4000-8000-00000000000b", false, entry{url: "x.txt", rt: mskblob.Static, data: "v2"})
	build(t, other, "00000000-0000-4000-8000-00000000000f", false, entry{url: "x.txt", rt: mskblob.Static, data: "zz"})
	patch := filepath.Join(dir, "c.blob")
	if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{}); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "out.blob")
	stale := []byte("whatever was here before, longer than the blob that replaces it" + string(make([]byte, 4096)))
	if err := os.WriteFile(out, stale, 0o644); err != nil {
		t.Fatal(err)
	}

	// the wrong old blob: refused, and the existing output is untouched
	if err := mskpatch.Apply(other, patch, out); err == nil {
		t.Fatal("Apply accepted a patch made for another blob")
	}
	if !bytes.Equal(read(t, out), stale) {
		t.Fatal("a refused Apply changed the existing output")
	}

	// the right one: the existing output is replaced, whole
	if err := mskpatch.Apply(a, patch, out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, out), read(t, b)) {
		t.Fatal("Apply over an existing output did not leave the target blob")
	}

	// and again over its own result
	if err := mskpatch.Apply(a, patch, out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, out), read(t, b)) {
		t.Fatal("a second Apply over the same output changed it")
	}

	// nothing else is left behind next to the output
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 5 {
		var got []string
		for _, n := range names {
			got = append(got, n.Name())
		}
		t.Errorf("files left in the directory = %q, want only the 3 blobs, the patch and the output", got)
	}
}

// Entries with no bytes and blobs with no entries are blobs like any other: they
// diff and rebuild in every direction.
func TestPatchEmptyEntriesAndBlobs(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }

	build(t, path("none1"), "00000000-0000-4000-8000-0000000000e1", false)
	build(t, path("none2"), "00000000-0000-4000-8000-0000000000e2", true)
	build(t, path("full"), "00000000-0000-4000-8000-0000000000e3", false,
		entry{url: "a.txt", rt: mskblob.Static, data: "some bytes"},
		entry{url: "b.txt", key: "/b", rt: mskblob.Static, data: "more bytes"})
	build(t, path("zeros"), "00000000-0000-4000-8000-0000000000e4", false,
		entry{url: "a.txt", rt: mskblob.Static, data: "some bytes"},
		entry{url: "empty.css", rt: mskblob.Static, data: ""},
		entry{url: "empty.js", rt: mskblob.Static, data: ""},
		entry{key: "/empty-tpl", rt: mskblob.HTMLTemplate, data: ""})
	build(t, path("onlyzeros"), "00000000-0000-4000-8000-0000000000e5", false,
		entry{url: "empty.css", rt: mskblob.Static, data: ""})

	for _, c := range []struct {
		a, b     string
		dataKeys int // data entries the patch must carry, besides the control one
	}{
		{"none1", "none2", 0},     // nothing to nothing (only id and case rule change)
		{"none1", "full", 2},      // everything is new
		{"full", "none1", 0},      // everything goes
		{"full", "zeros", 1},      // three empty entries travel as one
		{"zeros", "full", 1},      // the empty ones go; b.txt is new
		{"onlyzeros", "zeros", 1}, // A already has the empty content: only a.txt travels
		{"zeros", "onlyzeros", 0}, // nothing new at all
		{"none1", "onlyzeros", 1}, // an empty entry out of nothing
	} {
		patch := roundTrip(t, dir, path(c.a), path(c.b))
		if ks := keys(t, patch); len(ks) != c.dataKeys+1 {
			t.Errorf("%s → %s: patch keys = %q, want the control entry and %d data entries", c.a, c.b, ks, c.dataKeys)
		}
	}

	// the rebuilt blob really holds the empty entries
	out := filepath.Join(dir, "out-full-zeros")
	b, err := mskblob.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, url := range []string{"empty.css", "empty.js"} {
		it := b.GetByURL(url)
		if it == nil || it.Size != 0 {
			t.Errorf("%s in the rebuilt blob = %+v, want an entry of size 0", url, it)
		}
	}
	if it := b.GetByKey("/empty-tpl"); it == nil || it.Size != 0 || it.RestType != mskblob.HTMLTemplate {
		t.Errorf("/empty-tpl in the rebuilt blob = %+v", it)
	}
}

// noise is n reproducible pseudo-random bytes: the same seed gives the same
// stream, so an entry can be written twice without holding it in memory.
func noise(seed, n int64) io.Reader {
	return io.LimitReader(rand.New(rand.NewSource(seed)), n)
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// A blob far larger than any copy buffer goes through whole, and the patch
// carries only the entry that is new — not the big ones both blobs share.
func TestPatchLargeBlob(t *testing.T) {
	if testing.Short() {
		t.Skip("writes about 250 MiB of blobs")
	}
	const mib = 1 << 20
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob")
	write := func(path, id string, items ...mskblob.Item) {
		t.Helper()
		if _, err := mskblob.Write(path, items, mskblob.Options{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	big := func(url string, seed, n int64) mskblob.Item {
		return mskblob.Item{URL: url, Filename: url, RestType: mskblob.Static, Content: noise(seed, n)}
	}
	write(a, "00000000-0000-4000-8000-0000000000b1",
		big("kept.bin", 1, 40*mib+3),
		big("dropped.bin", 2, 8*mib),
		big("small.bin", 3, 5))
	write(b, "00000000-0000-4000-8000-0000000000b2",
		big("small.bin", 3, 5),
		big("added.bin", 4, 24*mib+1),
		big("kept-renamed.bin", 1, 40*mib+3)) // same bytes as kept.bin, other name and place

	patch := filepath.Join(dir, "c.blob")
	if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(patch)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() < 24*mib || st.Size() > 25*mib {
		t.Errorf("patch is %d bytes, want just over the 24 MiB of the one new entry", st.Size())
	}

	out := filepath.Join(dir, "out.blob")
	if err := mskpatch.Apply(a, patch, out); err != nil {
		t.Fatal(err)
	}
	if got, want := fileSHA256(t, out), fileSHA256(t, b); got != want {
		t.Fatalf("rebuilt blob sha256 = %s, want %s", got, want)
	}
	r, err := mskblob.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	it := r.GetByURL("kept-renamed.bin")
	if it == nil || it.Size != 40*mib+3 {
		t.Fatalf("kept-renamed.bin in the rebuilt blob = %+v", it)
	}
	// its bytes are the ones the seed gives, read back from the rebuilt file
	got, want := sha256.New(), sha256.New()
	if _, err := io.Copy(got, r.Reader(it)); err != nil {
		t.Fatal(err)
	}
	io.Copy(want, noise(1, 40*mib+3))
	if !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Error("kept-renamed.bin does not hold the bytes it was written with")
	}
}
