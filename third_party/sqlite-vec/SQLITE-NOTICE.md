# SQLite public-domain note

The sqlite-vec v0.1.9 amalgamation is compiled against the SQLite 3.45.3
`sqlite3ext.h` header from the official SQLite 3.45.3 amalgamation release
(`sqlite-amalgamation-3450300.zip`). SQLite's own copyright page states that
SQLite is in the public domain:
<https://www.sqlite.org/copyright.html>.

The SQLite runtime itself is provided by the
`github.com/ncruces/go-sqlite3-wasm/v6` build of the
`github.com/ncruces/go-sqlite3` dependency listed in
`../licenses/go-modules.txt`; that module carries its own MIT-0 license for
the translation and preserves SQLite's public-domain terms.
