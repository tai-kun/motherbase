import assert from "node:assert/strict";
import { rmSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test, describe } from "node:test";

import {
  runGoLicenseCheck,
  findLicenseViolations,
  isAllowedLicenseExpression,
} from "../check-licenses.mjs";
import { assertCliHelp } from "./_cli-help.mjs";

void describe("isAllowedLicenseExpression", () => {
  void test("許可リストの単一ライセンスを受け付ける", () => {
    assert.strictEqual(isAllowedLicenseExpression("MIT"), true);
    assert.strictEqual(isAllowedLicenseExpression("Apache-2.0"), true);
    assert.strictEqual(isAllowedLicenseExpression("MPL-2.0"), true);
  });

  void test("OR 式はいずれかが許可リストにあれば受け付ける", () => {
    assert.strictEqual(isAllowedLicenseExpression("(MIT OR GPL-3.0-only)"), true);
    assert.strictEqual(isAllowedLicenseExpression("(GPL-3.0-only OR AGPL-3.0-only)"), false);
  });

  void test("AND 式はすべて許可リストにある場合のみ受け付ける", () => {
    assert.strictEqual(isAllowedLicenseExpression("(MIT AND BSD-3-Clause)"), true);
    assert.strictEqual(isAllowedLicenseExpression("(MIT AND GPL-3.0-only)"), false);
  });

  void test("WITH 例外句のベースライセンスを判定する", () => {
    assert.strictEqual(isAllowedLicenseExpression("Apache-2.0 WITH LLVM-exception"), true);
    assert.strictEqual(
      isAllowedLicenseExpression("GPL-2.0-only WITH Classpath-exception-2.0"),
      false,
    );
  });

  void test("Unknown や空文字・非文字列を拒否する", () => {
    assert.strictEqual(isAllowedLicenseExpression("Unknown"), false);
    assert.strictEqual(isAllowedLicenseExpression(""), false);
    assert.strictEqual(isAllowedLicenseExpression(null), false);
  });
});

void describe("findLicenseViolations", () => {
  void test("許可リスト外のパッケージのみ抽出して名前順で返す", () => {
    const violations = findLicenseViolations({
      MIT: [
        {
          name: "ok-pkg",
          versions: ["1.0.0"],
        },
      ],
      "GPL-3.0-only": [
        {
          name: "z-pkg",
          versions: ["2.0.0"],
        },
        {
          name: "a-pkg",
          versions: ["1.2.3"],
        },
      ],
    });

    assert.deepStrictEqual(violations, [
      {
        name: "a-pkg",
        license: "GPL-3.0-only",
        versions: ["1.2.3"],
      },
      {
        name: "z-pkg",
        license: "GPL-3.0-only",
        versions: ["2.0.0"],
      },
    ]);
  });
});

void describe("runGoLicenseCheck", () => {
  void test("子プロセスの失敗終了と stderr を返す", (t) => {
    // Arrange
    const root = mkdtempSync(join(tmpdir(), "motherbase-check-licenses-"));
    t.after(() =>
      rmSync(root, {
        force: true,
        recursive: true,
      }),
    );
    const scriptPath = join(root, "failing-check.mjs");
    writeFileSync(
      scriptPath,
      `const args = process.argv.slice(2);
if (args.length !== 2 || args[0] !== "--root" || args[1] === "") {
  process.exit(2);
}
console.error(\`license violation for \${args[1]}\`);
process.exit(1);
`,
      "utf8",
    );

    // Act
    const result = runGoLicenseCheck({
      root,
      scriptPath,
    });

    // Assert
    assert.strictEqual(result.status, 1);
    assert.match(result.stderr, /license violation/u);
    assert.ok(result.stderr.includes(root));
  });
});

void describe("check-licenses CLI", () => {
  void test("--help が使い方を示して終了コード 0 で終わる", () => {
    assertCliHelp("check-licenses.mjs", [/check-go-licenses\.mjs/u]);
  });
});
