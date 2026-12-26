---
mkskill:
  pos: 75
---

## Patch a blob (diff → patch)

When a new version of a blob mostly repeats the old one, ship the difference instead of the whole file. `diff` writes the patch; `patch` rebuilds the new blob from the old one, **byte for byte**.

```
mskblob diff  -from site-v1.blob -to site-v2.blob -out v1-to-v2.blob
# …ship v1-to-v2.blob to where site-v1.blob lives…
mskblob patch -from site-v1.blob -diff v1-to-v2.blob -out site-v2.blob
```

The patch is an **ordinary blob** — `info` and `list` read it like any other. It holds the entries of the new blob whose bytes the old one lacks, plus one control entry (key `mskpatch-cacfe40a-c8f3-4b29-801a-1cad04fc43bb`, flagged `mskblobpatch,nomux`, never served) naming both blobs by guid and sha256, giving the new one's date when it has one, and describing every entry of the new one. Its own guid is `-id`, else fresh.

Entries are matched **by content** (crc32 + size): one that only changed its url, key, flags or mime is not carried, one that changed a single byte is carried whole — nested blobs included, since they are entries like any other. What the old blob has and the new one does not is simply left out. There is no binary delta inside an entry; a blob is a file, so any binary-delta tool works on it as is.

`patch` refuses an old blob that is not the one the patch was made from — a different guid, or the right guid over different bytes — and checks the sha256 of what it rebuilt before moving it into place: on any failure `-out` is left as it was. Neither command accepts an output that is also one of its inputs.
