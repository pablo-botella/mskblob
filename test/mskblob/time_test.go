package mskblob_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
)

// timeItems is a small fixed set of entries, fresh readers each time.
func timeItems() []mskblob.Item {
	return []mskblob.Item{
		mem("a.txt", "", "", "hello", mskblob.Static),
		mem("index.html", "/index", "", "<p>hi</p>", mskblob.Static),
	}
}

// writeTimed writes timeItems with a pinned id and the given date, and returns
// the file's bytes.
func writeTimed(t *testing.T, path string, when time.Time) []byte {
	t.Helper()
	if _, err := mskblob.Write(path, timeItems(), mskblob.Options{ID: "00000000-0000-4000-8000-0000000000c1", Time: when}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The date is optional and lives in eight bytes of the header: given, it comes
// back to the second and in UTC; not given, those bytes stay zero and the file
// is the one it always was. Nothing else in the blob depends on it.
func TestBlobTimeRoundTrip(t *testing.T) {
	dir := t.TempDir()
	// An offset and a fraction of a second: both are normalised away.
	given := time.Date(2026, 12, 11, 11, 30, 5, 987654321, time.FixedZone("x", 3600))
	want := time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC)

	plainPath, timedPath := filepath.Join(dir, "plain.blob"), filepath.Join(dir, "timed.blob")
	plain := writeTimed(t, plainPath, time.Time{})
	timed := writeTimed(t, timedPath, given)

	// Without a date the whole reserved stretch of the header is zero.
	if !bytes.Equal(plain[20:64], make([]byte, 44)) {
		t.Errorf("header bytes 20..63 of a blob with no date = % x, want zeros", plain[20:64])
	}
	if got := binary.LittleEndian.Uint64(timed[20:28]); got != uint64(want.Unix()) {
		t.Errorf("header time = %d, want %d (Unix seconds, little-endian, at offset 20)", got, want.Unix())
	}
	if !bytes.Equal(timed[28:64], make([]byte, 36)) {
		t.Errorf("header bytes 28..63 = % x, want zeros", timed[28:64])
	}
	// The date is the only difference between the two files.
	if len(plain) != len(timed) {
		t.Fatalf("a date changed the blob's size: %d → %d", len(plain), len(timed))
	}
	same := append([]byte(nil), timed...)
	copy(same[20:28], make([]byte, 8))
	if !bytes.Equal(same, plain) {
		t.Error("a date changed bytes outside header offsets 20..27")
	}

	for _, c := range []struct {
		path string
		want time.Time
	}{{plainPath, time.Time{}}, {timedPath, want}} {
		h, err := mskblob.ReadHeader(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if !h.Time.Equal(c.want) || h.Time.IsZero() != c.want.IsZero() {
			t.Errorf("ReadHeader(%s).Time = %v, want %v", filepath.Base(c.path), h.Time, c.want)
		}
		b, err := mskblob.Open(c.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.Header().Time; !got.Equal(c.want) || got.IsZero() != c.want.IsZero() {
			t.Errorf("Open(%s).Header().Time = %v, want %v", filepath.Base(c.path), got, c.want)
		}
		if got := b.Manifest().Time; !got.Equal(c.want) || got.IsZero() != c.want.IsZero() {
			t.Errorf("Open(%s).Manifest().Time = %v, want %v", filepath.Base(c.path), got, c.want)
		}
		if loc := b.Header().Time.Location(); !c.want.IsZero() && loc != time.UTC {
			t.Errorf("Header().Time is in %v, want UTC", loc)
		}
		// The entries are untouched by the date.
		if data, err := b.Bytes(b.GetByURL("a.txt")); err != nil || string(data) != "hello" {
			t.Errorf("a.txt = %q, %v", data, err)
		}
		b.Close()
	}

	// Same items, same id, same date: the same bytes, whenever it is written.
	if again := writeTimed(t, filepath.Join(dir, "again.blob"), given); !bytes.Equal(again, timed) {
		t.Error("writing the same blob with the same date twice gave different bytes")
	}
}

// 0 in the header means "no date", so the epoch and anything before it cannot be
// stored: Write refuses them before creating the file.
func TestWriteRejectsTimeNotAfterEpoch(t *testing.T) {
	for _, when := range []time.Time{
		time.Unix(0, 0),
		time.Unix(0, 500), // still second 0 once truncated
		time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC),
		time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		path := filepath.Join(t.TempDir(), "x.blob")
		_, err := mskblob.Write(path, timeItems(), mskblob.Options{Time: when})
		if err == nil || !strings.Contains(err.Error(), "1970") {
			t.Errorf("Write with time %v: err = %v, want a refusal naming 1970", when.UTC(), err)
		}
		if _, statErr := os.Stat(path); statErr == nil {
			t.Errorf("Write with time %v left a file behind", when.UTC())
		}
	}
	// The first storable second.
	path := filepath.Join(t.TempDir(), "one.blob")
	if _, err := mskblob.Write(path, timeItems(), mskblob.Options{Time: time.Unix(1, 0)}); err != nil {
		t.Fatalf("Write with time 1: %v", err)
	}
	if h, err := mskblob.ReadHeader(path); err != nil || h.Time.Unix() != 1 {
		t.Errorf("ReadHeader = %v, %v, want Unix second 1", h.Time, err)
	}
}

// In a manifest the date is "time": RFC 3339, in UTC and to the second when
// written, any offset accepted when read, and absent when there is none — so a
// manifest of a blob with no date is the JSON it always was.
func TestManifestTimeJSON(t *testing.T) {
	m := mskblob.NewManifest("some-id")
	m.AddItem(mskblob.Item{URL: "a.txt", Src: "a.txt", RestType: mskblob.Static})
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"time"`) {
		t.Errorf("a manifest with no date has a time field: %s", raw)
	}

	m.Time = time.Date(2026, 12, 11, 11, 30, 5, 999, time.FixedZone("x", 3600))
	if raw, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"time":"2026-12-11T10:30:05Z"`) {
		t.Errorf("manifest JSON = %s, want \"time\":\"2026-12-11T10:30:05Z\"", raw)
	}

	for in, want := range map[string]time.Time{
		`{"items": []}`:                                      {},
		`{"time": "", "items": []}`:                          {},
		`{"time": "2026-12-11T10:30:05Z", "items": []}`:      time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC),
		`{"time": "2026-12-11T11:30:05+01:00", "items": []}`: time.Date(2026, 12, 11, 10, 30, 5, 0, time.UTC),
	} {
		got := mskblob.Manifest{Time: time.Unix(99, 0)} // must be overwritten, also by "none"
		if err := json.Unmarshal([]byte(in), &got); err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if !got.Time.Equal(want) || got.Time.IsZero() != want.IsZero() {
			t.Errorf("%s: Time = %v, want %v", in, got.Time, want)
		}
	}
	for _, in := range []string{
		`{"time": "yesterday", "items": []}`,
		`{"time": "2026-12-11", "items": []}`,
		`{"time": "1765449005", "items": []}`, // bare Unix seconds are not a format here
		`{"time": "now", "items": []}`,        // "now" belongs to the command line only
	} {
		var got mskblob.Manifest
		if err := json.Unmarshal([]byte(in), &got); err == nil || !strings.Contains(err.Error(), "RFC 3339") {
			t.Errorf("%s: err = %v, want a refusal naming RFC 3339", in, err)
		}
	}
}

// Manifest.Write carries the manifest's date into the blob, and a manifest read
// back from that blob gives the same blob again.
func TestManifestWriteCarriesTime(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(src, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	m := mskblob.NewManifest("00000000-0000-4000-8000-0000000000c2")
	m.Time = when
	m.AddItem(mskblob.Item{URL: "a.txt", Filename: "a.txt", Src: src, RestType: mskblob.Static})
	first := filepath.Join(dir, "first.blob")
	if _, err := m.Write(first); err != nil {
		t.Fatal(err)
	}
	b, err := mskblob.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Header().Time; !got.Equal(when) {
		t.Errorf("Header().Time = %v, want %v", got, when)
	}
	// Through JSON and back, the way list -json → create goes.
	raw, err := json.Marshal(b.Manifest())
	b.Close()
	if err != nil {
		t.Fatal(err)
	}
	var back mskblob.Manifest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	for i := range back.Items {
		back.Items[i].Src = src
	}
	second := filepath.Join(dir, "second.blob")
	if _, err := back.Write(second); err != nil {
		t.Fatal(err)
	}
	one, _ := os.ReadFile(first)
	two, _ := os.ReadFile(second)
	if !bytes.Equal(one, two) {
		t.Error("blob → manifest JSON → blob did not give back the same bytes")
	}
}

// A nested blob has a header of its own, so a date of its own: the parent's says
// nothing about it, in either direction.
func TestNestedBlobKeepsItsOwnTime(t *testing.T) {
	dir := t.TempDir()
	childTime := time.Date(2025, 5, 5, 5, 5, 5, 0, time.UTC)
	parentTime := time.Date(2026, 6, 6, 6, 6, 6, 0, time.UTC)
	dated, bare := filepath.Join(dir, "dated.blob"), filepath.Join(dir, "bare.blob")
	if _, err := mskblob.Write(dated, timeItems(), mskblob.Options{Time: childTime}); err != nil {
		t.Fatal(err)
	}
	if _, err := mskblob.Write(bare, timeItems(), mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(dir, "parent.blob")
	if _, err := mskblob.Write(parent, []mskblob.Item{
		{Key: "/dated", Src: dated, RestType: mskblob.Mskblob | mskblob.Nomux},
		{Key: "/bare", Src: bare, RestType: mskblob.Mskblob | mskblob.Nomux},
	}, mskblob.Options{Time: parentTime}); err != nil {
		t.Fatal(err)
	}
	p, err := mskblob.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if got := p.Header().Time; !got.Equal(parentTime) {
		t.Errorf("parent time = %v, want %v", got, parentTime)
	}
	d, err := p.OpenBlob("/dated")
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Header().Time; !got.Equal(childTime) {
		t.Errorf("nested blob time = %v, want its own %v", got, childTime)
	}
	n, err := p.OpenBlob("/bare")
	if err != nil {
		t.Fatal(err)
	}
	if got := n.Header().Time; !got.IsZero() {
		t.Errorf("nested blob with no date reports %v", got)
	}
}
