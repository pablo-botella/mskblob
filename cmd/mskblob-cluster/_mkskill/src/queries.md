---
mkskill:
  pos: 60
---

## Queries


`list` and `find` write rows, `route;name;size;crc32;sha256`, in the order the files
are in their blobs. `find` takes a pattern where `*` stands for any run of characters
and `?` for one, matched against the whole name, folders included, in every route at
once, without telling the case of ASCII letters:

```
mskblob-cluster find cluster.json "*invoice-0042*"
mskblob-cluster get  cluster.json /data/2401/a/b.pdf b.pdf
```
