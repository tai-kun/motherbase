const DESTRUCTIVE_STATEMENTS = new Set([
  "ALTER",
  "ANALYZE",
  "ATTACH",
  "CREATE",
  "DELETE",
  "DETACH",
  "DROP",
  "PRAGMA",
  "REINDEX",
  "REPLACE",
  "TRUNCATE",
  "UPDATE",
  "VACUUM",
]);

const WITH_MAIN_STATEMENTS = new Set(["SELECT", "INSERT", "UPDATE", "DELETE", "REPLACE"]);

function skipQuoted(sql: string, start: number, quote: string): number {
  let index = start + 1;
  while (index < sql.length) {
    if (sql[index] === quote) {
      if (sql[index + 1] === quote) {
        index += 2;
        continue;
      }

      return index + 1;
    }
    index += 1;
  }

  return sql.length;
}

function tokenizeSql(sql: string): string[] {
  const tokens: string[] = [];
  let index = 0;
  while (index < sql.length) {
    const char = sql[index];
    if (char === undefined) {
      break;
    }
    if (/\s/u.test(char)) {
      index += 1;
      continue;
    }
    if (char === "-" && sql[index + 1] === "-") {
      const newline = sql.indexOf("\n", index + 2);
      index = newline === -1 ? sql.length : newline + 1;
      continue;
    }
    if (char === "/" && sql[index + 1] === "*") {
      const end = sql.indexOf("*/", index + 2);
      index = end === -1 ? sql.length : end + 2;
      continue;
    }
    if (char === "'" || char === '"' || char === "`") {
      index = skipQuoted(sql, index, char);
      continue;
    }
    if (char === "(" || char === ")" || char === ";") {
      tokens.push(char);
      index += 1;
      continue;
    }
    if (char === "[") {
      const end = sql.indexOf("]", index + 1);
      index = end === -1 ? sql.length : end + 1;
      continue;
    }
    if (/[A-Za-z_]/u.test(char)) {
      let end = index + 1;
      while (end < sql.length) {
        const next = sql[end];
        if (next === undefined || !/[A-Za-z0-9_$]/u.test(next)) {
          break;
        }
        end += 1;
      }
      tokens.push(sql.slice(index, end).toUpperCase());
      index = end;
      continue;
    }
    index += 1;
  }

  return tokens;
}

function quoteIdentifier(name: string): string {
  return `"${name.replaceAll('"', '""')}"`;
}

/** テーブル全体を確認するための SELECT 文を組み立てます。 */
export function buildTablePreviewSql(tableName: string, limit = 200): string {
  const safeLimit = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : 200;

  return `SELECT * FROM ${quoteIdentifier(tableName)} LIMIT ${String(safeLimit)}`;
}

export interface SqlStatementInfo {
  readonly keyword: string;
  readonly destructive: boolean;
}

function hasInsertOrReplace(tokens: readonly string[], start: number): boolean {
  for (let index = start + 1; index < tokens.length - 1; index += 1) {
    if (tokens[index] === "OR" && tokens[index + 1] === "REPLACE") {
      return true;
    }
  }
  let onConflict = false;
  for (let index = start + 1; index < tokens.length - 1; index += 1) {
    if (tokens[index] === "ON" && tokens[index + 1] === "CONFLICT") {
      onConflict = true;
    }
    if (onConflict && tokens[index] === "DO" && tokens[index + 1] === "UPDATE") {
      return true;
    }
  }

  return false;
}

function findWithMainStatement(tokens: readonly string[], withIndex: number): number {
  let depth = 0;
  for (let index = withIndex + 1; index < tokens.length; index += 1) {
    const token = tokens[index];
    if (token === "(") {
      depth += 1;
      continue;
    }
    if (token === ")") {
      depth = Math.max(0, depth - 1);
      continue;
    }
    if (depth === 0 && token !== undefined && WITH_MAIN_STATEMENTS.has(token)) {
      return index;
    }
  }

  return -1;
}

function isDestructiveAt(tokens: readonly string[], index: number): boolean {
  const statement = tokens[index];
  if (statement === undefined) {
    return false;
  }
  if (statement === "WITH") {
    const mainIndex = findWithMainStatement(tokens, index);

    return mainIndex >= 0 && isDestructiveAt(tokens, mainIndex);
  }
  if (statement === "EXPLAIN") {
    let next = index + 1;
    if (tokens[next] === "QUERY") {
      next += 1;
    }
    if (tokens[next] === "PLAN") {
      next += 1;
    }

    return isDestructiveAt(tokens, next);
  }
  if (statement === "INSERT") {
    return hasInsertOrReplace(tokens, index);
  }

  return DESTRUCTIVE_STATEMENTS.has(statement);
}

function splitStatements(tokens: readonly string[]): string[][] {
  const statements: string[][] = [];
  let current: string[] = [];
  for (const token of tokens) {
    if (token === ";") {
      if (current.length > 0) {
        statements.push(current);
        current = [];
      }
      continue;
    }
    current.push(token);
  }
  if (current.length > 0) {
    statements.push(current);
  }

  return statements;
}

/** SQL のステートメント種別から破壊的操作かどうかを判定します。 */
export function classifySql(sql: string): SqlStatementInfo {
  const statements = splitStatements(tokenizeSql(sql));
  let firstKeyword = "";

  for (const statementTokens of statements) {
    const keywordIndex = statementTokens.findIndex((token) => token !== "(" && token !== ")");
    if (keywordIndex < 0) {
      continue;
    }
    const keyword = statementTokens[keywordIndex] ?? "";
    if (firstKeyword === "") {
      firstKeyword = keyword;
    }
    if (isDestructiveAt(statementTokens, keywordIndex)) {
      return {
        keyword,
        destructive: true,
      };
    }
  }

  return {
    keyword: firstKeyword,
    destructive: false,
  };
}

/** クエリ結果の JSON 行配列を安全に表示用セル文字列の配列へ変換します。 */
export function parseQueryRows(rowsJson: readonly string[]): string[][] {
  return rowsJson.map((row) => {
    try {
      const parsed: unknown = JSON.parse(row);
      if (Array.isArray(parsed)) {
        return parsed.map((item: unknown): string => formatCell(item));
      }

      return [formatCell(parsed)];
    } catch {
      return [row];
    }
  });
}

function formatCell(value: unknown): string {
  if (value === null || value === undefined) {
    return "NULL";
  }
  if (typeof value === "string") {
    return value;
  }
  if (typeof value === "number" || typeof value === "boolean" || typeof value === "bigint") {
    return String(value);
  }

  try {
    const serialized = JSON.stringify(value);

    return serialized === undefined ? String(value) : serialized;
  } catch {
    return String(value);
  }
}

/** Exec の結果を日本語のサマリーに整形します。 */
export function formatExecSummary(rowsAffected: bigint, lastInsertId: bigint): string {
  if (lastInsertId > 0n) {
    return `影響を受けた行: ${rowsAffected.toString()} / 最終挿入 ID: ${lastInsertId.toString()}`;
  }

  return `影響を受けた行: ${rowsAffected.toString()}`;
}

/** TTL 秒数の入力値を bigint に変換します。不正な値は 0 になります。 */
export function parseTtlSeconds(raw: string): bigint {
  const trimmed = raw.trim();
  if (!/^\d+$/u.test(trimmed)) {
    return 0n;
  }

  return BigInt(trimmed);
}
