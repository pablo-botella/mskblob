// Package mskpatch builds and applies patches between two mskblob blobs. Given an
// old blob A and a new one B, [Diff] writes a patch blob C holding only the bytes
// of B that A lacks; [Apply] rebuilds B from A and C, byte for byte.
//
// A patch is an ordinary blob. Besides those bytes it carries one control entry,
// at the fixed key [ControlKey] and flagged mskblobpatch,nomux: a JSON document
// naming A and B (the guid and the sha256 of each file), giving B's date when it
// has one, and describing every entry of B — its names, flags and mime, and where
// its bytes come from: from A, found by crc32 + size, or from the patch itself.
// Names, flags and mime always come from B, so an entry that only changed those
// travels as a reference.
//
// Entries are compared whole: change one byte and the entry travels entire,
// nested blobs included — they are entries like any other. What A has and B does
// not is simply left out.
//
// Apply refuses an old blob that is not the A the patch was made from, and checks
// the sha256 of what it rebuilt: a file that is not B, byte for byte, never
// replaces the output.
package mskpatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/pablo-botella/mskblob"
)

// ControlKey is the key of a patch's control entry.
const ControlKey = "mskpatch-cacfe40a-c8f3-4b29-801a-1cad04fc43bb"

// dataPrefix names the patch's data entries: the bytes B has and A lacks, one
// entry per distinct content.
const dataPrefix = "mskpatch-data-"

// Options tunes how a patch is written.
type Options struct {
	ID string // the patch blob's own guid; a fresh one is generated when empty
}

// control is the document stored under ControlKey.
type control struct {
	From   blobRef `json:"from"`   // the old blob the patch applies to
	To     blobRef `json:"to"`     // the blob it rebuilds
	NoCase bool    `json:"nocase"` // the rebuilt blob's case rule
	// Time is the rebuilt blob's date as its header stores it — Unix seconds —
	// and absent when it has none. Without it Apply would rebuild another file.
	Time  int64   `json:"time,omitempty"`
	Items []entry `json:"items"` // every entry of the rebuilt blob
}

type blobRef struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"` // of the whole file
}

// entry is one entry of the rebuilt blob. Its bytes are the data entry named by
// Data or, when Data is empty, the old blob's entry with the same CRC32 and Size.
type entry struct {
	URL      string `json:"url,omitempty"`
	Key      string `json:"key,omitempty"`
	Filename string `json:"filename,omitempty"`
	Mime     string `json:"mime,omitempty"`
	RestType int32  `json:"restype"` // the exact value, unnamed bits included
	Size     uint64 `json:"size"`
	CRC32    uint32 `json:"crc32"`
	Data     string `json:"data,omitempty"`
}

// content identifies an entry's bytes for matching.
type content struct {
	crc  uint32
	size uint64
}

// Diff writes to outPath a patch that turns the blob at oldPath into the one at
// newPath, and returns the patch's id.
func Diff(oldPath, newPath, outPath string, opts Options) (string, error) {
	if err := distinct(outPath, oldPath, newPath); err != nil {
		return "", err
	}
	a, err := mskblob.Open(oldPath)
	if err != nil {
		return "", fmt.Errorf("mskpatch: opening old blob: %w", err)
	}
	defer a.Close()
	b, err := mskblob.Open(newPath)
	if err != nil {
		return "", fmt.Errorf("mskpatch: opening new blob: %w", err)
	}
	defer b.Close()
	aSum, err := fileSHA256(oldPath)
	if err != nil {
		return "", err
	}
	bSum, err := fileSHA256(newPath)
	if err != nil {
		return "", err
	}

	inOld := make(map[content]bool, len(a.Items()))
	for _, it := range a.Items() {
		inOld[content{it.CRC32, it.Size}] = true
	}
	ctl := control{
		From:   blobRef{ID: a.Header().ID, SHA256: aSum},
		To:     blobRef{ID: b.Header().ID, SHA256: bSum},
		NoCase: b.Header().NoCase,
	}
	if t := b.Header().Time; !t.IsZero() {
		ctl.Time = t.Unix()
	}
	var items []mskblob.Item
	data := map[content]string{} // content already carried → its data key
	for _, it := range b.Items() {
		e := entry{URL: it.URL, Key: it.Key, Filename: it.Filename, Mime: it.Mime, RestType: int32(it.RestType), Size: it.Size, CRC32: it.CRC32}
		if c := (content{it.CRC32, it.Size}); !inOld[c] {
			key, ok := data[c]
			if !ok {
				key = dataPrefix + strconv.Itoa(len(data))
				data[c] = key
				items = append(items, mskblob.Item{Key: key, Content: b.Reader(&it)})
			}
			e.Data = key
		}
		ctl.Items = append(ctl.Items, e)
	}
	doc, err := json.Marshal(ctl)
	if err != nil {
		return "", fmt.Errorf("mskpatch: encoding control: %w", err)
	}
	items = append(items, mskblob.Item{Key: ControlKey, RestType: mskblob.MskBlobPatch | mskblob.Nomux, Content: bytes.NewReader(doc)})
	return mskblob.Write(outPath, items, mskblob.Options{ID: opts.ID})
}

// Apply rebuilds at outPath the blob the patch at patchPath was made to, from the
// old blob at oldPath. It fails when oldPath is not the blob the patch was made
// from (guid or sha256), and when the result is not the target byte for byte; in
// both cases outPath is left as it was.
func Apply(oldPath, patchPath, outPath string) error {
	if err := distinct(outPath, oldPath, patchPath); err != nil {
		return err
	}
	p, err := mskblob.Open(patchPath)
	if err != nil {
		return fmt.Errorf("mskpatch: opening patch: %w", err)
	}
	defer p.Close()
	ci := p.GetByKey(ControlKey)
	if ci == nil || ci.RestType&mskblob.MskBlobPatch == 0 {
		return fmt.Errorf("mskpatch: %s is not a patch (no control entry)", patchPath)
	}
	doc, err := p.Bytes(ci)
	if err != nil {
		return fmt.Errorf("mskpatch: reading control: %w", err)
	}
	var ctl control
	if err := json.Unmarshal(doc, &ctl); err != nil {
		return fmt.Errorf("mskpatch: decoding control: %w", err)
	}

	a, err := mskblob.Open(oldPath)
	if err != nil {
		return fmt.Errorf("mskpatch: opening old blob: %w", err)
	}
	defer a.Close()
	if id := a.Header().ID; id != ctl.From.ID {
		return fmt.Errorf("mskpatch: the patch is for blob %s, not %s", ctl.From.ID, id)
	}
	if sum, err := fileSHA256(oldPath); err != nil {
		return err
	} else if sum != ctl.From.SHA256 {
		return fmt.Errorf("mskpatch: old blob %s has the expected id but not the expected contents (sha256 %s, expected %s)", oldPath, sum, ctl.From.SHA256)
	}

	inOld := make(map[content]*mskblob.Item, len(a.Items()))
	for _, it := range a.Items() {
		inOld[content{it.CRC32, it.Size}] = &it
	}
	items := make([]mskblob.Item, 0, len(ctl.Items))
	for _, e := range ctl.Items {
		var r io.Reader
		if e.Data != "" {
			it := p.GetByKey(e.Data)
			if it == nil {
				return fmt.Errorf("mskpatch: the patch lacks its data entry %q", e.Data)
			}
			r = p.Reader(it)
		} else {
			it := inOld[content{e.CRC32, e.Size}]
			if it == nil {
				return fmt.Errorf("mskpatch: old blob has no entry with crc32 %08x and size %d", e.CRC32, e.Size)
			}
			r = a.Reader(it)
		}
		items = append(items, mskblob.Item{URL: e.URL, Key: e.Key, Filename: e.Filename, Mime: e.Mime, RestType: mskblob.RestType(e.RestType), Content: r})
	}

	// Built aside and moved into place only once verified, so a failure never
	// leaves a wrong or half-written blob at outPath.
	tmp, err := os.CreateTemp(filepath.Dir(outPath), filepath.Base(outPath)+".*.tmp")
	if err != nil {
		return fmt.Errorf("mskpatch: %w", err)
	}
	name := tmp.Name()
	tmp.Close()
	defer os.Remove(name) // a no-op once renamed
	var when time.Time    // zero: the target carries no date
	if ctl.Time != 0 {
		when = time.Unix(ctl.Time, 0).UTC()
	}
	if _, err := mskblob.Write(name, items, mskblob.Options{ID: ctl.To.ID, NoCase: ctl.NoCase, Time: when}); err != nil {
		return err
	}
	if sum, err := fileSHA256(name); err != nil {
		return err
	} else if sum != ctl.To.SHA256 {
		return fmt.Errorf("mskpatch: the rebuilt blob is not the target (sha256 %s, expected %s)", sum, ctl.To.SHA256)
	}
	if err := os.Rename(name, outPath); err != nil {
		return fmt.Errorf("mskpatch: %w", err)
	}
	return nil
}

// distinct refuses an output that is one of the inputs: writing it would destroy
// what is being read. Compared as files, not as path strings.
func distinct(out string, ins ...string) error {
	oi, err := os.Stat(out)
	if err != nil {
		return nil // absent: it cannot be an input
	}
	for _, in := range ins {
		if ii, err := os.Stat(in); err == nil && os.SameFile(oi, ii) {
			return fmt.Errorf("mskpatch: output %s is also an input", out)
		}
	}
	return nil
}

// fileSHA256 returns the hex sha256 of a whole file.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("mskpatch: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("mskpatch: hashing %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
