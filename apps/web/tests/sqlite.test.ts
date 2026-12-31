import { test, expect, describe } from "vite-plus/test";

import {
  classifySql,
  parseQueryRows,
  parseTtlSeconds,
  formatExecSummary,
  buildTablePreviewSql,
} from "../src/_sqlite.js";

void describe("SQL ヘルパー", () => {
  test("テーブルプレビュー SQL を組み立てる", () => {
    // Assert
    expect(buildTablePreviewSql("users")).toBe('SELECT * FROM "users" LIMIT 200');
    expect(buildTablePreviewSql("users", 25)).toBe('SELECT * FROM "users" LIMIT 25');
    expect(buildTablePreviewSql("users", 0)).toBe('SELECT * FROM "users" LIMIT 200');
    expect(buildTablePreviewSql("users", Number.NaN)).toBe('SELECT * FROM "users" LIMIT 200');
    expect(buildTablePreviewSql('weird"name')).toBe('SELECT * FROM "weird""name" LIMIT 200');
  });

  test.for([
    {
      sql: "SELECT 1",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "  insert into x values (1)",
      keyword: "INSERT",
      destructive: false,
    },
    {
      sql: "UPDATE users SET a = 1",
      keyword: "UPDATE",
      destructive: true,
    },
    {
      sql: "delete from users where id = 1",
      keyword: "DELETE",
      destructive: true,
    },
    {
      sql: "DROP TABLE users",
      keyword: "DROP",
      destructive: true,
    },
    {
      sql: "ALTER TABLE users ADD COLUMN x",
      keyword: "ALTER",
      destructive: true,
    },
    {
      sql: "TRUNCATE users",
      keyword: "TRUNCATE",
      destructive: true,
    },
    {
      sql: "REPLACE INTO users VALUES (1)",
      keyword: "REPLACE",
      destructive: true,
    },
    {
      sql: "INSERT OR REPLACE INTO users VALUES (1)",
      keyword: "INSERT",
      destructive: true,
    },
    {
      sql: "WITH cte AS (SELECT 1) DELETE FROM users",
      keyword: "WITH",
      destructive: true,
    },
    {
      sql: "WITH cte AS (SELECT 1) UPDATE users SET a = 1",
      keyword: "WITH",
      destructive: true,
    },
    {
      sql: "WITH cte AS (SELECT 1) INSERT OR REPLACE INTO users VALUES (1)",
      keyword: "WITH",
      destructive: true,
    },
    {
      sql: "/* leading */ with x as (select 1) delete from users",
      keyword: "WITH",
      destructive: true,
    },
    {
      sql: "-- leading\nwith x as (select 1) update users set a = 1",
      keyword: "WITH",
      destructive: true,
    },
    {
      sql: "EXPLAIN DELETE FROM users",
      keyword: "EXPLAIN",
      destructive: true,
    },
    {
      sql: "ATTACH DATABASE 'x.db' AS x",
      keyword: "ATTACH",
      destructive: true,
    },
    {
      sql: "PRAGMA writable_schema = ON",
      keyword: "PRAGMA",
      destructive: true,
    },
    {
      sql: "CREATE TABLE t (id)",
      keyword: "CREATE",
      destructive: true,
    },
    {
      sql: "SELECT 'DELETE FROM users'",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: 'SELECT "delete" FROM users',
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "SELECT replace('a', 'b', 'c')",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "SELECT * FROM users WHERE replace(name, 'a', 'b') = 'x'",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "WITH cte AS (SELECT replace('a', 'b', 'c')) SELECT * FROM cte",
      keyword: "WITH",
      destructive: false,
    },
    {
      sql: "INSERT INTO users SELECT replace(name, 'a', 'b') FROM users",
      keyword: "INSERT",
      destructive: false,
    },
    {
      sql: "INSERT INTO users VALUES (1) ON CONFLICT(id) DO UPDATE SET name = 'x'",
      keyword: "INSERT",
      destructive: true,
    },
    {
      sql: "WITH cte AS (SELECT 1) INSERT INTO users VALUES (1)",
      keyword: "WITH",
      destructive: false,
    },
    {
      sql: "EXPLAIN SELECT replace('a', 'b', 'c')",
      keyword: "EXPLAIN",
      destructive: false,
    },
    {
      sql: "EXPLAIN QUERY PLAN DELETE FROM users",
      keyword: "EXPLAIN",
      destructive: true,
    },
    {
      sql: "ANALYZE",
      keyword: "ANALYZE",
      destructive: true,
    },
    {
      sql: "-- comment\nDELETE FROM users",
      keyword: "DELETE",
      destructive: true,
    },
    {
      sql: "/* block */ UPDATE users SET a = 1",
      keyword: "UPDATE",
      destructive: true,
    },
    {
      sql: "/* multi\nline */ SELECT 1",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "/* unterminated",
      keyword: "",
      destructive: false,
    },
    {
      sql: "-- only comment",
      keyword: "",
      destructive: false,
    },
    {
      sql: "",
      keyword: "",
      destructive: false,
    },
    {
      sql: "SELECT 1; DROP TABLE users;",
      keyword: "DROP",
      destructive: true,
    },
    {
      sql: "SELECT 1; DELETE FROM items;",
      keyword: "DELETE",
      destructive: true,
    },
    {
      sql: "SELECT 1; UPDATE items SET a = 1;",
      keyword: "UPDATE",
      destructive: true,
    },
    {
      sql: "SELECT 1; INSERT INTO items VALUES (1) ON CONFLICT(id) DO UPDATE SET a = 1;",
      keyword: "INSERT",
      destructive: true,
    },
    {
      sql: "SELECT 1; SELECT 2;",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "SELECT 1; ; ;",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "SELECT 1; (DELETE FROM items);",
      keyword: "DELETE",
      destructive: true,
    },
    {
      sql: "SELECT 1; -- comment\nDROP TABLE users",
      keyword: "DROP",
      destructive: true,
    },
    {
      sql: "SELECT '; DROP TABLE users;'",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: 'SELECT "; DROP TABLE users;"',
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "SELECT 1 -- ; DROP TABLE users",
      keyword: "SELECT",
      destructive: false,
    },
    {
      sql: "SELECT 1 /* ; DROP TABLE users */",
      keyword: "SELECT",
      destructive: false,
    },
  ])("$sql -> $keyword", ({ sql, keyword, destructive }) => {
    // Act / Assert
    expect(classifySql(sql)).toEqual({
      keyword,
      destructive,
    });
  });
});

void describe("クエリ結果の変換", () => {
  test("行 JSON を表示用セル文字列に変換する", () => {
    // Arrange
    const rows = ['[1,"a",null,true]', '[10,false,{"a":1}]', '{"nested":1}', "42", "not-json"];

    // Act
    const parsed = parseQueryRows(rows);

    // Assert
    expect(parsed).toEqual([
      ["1", "a", "NULL", "true"],
      ["10", "false", '{"a":1}'],
      ['{"nested":1}'],
      ["42"],
      ["not-json"],
    ]);
  });

  test("formatExecSummary は最終挿入 ID の有無で文言を変える", () => {
    // Assert
    expect(formatExecSummary(3n, 0n)).toBe("影響を受けた行: 3");
    expect(formatExecSummary(1n, 42n)).toBe("影響を受けた行: 1 / 最終挿入 ID: 42");
  });

  test("parseTtlSeconds は正の整数だけを bigint にする", () => {
    // Assert
    expect(parseTtlSeconds("60")).toBe(60n);
    expect(parseTtlSeconds(" 0 ")).toBe(0n);
    expect(parseTtlSeconds("")).toBe(0n);
    expect(parseTtlSeconds("-1")).toBe(0n);
    expect(parseTtlSeconds("1.5")).toBe(0n);
    expect(parseTtlSeconds("abc")).toBe(0n);
  });
});
