import { bytesToBase64 } from "./_base64.js";
import { formatTimestamp } from "./_format.js";
import { parseTtlSeconds } from "./_sqlite.js";

/** TTL 入力（秒）を bigint に変換します。不正な値は null を返します。 */
export function parseTtlInput(raw: string): bigint | null {
  const trimmed = raw.trim();
  if (trimmed === "") {
    return 0n;
  }
  if (!/^\d+$/u.test(trimmed)) {
    return null;
  }

  return parseTtlSeconds(trimmed);
}

/** リース TTL 入力（秒）を bigint に変換します。1 未満や不正な値は null を返します。 */
export function parseLeaseTtlInput(raw: string): bigint | null {
  const value = parseTtlInput(raw);

  return value === null || value < 1n ? null : value;
}

export interface DecodedKvValue {
  readonly text: string;
  readonly binary: boolean;
}

/** KV のバイト値を UTF-8 テキストとしてデコードし、非 UTF-8 なら Base64 で返します。 */
export function decodeKvValue(bytes: Uint8Array): DecodedKvValue {
  try {
    return {
      text: new TextDecoder("utf-8", { fatal: true }).decode(bytes),
      binary: false,
    };
  } catch {
    return {
      text: bytesToBase64(bytes),
      binary: true,
    };
  }
}

/** 有効期限文字列を表示用に整形します。空の場合は無期限と表示します。 */
export function formatExpiry(expiresAt: string): string {
  return expiresAt.trim() === "" ? "無期限" : formatTimestamp(expiresAt);
}
