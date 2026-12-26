import assert from "node:assert/strict";
import { rmSync, mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { test, describe } from "node:test";

import { checkSkills, computeSkillFolderHash } from "../check-skills.mjs";
import { assertCliHelp } from "./_cli-help.mjs";

const VALID_SKILL = `---
name: valid-skill
description: A valid test skill
---

# Valid Skill
`;
const VALID_SKILL_HASH = "1b114166f1a1d6802ab3a48fb11bb4a0a1d0361021d0cb52280f5203b40b51dc";

function withTempRoot(setup, run) {
  const root = mkdtempSync(join(tmpdir(), "check-skills-test-"));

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

function writeSkillFile(root, name, relativePath, content) {
  const path = join(root, ".agents", "skills", name, relativePath);

  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, content);
}

function lockEntry(skillPath) {
  return {
    commit: "0".repeat(40),
    source: "test/skills",
    skillPath,
    sourceType: "github",
    computedHash: VALID_SKILL_HASH,
  };
}

function writeLock(root, skills) {
  writeFileSync(
    join(root, "skills-lock.json"),
    JSON.stringify(
      {
        skills,
        version: 2,
      },
      null,
      2,
    ),
  );
}

void describe("computeSkillFolderHash", () => {
  void test("SKILL.md の内容から既知の SHA-256 ハッシュを計算する", () => {
    // Arrange
    const root = mkdtempSync(join(tmpdir(), "check-skills-test-"));

    try {
      writeSkillFile(root, "valid-skill", "SKILL.md", VALID_SKILL);

      // Act
      const hash = computeSkillFolderHash(join(root, ".agents", "skills", "valid-skill"));

      // Assert
      assert.strictEqual(hash, VALID_SKILL_HASH);
    } finally {
      rmSync(root, {
        force: true,
        recursive: true,
      });
    }
  });

  void test("改行コードの違いを正規化し、除外ファイルを無視する", () => {
    // Arrange
    const root = mkdtempSync(join(tmpdir(), "check-skills-test-"));

    try {
      writeSkillFile(root, "lf", "SKILL.md", "line1\nline2\n");
      writeSkillFile(root, "crlf", "SKILL.md", "line1\r\nline2\r\n");
      writeSkillFile(root, "crlf", "metadata.json", "{}\n");

      // Act
      const lfHash = computeSkillFolderHash(join(root, ".agents", "skills", "lf"));
      const crlfHash = computeSkillFolderHash(join(root, ".agents", "skills", "crlf"));

      // Assert
      assert.strictEqual(crlfHash, lfHash);
    } finally {
      rmSync(root, {
        force: true,
        recursive: true,
      });
    }
  });
});

void describe("checkSkills", () => {
  void test("lock の全スキルが .agents/skills に一致すると名前順で返す", () => {
    withTempRoot(
      (root) => {
        writeSkillFile(root, "zeta", "SKILL.md", VALID_SKILL);
        writeSkillFile(root, "alpha", "SKILL.md", VALID_SKILL);
        writeLock(root, {
          zeta: lockEntry("skills/zeta/SKILL.md"),
          alpha: lockEntry("skills/alpha/SKILL.md"),
        });
      },
      (root) => {
        // Act
        const result = checkSkills(root);

        // Assert
        assert.deepStrictEqual(result, ["alpha", "zeta"]);
      },
    );
  });

  void test("スキルが .agents/skills に存在しなければ失敗する", () => {
    withTempRoot(
      () => {},
      (root) => {
        assert.throws(
          () => checkSkills(root),
          (error) => error instanceof Error && error.message.includes("skills-lock.json"),
        );
      },
    );
    withTempRoot(
      (root) => {
        writeLock(root, {
          missing: lockEntry("skills/missing/SKILL.md"),
        });
      },
      (root) => {
        assert.throws(
          () => checkSkills(root),
          (error) =>
            error instanceof Error &&
            error.message.includes("missing") &&
            error.message.includes(".agents/skills") &&
            error.message.includes("mise run setup"),
        );
      },
    );
  });

  void test("スキルの内容が lock のハッシュと一致しなければ失敗する", () => {
    withTempRoot(
      (root) => {
        writeSkillFile(root, "tampered", "SKILL.md", `${VALID_SKILL}\nchanged\n`);
        writeLock(root, {
          tampered: lockEntry("skills/tampered/SKILL.md"),
        });
      },
      (root) => {
        assert.throws(
          () => checkSkills(root),
          (error) =>
            error instanceof Error &&
            error.message.includes("tampered") &&
            error.message.includes("一致しません"),
        );
      },
    );
  });

  void test("lock にスキルが登録されていなければ失敗する", () => {
    withTempRoot(
      (root) => {
        writeLock(root, {});
      },
      (root) => {
        assert.throws(
          () => checkSkills(root),
          (error) =>
            error instanceof Error && error.message.includes("検証対象のスキルがありません"),
        );
      },
    );
  });
});

void describe("check-skills CLI", () => {
  void test("--help が使い方を示して終了コード 0 で終わる", () => {
    assertCliHelp("check-skills.mjs");
  });
});
