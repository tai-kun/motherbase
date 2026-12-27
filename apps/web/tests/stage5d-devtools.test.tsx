import { spawnSync } from "node:child_process";
import { rmSync, existsSync, mkdtempSync, readdirSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

import { test, expect, describe } from "vite-plus/test";

const testsDir = import.meta.dirname;
const webDir = resolve(testsDir, "..");
const indexSource = readFileSync(resolve(webDir, "src", "index.tsx"), "utf8");

const PROD_BUNDLE_MARKERS = [
  "TanStack Devtools",
  "TanStackDevtools",
  "tanstack-devtools",
  "solid-devtools",
] as const;

void describe("Stage 5d: 開発者ツールの dev ビルド限定組み込み（solid-devtools）", () => {
  test("index.tsx は import.meta.env.DEV ガード内でのみ Devtools を描画する", () => {
    // Assert
    expect(indexSource.includes("@tanstack/solid-devtools"), "solid-devtools の import").toBe(true);

    // Devtools を参照する行は import 行か、ガードと同じ行のみを許す
    const usageLines = indexSource
      .split("\n")
      .filter((line) => line.includes("Devtools") && !line.trimStart().startsWith("import"));
    expect(usageLines.length, "Devtools を描画する行の存在").toBeGreaterThanOrEqual(1);
    for (const line of usageLines) {
      expect(
        line.includes("import.meta.env.DEV"),
        `Devtools の描画が import.meta.env.DEV ガード外にある: ${line.trim()}`,
      ).toBe(true);
    }
  });

  test(
    "本番ビルドの成果物に Devtools のコードが含まれない",
    // テスト内で vite build を実行する決定論的処理であり、machine 負荷（Go race テスト等の並行実行）下では
    // 通常 2.7〜3.3 秒が規定の 5 秒を超えることがあるため、時間的余裕だけを与える（retry はしない）。
    { timeout: 60_000 },
    () => {
      // Arrange
      const outDir = mkdtempSync(join(tmpdir(), "stage5d-bundle-"));
      try {
        const viteBin = resolve(webDir, "node_modules", ".bin", "vite");
        expect(existsSync(viteBin), "vite CLI").toBe(true);
        const result = spawnSync(viteBin, ["build", "--outDir", outDir, "--emptyOutDir"], {
          cwd: webDir,
          encoding: "utf8",
        });

        // Act / Assert
        expect(result.status, `ビルド失敗: ${result.stderr}`).toBe(0);
        const assetsDir = join(outDir, "assets");
        const files = [
          join(outDir, "index.html"),
          ...readdirSync(assetsDir).map((name) => join(assetsDir, name)),
        ];
        expect(files.length, "成果物の存在").toBeGreaterThan(1);
        for (const file of files) {
          const content = readFileSync(file, "utf8");
          for (const marker of PROD_BUNDLE_MARKERS) {
            expect(content.includes(marker), `${file} に Devtools の痕跡: ${marker}`).toBe(false);
          }
        }
      } finally {
        rmSync(outDir, {
          force: true,
          recursive: true,
        });
      }
    },
  );
});
