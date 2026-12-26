# SQLite public-domain note

Upstream `sqlite-vec` v0.1.9 builds against the SQLite amalgamation
(sqlite-amalgamation-3450300, SQLite 3.45.3). SQLite's own copyright page
states that SQLite is in the public domain:
<https://www.sqlite.org/copyright.html>.

The generated Go files in `vec0/` include SQLite extension interface calls;
SQLite itself is provided by the `github.com/ncruces/go-sqlite3` /
`github.com/ncruces/go-sqlite3-wasm/v6` dependencies listed in
`../licenses/go-modules.txt`.
