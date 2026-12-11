package mskpatch_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/mskpatch"
)

// The mime is part of what the patch says about every entry of the new blob: it
// survives the round trip byte for byte, and an entry that only gained, lost or
// changed its mime travels as a reference, like one that only changed its name.
func TestPatchCarriesMime(t *testing.T) {
	dir := t.TempDir()
	item := func(url, mime, data string) mskblob.Item {
		return mskblob.Item{URL: url, Filename: url, Mime: mime, RestType: mskblob.Static, Content: strings.NewReader(data)}
	}
	a, b := filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob")
	if _, err := mskblob.Write(a, []mskblob.Item{
		item("site.json", "", `{"name":"x"}`),
		item("feed", "application/xml", "<feed/>"),
		item("old.bin", "application/x-old", "bytes"),
		item("same.css", "", "body{}"),
	}, mskblob.Options{ID: "00000000-0000-4000-8000-00000000000a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mskblob.Write(b, []mskblob.Item{
		item("site.json", "application/manifest+json", `{"name":"x"}`), // gained a mime, same bytes
		item("feed", "application/atom+xml", "<feed/>"),                // changed its mime, same bytes
		item("old.bin", "", "bytes"),                                   // lost its mime, same bytes
		item("same.css", "", "body{}"),                                 // untouched
		item("new.woff2", "font/woff2", "WOFF"),                        // new bytes, with a mime
	}, mskblob.Options{ID: "00000000-0000-4000-8000-00000000000b"}); err != nil {
		t.Fatal(err)
	}

	patch := filepath.Join(dir, "p.blob")
	if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{}); err != nil {
		t.Fatal(err)
	}
	// Only the new bytes travel: the control entry plus one data entry.
	if ks := keys(t, patch); len(ks) != 2 {
		t.Errorf("patch entries = %v, want the control and one data entry", ks)
	}

	out := filepath.Join(dir, "rebuilt.blob")
	if err := mskpatch.Apply(a, patch, out); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, out), read(t, b)) {
		t.Fatal("the rebuilt blob is not the new one byte for byte")
	}
	rb, err := mskblob.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()
	for url, want := range map[string]string{
		"site.json": "application/manifest+json", "feed": "application/atom+xml",
		"old.bin": "", "same.css": "", "new.woff2": "font/woff2",
	} {
		if it := rb.GetByURL(url); it == nil || it.Mime != want {
			t.Errorf("rebuilt %q = %+v, want mime %q", url, it, want)
		}
	}
}
