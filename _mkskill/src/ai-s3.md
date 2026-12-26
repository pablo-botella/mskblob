---
mkskill:
  pos: 217
  in: ai*
---

## Blobs in an S3-compatible store (`msks3`)

```go
import "github.com/pablo-botella/mskblob/msks3"

obj, err := msks3.Open(msks3.Config{Endpoint: "https://s3.example.com", Region: "auto",
    PathStyle: true, AccessKey: a, SecretKey: s}, "bucket", "site.blob")
b, err := mskblob.OpenReaderAt(obj, obj.Size())

etag, err := msks3.Put(ctx, cfg, "bucket", "site-2.blob", file, size) // io.ReaderAt; replaces

w, err := msks3.Create(ctx, cfg, "bucket", "site-3.blob", mskblob.HeadSize(items), 0)
defer w.Abort()                                  // no-op once closed
h, err := mskblob.WriteTo(w, items, mskblob.Options{}) // no file in between
err = w.Close()                                  // only now does the store show it
```

Standard library only, any provider (the endpoint is required; `PathStyle`
false = `bucket.endpoint`). Both keys empty = unsigned. `*Object` is an `io.ReaderAt`, safe
for concurrent use, nothing to close: 1 MiB blocks, 64 cached (`BlockSize`, `CacheBlocks`),
one request to open, transient failures retried. It is pinned to the `ETag` seen on opening:
if the object is replaced, reads that reach the store return `msks3.ErrChanged` — reopen.
`Put` sends what exceeds `PartSize` (16 MiB) as a multipart upload, part by part with retries
(`Config.Parallel` of them at once; 0 = 1), up to 5 TiB, calling `Config.Progress`; on failure or cancellation it discards the parts (a
killed process cannot: use a bucket lifecycle rule). No resuming.
`Create(ctx, cfg, bucket, key, head, expect)` returns a `*Writer` (`Write`, `WriteAt`, `Close`,
`Abort`, `ETag`, `Size`) for an object made on the fly: parts go out as they fill, the first
one is kept in memory and sent last so `WriteAt` can rewrite the first `head` bytes, and
nothing shows in the store until `Close`. Two parts of memory whatever the size, plus one per
part in flight beyond the first (`Config.Parallel`); `expect`
(0 = unknown) sizes the parts. It is what `mskblob.WriteTo` writes to.
`Config.Resume = &msks3.Resume{UploadID, Began func(id) error}` makes a `Writer`'s upload one to
go on with: `Abort`/failure then leave the parts in the store, `Began` is told the upload id to
keep, and a later `Writer` given that `UploadID` lists the stored parts and skips those whose
size and ETag (MD5) match what it is about to send; `Writer.Resumed()` counts them. An id the
store no longer knows begins a new upload.
Store errors are `*msks3.Error{Status, Code, Message}`. The package never looks for
credentials.

CLI: `info`, `list`, `dump` (`-blob`) and `serve` (`-auto`, and `blobs[].file`) accept
**`s3://id/key`**; so does `create -out` (written straight to the store as it is made, no temporary file;
`-strict` failures leave the store as it was; `-skip-unchanged` reads the id of the blob in the store).
`upload -blob <file> -out s3://id/key` stores an existing blob file as it is (refuses a
non-blob). `diff` and `patch` are local only.
`create` and `upload` send 16 parts at once; `-parallel n` (1 to 32) says another number, each
one 16 MiB of memory more in `create`; in a jobs file, `"parallel": n` (the flag overrides it).
In a jobs file, `"resume": "file.json"` remembers the uploads that were cut (blob → upload id):
the parts sent stay in the store on failure, Ctrl+C or kill, and the next run reads the folder
again and sends only the parts the store lacks (matched by number, size and ETag = MD5; a part
that changed is sent again). It also remembers the blobs that were finished (blob → id): the
next run skips a job whose blob is still in place with that id (`skipped` in the log), and
`create -jobs f -force` makes them all again.
`create -jobs <file>` packs whole folders, one blob each, one after another:
`{"credentials": "creds.json", "nocase": true, "recurse": true, "log": "jobs.csv", "jobs": [{"folder": "data/2401", "out": "s3://id/2401.blob"}]}`
— `nocase` (optional, default false) marks all the blobs case-insensitive; every file of the folder under its name; subfolders only with `recurse` (entries named
`sub/name`), else a warning; `log` (optional) gets one `;`-separated line per job, appended:
`out;folder;status;files;bytes;started;finished;seconds;mib_per_s;parts;id;error`; stdout
gives the same per job plus a totals line. A fresh id, `out` a file or `s3://id/key`. The file is checked whole before any job runs; a
job that fails does not stop the others and the command ends in error listing them. Source
folders are only read. `-credentials` overrides the file's `credentials` (relative to the
jobs file).

**The `id` is a profile, not the bucket.** It is looked up in the JSON file of
`-credentials <file>` (or `MSKBLOB_CREDENTIALS`): `{"<id>": {"endpoint", "region", "bucket",
"path_style", "access_key", "secret_key"}}`. `bucket` omitted = the bucket is called like the
id. Each key may instead be given, one way only, as `<key>_b64` (base64), `<key>_env` (name
of an environment variable) or `<key>_env_b64` (variable holding base64), e.g.
`"secret_key_env_b64": "WEB_S3_SECRET"`. There is no other way to name a store: no
`-profile`, no flag or fixed variable for endpoint, bucket or keys. **Never put keys in a
serve config, a manifest or a command line.** A blob replaced while served needs a server
restart: prefer a new object name per version.

