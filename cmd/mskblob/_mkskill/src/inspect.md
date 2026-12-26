---
mkskill:
  pos: 50
---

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

