---
mkskill:
  pos: 70
---

## report

Writes what the cluster holds, file by file, as CSV files with `;` between fields.

```
mskblob-cluster report cluster.json -out check                     the indexes; reads no data
mskblob-cluster report cluster.json -out check -sha256             every blob read whole
mskblob-cluster report cluster.json -out check -sha256 -source     and compared with the folders
```

| File | Rows |
|---|---|
| `<name>_summary.csv` | One per blob and, with `-source`, one per folder: `route;kind;origin;id;files;bytes;sha256;wrong`. `kind` is `blob` or `folder`, `origin` where it was read from, `sha256` how many files have one, `wrong` how many are wrong on their own. |
| `<name>_blobs.csv` | One per file of a blob: `route;name;size;crc32;sha256;checked`. |
| `<name>_sources.csv` | With `-source`, one per file of a folder: `route;name;size;crc32;sha256;error`. |
| `<name>_diff.csv` | With `-source`, one per file that is not the same on both sides: `route;name;status;` and then size, CRC-32 and SHA-256 of the blob's and of the folder's. |

On its own, `report` lists what the indexes of the blobs say. That reads no data: the
size and CRC-32 are the ones written when the blob was made.

`-sha256` reads every blob whole, from wherever it is, several pieces at a time
(`-parallel`, 16 by default). Each file gets its SHA-256, and its CRC-32 is worked
out again and compared with the one the blob carries: `checked` is `ok`, `crc32
differs` or `not read`. This is what shows that the bytes kept are the ones that were
packed, and it reads them all every time it is asked.

`-source` reads the folders of `source_original` too and compares them with the
blobs by name, size and CRC-32, and by SHA-256 when both sides have one. `status` is
`missing in blob`, `missing in source`, `size differs`, `crc32 differs`, `sha256
differs` or `source not read`. Only the routes that have a folder are compared.

The command ends in error, saying how many things are wrong, when a blob or a folder
could not be read, a file does not match its CRC-32, or the two sides differ. When
nothing is wrong it says what was looked at, which is not the same in each of the
three forms above.
