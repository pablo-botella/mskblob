---
mkskill:
  pos: 55
  in: readme
---

## Patches

The `mskpatch` subpackage builds and applies patches between two blobs. Given an
old blob A and a new one B, `Diff` writes a patch blob C holding only the bytes of
B that A lacks; `Apply` rebuilds B from A and C, **byte for byte**. A program that
imports only `mskblob` compiles none of it.

```go
import "github.com/pablo-botella/mskblob/mskpatch"

func Diff(oldPath, newPath, outPath string, opts Options) (id string, err error)
func Apply(oldPath, patchPath, outPath string) error

type Options struct {
    ID string // the patch blob's own guid; a fresh one is generated when empty
}

const ControlKey = "mskpatch-cacfe40a-c8f3-4b29-801a-1cad04fc43bb"
```

```go
id, err := mskpatch.Diff("site-v1.blob", "site-v2.blob", "v1-to-v2.blob", mskpatch.Options{})
// … ship v1-to-v2.blob to where site-v1.blob lives …
err = mskpatch.Apply("site-v1.blob", "v1-to-v2.blob", "site-v2.blob")
```

**A patch is an ordinary blob.** Besides the new bytes it carries one control entry,
at the fixed key `ControlKey` and flagged `mskblobpatch,nomux` — key-only, never
served. It names A and B (the guid and the sha256 of each file), gives B's date when
it has one, and describes every entry of B: its names, flags and mime, and where its
bytes come from. The patch blob itself carries no date.

**Entries are compared by content.** An entry of B whose bytes A already has (same
crc32 and size) travels as a reference, whatever its url, key, flags or mime were in A —
names, flags and mime always come from B. Any other entry travels whole: change one byte
and the entire entry goes into the patch, nested blobs included, since they are
entries like any other. Identical new contents travel once. What A has and B does
not is simply left out. There is no binary delta inside an entry — a blob is a file,
so any binary-delta tool works on it as is.

**Apply verifies both ends.** It refuses an old blob that is not the A the patch
was made from — a different guid, or the right guid over different bytes. It builds
the result aside and checks its sha256 against B's before moving it into place, so
a failure leaves the output as it was. Neither `Diff` nor `Apply` accepts an output
that is also one of its inputs.

---
