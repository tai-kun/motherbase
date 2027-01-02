import { FastUtf8 } from "fast-utf8";

/** バイト列を標準 Base64 文字列に変換します。 */
export function bytesToBase64(bytes: Uint8Array): string {
  let binary = "";
  const chunkSize = 0x80_00;
  for (let index = 0; index < bytes.length; index += chunkSize) {
    const chunk = bytes.subarray(index, index + chunkSize);
    binary += String.fromCharCode(...chunk);
  }

  return globalThis.btoa(binary);
}

/** 標準 Base64 文字列をバイト列に変換します。 */
export function base64ToBytes(value: string): Uint8Array {
  const binary = globalThis.atob(value);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }

  return bytes;
}

/** バイト列をパディングなしの Base64URL 文字列に変換します。 */
export function bytesToBase64Url(bytes: Uint8Array): string {
  return bytesToBase64(bytes).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/u, "");
}

/** Base64URL 文字列をバイト列に変換します。 */
export function base64UrlToBytes(value: string): Uint8Array {
  const base64 = value.replaceAll("-", "+").replaceAll("_", "/");
  const remainder = base64.length % 4;
  const padded = remainder === 0 ? base64 : `${base64}${"=".repeat(4 - remainder)}`;

  return base64ToBytes(padded);
}

const utf8 = new FastUtf8({ strict: true });

/** UTF-8 テキストをバイト列に変換します。 */
export function textToBytes(value: string): Uint8Array {
  return utf8.encode(value);
}

/** バイト列を厳密な UTF-8 テキストとしてデコードします。 */
export function decodeUtf8Strict(bytes: Uint8Array): string {
  return utf8.decode(bytes);
}
