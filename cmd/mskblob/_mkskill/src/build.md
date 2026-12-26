---
mkskill:
  pos: 60
---

## Build a blob

`create` reads a manifest and packs the bytes. The manifest may be a JSON object `{id?, nocase?, time?, items:[{url, src, [key], [filename], [restype], [mime]}]}`, a bare `[ … ]` items array, or a text list of `"<url>\t<src>"` lines.

An item may declare the `Content-Type` it is served with — `{"url": "about", "src": "about.html", "mime": "text/html; charset=utf-8"}`. It is optional: without it nothing is stored and the type comes from the url's extension, so declare it only where the extension is missing or gives the wrong type.

`manifest -mime <file>` fills it in while scanning, from a JSON list of rules — `[{"mask": "*.woff2", "mime": "font/woff2"}, {"mask": "LICENSE", "mime": "text/plain; charset=utf-8"}]`. Each mask is a glob on the file name; the first that matches wins, and a file none matches gets no `mime`. The rules only assign types: which files are scanned is still `-include` / `-exclude`.

```
mskblob manifest -dir ./assets -include "*.png,*.jpg" -recurse -base ./assets -o img.json
mskblob create   -manifest img.json -out img.blob -base ./assets
```

`-out` may be a file or `s3://id/key`, a blob in an S3-compatible store. To pack whole folders with no manifest, each into its own blob, give `create -jobs <file>` instead — both are in [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store).

Relative `src` resolves against `-base` (default: the manifest's own dir). The guid is taken from `-id`, else the manifest's `id`, else freshly generated. A source that is the output file itself is rejected — a blob cannot include itself.

### Dating a blob

A blob carries a date only when it is given one — `-time`, else `"time"` at the top of the manifest:

```
mskblob create -manifest img.json -out img.blob -time 2026-12-11T10:30:05Z
mskblob create -manifest img.json -out img.blob -time now
```

The value is RFC 3339; it is stored in the header in UTC, to the second. With neither, the blob has **no date**: nothing is read from the clock or from the source files, so the same manifest and id keep giving the same bytes. A date is part of those bytes — `-time now` makes every build a different file, which is yours to choose. `serve` can send it as `Last-Modified` (`last_modified`, per mount).

### A blob inside a blob

An entry can hold another blob, so a whole tree ships as one file. Build bottom up, one `create` per level, and declare the inner one with `restype` **`mskblob,nomux`**, a `key` and no `url`:

```
mskblob create -manifest docs.json -out docs.blob   # the inner blob
mskblob create -manifest site.json -out site.blob   # the container
```

```json
[
  { "url": "index.html", "src": "index.html" },
  { "key": "/docs", "restype": "mskblob,nomux", "src": "docs.blob" }
]
```

`mskblob` and `auto` are mskblob's own type flags, and whatever carries one is never served: such an entry **must** have a key, no url and `nomux` as well, or `create` refuses to build the blob. A nested blob is not reachable through its parent — `list` shows it as one more entry and `dump` extracts it as a file; to serve it, name it in the server config (see `internal_path` below).

### Skipping an unchanged rebuild

A pinned id *is* the content's identity, so if the output blob already carries that id the bytes are the same by contract. `-skip-unchanged` makes `create` a **no-op** in that case: it reads only the 128-byte header (no source file is touched) and leaves the file as is.

```
mskblob create -manifest img.json -out img.blob -id 947d88a9-… -skip-unchanged
```

It needs a pinned id; with an auto id every build mints a fresh guid, so there is nothing to compare and the build runs (with a warning). Handy in projects that rebuild many blobs repeatedly. To force a rebuild, delete the `.blob` or change the id.

