import assert from "node:assert/strict";
import { rmSync, mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { test, describe } from "node:test";

import {
  runCli,
  checkConsistency,
  getReleaseBlockers,
  validateStackStatus,
  validateRequirementsLedger,
} from "../check-requirements.mjs";

function withTempRoot(setup, run) {
  const root = mkdtempSync(join(tmpdir(), "check-requirements-test-"));

  try {
    setup(root);

    return run(root);
  } finally {
    rmSync(root, {
      force: true,
      recursive: true,
    });
  }
}

function writeFile(root, relativePath, content) {
  const path = join(root, relativePath);

  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, content);
}

function baseRequirement(overrides = {}) {
  return {
    approval_required: false,
    evidence: ["mise run test"],
    files: ["internal/a.go"],
    id: "M1-01",
    notes: "テスト用要件",
    release_blocking: true,
    status: "implemented",
    summary: "テスト用の要件サマリー",
    tests: ["internal/a_test.go"],
    title: "テスト要件",
    ...overrides,
  };
}

function baseStackEntry(overrides = {}) {
  return {
    approval_required: false,
    dependency: "example.com/mod",
    import_evidence: "internal/a.go",
    name: "example-mod",
    notes: "テスト用スタック",
    required: true,
    status: "implemented",
    ...overrides,
  };
}

function writeMinimalProject(
  root,
  { stack = [baseStackEntry()], requirements = [baseRequirement()] } = {},
) {
  writeFile(root, "internal/a.go", 'package internal\n\nimport _ "example.com/mod"\n');
  writeFile(root, "internal/a_test.go", "package internal\n");
  writeFile(
    root,
    "go.mod",
    "module example.com/test\n\ngo 1.27.0\n\nrequire example.com/mod v1.0.0\n",
  );
  writeFile(root, "package.json", '{"name":"test","private":true}\n');
  writeFile(root, "apps/web/package.json", '{"name":"web","private":true}\n');
  writeFile(
    root,
    "docs/requirements.json",
    JSON.stringify(
      {
        version: 1,
        milestone: "M1",
        requirements,
      },
      null,
      2,
    ),
  );
  writeFile(
    root,
    "docs/stack-status.json",
    JSON.stringify(
      {
        stack,
        version: 1,
      },
      null,
      2,
    ),
  );
}

function createOutput() {
  let content = "";

  return {
    get content() {
      return content;
    },
    write(chunk) {
      content += chunk;
    },
  };
}

void describe("validateRequirementsLedger", () => {
  void test("有効な要件台帳を受け入れ、状態ごとの件数を返す", () => {
    // Arrange
    const root = mkdtempSync(join(tmpdir(), "check-requirements-test-"));

    try {
      writeFile(root, "internal/a.go", "package internal\n");
      writeFile(root, "internal/a_test.go", "package internal\n");

      // Act
      const result = validateRequirementsLedger({ requirements: [baseRequirement()] }, root);

      // Assert
      assert.deepStrictEqual(result.counts, {
        blocked: 0,
        partial: 0,
        planned: 0,
        implemented: 1,
      });
      assert.strictEqual(result.requirements.length, 1);
    } finally {
      rmSync(root, {
        force: true,
        recursive: true,
      });
    }
  });

  void test("存在しない実装ファイルで失敗する", () => {
    withTempRoot(
      (root) => {
        writeFile(root, "internal/a_test.go", "package internal\n");
      },
      (root) => {
        // Act + Assert
        assert.throws(
          () =>
            validateRequirementsLedger(
              { requirements: [baseRequirement({ files: ["internal/missing.go"] })] },
              root,
            ),
          (error) => error instanceof Error && error.message.includes("internal/missing.go"),
        );
      },
    );
  });

  void test("存在しないテストファイルで失敗する", () => {
    withTempRoot(
      (root) => {
        writeFile(root, "internal/a.go", "package internal\n");
      },
      (root) => {
        // Act + Assert
        assert.throws(
          () =>
            validateRequirementsLedger(
              { requirements: [baseRequirement({ tests: ["internal/missing_test.go"] })] },
              root,
            ),
          (error) => error instanceof Error && error.message.includes("internal/missing_test.go"),
        );
      },
    );
  });

  void test("重複した要件 ID で失敗する", () => {
    withTempRoot(
      (root) => {
        writeFile(root, "internal/a.go", "package internal\n");
        writeFile(root, "internal/a_test.go", "package internal\n");
      },
      (root) => {
        // Act + Assert
        assert.throws(
          () =>
            validateRequirementsLedger(
              {
                requirements: [baseRequirement(), baseRequirement({ title: "別の要件" })],
              },
              root,
            ),
          (error) => error instanceof Error && error.message.includes("重複"),
        );
      },
    );
  });

  void test("不正なステータスで失敗する", () => {
    withTempRoot(
      (root) => {
        writeFile(root, "internal/a.go", "package internal\n");
        writeFile(root, "internal/a_test.go", "package internal\n");
      },
      (root) => {
        // Act + Assert
        assert.throws(
          () =>
            validateRequirementsLedger(
              { requirements: [baseRequirement({ status: "done" })] },
              root,
            ),
          (error) =>
            error instanceof Error &&
            error.message.includes("status") &&
            error.message.includes("done"),
        );
      },
    );
  });

  void test("partial 要件に notes がなければ失敗する", () => {
    withTempRoot(
      (root) => {
        writeFile(root, "internal/a.go", "package internal\n");
        writeFile(root, "internal/a_test.go", "package internal\n");
      },
      (root) => {
        // Act + Assert
        assert.throws(
          () =>
            validateRequirementsLedger(
              {
                requirements: [
                  baseRequirement({
                    notes: "",
                    status: "partial",
                    approval_required: false,
                  }),
                ],
              },
              root,
            ),
          (error) => error instanceof Error && error.message.includes("notes"),
        );
      },
    );
  });
});

void describe("validateStackStatus", () => {
  void test("有効な技術スタック定義を受け入れる", () => {
    withTempRoot(writeMinimalProject, (root) => {
      // Act
      const result = validateStackStatus(
        {
          stack: [baseStackEntry()],
          version: 1,
        },
        root,
      );

      // Assert
      assert.strictEqual(result.entries.length, 1);
      assert.strictEqual(result.counts.implemented, 1);
    });
  });

  void test("implemented の依存が go.mod / package.json にない場合に失敗する", () => {
    withTempRoot(writeMinimalProject, (root) => {
      // Act + Assert
      assert.throws(
        () =>
          validateStackStatus(
            {
              stack: [baseStackEntry({ dependency: "example.com/missing" })],
              version: 1,
            },
            root,
          ),
        (error) =>
          error instanceof Error &&
          error.message.includes("example.com/missing") &&
          error.message.includes("見つかりません"),
      );
    });
  });

  void test("import_evidence が依存を参照しない場合に失敗する", () => {
    withTempRoot(
      (root) => {
        writeMinimalProject(root);
        writeFile(root, "internal/other.go", "package internal\n");
      },
      (root) => {
        // Act + Assert
        assert.throws(
          () =>
            validateStackStatus(
              {
                stack: [baseStackEntry({ import_evidence: "internal/other.go" })],
                version: 1,
              },
              root,
            ),
          (error) =>
            error instanceof Error &&
            error.message.includes("import_evidence") &&
            error.message.includes("example.com/mod"),
        );
      },
    );
  });

  void test("承認が必要なスタック項目をサマリーに列挙する", () => {
    withTempRoot(
      (root) => {
        writeMinimalProject(root, {
          stack: [
            baseStackEntry(),
            baseStackEntry({
              name: "pending-ui-lib",
              notes: "承認待ちの技術スタック",
              status: "not-adopted",
              dependency: "@example/not-installed",
              import_evidence: null,
              approval_required: true,
            }),
          ],
        });
      },
      (root) => {
        // Act
        const summary = checkConsistency(root);

        // Assert
        assert.strictEqual(summary.stackApprovals.length, 1);
        assert.strictEqual(summary.stackApprovals[0].name, "pending-ui-lib");
        assert.strictEqual(summary.stackApprovals[0].notes, "承認待ちの技術スタック");
      },
    );
  });

  void test("not-adopted の依存が実際に存在する場合に失敗する", () => {
    withTempRoot(writeMinimalProject, (root) => {
      // Act + Assert
      assert.throws(
        () =>
          validateStackStatus(
            {
              stack: [
                baseStackEntry({
                  status: "not-adopted",
                  import_evidence: null,
                }),
              ],
              version: 1,
            },
            root,
          ),
        (error) => error instanceof Error && error.message.includes("not-adopted"),
      );
    });
  });
});

void describe("release gate", () => {
  void test("未実装・partial・承認待ちの release_blocking 要件をブロッカーにする", () => {
    // Arrange
    const ledger = {
      requirements: [
        baseRequirement(),
        baseRequirement({
          id: "M1-02",
          notes: "未完了",
          status: "partial",
        }),
        baseRequirement({
          id: "M1-03",
          approval_required: true,
        }),
        baseRequirement({
          id: "M1-04",
          notes: "計画中",
          status: "planned",
          release_blocking: false,
        }),
      ],
    };

    // Act
    const blockers = getReleaseBlockers(ledger);

    // Assert
    assert.deepStrictEqual(
      blockers.map((blocker) => blocker.id),
      ["M1-02", "M1-03"],
    );
  });

  void test("stack-status の approval_required: true または required && not-adopted をブロッカーにする", () => {
    // Arrange
    const ledger = { requirements: [baseRequirement()] };
    const stackData = {
      entries: [
        baseStackEntry({
          name: "ok-lib",
          status: "implemented",
          required: true,
          approval_required: false,
        }),
        baseStackEntry({
          name: "needs-approval-lib",
          status: "implemented",
          required: false,
          approval_required: true,
        }),
        baseStackEntry({
          name: "missing-required-lib",
          status: "not-adopted",
          required: true,
          approval_required: false,
        }),
        baseStackEntry({
          name: "optional-not-adopted-lib",
          status: "not-adopted",
          required: false,
          approval_required: false,
        }),
      ],
    };

    // Act
    const blockers = getReleaseBlockers(ledger, stackData);

    // Assert
    assert.deepStrictEqual(
      blockers.map((blocker) => blocker.id),
      ["stack:needs-approval-lib", "stack:missing-required-lib"],
    );
  });

  void test("--release は stack-status のブロッカーがある場合も終了コード 1 を返す", () => {
    withTempRoot(
      (root) => {
        writeMinimalProject(root, {
          stack: [
            baseStackEntry(),
            baseStackEntry({
              name: "required-missing-pkg",
              notes: "必須スタック未導入",
              status: "not-adopted",
              required: true,
              dependency: "@example/missing-required",
              import_evidence: null,
              approval_required: false,
            }),
          ],
          requirements: [baseRequirement()],
        });
      },
      (root) => {
        // Arrange
        const stdout = createOutput();
        const stderr = createOutput();

        // Act
        const code = runCli(["--release"], {
          root,
          stderr,
          stdout,
        });

        // Assert
        assert.strictEqual(code, 1);
        assert.match(stderr.content, /不合格/);
        assert.match(stderr.content, /stack:required-missing-pkg/);
        assert.match(stderr.content, /必須スタック未導入/);
      },
    );
  });

  void test("validateStackStatus は packages/api/package.json の依存を検証対象に含める", () => {
    withTempRoot(
      (root) => {
        writeMinimalProject(root);
        writeFile(
          root,
          "packages/api/package.json",
          JSON.stringify(
            {
              name: "@motherbase/api",
              private: true,
              dependencies: {
                "@example/api-only-dep": "1.0.0",
              },
            },
            null,
            2,
          ),
        );
        writeFile(root, "packages/api/src/index.ts", 'import "@example/api-only-dep";\n');
      },
      (root) => {
        // Act
        const result = validateStackStatus(
          {
            stack: [
              baseStackEntry({
                name: "api-only-dep",
                dependency: "@example/api-only-dep",
                import_evidence: "packages/api/src/index.ts",
              }),
            ],
            version: 1,
          },
          root,
        );

        // Assert
        assert.strictEqual(result.entries.length, 1);
        assert.strictEqual(result.counts.implemented, 1);
      },
    );
  });

  void test("--release はブロッカーがある場合に終了コード 1 とブロッカーを出力する", () => {
    const root = mkdtempSync(join(tmpdir(), "check-requirements-test-"));

    try {
      // Arrange
      writeMinimalProject(root, {
        requirements: [
          baseRequirement(),
          baseRequirement({
            id: "M1-02",
            notes: "承認待ちのブロッカー",
            status: "blocked",
            release_blocking: true,
          }),
        ],
      });
      const stdout = createOutput();
      const stderr = createOutput();

      // Act
      const code = runCli(["--release"], {
        root,
        stderr,
        stdout,
      });

      // Assert
      assert.strictEqual(code, 1);
      assert.match(stderr.content, /不合格/);
      assert.match(stderr.content, /M1-02/);
      assert.match(stderr.content, /blocked/);
      assert.match(stderr.content, /承認待ちのブロッカー/);
    } finally {
      rmSync(root, {
        force: true,
        recursive: true,
      });
    }
  });

  void test("--release は全 release_blocking 要件が implemented かつ承認不要なら成功する", () => {
    const root = mkdtempSync(join(tmpdir(), "check-requirements-test-"));

    try {
      // Arrange
      writeMinimalProject(root, {
        requirements: [
          baseRequirement(),
          baseRequirement({
            id: "M1-02",
            notes: "将来計画",
            status: "planned",
            release_blocking: false,
          }),
        ],
      });
      const stdout = createOutput();
      const stderr = createOutput();

      // Act
      const code = runCli(["--release"], {
        root,
        stderr,
        stdout,
      });

      // Assert
      assert.strictEqual(code, 0);
      assert.match(stdout.content, /合格/);
      assert.strictEqual(stderr.content, "");
    } finally {
      rmSync(root, {
        force: true,
        recursive: true,
      });
    }
  });

  void test("通常モードは非実装・承認待ち要件を表示しつつ整合性エラーがなければ成功する", () => {
    const root = mkdtempSync(join(tmpdir(), "check-requirements-test-"));

    try {
      // Arrange
      writeMinimalProject(root, {
        stack: [
          baseStackEntry(),
          baseStackEntry({
            name: "pending-lib",
            notes: "承認が必要なスタック",
            status: "not-adopted",
            dependency: "@example/not-installed",
            import_evidence: null,
            approval_required: true,
          }),
        ],
        requirements: [
          baseRequirement(),
          baseRequirement({
            id: "M1-02",
            notes: "承認が必要な要件",
            status: "partial",
            approval_required: true,
          }),
        ],
      });
      const stdout = createOutput();
      const stderr = createOutput();

      // Act
      const code = runCli([], {
        root,
        stderr,
        stdout,
      });

      // Assert
      assert.strictEqual(code, 0);
      assert.strictEqual(stderr.content, "");
      assert.match(stdout.content, /要件台帳: 2 件/);
      assert.match(stdout.content, /M1-02/);
      assert.match(stdout.content, /承認が必要な要件/);
      assert.match(stdout.content, /承認が必要なスタック/);
      assert.match(stdout.content, /技術スタック: 2 行/);
    } finally {
      rmSync(root, {
        force: true,
        recursive: true,
      });
    }
  });
});

void describe("check-requirements CLI", () => {
  void test("runCli --help は出力ストリームへヘルプを書く", () => {
    // Arrange
    const stdout = createOutput();
    const stderr = createOutput();

    // Act
    const code = runCli(["--help"], {
      stderr,
      stdout,
    });

    // Assert
    assert.strictEqual(code, 0);
    assert.match(stdout.content, /使い方/u);
    assert.strictEqual(stderr.content, "");
  });
});
