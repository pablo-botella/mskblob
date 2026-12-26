---
mkskill:
  pos: 50
---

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
