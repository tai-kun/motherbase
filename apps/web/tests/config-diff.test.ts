import { create } from "@bufbuild/protobuf";
import { ConfigChangeSchema } from "@motherbase/api";
import { test, expect, describe } from "vite-plus/test";

import { diffTextOrEmpty, formatConfigChanges } from "../src/_config-diff.js";

void describe("formatConfigChanges", () => {
  test("変更一覧を表示用に整形する", () => {
    // Arrange
    const changes = [
      create(ConfigChangeSchema, {
        kind: "change",
        path: "workloads.web.memory",
        after: "512",
        before: "256",
        summary: "メモリ上限を変更",
      }),
      create(ConfigChangeSchema, {
        kind: "add",
        path: "",
        after: "new",
        before: "",
        summary: "  ",
      }),
    ];

    // Act
    const formatted = formatConfigChanges(changes);

    // Assert
    expect(formatted).toHaveLength(2);
    expect(formatted[0]).toMatchObject({
      kind: {
        tone: "warning",
        label: "変更",
      },
      path: "workloads.web.memory",
      after: "512",
      before: "256",
      summary: "メモリ上限を変更",
      hasAfter: true,
      hasBefore: true,
    });
    expect(formatted[1]).toMatchObject({
      kind: {
        tone: "success",
        label: "追加",
      },
      path: "—",
      after: "new",
      before: "",
      summary: "追加: —",
      hasAfter: true,
      hasBefore: false,
    });
  });
});

void describe("差分テキスト", () => {
  test("空の差分には代替メッセージを返す", () => {
    // Assert
    expect(diffTextOrEmpty("")).toBe("差分はありません。");
    expect(diffTextOrEmpty("  \n")).toBe("差分はありません。");
    expect(diffTextOrEmpty("--- a\n+++ b")).toBe("--- a\n+++ b");
  });
});
