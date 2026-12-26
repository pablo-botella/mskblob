---
mkskill:
  pos: 70
  in: readme
---

## Manifest format

One JSON shape is used everywhere — `create` reads it; `manifest`, `dump` and
`list` produce it:

```json
{
  "id": "947d88a9-7196-490c-87dd-9a8a1262b0ec",
  "items": [
    {
      "url": "img/logo.png",
      "key": "/img/logo.png",
      "filename": "logo.png",
      "restype": "static",
      "src": "assets/logo.png",
      "crc32": "0x15BF411A",
      "sizeLow": "0x00000003",
      "sizeHigh": "0x00000000",
      "offsetLow": "0x000000E0",
      "offsetHigh": "0x00000000"
    }
  ]
}
```

**The blob's date** — an optional top-level `"time"`, next to `"id"`:

```json
{ "id": "947d88a9-7196-490c-87dd-9a8a1262b0ec", "time": "2026-12-11T10:30:05Z", "items": [ … ] }
```

It is RFC 3339; an offset or a fraction of a second is accepted and normalised, since
the blob stores UTC to the second. Without it the blob carries **no date** — nothing
is taken from the clock or from the source files, so the same manifest keeps giving
the same bytes. `list -json` and `dump -manifest` write it only for a blob that has
one.

**Declarative fields** — what to pack (read on `create`):

| Field | Required | Meaning |
|-------|----------|---------|
| `url` | one of `url`/`key` | lookup key, relative to the mount base |
| `src` | yes (build) | file to read the bytes from |
| `key` | one of `url`/`key` | logical key — how a template or a nested blob is reached |
| `filename` | no | recorded source name (defaults to `url`) |
| `restype` | no | type-flag mask (defaults to `static`) |
| `mime` | no | the `Content-Type` to serve the entry with (defaults to none: by the url's extension) |

**`mime`** is optional per entry. Declare it where the extension would give the wrong
type, or where there is no extension at all:

```json
{ "url": "site.webmanifest", "src": "site.webmanifest", "mime": "application/manifest+json" }
{ "url": "about", "src": "about.html", "mime": "text/html; charset=utf-8" }
```

An entry without it stores nothing and is served by extension, as always. `list` and
`dump -manifest` write the field back only for the entries that declare it — a type
worked out from the extension is never written down — so a dump → create round trip
gives the same blob.

**`restype`** is a human flag mask: comma-separated names
`static,tpl,parse,rsp,nomux,mskblob,auto,mskblobpatch` (empty = none). On input a hex or decimal value
(`"0x05"`, `5`) is also accepted, but the canonical output is names.

**A nested blob** is declared like any other entry — `restype: "mskblob,nomux"`, a
`key`, no `url` (it is mounted, never served), and `src` pointing at the already-built
`.blob`:

```json
{ "key": "/img", "filename": "img.blob", "restype": "mskblob,nomux", "src": "dist/img.blob" }
```

**`mskblob`, `auto` and `mskblobpatch` are mskblob's own flags**, and whatever carries one is never
served: the entry must have a `key`, no `url`, and `nomux` as well. `create` refuses
to build the blob otherwise. The blob's **self-contained server configuration** (see
`serve -auto`) is one such entry, at a fixed key:

```json
{ "key": "/mskblob/auto/site.json", "restype": "auto,nomux", "src": "site.json" }
```

The folder `/mskblob/` is where the server reads what it needs from the blob itself:
that configuration and, for HTTPS, the certificate and its key. Each such entry must
be under `/mskblob/` **and** flagged `auto,nomux`, or the server will not use it.

Each level has its own manifest: build the inner blobs first, then reference them
from the one above.

**Computed fields** — `crc32`, `sizeLow`/`sizeHigh`, `offsetLow`/`offsetHigh`
(plus the manifest-level `version`, `count`, `dataCRC32`). They are emitted for
inspection and **ignored on `create`** (always recomputed from the actual bytes),
so you never have to keep them in sync by hand. They are fixed-width 32-bit hex
strings; the 64-bit `size`/`offset` are split into low/high halves — see
[Design notes](#design-notes) for why.

---

