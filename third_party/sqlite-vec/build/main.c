#include "compat.h"
#include "sqlite-vec.c"

int sqlite3_extension_init(sqlite3 *db, char **pzErrMsg, const sqlite3_api_routines *pApi) {
  return sqlite3_vec_init(db, pzErrMsg, pApi);
}
