---
mkskill:
  pos: 40
---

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
