#pragma once

#include "sqlite3ext.h"

static void mb_sqlite3_free(void *p) {
  sqlite3_free(p);
}

#define sqlite3_free mb_sqlite3_free
