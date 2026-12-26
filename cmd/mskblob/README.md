# mskblob (CLI)

[![Go Reference](https://pkg.go.dev/badge/github.com/pablo-botella/mskblob/cmd/mskblob.svg)](https://pkg.go.dev/github.com/pablo-botella/mskblob/cmd/mskblob)

Command-line interface for [mskblob](https://pkg.go.dev/github.com/pablo-botella/mskblob) — read, create, inspect, dump and serve `.blob` pack files.

A `.blob` bundles many assets (their bytes plus a self-describing index) into one sidecar kept **outside** the Go binary, so the binary stays small and the assets are redeployed without recompiling. This CLI is the build-time and inspection side of the format; the [`mskblob`](https://pkg.go.dev/github.com/pablo-botella/mskblob) Go package is the runtime side.

## Install

```
go install github.com/pablo-botella/mskblob/cmd/mskblob@latest
```

## Commands

| Command | Description |
|---|---|
| `info` | Print the header (id, entries, dataCRC, size, nocase) |
| `list` | List the header + entries as a markdown table or JSON |
| `manifest` | Scan a directory into a reviewable JSON manifest |
| `create` | Build a blob from a manifest, or one blob per folder from a jobs file (`-jobs`) |
| `dump` | Extract a blob's asset files (all, or one by key with `-file`) |
| `serve` | Serve one or more blobs over HTTP from a JSON config — a file, or the one a blob carries inside |
| `diff` | Write the patch that turns one blob into another |
| `patch` | Rebuild a blob from an older one plus a patch |
| `upload` | Store a blob file in an S3-compatible store |
| `generate-claude-skill` | Generate the Claude Code `SKILL.md` |
| `generate-agent-docs` | Generate the agent-agnostic `AGENTS.md` (Cursor, Aider, …) |

**Every option is a named flag**, so argument order never matters — a forgotten flag can just be added at the end. There are no positional arguments; an unknown flag or stray argument is reported with a clear error, and a command run with no flags prints its own help.

> On Windows, a trailing backslash inside quotes (`-dir "C:\path\"`) escapes the closing quote and merges it with the next argument — drop the trailing backslash.

## Flags

`info`:

| Flag | Default | Description |
|---|---|---|
| `-blob` | | Blob file to read (required) |
| `-short` | | One-line summary instead of the full header |
| `-credentials` | | For an `s3://id/key` blob, the file with the profile `id`: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |

`list`:

| Flag | Default | Description |
|---|---|---|
| `-blob` | | Blob file to read (required) |
| `-md` | (default) | Emit the markdown table |
| `-json` | | Emit JSON `{id,…,items:[…]}` instead (mutually exclusive with `-md`) |
| `-o` | stdout | Write to this file instead of stdout |
| `-credentials` | | For an `s3://id/key` blob, the file with the profile `id`: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |

`manifest`:

| Flag | Default | Description |
|---|---|---|
| `-dir` | | Directory to scan (required) |
| `-o` | | Write the JSON manifest to a file (else stdout) |
| `-base` | scanned dir | Write `src` relative to this root (portable) |
| `-include` | | Comma-separated name globs to include |
| `-exclude` | | Comma-separated name globs to exclude |
| `-recurse` | | Recurse into subdirectories |
| `-nocase` | | Case-insensitive globbing; marks the blob case-insensitive |
| `-mime` | | JSON file of `[{"mask": glob, "mime": type}]` rules: the first mask matching a file name sets that entry's `mime` |

`create`:

| Flag | Default | Description |
|---|---|---|
| `-manifest` | | Manifest to build from (required, unless `-jobs`) |
| `-force` | | With `-jobs` and a `resume` file: make again the blobs a run before this one already made |
| `-jobs` | | JSON file of folders to pack, each into its own blob, instead of `-manifest` and `-out`: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |
| `-out` | | Output `.blob` file, or `s3://id/key` (required) |
| `-dir` | | Fill each item's `src` as `<dir>/<url>` when the manifest has none |
| `-id` | manifest's id, else fresh | Guid to stamp |
| `-time` | manifest's time, else none | The blob's date: RFC 3339 (`2026-12-11T10:30:05Z`), or `now` |
| `-base` | manifest's dir | Resolve relative `src` paths against this dir |
| `-nocase` | | Force the blob case-insensitive |
| `-strict` | | Fail (not warn) if the rebuilt data CRC differs from the manifest's `dataCRC32` |
| `-skip-unchanged` | | No-op when the output already exists with the pinned id (no source file is read) |
| `-parallel` | `16` | For an `s3://id/key` output, how many parts go at once, 1 to 32 |
| `-credentials` | | For an `s3://id/key` output, the file with the profile `id`: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |

`dump`:

| Flag | Default | Description |
|---|---|---|
| `-blob` | | Blob file to read (required) |
| `-baseout <dir>` | | Base directory the asset files are extracted into |
| `-manifest <file>` | | Full mode: also write the manifest to this file (`src` points at the extracted files) |
| `-file <key>` | | Single-entry mode: extract only the entry with this key |
| `-out <file>` | | Single-entry destination: an explicit path (a dir if it ends in a separator) |
| `-stdout` | | Single-entry destination: write the entry's bytes to stdout |
| `-credentials` | | For an `s3://id/key` blob, the file with the profile `id`: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |

> **Full mode** (`-baseout` only) extracts every entry; `-manifest <file>` additionally
> emits the round-trippable manifest. **Single-entry mode** (`-file <key>`) extracts just
> that one entry — by key — to exactly one of `-baseout <dir>` (kept at its subpath),
> `-out <file>`, or `-stdout`. `-out`/`-stdout` apply only with `-file`.

`serve`:

| Flag | Default | Description |
|---|---|---|
| `-config` | | JSON server config: the config names the blobs to open |
| `-auto` | | Blob to serve from the config **it carries inside** |
| `-credentials` | | For `s3://id/key` blobs, the file with their profiles: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |

> Exactly one of the two: `-config` and `-auto` cannot be combined, and nothing is merged.

`diff`:

| Flag | Default | Description |
|---|---|---|
| `-from` | | The old blob (required) |
| `-to` | | The new blob (required) |
| `-out` | | Output patch `.blob` (required) |
| `-id` | fresh | Guid to stamp on the patch |

`patch`:

| Flag | Default | Description |
|---|---|---|
| `-from` | | The old blob (required) — must be the one the patch was made from |
| `-diff` | | The patch `.blob` written by `diff` (required) |
| `-out` | | Output `.blob`: the new blob, rebuilt byte for byte (required) |

`upload`:

| Flag | Default | Description |
|---|---|---|
| `-blob` | | The blob file to upload (required) |
| `-out` | | Where to store it: `s3://id/key` (required) |
| `-parallel` | `16` | How many parts go at once, 1 to 32 |
| `-credentials` | | The file with the profile `id`: see [Blobs in an S3-compatible store](#blobs-in-an-s3-compatible-store) |

`generate-claude-skill`:

| Flag | Default | Description |
|---|---|---|
| `-dst` | `.claude/skills/mskblob/SKILL.md` | Destination path (mutually exclusive with `-global`) |
| `-global` | | Install into `~/.claude/skills/mskblob/SKILL.md` (available from every project) |
| `-force` | | Overwrite an existing destination file |

`generate-agent-docs`:

| Flag | Default | Description |
|---|---|---|
| `-dst` | `AGENTS.md` | Destination path |
| `-force` | | Overwrite an existing destination file |

## Inspect a blob

A blob is fully self-describing, so these read only the file you point at — no source tree needed.

```
mskblob info -blob img.blob            # header: id, entries, dataCRC, size, nocase, time if any
mskblob info -blob img.blob -short     # one line
mskblob list -blob img.blob            # header + items table (markdown) to stdout
mskblob list -blob img.blob -json      # JSON to stdout (redirect with > if you want)
mskblob list -blob img.blob -json -o out.json   # JSON written to a file
```

A blob that carries a date shows it — a `time:` line in `info` and in the header of `list`, `"time"` in the JSON; one that carries none shows nothing.

When some entry declares its own `Content-Type`, the table gains a `MIME` column and the JSON a `"mime"` field on those entries; a blob that declares none lists as it always did. Likewise the table gains a `KEY` column, right after `URL`, when some entry has a key, so entries reached only by key are not listed nameless.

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

## Edit a blob (dump → edit → create)

A blob is **not updatable in place** — rewriting one entry would shift every following offset and the data CRC. The edit loop is explicit:

```
mskblob dump   -blob img.blob -baseout ./out -manifest ./out/manifest.json
# …edit files and/or ./out/manifest.json…
mskblob create -manifest ./out/manifest.json -out img2.blob
```

`dump` extracts the asset files into `-baseout`; pass `-manifest <file>` to also get the manifest, whose `src` points at the just-written files, so `create -manifest <file>` re-creates the blob (no `-dir` needed). Entry paths are validated — an entry that would escape the base dir (`..`, absolute) is rejected.

### Extract a single entry

`dump -file <key>` pulls just the entry with that **key** to one destination:

```
mskblob dump -blob img.blob -file /patata/frita.png -baseout ./out  # ./out/patata/frita.png
mskblob dump -blob img.blob -file /patata/frita.png -out frita.png  # ./frita.png (cwd-relative)
mskblob dump -blob img.blob -file /patata/frita.png -out ./imgs/    # ./imgs/frita.png (dir → basename)
mskblob dump -blob img.blob -file /patata/frita.png -stdout         # raw bytes to stdout
```

`-baseout` keeps the entry at its subpath; `-out` is an explicit path (a directory if it ends in a separator, then the basename is appended); `-stdout` writes the raw bytes. `-out`/`-stdout` apply only with `-file`, and a missing or duplicate destination is an error.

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

## Serve blobs over HTTP

```
mskblob serve -config server.json   # the config names the blobs
mskblob serve -auto site.blob       # the blob carries its config
```

```json
{
  "addr": "0.0.0.0:8080",
  "tls": { "cert": "cert.pem", "key": "key.pem" },
  "vars": { "title": "My site" },
  "headers": [ { "name": "Cache-Control", "value": "public, max-age=3600" } ],
  "blobs": [
    { "file": "img.blob",  "base": "/img/", "id": "947d…" },
    { "file": "site.blob", "base": "/", "vars": { "section": "home" } }
  ]
}
```

Each blob mounts as a sub-mux under its `base`; static entries stream lazily and **template** entries are rendered (`html/template`) with the merged variables. Each goes out with the `Content-Type` it declares (`mime` in the manifest); one that declares none gets it from its url's extension when static, and `text/html` when it is a template; a `Content-Type` in `headers` overrides both for every entry of the mount. `vars` and `headers` exist at two levels — global and per-blob — and merge, the blob's winning. Serves HTTPS when `tls.cert`/`tls.key` are set, else plain HTTP. Only `blobs[].file` is required (`addr` defaults to `:8080`, `base` to `/`). An entry flagged `nomux` is never routed, whatever its url.

### Ranges and `Last-Modified`

Static entries go out with `Content-Length` and answer **byte ranges** (`Range` → `206`), so audio and video can seek and a broken download can resume. `ETag` is the entry's crc32 and answers `If-None-Match` with `304`.

`Last-Modified` is **off unless a mount asks for it**: `"last_modified": true` sends the date of the blob mounted there — for a nested blob, its own — with its static entries, and answers `If-Modified-Since`.

```json
{ "file": "site.blob", "base": "/", "last_modified": true,
  "headers": [ { "name": "Cache-Control", "value": "no-cache" } ] }
```

Nothing is sent for a blob without a date (see `create -time`), nor for templates; a `Last-Modified` among the mount's `headers` wins. It is opt-in because a response with `Last-Modified` and no `Cache-Control` may be reused by a browser for a while without asking: set a `Cache-Control` next to it to decide that yourself.

### Serving a blob nested in another

A nested blob is served only when the config names it — nothing is mounted by itself. `internal_path` lists the **keys to descend through**, outermost first, one nested blob per element; it is an array because a key may contain slashes of its own:

```json
{
  "blobs": [
    { "file": "site.blob", "base": "/" },
    { "file": "site.blob", "base": "/docs/",    "internal_path": ["/docs"] },
    { "file": "site.blob", "base": "/docs/es/", "internal_path": ["/docs", "/es"], "id": "947d…" }
  ]
}
```

The nested blob is read in place, straight from its section of the file, and a file listed by several entries is opened once. `id` checks the blob **finally mounted**. A key that does not exist, or is not a nested blob, stops the server from starting.

### Default document and extension-less URLs

A mount serves exact matches only: `/` and `/docs/` are a 404, because no entry has that url. Two options, **per mount** and off unless declared, say what else to try when the URL is not an entry — each a list tried in order, the first hit winning:

```json
{ "file": "site.blob", "base": "/",
  "remove_extensions": [".html"],
  "default_document": ["index.html"] }
```

| Option | Applies when the URL… | Tries | Example |
|---|---|---|---|
| `remove_extensions` | has no extension, or ends in `/` | the URL (minus its slash) + each extension | `/about` → `about.html` |
| `default_document` | is the root, or ends in `/` | the URL + each name | `/docs/` → `docs/index.html` |

An entry by the exact URL always wins and is served as it is — there are **no redirects**, so `/about.html` keeps working next to `/about`. When both apply the extensions go first. Nothing else is guessed: `/docs` without its slash is not the folder and stays a 404. A `nomux` entry is never found this way; a template found this way is rendered like any other.

### HTTPS with an encrypted key

`tls.cert` and `tls.key` are PEM files. The key may be **encrypted** — PKCS#8 with PBKDF2 and AES or triple-DES, what `openssl` writes (`BEGIN ENCRYPTED PRIVATE KEY`). Its password is never in the config, only where to find it:

```json
"tls": { "cert": "cert.pem", "key": "key.pem",
         "password_file": "/run/secrets/tls_password",
         "password_env": "MSKBLOB_TLS_PASSWORD" }
```

`password_file` is a file holding the password (a trailing newline is dropped) — a mounted Docker/Kubernetes secret fits; `password_env` names an environment variable. With both, the file wins, and the variable is used when the file is not there. An unencrypted key needs neither. A key derived with scrypt, a legacy `DEK-Info` PEM or a PFX is refused with a message saying so.

### Self-contained: the blob carries its own config

With `-config` the config is the entry point and names the blobs to open. `-auto` turns it round: the blob is the entry point and brings the config that serves it — one file to deploy.

```
mskblob serve -auto site.blob
```

The config is an entry of the blob at the fixed key **`/mskblob/auto/site.json`**, flagged `auto,nomux` and with no url, so it is never served itself:

```json
{ "key": "/mskblob/auto/site.json", "restype": "auto,nomux", "src": "site.json" }
```

Its content is the same JSON as above, except that `file` may be left out, meaning **this same blob** — the config cannot know what the file will be called once deployed. `internal_path` then descends from it, and a `file` with a value is still an external file:

```json
{
  "blobs": [
    { "base": "/", "default_document": ["index.html"] },
    { "base": "/docs/", "internal_path": ["/docs"] }
  ]
}
```

If the entry is missing, lacks `auto` or `nomux`, has a url, or is not valid JSON, the server does not start. The config of a nested blob is ignored when its parent is served. `-auto` and `-config` cannot be combined: to serve the blob another way, pass a config file and the one inside is not looked at.

The certificate can travel in the blob too. With `-auto`, `tls.cert` and `tls.key` are not paths but **keys of entries of the blob itself**, which must live under `/mskblob/` and be flagged `auto,nomux` — without those attributes they cannot be used:

```json
{ "key": "/mskblob/auto/cert.pem", "restype": "auto,nomux", "src": "cert.pem" },
{ "key": "/mskblob/auto/key.pem",  "restype": "auto,nomux", "src": "key.pem" }
```

```json
"tls": { "cert": "/mskblob/auto/cert.pem", "key": "/mskblob/auto/key.pem",
         "password_env": "MSKBLOB_TLS_PASSWORD" }
```

They are never served, but the blob now **contains the private key**, and `dump` extracts it like any entry: encrypt the key, so the file alone is not enough, and keep its password outside. To use a certificate on disk instead (say, one renewed without rebuilding the blob), serve with `-config`.

## Blobs in an S3-compatible store

`info`, `list`, `dump` and `serve` read a blob straight from any store that speaks the S3 protocol, without downloading it: write `s3://id/key` where a blob file goes. `create` writes one there with `-out s3://id/key`, and `upload` stores a blob file that already exists. `diff` and `patch` work on local files.

```
mskblob info   -blob s3://web/site.blob
mskblob serve  -auto s3://web/site.blob
mskblob create -manifest site.json -out s3://deploy/site-2.blob
mskblob upload -blob site.blob     -out s3://deploy/site-2.blob
```

### The id and its profile

The `id` is **not the bucket**: it is the name of a profile, and the profile says which store and which bucket it stands for today. Move the blobs to another bucket or another provider and only the profile changes — commands and server configs keep saying `s3://web/…`.

Profiles live in a JSON credentials file, named by `-credentials` or by the `MSKBLOB_CREDENTIALS` variable:

```json
{
  "web":    { "endpoint": "https://s3.example.com", "region": "auto", "bucket": "site-assets",
              "path_style": true, "access_key": "…", "secret_key": "…" },
  "public": { "endpoint": "https://s3.example.com", "path_style": true }
}
```

| Field | Meaning |
|---|---|
| `endpoint` | Scheme and host of the store (required: no provider is assumed) |
| `region` | The region name the provider gives; required with keys |
| `bucket` | The bucket the id stands for; left out, the bucket is called like the id |
| `path_style` | `true` = `endpoint/bucket/key`, `false` = `bucket.endpoint/key`; which one works depends on the store |
| `access_key`, `secret_key` | The key pair. Without them requests go unsigned, for a public object |
| `access_key_b64`, `secret_key_b64` | The same, in base64 |
| `access_key_env`, `secret_key_env` | The name of an environment variable holding the key |
| `access_key_env_b64`, `secret_key_env_b64` | The name of an environment variable holding the key in base64 |

Each key is given in one way only. With `_env` the file holds no secret, and the variables are whichever the profile names; one that is not set is an error. Base64 only spares trouble with odd characters: it protects nothing.

```json
{ "web": { "endpoint": "https://s3.example.com", "region": "auto", "bucket": "site-assets",
           "access_key_env": "WEB_S3_ACCESS", "secret_key_env_b64": "WEB_S3_SECRET" } }
```

Everything about a store is in its profile: there is no flag for a key, a bucket or an endpoint — a command line is seen by others and remembered by the shell. Serve with a key that can only read, leave the one that can write where blobs are built, and keep the credentials file out of the repository.

A `serve -config` file names its blobs the same way:

```json
{ "blobs": [ { "file": "s3://web/site.blob", "base": "/" } ] }
```

### Uploading

`upload` sends the file as it is, and refuses one that is not a blob. `create` sends the blob as it makes it: no file in between, each source read once, and the same memory whatever its size. Either way it goes in parts, up to 5 TiB, replacing the object of that name.

The parts go 16 at once, each on its own connection, which is what makes a large blob quick over a line that gives little to a single one. `-parallel n` says another number, from 1 to 32; try a few and keep the one after which the pace shown stops growing. In `create` each part on its way is 16 MiB of memory: some 290 MiB with 16, some 100 with 4.

While it goes, a line says how much is stored, at what pace and how long is left at it:

```
uploaded 1232 of 4309 MiB (28%), 6.41 MiB/s, 8m0s left
``` The store shows it whole or not at all. Ctrl+C cancels the upload and discards what was sent; a process that is killed leaves its parts in the store, unseen but taking up space, so give the bucket a lifecycle rule that removes incomplete multipart uploads. If `-strict` objects, what was sent is discarded and the store keeps what it had; `-skip-unchanged` looks at the id of the blob already in the store, so it needs permission to read it.

### Packing folders

`create -jobs <file>` packs whole folders, each into its own blob, one after another:

```json
{
  "credentials": "credentials.json",
  "nocase": true,
  "recurse": true,
  "log": "months.csv",
  "jobs": [
    { "folder": "data/2401", "out": "s3://web/2401.blob" },
    { "folder": "data/2402", "out": "s3://web/2402.blob" }
  ]
}
```

```
mskblob create -jobs months.json
```

| Field | Meaning |
|---|---|
| `credentials` | The credentials file for the `s3://` outputs; a relative path starts at the jobs file. `-credentials` overrides it |
| `nocase` | `true` makes every blob case-insensitive: a file is found whatever the case it is asked in. A folder with two names that differ only in case then fails its job. Left out, the blobs tell case apart |
| `recurse` | `true` packs the folders inside each folder too; a file is then named by its path from the job's folder (`sub/name.pdf`). Left out, only the folder's own files go in, and a warning tells of the folders that did not |
| `log` | A file that gets one line per job as it ends, to count with afterwards. A relative path starts at the jobs file |
| `parallel` | How many parts of a blob go to the store at once, 1 to 32; left out, 16. `-parallel` overrides it |
| `resume` | A file that remembers the uploads that were cut and the blobs that were made, so that the next run goes on with the first and leaves the second alone: see below. A relative path starts at the jobs file |
| `jobs[].folder` | The folder to pack: every file in it, under its own name |
| `jobs[].out` | The blob to make: `s3://id/key`, or a file |

The file is checked whole before anything is read — folders that exist, a profile for every id, no blob named twice — so a slip in the last job does not wait for the others. A job that fails, an empty folder among them, does not stop the rest: the command goes on, lists the ones that made no blob and ends in error. Ctrl+C gives up the job under way and starts no other. Each blob gets a fresh id. **The folders are only read:** nothing in them is changed, moved or removed.

Every job that makes its blob says how it went, and a last line adds them up:

```
job 1 of 2: s3://web/2401.blob
  folder:   data/2401
  files:    21085
  bytes:    4520312345 (4.21 GiB)
  started:  2026-12-11 22:10:04
  finished: 2026-12-11 23:22:07
  elapsed:  1h12m3s
  speed:    1.00 MiB/s
  parts:    270
  id:       947d88a9-7196-490c-87dd-9a8a1262b0ec
2 jobs: 2 done, 0 failed — 39363 files, 7.28 GiB in 2h1m10s (1.00 MiB/s)
```

The `log` holds the same, one line per job with `;` between fields, the failed ones and the ones never started too. It is written as each job ends and added to on every run, so a run that is cut keeps what it did and the history piles up:

```
out;folder;status;files;bytes;started;finished;seconds;mib_per_s;parts;id;error
s3://web/2401.blob;data/2401;ok;21085;4520312345;2026-12-11T22:10:04;2026-12-11T23:22:07;4323;1.00;270;947d88a9-7196-490c-87dd-9a8a1262b0ec;
```

`status` is `ok`, `skipped`, `failed` or `not started`; times are local; `bytes` is the data of the files, and `parts` the pieces the blob went to the store in (0 for a blob written to a file).

#### Going on with an upload that was cut

Without `resume`, a blob whose upload fails or is interrupted is sent again from the start, and what was sent is discarded. With it, the parts already in the store are kept, and the next run of the same jobs file sends only the ones that are missing:

```json
{ "credentials": "credentials.json", "resume": "months.resume.json", "jobs": [ … ] }
```

- When a blob begins to go up, the file gets the name of the blob and the id the store gave its upload. When the blob is finished that entry is taken off.
- If the job fails, Ctrl+C is pressed or the process is killed, the entry stays and so do the parts that had arrived. Those on their way at that moment are lost.
- The next run reads the folder again, from the start — reading is quick, sending is not — and asks the store which parts it has. A part is not sent when the store has one of that number and size whose ETag is the MD5 of the bytes about to go, which is what stores give for a part. Nothing is taken on trust: if a file of the folder changed, was added or removed in between, the parts that no longer match are sent again, and the blob is right all the same.
- The command says how many parts it was spared: `s3://web/2401.blob: went on with an upload that was cut: 187 of its parts were already in the store`.

The parts of an unfinished upload take up space in the store, unseen, until the blob is finished: a lifecycle rule that removes incomplete multipart uploads clears those nobody goes on with — give it more days than you would wait before running the jobs again. In a store whose part ETags are not MD5 nothing matches and everything is sent again, as without `resume`.

#### Leaving alone the blobs already made

The same file remembers every blob that was finished, with its id, so a jobs file can be run again as it is — after a failure, or with jobs added — and only what is missing gets done:

```
job 1 of 3: s3://web/2401.blob is already made (21085 files, id 947d88a9-7196-490c-87dd-9a8a1262b0ec): skipped
…
3 jobs: 1 done, 2 already made, 0 failed — 18278 files, 3.07 GiB in 8m2s (6.37 MiB/s)
```

A blob is left alone only while the one found under its name has the id it was given then: one that was removed, or replaced by another, is made again. The folder is not looked at, so files added to it since are not noticed. To make them all again, `-force`:

```
mskblob create -jobs months.json -force
```

and to make one again, take its entry off `done` in the file. In the `log` a blob left alone is a line with the status `skipped`.

### Serving

The server keeps up to 64 MiB of each remote blob in memory. If the blob is replaced in the store, restart the server to serve the new one: until then requests may be cut short — old and new bytes are never mixed — and the reason is printed on stderr. A new name for every version avoids it, and going back is pointing at the previous one.

## Generate the AI docs

`SKILL.md` (Claude Code) and `AGENTS.md` (tool-agnostic) are composed from the `ai/` sources — edit those, not the generated files, then re-run:

```
mskblob generate-agent-docs                  # → AGENTS.md
mskblob generate-claude-skill                # → .claude/skills/mskblob/SKILL.md (project-local)
mskblob generate-claude-skill -global        # → ~/.claude/skills/mskblob/SKILL.md (every project)
```

`-global` installs the skill under your own home, so it needs **no elevation/admin**; it is mutually exclusive with `-dst`. Use `-force` to overwrite an existing destination.

## See also

- [Library documentation](https://pkg.go.dev/github.com/pablo-botella/mskblob) — the `mskblob` package API (`Write`, `Open`, `Load`, `Blob.Handler`, …)
- [Project README](https://github.com/pablo-botella/mskblob#readme) — concepts, the manifest shape, the on-disk binary format, design notes
- [mskblob-cluster](https://github.com/pablo-botella/mskblob/tree/main/cmd/mskblob-cluster#readme) — a second command that serves and queries many blobs as one tree of files
- [miniskin]
(https://pkg.go.dev/github.com/pablo-botella/miniskin) — the build-time assembler that produces these `.blob` files

## License

MIT
