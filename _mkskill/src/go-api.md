---
mkskill:
  pos: 50
  in: readme
---

## Go API

### Writing

```go
func Write(path string, items []Item, opts Options) (id string, err error)
func WriteTo(w Target, items []Item, opts Options) (Header, error) // to something that is not a file
func HeadSize(items []Item) int64   // bytes before the data: what WriteTo writes last
func NewID() (string, error)   // a random RFC-4122 v4 GUID

type Options struct {
    ID            string // guid to stamp; a fresh v4 GUID is generated when empty
    NoCase        bool   // record the blob as case-insensitive (URL/Key lookups fold case)
    SkipUnchanged bool   // with a pinned ID, skip the write (no Src read) when path already holds that id
    Time          time.Time // the blob's date; zero (the default) = it carries none
}

type Target interface { io.Writer; io.WriterAt } // an *os.File, an msks3.Writer
```

`WriteTo` writes the same bytes `Write` does, to a `Target`: the data in order, each
source read once, and then the header and the index at the beginning — the first
`HeadSize(items)` bytes, which the target must still accept. It returns the header of
what it wrote. `Write` and `WriteTo` refuse an index that would not fit in 4 GiB, the
most the header can point past.

`Time` dates the blob. It is **optional and never taken from the clock**: leave it
zero and the blob has no date and is byte for byte what it always was, so the same
items, id and options keep giving the same file. Given, it is stored in the header
to the second, in UTC, and is part of the blob's bytes — another date is another
file. It must be later than `1970-01-01T00:00:00Z`. A `Manifest` has the same field
(`Manifest.Time`, `"time"` in JSON), which `Manifest.Write` passes on.

### Opening

```go
func Open(path string) (*Blob, error)              // open + read index into memory
func Load(path, expectID string) (*Blob, error)    // Open + verify GUID when expectID != ""
func ReadHeader(path string) (Header, error)       // cheap: 128-byte header only

func OpenReaderAt(r io.ReaderAt, size int64) (*Blob, error)                  // a blob that is not a local file
func LoadReaderAt(r io.ReaderAt, size int64, expectID string) (*Blob, error) // + verify the GUID
func ReadHeaderAt(r io.ReaderAt, size int64) (Header, error)                 // its header only, never the index


type Header struct {
    Version   uint8
    ID        string
    Count     uint32
    DataCRC32 uint32
    DataSize  int64
    NoCase    bool
    Time      time.Time // the blob's date, UTC to the second; zero when it carries none
}
```

`ReadHeader` is the cheap path for cache checks: it reads only the 128-byte header
(magic, version, count, data crc, and the GUID) without touching the index or
data — enough to confirm a deployed file matches the program via its GUID.

`OpenReaderAt` opens a blob from **wherever it lives** — memory, a database, an
object store asked for byte ranges: `r` reads it and `size` is its length, which a
reader cannot tell by itself. The result is an ordinary `*Blob` — lookups, `Bytes`,
`Reader`, `Handler` with its ranges, nested blobs.

```go
b, err := mskblob.OpenReaderAt(bytes.NewReader(data), int64(len(data)))
```

- Opening makes **two reads**: the 128-byte header, then the whole index in one
  piece. Nothing of the data is touched.
- Each entry is then read on demand at its own offset: `Bytes` in one read,
  `Reader` in as many as its consumer makes, and a range request asks only for its
  part. Over a slow origin, buffering or reading ahead is `r`'s business.
- `r` must be safe for concurrent use if the blob is — as it is when served.
- **`r` stays yours**: `Close` does not close it. It does end the blob — later
  reads, also on blobs nested in it, return `ErrClosed` — so `r` can be released
  afterwards.

### Nested blobs

A blob's bytes are opaque, so an entry can hold another blob. Mark it
`Mskblob | Nomux` and give it a **key and no URL** — `Write` enforces all three —
and it is mounted instead of served:

```go
func (b *Blob) OpenBlob(key string) (*Blob, error)            // mount the nested blob
func (b *Blob) LoadBlob(key, expectID string) (*Blob, error)  // OpenBlob + verify the GUID

var ErrClosed = errors.New("mskblob: blob is closed")
```

What comes back is an ordinary `*Blob`, read **in place** over its own section of
the parent — nothing is extracted — so `OpenBlob` works on it again, at any depth.
Each level keeps its own GUID, index and case rule, and its offsets stay relative
to itself: composing levels is one addition each, resolved when mounting and not
on every read.

The whole tree reads through the descriptor the root opened. A nested blob's
`Close` is therefore a no-op — it owns nothing — while closing the root closes the
subtree with it: a later read returns `ErrClosed` instead of reaching a freed
descriptor.

Composing one is the usual build, bottom up — write each inner blob as a file,
then pack it like any other source:

```go
mskblob.Write("dist/site.blob", []mskblob.Item{
    {Key: "/img", Filename: "img.blob", RestType: mskblob.Mskblob | mskblob.Nomux, Src: "dist/img.blob"},
}, mskblob.Options{})
```

A blob cannot include itself: `Write` rejects any item, nested or not, whose `Src`
is the output file. The two are compared as files rather than as path strings, and
the check runs before anything is created, so the existing file is left untouched.

### Writing from a stream

An item can take its bytes from `Content`, an `io.Reader`, instead of the file
named by `Src` — an entry of another blob, bytes already in memory. The two are
mutually exclusive: an item with both is rejected before anything is created.
`Write` reads each `Content` once, to the end, in packing order, and never closes
it. The output is the same file either way, so rebuilding a blob from its own
readers, with the same id and case rule, reproduces it byte for byte:

```go
var items []mskblob.Item
for _, it := range a.Items() {
    items = append(items, mskblob.Item{URL: it.URL, Key: it.Key, Filename: it.Filename,
        RestType: it.RestType, Content: a.Reader(&it)})
}
h := a.Header()
mskblob.Write("copy.blob", items, mskblob.Options{ID: h.ID, NoCase: h.NoCase})
```

The self-inclusion check only sees `Src`: a `Content` reading from the output file
itself is the caller's to avoid.

### Listing & access

The package's job is to **list** what's inside and hand you the bytes — it finds
resources for you so you never walk the index yourself. An entry is identified by
its **URL** (how it's served) and/or its **Key** (a logical id), which may differ:
`static` resources have a URL; `template`/`parse` resources usually have only a Key
and aren't served as a route.

```go
func (b *Blob) Items() []Item                         // list everything
func (b *Blob) GetByURL(url string) *Item             // lookup by URL  (nil if absent)
func (b *Blob) GetByKey(key string) *Item             // lookup by Key  (nil if absent — how templates are reached)
func (b *Blob) Bytes(it *Item) ([]byte, error)        // read an entry whole
func (b *Blob) Reader(it *Item) *io.SectionReader     // stream an entry (nothing resident — use io.Copy)
func (b *Blob) Header() Header
func (b *Blob) Manifest() Manifest                     // header + items as the interchange struct
func (b *Blob) Close() error
```

`GetBy*` return a read-only `*Item` handle (URL, Key, Filename, RestType, Size,
…); internal layout (offsets, alignment) is never exposed. Lookups are pure
in-memory map reads — they can't fail, so there's no error to check, just `nil`.

### Serving

```go
const (
    DispatchAuto = 0 // let the blob serve it (a static entry; anything else → 404)
    DispatchDone = 1 // the middleware already wrote the whole response
    // any other int → returned as that HTTP status
)
type Middleware func(w http.ResponseWriter, r *http.Request, it *Item) int

func (b *Blob) Handler(base string, mw Middleware) http.Handler
func MimeByExt(name string) string   // extension → Content-Type, for an entry that declares none
```

`Handler` is the sub-mux described above: a `nil` middleware serves only static
entries; a middleware sees every request (item `nil` if absent) and its return
drives dispatch. A static entry goes out with the `Content-Type` it declares
(`Item.Mime`), else with the one `MimeByExt` gives for its URL. To decide the type
yourself, set `Content-Type` on the response in the middleware and return
`DispatchAuto`: a header already set is left alone.

`MimeByExt` is a fixed table, the same on every machine (the system's mime files and
registry are not consulted), and ignores case:

| extension | `Content-Type` |
|---|---|
| `.html` `.htm` | `text/html; charset=utf-8` |
| `.css` | `text/css; charset=utf-8` |
| `.js` `.mjs` | `application/javascript` |
| `.json` `.map` | `application/json` |
| `.webmanifest` | `application/manifest+json` |
| `.xml` | `application/xml` |
| `.txt` | `text/plain; charset=utf-8` |
| `.md` | `text/markdown; charset=utf-8` |
| `.csv` | `text/csv; charset=utf-8` |
| `.ico` | `image/x-icon` |
| `.png` | `image/png` |
| `.jpg` `.jpeg` | `image/jpeg` |
| `.svg` | `image/svg+xml` |
| `.gif` | `image/gif` |
| `.webp` | `image/webp` |
| `.avif` | `image/avif` |
| `.bmp` | `image/bmp` |
| `.ttf` | `font/ttf` |
| `.woff` | `font/woff` |
| `.woff2` | `font/woff2` |
| `.otf` | `font/otf` |
| `.eot` | `application/vnd.ms-fontobject` |
| `.mp3` | `audio/mpeg` |
| `.wav` | `audio/wav` |
| `.ogg` | `audio/ogg` |
| `.mp4` | `video/mp4` |
| `.webm` | `video/webm` |
| `.pdf` | `application/pdf` |
| `.wasm` | `application/wasm` |
| `.zip` | `application/zip` |
| anything else | `application/octet-stream` |

Declare the mime of an entry for whatever the table cannot know: a name with no
extension, an extension of your own, or a text that is not UTF-8.

A static entry is served through `http.ServeContent`: streamed from the file, with
`Content-Length`, `HEAD`, and **byte ranges** — `Range` → `206` (several ranges
too), `If-Range`, `416` past the end — so media can seek and a download can resume.
`ETag` is the entry's crc32 and answers `If-None-Match` with `304`. **`Last-Modified`
is not sent** unless it is already set on the response, the same hook as the type:
set it in the middleware — `w.Header().Set("Last-Modified",
b.Header().Time.Format(http.TimeFormat))` for the blob's own date — and the handler
serves with it and answers `If-Modified-Since`. It is left off by default because
a response with `Last-Modified` and no `Cache-Control` lets a browser reuse it for
a while without asking.

An entry flagged `Nomux` is **not routed**: for the handler and for
the middleware alike it counts as absent, and stays reachable by key. It is the **only** part touching `net/http`; everything else is
router-agnostic, so you can also ignore `Handler` and build serving yourself from
`GetByURL`/`Reader`.

### Item & resource-type flags

```go
type Item struct {
    URL      string    // lookup key, relative to the mount base
    Key      string    // optional logical key
    Filename string    // recorded source name
    RestType RestType  // type flags
    Mime     string    // optional Content-Type; empty = not stored, served by extension
    Src      string    // build-time source path (ignored at runtime)
    Content  io.Reader // build-time stream, read instead of Src (not in JSON)
    Size     uint64    // computed by Write
    CRC32    uint32    // computed by Write (also the ETag)
    Offset   uint64    // computed by Write
}

type RestType int32
const (
    Static       RestType = 0x0001
    HTMLTemplate RestType = 0x0002
    Parse        RestType = 0x0004
    Response     RestType = 0x0008
    Nomux        RestType = 0x0010
    // low byte: miniskin's flags; second byte: mskblob's own
    Mskblob      RestType = 0x0100 // the entry's bytes are themselves a blob
    MskBlobAuto  RestType = 0x0200 // the entry is the blob's self-contained server configuration
    MskBlobPatch RestType = 0x0400 // the entry is a patch's control document (see Patches)
)

func (r RestType) Names() string  // "static,parse"  (the JSON form)
func (r RestType) String() string // "0x00000005"    (hex form)
```

`RestType` mirrors miniskin's item `type=` flags so a blob built by miniskin
preserves how each resource should be wired. For standalone use you typically only
need `Static`. The second byte holds mskblob's own flags, never miniskin's: `Mskblob`
marks a [nested blob](#nested-blobs), mounted with `OpenBlob` rather than served;
`MskBlobAuto` the configuration `serve -auto` reads; `MskBlobPatch` the control entry
of a [patch](#patches).

---

