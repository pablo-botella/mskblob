---
name: mskblob-cluster
description: "Serves and queries a cluster of mskblob blobs, on disk or in an S3-compatible store, as one tree of files. Use when working with the mskblob-cluster command of github.com/pablo-botella/mskblob: its cluster JSON file, routes and copies of a blob, the SQLite index, serve with tokens, addresses that expire, virtual servers by domain with static paths, paths handed to another server and certificates, routes and hosts kept in a database, reload, and the integrity report."
---

# mskblob-cluster

Serves and queries a cluster of [mskblob](https://github.com/pablo-botella/mskblob)
blobs as one tree of files.

A cluster is a JSON file of routes, each one read from a blob that is on disk or in an
S3-compatible store. `/data/2401/a/b.pdf` is the entry `a/b.pdf` of the blob of the
route `/data/2401`: whoever asks knows nothing of blobs, or of where they are. The
cluster is read-only, and the cluster file is the only thing the command is given.

```
mskblob-cluster serve   <cluster.json>                    serve the files of the cluster over HTTP
mskblob-cluster info    <cluster.json>                    the routes, their blobs and their totals
mskblob-cluster list    <cluster.json> [route]            the files of a route, or of all of them
mskblob-cluster find    <cluster.json> <pattern>          files by name in every route
mskblob-cluster get     <cluster.json> <path> [outfile]   one file, by its path in the cluster
mskblob-cluster index   <cluster.json> [-force]           read again the blobs that are new or were replaced
mskblob-cluster report  <cluster.json> -out <name> [-sha256] [-source] [-parallel n]
mskblob-cluster token   <name>                          make a token for "tokens", and its entry
mskblob-cluster version
```

Exit code is 0 on success, 1 on any failure, 2 on a command that is not one.

## Build

`mskblob-cluster` keeps its index in SQLite, the one written in C, through
[go-sqlite3](https://github.com/mattn/go-sqlite3). So, unlike `mskblob`, it is built
with cgo and takes a C compiler — gcc or clang — in the `PATH`. Its other dependencies
are the [MySQL driver](https://github.com/go-sql-driver/mysql), for what is kept there, and
[upinpfx](https://github.com/pablo-botella/upinpfx), for certificates in PKCS#12 files:


```
go install github.com/pablo-botella/mskblob/cmd/mskblob-cluster@latest
```

or, from a clone, `cd cmd/mskblob-cluster && go build .`. The first build compiles SQLite
and takes about a minute; the next ones do not. Without a C compiler it does not
build. The program built needs nothing installed where it runs.

It is a module of its own inside the repository of `mskblob`, with its own version,
so that this dependency is not one of the `mskblob` module, which has none.

## The cluster file

```json
{
  "credentials": "credentials.json",
  "db": "cluster.db",
  "addr": "127.0.0.1:8080",
  "tls": {"cert": "cert.pem", "key": "key.pem"},
  "recurse": false,
  "tokens": [{"name": "app", "token_sha256": "9f86d081...", "routes": ["/data/2401"]}],
  "routes": {
    "/data/2401": {"location": "s3://web/data_2401.blob"},
    "/data/2402": {"location": ["data_2402.blob", "s3://web/data_2402.blob"],
                   "source_original": "c:/data/2402"}
  }
}
```

Only `routes`, or `hosts`, is needed. Paths are relative to where the cluster file is, and a field
that is not one of these is an error rather than something ignored.

| Field | What it is |
|---|---|
| `routes` | The routes, by their path. Or the table they are in: see [Routes and hosts in a database](#routes-and-hosts-in-a-database). A route begins with a slash, does not end in one, and is not `/` alone. Of two routes one inside the other, the inner one answers for what is under it. |
| `location` | The blob of the route: a file, or `s3://id/key`. It is always a blob. A list of them are copies of the same blob. |
| `source_original` | Optional. The folder the blob was made from. Only `report -source` reads it. |
| `credentials` | The credentials file of the `s3://` locations, the one `mskblob` takes: `id` is a profile of it. Default: the file `MSKBLOB_CREDENTIALS` names. |
| `db` | The index of the cluster. Default: the cluster file, ended in `.db`. |
| `addr` | Where `serve` listens. Default: `127.0.0.1:8080`, this machine only. |
| `tls` | Serve over HTTPS with this certificate and key, PEM files. The key is not encrypted. |
| `urls` | Optional. Addresses made up by an application, each standing for a file and limited in who, until when and how many times: see [Addresses made up by an application](#addresses-made-up-by-an-application). |
| `tokens` | Optional. Who may ask `serve` for files, and for which routes: a list of them, or a table of a database. See [Tokens](#tokens). Left out, `serve` answers whoever asks. |
| `recurse` | The folders of `source_original` are read with what is under them, as a blob made with `"recurse"` was. |
| `hosts` | Optional. Virtual servers: what each domain is answered with. See [Virtual servers](#virtual-servers). |
| `reload` | Optional. The address that makes `serve` read the cluster again. See [Reading the cluster again](#reading-the-cluster-again). |
| `certs` | Optional. A folder of PKCS#12 files: the certificates, whatever domains they are for. See [Virtual servers](#virtual-servers). |

### Copies

When `location` is a list, every blob in it must be the same one: the same id. The
first that opens is read; when a read fails, it is made again on the next, which is
the one asked first from then on. A copy that turns out to be another blob is not
read, and says so.

### `source_original`

A blob made straight out of a folder into a store — `mskblob create -jobs` — never
was a file on disk: the only local thing is the folder it came from. That is what
`source_original` names, and it is not a blob. Nothing is ever served from it, and a
cluster works the same without it or once the folder is gone. A blob given there is
refused: a blob goes in `location`.

## The index

`db` is a SQLite file with what every blob of the cluster holds: for each file its
name, size, CRC-32, where it is in its blob and, once `report -sha256` has read it,
its SHA-256. With it a file is found and read at its place without reading the index
of its blob again, so a cluster of many large blobs starts at once and keeps little in
memory.

It is made out of the blobs, so it can be deleted: it is made again. A route new to
the cluster is indexed the first time a command runs; `index` looks at every route and
indexes those whose blob was replaced by another, and `index -force` reads them all
again. A route that left the cluster is forgotten.

## serve

Answers `GET` and `HEAD`. The route says which blob, the index where in it, and only
those bytes are read: one request to the store for a small file. Ranges (`Range`,
206), `If-None-Match` against the `ETag` (the CRC-32) and `Content-Length` work as in
`mskblob serve`; the `Content-Type` is the one the entry declares, else by extension.
Names are looked up as each blob takes them: a blob made with `nocase` finds a name
however it is written.

There is no listing: a folder, a route alone or `/` are 404.

Only static entries are served, as in `mskblob`
: templates, and entries flagged
`nomux`, are as if they were not there. What is not found is 404; a route whose blob
cannot be read is 502, and the reason goes to the standard error.

The blob of a route is opened the first time something under it is asked for, and
compared with the index then: one that was replaced is indexed again on the spot. A
route that cannot be read does not keep the others from being served. A blob replaced
while the server runs is refused, not served wrong: restart the server, or have it
[read the cluster again](#reading-the-cluster-again).

### Tokens

With `tokens` in the cluster file, `serve` answers only the requests that carry one of
them, as `Authorization: Bearer <token>`. Without one, or with one it does not know,
the answer is 401, whatever was asked for; with one that does not reach the route, 403.

A token reaches every route of the cluster unless its `routes` name some, and then
only those. Routes that are not in the cluster are an error.

Written in the cluster file, as above, `tokens` holds the SHA-256 of each token and
never the token: whoever reads the file cannot ask with what is there. `mskblob-cluster
token <name>` makes a token at random and writes it once, for whoever is going to
ask, together with its entry for `tokens`. The token is kept nowhere by `mskblob-cluster`.

#### Tokens in a database

The tokens may be instead in a table of keys and values of a database, SQLite or
MySQL, that something else keeps:

```json
"tokens": {"sqlite": "app.db", "table": "settings", "k": "name", "v": "value"}
```

```json
"tokens": {"mysql": {"addr": "127.0.0.1:3306", "db": "app", "user": "reader",
                     "password_env": "APP_DB_PASSWORD"},
           "table": "settings", "k": "name", "v": "value"}
```

`table` is the table, and `k` and `v` its columns of keys and of values: the table
may have others. The key is the token as it is; with `"hashed": true` it is the
SHA-256 of the token, in hex. The value is text with JSON in it:

```json
{"name": "app", "routes": ["/data/2401", "/data/2402"]}
```

Both are optional, and an empty value is a token that reaches every route. What else
the JSON holds is let be. A value that is not JSON refuses the request with 503, as
does a database that cannot be asked: nothing is served when who asks cannot be told.

The table is only read, never made or written: `SELECT` on it is all that is needed.
It is asked when a token is first seen, and the answer kept for 30 seconds, so a
token given is taken at once and one taken away goes on for up to that long. A table
or a column that is not there is told when the server starts.

The password of a MySQL database is given as the keys of a credentials profile are:
`password`, `password_b64`, `password_env` or `password_env_b64`.

Tokens are for `serve` alone. `list`, `find`, `get` and `report` ask for none: whoever
runs them already has the cluster file and its credentials.

Over plain HTTP a token is sent in the clear. That is of no account when what asks
is on the same machine, the default; anywhere else, serve with `tls`.

### Addresses made up by an application

With `urls` in the cluster file, `serve` also answers addresses that an application
makes up, each one standing for a file of the cluster and given only to whom, until
when and as many times as the application said: a download handed to one session
for a day and three times, say. The address tells nothing of the file or of where
it is, and needs no token: it is its own leave to ask.

```json
"urls": {"base": "/d/",
         "mysql": {"addr": "127.0.0.1:3306", "db": "app", "user": "files",
                   "password_env": "APP_DB_PASSWORD"},
         "table": "cluster_urls"}
```

The address is `base` followed by a key, `/d/<k>`. The keys are rows of a table of a
MySQL database, which the application writes and `mskblob-cluster` never makes:

```sql
CREATE TABLE cluster_urls (
  id        BIGINT        NOT NULL AUTO_INCREMENT PRIMARY KEY,
  k         VARCHAR(255)  NOT NULL,            -- the address after the base: a UUID, say
  v         VARCHAR(1024) NOT NULL,            -- the file of the cluster: /data/2401/a/b.pdf
  active    TINYINT       NOT NULL DEFAULT 1,  -- 0 = as if the row were not there
  cookie    VARCHAR(255)  NULL,                -- name=value the request must carry; NULL = none
  tsexpire  BIGINT        NULL,                -- Unix seconds; NULL or 0 = never
  maxserve  INT           NULL,                -- times it may be served; NULL = any number
  served    INT           NOT NULL DEFAULT 0,  -- times it was: written by serve
  log       TEXT          NULL,                -- a line each time: written by serve
  KEY (k)
) ENGINE=InnoDB;
```

A column called otherwise is named in `"columns"`, `{"v": "file", "id": "num"}`; the
table may have others. Of all of it, `serve` writes only `served` and `log`: the user
it connects as needs `SELECT`, and `UPDATE` on those two.

A key may have several rows, one for each session a file was handed to. A request is
answered from a row that asks for a cookie it carries, else from one that asks for
none. It is served when the row is active, its time has not passed and it has not
been served as many times as it may; then `served` goes up by one and a line is added
to `log`, with the time, who asked and `served`. Whatever else is the case — no such
key, another session's cookie, past its time, served out — the answer is 404, the
same for all, and a row of whoever did have the cookie gets its line in `log`:
`expired` or `exhausted`.

Serving once is serving a file from its beginning: a request with no `Range`, or for
a range that begins at byte 0. One for a later stretch goes on with a download
already counted — one taken up again, a reader that asks in pieces — and is not
counted again, though it is not given before the file was begun, nor after its time.
`HEAD` is never counted. The count goes up in one statement that also checks the
limit, so of several requests at once for the last time, in one process or in many,
one is served.

The file is sent to be kept, under its own name (`Content-Disposition: attachment`),
and not to be kept on the way (`Cache-Control: private, no-store`).

`serve` is then what the browser of a user asks, and three things follow. It must be
reachable by that browser, itself or behind a proxy that hands it what begins with
the base. The cookie is sent by a browser only to the host that set it — the port
does not matter — so `serve` must answer under that host. And a session cookie goes
over HTTPS: `tls`, or the proxy's.

Nothing is ever listed: neither the keys nor the files of a route.

### Virtual servers

With `hosts`, the domain a request is for says what it is answered with. Each domain
is a virtual server with three kinds of paths, and a path is of one kind only:

```json
"hosts": {
  "www.example.com": {
    "cert": "certs/www.example.com.pem",
    "key":  "certs/www.example.com.key",
    "urls":   {"base": "/files/", "table": "site_urls"},
    "static": {
      "/":         {"location": "s3://web/site.blob",
                    "default_document": ["index.html"],
                    "remove_extensions": [".html"]},
      "/download": {"location": "s3://web/download.blob"}
    },
    "router": {
      "/api":  "http://127.0.0.1:3000/internal",
      "/form": {"to": "http://127.0.0.1:3001", "methods": ["POST"]}
    }
  },
  "*": {"static": {"/": {"location": "s3://web/default.blob"}}}
}
```

| Field | What it is |
|---|---|
| `static` | Paths read from a blob. Each is what a route is — `location`, its copies, `source_original` — and here it may be `/`, all of the domain. |
| `default_document` | Of a static path: what is served for a folder, `/` and `/folder/`. A folder asked for without its last slash is sent to ask with it. |
| `remove_extensions` | Of a static path: the endings a path may leave out. With `.html`, `/about` finds `about.html`. |
| `router` | Paths handed to another server: where to, or `{"to", "methods"}` to hand over only some methods. |
| `urls` | [Addresses made up by an application](#addresses-made-up-by-an-application), of this domain: its `base` and, when they are not those of the `urls` of the cluster, its `table` and `columns`. The database is that of the cluster's `urls`, which then needs no `base` of its own. The file an address stands for is looked for among the static paths of the domain. |
| `cert`, `key` | The certificate of the domain and its key, PEM files. |

Of two paths one inside the other, the inner one answers. `*` is the server of every
domain that has none; without it, and without `routes`, such a domain gets a 404. A
cluster may have `routes`, `hosts` or both: the routes answer the domains that are
none of the hosts.

What is under `/api` above is asked of the other server with `/internal` in its
place — `/api/login?page=2` as `/internal/login?page=2` — with its method, query,
headers, cookies and body as they came, and with `X-Forwarded-For`,
`X-Forwarded-Host` and `X-Forwarded-Proto` said anew. Paths are changed by what they
begin with and nothing else: there are no patterns. A server that does not answer is
a 502. [Tokens](#tokens) are for static paths only: what is handed over is the other
server's to let in or not.

The blob of a static path is known to the index, to the queries, to `report` and to
the `routes` of a token as `//domain/path`: `//www.example.com/download`, and
`//www.example.com` for `/`.

The certificate is chosen by the domain a connection is for, before any request is
read: that of the domain, else that of `*`, else the `tls` of the cluster. Something
else issues and renews them; `serve` reads the files, and reads them again when they
change — they are looked at every ten seconds — keeping the one it had while a new
one cannot be read. Whether `serve` listens over HTTPS at all is settled when it
starts, by there being any certificate.

The certificates may also be a folder of PKCS#12 files, `"certs": "certs"` in the
cluster file, that something else issues, renews and leaves there. Nothing says
which certificate is for which domain: each one says the domains it is for. A
certificate that names the domain goes before one for all of its kind
(`*.example.com`, which is for one more part and no more), one that is in its time
before one that is not, and of those left the one good for longer — so a renewed
certificate is taken as soon as its file is there. The certificate of a domain in
`hosts` goes before the folder, and the folder before `*` and `tls`. The folder is
looked at every ten seconds and read again, all of it, when a `.pfx` or `.p12` file
changes, comes or goes; one that cannot be opened then leaves those there were in
use, and when `serve` starts it is an error.

A file `certs.json` in the folder says how its files are opened. It names the
environment variable that holds the password rather than the password:

```json
{
  "password_env": "CERTS_PFX_PASSWORD",
  "files": {"other.pfx": {"password_env_b64": "OTHER_PFX_PASSWORD"}}
}
```

The password is for every file of the folder, but for those `files` gives another.
It is given as `password`, `password_b64`, `password_env` or `password_env_b64`.
Without `certs.json`, the files are opened with no password.

This is not a web server to host the public with: no certificates are issued, there
is no port 80 nor redirection to HTTPS, no compression, no cache of what another
server answers, no balancing, no error pages, no limits on who asks or how often. It
serves blobs, with what little is needed around them.

### Routes and hosts in a database

`routes` and `hosts` may each be, instead of what is written in the file, a table of
keys and values of a SQLite or MySQL database that something else keeps:

```json
"routes": {"mysql": {"addr": "127.0.0.1:3306", "db": "app", "user": "reader",
                     "password_env": "APP_DB_PASSWORD"},
           "table": "cluster_routes", "k": "k", "v": "v"},
"hosts":  {"sqlite": "app.db", "table": "cluster_hosts", "k": "k", "v": "v"}
```

The key is the route, or the domain, and the value is text with the JSON that would
be written in the file for it: `{"location": "s3://web/data_2401.blob"}` for a route,
`{"static": {"/": {"location": "s3://web/site.blob"}}}` for a domain. The table is
only read, when a command starts and when `serve` is told to read the cluster again;
never while answering. A table that cannot be read, or a value that is not that
JSON, is an error: nothing is served half read.

### Reading the cluster again

```json
"reload": "/-/reload"
```

A `GET` or `POST` of that address, whatever the domain, makes `serve` read the
cluster file and its tables again without stopping. Routes and domains that are new
are indexed, those that left are forgotten, a blob that was replaced is indexed
again, and the answer says so line by line. A cluster that cannot be read changes
nothing: the answer is a 500 that says why, and what was being served goes on.

It is answered only to this machine, and not to a request a proxy on this machine
hands over (one that carries `X-Forwarded-For`, `Forwarded` or `X-Real-IP`): anybody
else is told there is no such address. With `tokens`, it takes one. `addr`, and
whether there are certificates at all, are taken only when `serve` starts.

## Queries


`list` and `find` write rows, `route;name;size;crc32;sha256`, in the order the files
are in their blobs. `find` takes a pattern where `*` stands for any run of characters
and `?` for one, matched against the whole name, folders included, in every route at
once, without telling the case of ASCII letters:

```
mskblob-cluster find cluster.json "*invoice-0042*"
mskblob-cluster get  cluster.json /data/2401/a/b.pdf b.pdf
```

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

## License

The one of [mskblob](https://github.com/pablo-botella/mskblob).
