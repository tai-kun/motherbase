# sqlite-vec (vendored generated code)

This directory contains Go code generated directly from the official
[`asg017/sqlite-vec`](https://github.com/asg017/sqlite-vec) `v0.1.9` release
amalgamation (commit `e9f598abfa0c06b328d8fe5da9c3760cce74be10`, build date
`2026-03-31T08:01:41Z+0000`), translated from WebAssembly to Go with
`wasm2go` `v0.4.25` and `libc-gen` `v0.4.25`:

- `vec0/vec0.go`
- `vec0/libc.go`

The build harness in `build/` (`main.c`, `compat.h`) is authored by MotherBase.
It compiles the upstream `sqlite-vec.c` against the official SQLite `3.45.3`
`sqlite3ext.h` header and exports `sqlite3_extension_init`. The translation is
consumed by `internal/data/sqlitedb/vec.go` through `ncruces/go-sqlite3`'s
`sqlite3.AutoExtension` and `sqlite3.ExtensionInit`.

Upstream `sqlite-vec` is dual-licensed under MIT OR Apache-2.0. The upstream
license texts for `v0.1.9` are reproduced verbatim in `LICENSE-MIT` and
`LICENSE-APACHE`. See `NOTICE` for attribution, `SQLITE-NOTICE.md` for the
SQLite public-domain note, and `PROVENANCE.json` for the machine-checked
version, commit, source artifact URLs/checksums, toolchain versions, and
SHA-256 digests of every vendored source and generated file.

The provenance manifest and all license documents in this repository are
verified offline by `scripts/check-third-party-licenses.mjs`, invoked from
`scripts/check-licenses.mjs`. Updating `vec0/` requires updating
`PROVENANCE.json` and the license texts together; missing, unlisted, or
mismatched files fail the license gate.
