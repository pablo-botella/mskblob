package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/mskpatch"
)

// patchBlob writes a blob whose entries come straight from strings.
func patchBlob(t *testing.T, path, id string, entries map[string]string) {
	t.Helper()
	var items []mskblob.Item
	for url, data := range entries {
		items = append(items, mskblob.Item{URL: url, Filename: url, RestType: mskblob.Static, Content: strings.NewReader(data)})
	}
	if _, err := mskblob.Write(path, items, mskblob.Options{ID: id}); err != nil {
		t.Fatal(err)
	}
}

// diff writes the patch, patch rebuilds the new blob from the old one: the two
// commands over the mskpatch subpackage, with every option a named flag.
func TestDiffPatchRoundTrip(t *testing.T) {
	dir := t.TempDir()
	old, want := filepath.Join(dir, "v1.blob"), filepath.Join(dir, "v2.blob")
	patchBlob(t, old, "00000000-0000-4000-8000-000000000001", map[string]string{"same.css": "body{}", "page.html": "v1", "gone.txt": "old"})
	patchBlob(t, want, "00000000-0000-4000-8000-000000000002", map[string]string{"same.css": "body{}", "page.html": "v2", "new.js": "js"})

	patch := filepath.Join(dir, "v1-to-v2.blob")
	if err := cmdDiff([]string{"-out", patch, "-from", old, "-to", want, "-id", "patch-id"}); err != nil {
		t.Fatal(err)
	}
	// The patch is an ordinary blob: inspectable with the usual commands, its own id
	// pinned by -id, with the control entry and one data entry per new content.
	h, err := mskblob.ReadHeader(patch)
	if err != nil {
		t.Fatal(err)
	}
	if h.ID != "patch-id" || h.Count != 3 {
		t.Errorf("patch header = %+v, want id patch-id and 3 entries (control + page v2 + new.js)", h)
	}
	p, err := mskblob.Open(patch)
	if err != nil {
		t.Fatal(err)
	}
	if ci := p.GetByKey(mskpatch.ControlKey); ci == nil || ci.RestType != mskblob.MskBlobPatch|mskblob.Nomux {
		t.Errorf("control entry = %+v", ci)
	}
	p.Close()

	out := filepath.Join(dir, "rebuilt.blob")
	if err := cmdPatch([]string{"-diff", patch, "-out", out, "-from", old}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	exp, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, exp) {
		t.Fatal("patch did not rebuild the new blob byte for byte")
	}
}

// A patch applied to the wrong old blob fails and leaves -out as it was.
func TestPatchWrongOldBlob(t *testing.T) {
	dir := t.TempDir()
	old, newer, other := filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob"), filepath.Join(dir, "other.blob")
	patchBlob(t, old, "00000000-0000-4000-8000-000000000001", map[string]string{"x": "1"})
	patchBlob(t, newer, "00000000-0000-4000-8000-000000000002", map[string]string{"x": "2"})
	patchBlob(t, other, "00000000-0000-4000-8000-000000000003", map[string]string{"x": "1"})
	patch := filepath.Join(dir, "p.blob")
	if err := cmdDiff([]string{"-from", old, "-to", newer, "-out", patch}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.blob")
	if err := os.WriteFile(out, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := cmdPatch([]string{"-from", other, "-diff", patch, "-out", out})
	if err == nil || !strings.Contains(err.Error(), "the patch is for blob") {
		t.Fatalf("patch with another old blob: got %v", err)
	}
	if b, _ := os.ReadFile(out); string(b) != "previous" {
		t.Errorf("a failed patch changed -out: %q", b)
	}
}

// Every option is a named flag: a missing one is reported by name, and no flags
// print the help instead of failing.
func TestDiffPatchFlags(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		run  func([]string) error
		args []string
		want string
	}{
		{"diff no -from", cmdDiff, []string{"-to", "b", "-out", "c"}, "-from"},
		{"diff no -to", cmdDiff, []string{"-from", "a", "-out", "c"}, "-to"},
		{"diff no -out", cmdDiff, []string{"-from", "a", "-to", "b"}, "-out"},
		{"patch no -from", cmdPatch, []string{"-diff", "c", "-out", "b"}, "-from"},
		{"patch no -diff", cmdPatch, []string{"-from", "a", "-out", "b"}, "-diff"},
		{"patch no -out", cmdPatch, []string{"-from", "a", "-diff", "c"}, "-out"},
		{"diff positional", cmdDiff, []string{"a", "b", "c"}, "unexpected argument"},
		{"patch positional", cmdPatch, []string{filepath.Join(dir, "a")}, "unexpected argument"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.run(c.args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want an error mentioning %q", err, c.want)
			}
		})
	}
	if err := cmdDiff(nil); err != nil {
		t.Errorf("diff with no flags should print help, got %v", err)
	}
	if err := cmdPatch(nil); err != nil {
		t.Errorf("patch with no flags should print help, got %v", err)
	}
}
