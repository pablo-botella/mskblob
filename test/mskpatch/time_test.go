package mskpatch_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/mskpatch"
)

// The new blob's date is part of its bytes, so the patch carries it: whatever A
// has, the rebuilt blob has B's date — or none, when B has none — and two blobs
// that differ only in their date need a patch with nothing but the control.
func TestPatchCarriesTime(t *testing.T) {
	early := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	late := time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC)
	for _, c := range []struct {
		name         string
		aTime, bTime time.Time
	}{
		{"gains a date", time.Time{}, late},
		{"loses its date", early, time.Time{}},
		{"changes its date", early, late},
		{"keeps its date", late, late},
		{"never had one", time.Time{}, time.Time{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			items := func() []mskblob.Item {
				return []mskblob.Item{
					{URL: "a.txt", Filename: "a.txt", RestType: mskblob.Static, Content: strings.NewReader("hello")},
					{URL: "b.css", Filename: "b.css", RestType: mskblob.Static, Content: strings.NewReader("body{}")},
				}
			}
			a, b := filepath.Join(dir, "a.blob"), filepath.Join(dir, "b.blob")
			if _, err := mskblob.Write(a, items(), mskblob.Options{ID: "00000000-0000-4000-8000-00000000001a", Time: c.aTime}); err != nil {
				t.Fatal(err)
			}
			if _, err := mskblob.Write(b, items(), mskblob.Options{ID: "00000000-0000-4000-8000-00000000001b", Time: c.bTime}); err != nil {
				t.Fatal(err)
			}
			patch := filepath.Join(dir, "p.blob")
			if _, err := mskpatch.Diff(a, b, patch, mskpatch.Options{}); err != nil {
				t.Fatal(err)
			}
			// Same contents on both sides: only the control travels.
			if ks := keys(t, patch); len(ks) != 1 || ks[0] != mskpatch.ControlKey {
				t.Errorf("patch entries = %v, want the control alone", ks)
			}
			// The patch is a blob like any other: its own date is not B's.
			if h, err := mskblob.ReadHeader(patch); err != nil || !h.Time.IsZero() {
				t.Errorf("the patch blob is dated %v (%v), want no date", h.Time, err)
			}
			out := filepath.Join(dir, "rebuilt.blob")
			if err := mskpatch.Apply(a, patch, out); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(read(t, out), read(t, b)) {
				t.Fatal("the rebuilt blob is not the new one byte for byte")
			}
			h, err := mskblob.ReadHeader(out)
			if err != nil {
				t.Fatal(err)
			}
			if !h.Time.Equal(c.bTime) || h.Time.IsZero() != c.bTime.IsZero() {
				t.Errorf("rebuilt time = %v, want %v", h.Time, c.bTime)
			}
		})
	}
}
