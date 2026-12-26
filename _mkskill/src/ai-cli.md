---
mkskill:
  pos: 220
  in: ai*
---

## CLI

```
mskblob info     -blob <file>                  [-short]
mskblob list     -blob <file>                  [-md | -json] [-o f]
mskblob manifest -dir <dir>                    [-o f] [-base d] [-include g] [-exclude g] [-recurse] [-nocase] [-mime f]
mskblob create   -manifest <f> -out <blob>     [-id guid] [-time t] [-base d] [-nocase] [-skip-unchanged]
mskblob create   -jobs <file>                  [-force] [-parallel n] [-credentials f]   (folders → one blob each)
mskblob dump     -blob <file> -baseout <dir>   [-manifest f]
mskblob dump     -blob <file> -file <key>      (-baseout d | -out f | -stdout)
mskblob serve    -config <file> | -auto <blob>
mskblob diff     -from <old> -to <new> -out <patch>  [-id guid]
mskblob patch    -from <old> -diff <patch> -out <new>
mskblob upload   -blob <file> -out <s3://id/key>     [-parallel n] [-credentials f]
```

`go install github.com/pablo-botella/mskblob/cmd/mskblob@latest`

> **Every option is a named flag** — order never matters, so a forgotten flag can
> just be added at the end (`mskblob manifest -dir ./d -include "*.png" -nocase`).
> There are no positional arguments: an unknown flag or a stray argument is reported
> with a clear error, and a command run with **no** flags prints its own help.

- `list` prints a markdown doc (header section + items table) by default, or JSON
  `{id,…,items:[…]}` with `-json` (`-md`/`-json` are mutually exclusive). Output goes
  to stdout — view it, or redirect with `>` — unless `-o <file>` writes it to a file
  (same meaning as `manifest -o`). `info -short` is a one-liner. The table gains a
  `KEY` column (after `URL`) only when some entry has a key, and a
  `MIME` column only when some entry declares one; the JSON carries `"mime"` only on
  those entries.
- `manifest` scans `-dir` into a JSON manifest (not recursive unless `-recurse`;
  `-include`/`-exclude` globs on the file name) so flags can be reviewed by hand
  before `create`. `-base <dir>` writes `src` relative to that root (portable);
  `create -base <dir>` resolves it. `-nocase` makes the glob matching
  case-insensitive **and** marks the resulting blob case-insensitive (recorded in
  its header; `create -nocase` forces it too; `manifest -nocase` also warns about
  case-folded duplicate URLs). `info`/`list` show the `nocase` flag. `-mime <file>`
  reads a JSON list of rules `[{"mask": "*.woff2", "mime": "font/woff2"}, …]` and
  writes `"mime"` on each scanned file whose **name** matches a mask: first match
  wins, no match = no mime (served by extension). It only assigns types — it does
  not filter files — and follows `-nocase`.
- `create` dates the blob **only when told**: `-time <RFC 3339>` (or `-time now`),
  else the manifest's `"time"`; with neither the blob has no date and the build
  stays reproducible. `info`/`list` show it, and `list -json`/`dump -manifest` emit
  `"time"`, only for a blob that has one.
- `create` reads a JSON manifest (`{id?, nocase?, time?, items:[{url, src, [key],
  [filename], [restype], [mime]}]}`, a bare `[…]` array, or a `<url>\t<src>` text list);
  relative `src` resolves against `-base` (default: the manifest's dir). For a
  manifest with **no** src (e.g. from `list -json`), `-dir <srcdir>` fills each
  item's src as `<srcdir>/<url>` — so a blob's `list` inventory round-trips back
  into a blob once you point it at the source files. (`dump -manifest <file>` writes
  a src-bearing manifest, directly create-able without `-dir`.) When the `id`
  is **pinned**, create verifies the content: if the manifest carries a `dataCRC32`
  the rebuilt CRC must match it, and if it carries **no** dataCRC32 the content
  can't be verified at all — either case is a warning, or an error with `-strict`.
  With an auto id there's nothing to check. `-skip-unchanged` makes `create` a no-op
  when the output blob already exists with the **pinned** id: a pinned id is the
  content's identity, so the bytes are the same by contract — no source file is read
  (only the 128-byte header) and the file is left untouched. It needs a pinned id
  (`-id` or the manifest's); with an auto id every build mints a fresh guid, so there
  is nothing to compare and the build runs (with a warning). Handy in projects that
  rebuild many blobs repeatedly; to force a rebuild, delete the `.blob` or change the id.
  A **nested blob** needs no special flag: give the item `restype: "mskblob,nomux"`, a
  `key`, no `url`, and a built `.blob` as `src`. Levels are built bottom up, one `create`
  each.
- `dump` is for **extracting the asset files**: it writes every entry under `-baseout`
  (its directory), each at its url — or at its **key** when it has none, as a template
  or a nested blob does. It does **not** write a manifest by default; `-manifest <file>`
  is an extra that also emits the manifest in one go, with each `src` pointing at the
  just-extracted files so `create -manifest <file>` round-trips the blob, nested blobs
  included. An entry that would escape the base dir, or has no name at all, is rejected.
- `dump -file <key>` extracts **just one entry** (looked up by **key**) to exactly one
  destination: `-baseout <dir>` (lands at the entry's subpath, e.g. key
  `/patata/frita.png` → `<dir>/patata/frita.png`), `-out <file>` (an explicit path,
  relative to the cwd — or a directory if it ends in a separator, then the entry's
  basename is appended), or `-stdout`. `-out`/`-stdout` apply only with `-file`, and a
  missing/duplicate destination is an error.
- **Not updatable**: to change a blob, `dump` it (use `-manifest` to get the manifest
  too), edit, then `create`. The guid is automatic unless you pass `-id`.
- `diff -from <old> -to <new> -out <patch> [-id guid]` writes the patch between two
  blobs (the `mskpatch` subpackage): an ordinary blob with the new entries whose bytes
  the old blob lacks plus a control entry (`mskblobpatch,nomux`). `patch -from <old>
  -diff <patch> -out <new>` rebuilds the new blob byte for byte; it refuses an old blob
  that is not the patch's origin (guid + sha256), verifies the result's sha256 and
  leaves `-out` untouched on failure. Matching is by content: a changed entry travels
  whole, a renamed/reflagged one does not.

### serve — a web server from a JSON config

```sh
mskblob serve -config server.json
```

```json
{
  "addr": "0.0.0.0:8080",
  "tls": { "cert": "cert.pem", "key": "key.pem" },
  "vars": { "title": "My site", "env": "prod" },
  "headers": [ { "name": "Cache-Control", "value": "public, max-age=3600" } ],
  "blobs": [
    { "file": "img.blob",  "base": "/img/",  "id": "947d…" },
    { "file": "site.blob", "base": "/", "vars": { "section": "home" },
      "headers": [ { "name": "X-Frame-Options", "value": "DENY" } ] }
  ]
}
```

Mounts each blob as a sub-mux under its `base`; statics stream lazily and
**template** entries are rendered (`html/template`) with the merged variables.
`Content-Type` is the entry's declared `mime`; without one, by the url's extension
for a static and `text/html; charset=utf-8` for a template. A `Content-Type` in
`headers` overrides both for the whole mount.
`vars` and `headers` exist at **two levels — global and per-blob** — and merge, the
blob's winning. Serves HTTPS when `tls.cert`/`tls.key` are set, else plain HTTP
(fine behind a Cloudflare-style tunnel that terminates TLS). Only `blobs[].file`
is required — and not even that with `-auto` (`addr` defaults `:8080`, `base` defaults `/`).

**Nested blobs are served only when named.** `serve` never descends by itself, and a
nested blob has no url, so its parent 404s for it. Add `"internal_path": ["/docs", "/es"]`
to an entry — an **array of keys** to descend through, outermost first, one nested
blob per element (an array, not a slash-separated string: keys may contain slashes).
Absent/empty = the file itself. The same `file` may appear in several entries (the
container at `/`, a child at `/docs/`…); it is opened once and each nested blob is
read in place. `id` then verifies the blob finally mounted. An unknown key, or one
that is not a `mskblob` entry, is a startup error naming `internal_path[n]`.

**`serve -auto <blob>` — the blob carries its own config.** `-config`: the config
loads the blobs. `-auto`: the blob loads the config, from its entry with the fixed key
**`/mskblob/auto/site.json`**, which must be flagged `auto,nomux` and have no url
(manifest: `{"key": "/mskblob/auto/site.json", "restype": "auto,nomux", "src": "site.json"}`).
Same JSON as `-config`, except `blobs[].file` may be omitted = **this same blob**
(`internal_path` descends from it; a `file` with a value is an external file). Entry
missing / wrongly flagged / with a url / invalid JSON → startup error. `-auto` and
`-config` are mutually exclusive: nothing is merged. A nested blob's own config is
ignored when its parent is served.

**Statics answer byte ranges** (`Range` → 206, `If-Range`, `HEAD`, `Content-Length`);
`ETag` = crc32. **`Last-Modified` is opt-in per mount:** `"last_modified": true` sends
the date of the blob finally mounted (a nested blob's own) with its static entries and
answers `If-Modified-Since`; nothing for a blob without a date, nor for templates; a
`Last-Modified` in `headers` wins. Pair it with a `Cache-Control`, or browsers may
reuse responses heuristically.

**A URL that is not an entry is a 404 unless the mount declares otherwise.** Two
per-mount options, off by default, each a list tried in order (first hit wins):
`"remove_extensions": [".html"]` — a URL with no extension or ending in `/` also
tries itself (minus the slash) + each extension (`/about` → `about.html`);
`"default_document": ["index.html"]` — the root or a URL ending in `/` also tries
itself + each name (`/docs/` → `docs/index.html`). Exact matches always win and are
served as they are: **no redirects**. Extensions are tried before documents. `/docs`
without its slash is **not** the folder (404): nothing undeclared exists. `nomux`
entries are never found this way; templates found this way are rendered.

**TLS.** `tls.cert`/`tls.key`: with `-config`, PEM **paths on disk**; with `-auto`,
**keys of entries of the blob itself**, which must be under `/mskblob/` and flagged
`auto,nomux` (else startup error) — e.g. `/mskblob/auto/cert.pem`, `/mskblob/auto/key.pem`.
The key may be an **encrypted PKCS#8** (PBES2: PBKDF2 + AES-CBC or 3DES-CBC, what openssl writes);
the password comes from `tls.password_file` (file content, trailing newline dropped)
or the env var named by `tls.password_env` — file wins, env is the fallback when the
file is absent; never from the config. Unencrypted keys need neither. scrypt, legacy
`DEK-Info` PEM and PFX are refused by name. A blob carrying its key contains a
secret (`dump` extracts it): encrypt the key and keep the password outside.

### Generating these docs

```
mskblob generate-claude-skill  [-dst .claude/skills/mskblob/SKILL.md] [-global] [-force]
mskblob generate-agent-docs    [-dst AGENTS.md] [-force]
```

Both are composed from the `ai/` sources (`generate-agent-docs` is tool-agnostic —
AGENTS.md, `.cursor/rules`, CONVENTIONS.md, …). `generate-claude-skill` writes the
project-local skill by default; `-global` installs it into the user-global skills
dir (`~/.claude/skills/mskblob/SKILL.md`) so the skill is available from every
project. The home dir is writable without elevation, so `-global` needs no admin
rights; it is mutually exclusive with `-dst`.
