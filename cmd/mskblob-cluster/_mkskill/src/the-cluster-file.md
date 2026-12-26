---
mkskill:
  pos: 30
---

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
