---
mkskill:
  pos: 95
  in: readme
---

## Running the tests

```
go generate ./...     # first, on a fresh clone
go vet ./...
go test ./...
```

`go generate` goes first because `test/golden` compares every generated document
with its sources, and one of them — the project-local Claude skill, under
`.claude/` — is not kept in git: a fresh clone does not have it until it is
generated. Run again after editing anything under `_mkskill/`; the release
workflow refuses a tag whose committed documents are stale.

`go test -short ./...` skips the one test that writes a large blob (about 250 MiB
of temporary files).

`cmd/mskblob-cluster` is a module of its own and is not reached by the commands above:
its tests run from its folder, `cd cmd/mskblob-cluster && go test .`, and take a C
compiler in the `PATH`, since it is built with cgo.

The C and Harbour readers have no automated tests.
 `capi/test_hbmskblob.prg` is a
program to build with `hbmk2` and run against a blob; see
[`capi/README.md`](capi/README.md).

---

