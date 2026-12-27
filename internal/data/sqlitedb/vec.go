package sqlitedb

import (
	"github.com/ncruces/go-sqlite3"

	"github.com/tai-kun/motherbase/third_party/sqlite-vec/vec0"
)

func init() {
	sqlite3.AutoExtension(registerSQLiteVec)
}

func registerSQLiteVec(db *sqlite3.Conn) error {
	return db.ExtensionInit(vec0.New, vec0.DylinkInfo)
}
