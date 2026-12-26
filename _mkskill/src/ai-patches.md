---
mkskill:
  pos: 215
  in: ai*
---

## Patches (mskpatch)

```go
import "github.com/pablo-botella/mskblob/mskpatch"

id, err := mskpatch.Diff(oldA, newB, outC, mskpatch.Options{}) // Options.ID pins C's guid
err = mskpatch.Apply(oldA, patchC, outB)                       // rebuilds B byte for byte
```

- A patch is an **ordinary blob**: data entries (`mskpatch-data-N`, key-only) plus one
  control entry at `mskpatch.ControlKey` (`mskpatch-cacfe40a-c8f3-4b29-801a-1cad04fc43bb`),
  flagged `mskblobpatch,nomux`, holding JSON: guid + sha256 of A and of B, B's
  `nocase`, B's date (`time`, Unix seconds, absent when B has none) and every entry
  of B with its exact restype. Two blobs that differ only in their date give a patch
  with the control alone.
- **Matching is by content** (crc32 + size): an entry A already has travels as a
  reference even if its url/key/flags/mime changed; names, flags and mime always come from B.
  Anything else travels **whole** — one byte changed means the whole entry, nested
  blobs included. Entries only in A are dropped. No binary delta inside entries.
- `Apply` checks A's guid **and** sha256, builds into a temp file next to the output,
  checks the result's sha256 against B's and only then renames it into place: on any
  failure the output is untouched. An output that is also an input is refused.
- The subpackage is compiled only by programs that import it.
