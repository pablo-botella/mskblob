package mskblob_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
)

// The header holds the offset of the data in 32 bits: an index that does not fit
// below 4 GiB is refused, and nothing is created. The entries share one long
// filename, so the test needs the memory of a single one.
func TestWriteRefusesAnIndexPast4GiB(t *testing.T) {
	const entries = 256
	long := strings.Repeat("n", 16<<20) // 256 entries of 16 MiB: just past 4 GiB
	items := make([]mskblob.Item, entries)
	for i := range items {
		items[i] = mskblob.Item{URL: fmt.Sprintf("f%d", i), Filename: long, Content: strings.NewReader("x")}
	}
	path := filepath.Join(t.TempDir(), "big.blob")
	_, err := mskblob.Write(path, items, mskblob.Options{})
	if err == nil || !strings.Contains(err.Error(), "4 GiB") {
		t.Fatalf("Write = %v, want it to refuse an index past 4 GiB", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the blob was created anyway (stat: %v)", err)
	}

}
