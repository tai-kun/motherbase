import { test, expect, describe } from "vite-plus/test";

import {
  base64ToBytes,
  bytesToBase64,
  base64UrlToBytes,
  bytesToBase64Url,
} from "../src/_base64.js";

void describe("base64 ヘルパー", () => {
  test("標準 Base64 の既知ベクターを変換する", () => {
    // Arrange
    const bytes = new Uint8Array([0x66, 0x6f, 0x6f, 0x62, 0x61, 0x72]);

    // Act
    const encoded = bytesToBase64(bytes);
    const decoded = base64ToBytes(encoded);

    // Assert
    expect(encoded).toBe("Zm9vYmFy");
    expect([...decoded]).toEqual([...bytes]);
    expect(bytesToBase64(new Uint8Array())).toBe("");
    expect(base64ToBytes("").length).toBe(0);
  });

  test("Base64URL はパディングなしで URL 安全な文字を使う", () => {
    // Arrange
    const bytes = new Uint8Array([0xfb, 0xff, 0xfe]);

    // Act
    const encoded = bytesToBase64Url(bytes);

    // Assert
    expect(encoded).toBe("-__-");
    expect(encoded).not.toContain("=");
    expect([...base64UrlToBytes(encoded)]).toEqual([...bytes]);
    expect(bytesToBase64Url(new Uint8Array())).toBe("");
  });

  test("長さの剰余が 2 と 3 の Base64URL を復元する", () => {
    // Arrange
    const oneByte = new Uint8Array([0xff]);
    const twoBytes = new Uint8Array([0xff, 0xee]);

    // Assert
    expect(bytesToBase64Url(oneByte)).toBe("_w");
    expect([...base64UrlToBytes("_w")]).toEqual([0xff]);
    expect(bytesToBase64Url(twoBytes)).toBe("_-4");
    expect([...base64UrlToBytes("_-4")]).toEqual([0xff, 0xee]);
  });

  test("チャンクをまたぐ大きなバイト列を往復変換する", () => {
    // Arrange
    const bytes = new Uint8Array(70_000);
    for (let index = 0; index < bytes.length; index += 1) {
      bytes[index] = index % 251;
    }

    // Act
    const encoded = bytesToBase64(bytes);
    const decoded = base64ToBytes(encoded);

    // Assert
    expect([...decoded]).toEqual([...bytes]);
  });
});
