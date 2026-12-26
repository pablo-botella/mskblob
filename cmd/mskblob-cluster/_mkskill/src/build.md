---
mkskill:
  pos: 20
---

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
