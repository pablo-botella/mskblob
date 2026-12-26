---
mkskill:
  pos: 10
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
