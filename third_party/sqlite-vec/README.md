# sqlite-vec (vendored generated code)

This directory contains generated Go code derived from upstream
[`asg017/sqlite-vec`](https://github.com/asg017/sqlite-vec) `v0.1.9`
(commit `e9f598abfa0c06b328d8fe5da9c3760cce74be10`, build date
`2026-03-31T08:01:41Z+0000`), translated from WebAssembly to Go with
`wasm2go` and `libc-gen`:

- `vec0/vec0.go`
- `vec0/libc.go`

The embedded version metadata in `vec0/vec0.go` (`Version: v0.1.9`,
`Commit: e9f598abfa0c06b328d8fe5da9c3760cce74be10`) and the generated-code
headers were used to verify provenance. The two generated files were copied
from `github.com/luist18/sqlite-vec-go` `v0.1.0-alpha.1`
(`internal/vec0/vec0.go` and `internal/vec0/libc.go`), which carried no
license files. No hand-written wrapper code from that module is copied.
MotherBase registers the extension directly in
`internal/data/sqlitedb/vec.go` using `ncruces/go-sqlite3`'s
`sqlite3.AutoExtension` and `sqlite3.ExtensionInit`.

Upstream `sqlite-vec` is dual-licensed under MIT OR Apache-2.0. The upstream
license texts for `v0.1.9` are reproduced verbatim in `LICENSE-MIT` and
`LICENSE-APACHE` (checked against
`https://raw.githubusercontent.com/asg017/sqlite-vec/v0.1.9/LICENSE-MIT` and
`LICENSE-APACHE`). See `NOTICE` for attribution and `SQLITE-NOTICE.md` for
the SQLite amalgamation public-domain note.

Residual provenance note: the original wrapper module's build scripts fetched
upstream archives without checksum verification. The generated files are
vendored here to avoid depending on that module; this file records the
concrete provenance available from the generated artifacts and upstream tag.
