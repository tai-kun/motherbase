#!/usr/bin/env node

import { createHash } from "node:crypto";
import { statSync, readdirSync, readFileSync, realpathSync } from "node:fs";
import { sep, join, relative } from "node:path";

import { isMainModule } from "./lib/main-module.mjs";
import { ROOT } from "./lib/project-paths.mjs";

const EXCLUDED_FILES = new Set(["metadata.json"]);
const EXCLUDED_DIRS = new Set([".git", "__pycache__", "__pypackages__"]);

function printHelp() {
  console.log(`使い方: node scripts/check-skills.mjs

skills-lock.json の全スキルが .agents/skills/<スキル名>/SKILL.md に存在し、
computedHash と一致することを検証します。`);
}

function parseArgs(args) {
  for (const arg of args) {
    if (arg === "-h" || arg === "--help") {
      return { help: true };
    }

    throw new Error(`不明な引数です: ${arg}`);
  }

  return { help: false };
}

function isDirectory(path) {
  try {
    return statSync(path).isDirectory();
  } catch {
    return false;
  }
}

function isFile(path) {
  try {
    return statSync(path).isFile();
  } catch {
    return false;
  }
}

function isExcluded(name, directory) {
  return EXCLUDED_FILES.has(name) || (directory && EXCLUDED_DIRS.has(name));
}

function isAllowedLinkTarget(root, target) {
  if (target !== root && !target.startsWith(`${root}${sep}`)) {
    return false;
  }

  return !relative(root, target)
    .split(sep)
    .some((part) => part.toLowerCase() === ".git");
}

function collectFiles(dir, realDir, prefix, root, ancestors, results) {
  if (ancestors.has(realDir)) {
    return;
  }

  const nextAncestors = new Set(ancestors).add(realDir);

  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    if (isExcluded(entry.name, entry.isDirectory())) {
      continue;
    }

    const fullPath = join(dir, entry.name);
    const relativePath = `${prefix}${entry.name}`;
    let directory = entry.isDirectory();
    let childRealPath = join(realDir, entry.name);

    if (entry.isSymbolicLink()) {
      let target;

      try {
        target = realpathSync(fullPath);
      } catch {
        continue;
      }

      if (!isAllowedLinkTarget(root, target)) {
        continue;
      }

      let targetStat;

      try {
        targetStat = statSync(target);
      } catch {
        continue;
      }

      directory = targetStat.isDirectory();

      if (directory && isExcluded(entry.name, true)) {
        continue;
      }

      childRealPath = target;
    } else if (!directory && !entry.isFile()) {
      continue;
    }

    if (directory) {
      collectFiles(fullPath, childRealPath, `${relativePath}/`, root, nextAncestors, results);
      continue;
    }

    results.push({
      path: relativePath,
      content: readFileSync(fullPath),
    });
  }
}

function normalizeLineEndings(content) {
  if (content.includes(0) || !content.includes("\r\n")) {
    return content;
  }

  return Buffer.from(content.toString("latin1").replaceAll("\r\n", "\n"), "latin1");
}

function hashSkillFiles(files) {
  const entries = files
    .map((file) => ({
      path: Buffer.from(file.path.split("\\").join("/"), "utf8"),
      content: normalizeLineEndings(file.content),
    }))
    .toSorted((left, right) => Buffer.compare(left.path, right.path));
  const hash = createHash("sha256");

  for (const entry of entries) {
    hash.update(entry.path);
    hash.update("\0");
    hash.update(String(entry.content.length));
    hash.update("\0");
    hash.update(entry.content);
  }

  return hash.digest("hex");
}

function computeSkillFolderHash(skillDir) {
  const realSkillDir = realpathSync(skillDir);
  const files = [];

  collectFiles(skillDir, realSkillDir, "", realSkillDir, new Set(), files);

  return hashSkillFiles(files);
}

function readSkillsLock(root) {
  const lockPath = join(root, "skills-lock.json");

  if (!isFile(lockPath)) {
    throw new Error(
      `skills-lock.json が見つかりません: ${lockPath}。リポジトリーのルートで実行してください。`,
    );
  }

  let parsed;

  try {
    parsed = JSON.parse(readFileSync(lockPath, "utf8"));
  } catch (error) {
    throw new Error(
      `skills-lock.json を解釈できません: ${error instanceof Error ? error.message : String(error)}`,
      { cause: error },
    );
  }

  if (
    typeof parsed !== "object" ||
    parsed === null ||
    typeof parsed.skills !== "object" ||
    parsed.skills === null ||
    Array.isArray(parsed.skills)
  ) {
    throw new Error("skills-lock.json の skills がオブジェクトではありません。");
  }

  return parsed.skills;
}

function verifySkill(root, skillName, entry) {
  if (
    typeof entry !== "object" ||
    entry === null ||
    typeof entry.computedHash !== "string" ||
    entry.computedHash === ""
  ) {
    throw new Error(`skills-lock.json の ${skillName} に computedHash がありません。`);
  }

  const skillDir = join(root, ".agents", "skills", skillName);

  if (!isDirectory(skillDir) || !isFile(join(skillDir, "SKILL.md"))) {
    throw new Error(
      `スキル ${skillName} が .agents/skills/${skillName}/SKILL.md に見つかりません。mise run setup を実行してください。`,
    );
  }

  let actualHash;

  try {
    actualHash = computeSkillFolderHash(skillDir);
  } catch (error) {
    throw new Error(
      `スキル ${skillName} のハッシュを計算できませんでした: ${error instanceof Error ? error.message : String(error)}`,
      { cause: error },
    );
  }

  if (actualHash !== entry.computedHash) {
    throw new Error(
      `スキル ${skillName} の内容が skills-lock.json と一致しません（期待値: ${entry.computedHash}, 実際: ${actualHash}）。mise run setup または pnpm exec skills install --frozen-lockfile で復元してください。`,
    );
  }
}

function checkSkills(root) {
  const lockedSkills = readSkillsLock(root);
  const skillNames = Object.keys(lockedSkills).toSorted((left, right) =>
    left < right ? -1 : left > right ? 1 : 0,
  );

  if (skillNames.length === 0) {
    throw new Error("skills-lock.json に検証対象のスキルがありません。");
  }

  const failures = [];

  for (const skillName of skillNames) {
    try {
      verifySkill(root, skillName, lockedSkills[skillName]);
    } catch (error) {
      failures.push({
        reason: error instanceof Error ? error.message : String(error),
        skillName,
      });
    }
  }

  if (failures.length > 0) {
    const detail = failures.map(({ reason, skillName }) => `- ${skillName}: ${reason}`).join("\n");

    throw new Error(`スキルの検証に失敗しました（${failures.length} 件）:\n${detail}`);
  }

  return skillNames;
}

function main() {
  const { help } = parseArgs(process.argv.slice(2));

  if (help) {
    printHelp();

    return;
  }

  const skillNames = checkSkills(ROOT);

  console.log(`スキルの検証に成功しました: ${skillNames.join(", ")}`);
}

if (isMainModule(import.meta.filename)) {
  try {
    main();
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}

export { checkSkills, readSkillsLock, computeSkillFolderHash };
