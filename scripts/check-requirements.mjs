#!/usr/bin/env node

import { statSync, existsSync, readFileSync } from "node:fs";
import { sep, join, resolve, isAbsolute } from "node:path";

import { readJsonFile } from "./lib/file-io.mjs";
import { isMainModule } from "./lib/main-module.mjs";
import { ROOT } from "./lib/project-paths.mjs";

const REQUIREMENTS_FILE = join("docs", "requirements.json");
const STACK_STATUS_FILE = join("docs", "stack-status.json");
const REQUIREMENT_STATUSES = ["implemented", "partial", "planned", "blocked"];
const STACK_STATUSES = ["implemented", "partial", "planned", "not-adopted"];
const REQUIREMENT_STATUS_SET = new Set(REQUIREMENT_STATUSES);
const STACK_STATUS_SET = new Set(STACK_STATUSES);
const PACKAGE_JSON_FILES = ["package.json", "packages/api/package.json", "apps/web/package.json"];
const DEPENDENCY_SECTIONS = [
  "dependencies",
  "devDependencies",
  "peerDependencies",
  "optionalDependencies",
];

function isPlainObject(value) {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function readStringArrayField(entry, field, context, failures) {
  const value = entry[field];

  if (!Array.isArray(value)) {
    failures.push(`${context}.${field}: 配列が必要です。`);

    return [];
  }

  const result = [];

  for (const [index, item] of value.entries()) {
    if (typeof item !== "string" || item.trim() === "") {
      failures.push(`${context}.${field}[${index}]: 空でない文字列が必要です。`);
      continue;
    }

    result.push(item);
  }

  return result;
}

function readStringOrArrayField(entry, field, context, failures, { allowNull = false } = {}) {
  const value = entry[field];

  if (value === null) {
    if (!allowNull) {
      failures.push(`${context}.${field}: null は使用できません。`);
    }

    return [];
  }

  if (typeof value === "string") {
    if (value.trim() === "") {
      failures.push(`${context}.${field}: 空でない文字列が必要です。`);

      return [];
    }

    return [value];
  }

  if (Array.isArray(value)) {
    const result = [];

    if (value.length === 0) {
      failures.push(`${context}.${field}: 空配列は使用できません。`);
    }

    for (const [index, item] of value.entries()) {
      if (typeof item !== "string" || item.trim() === "") {
        failures.push(`${context}.${field}[${index}]: 空でない文字列が必要です。`);
        continue;
      }

      result.push(item);
    }

    return result;
  }

  failures.push(
    `${context}.${field}: ${allowNull ? "文字列・文字列配列・null" : "文字列・文字列配列"} が必要です。`,
  );

  return [];
}

function validateRelativeFile(root, relativePath, context, failures) {
  if (isAbsolute(relativePath)) {
    failures.push(`${context}: 絶対パスは使用できません: ${relativePath}`);

    return null;
  }

  const rootPath = resolve(root);
  const fullPath = resolve(rootPath, relativePath);
  const rootPrefix = rootPath.endsWith(sep) ? rootPath : `${rootPath}${sep}`;

  if (fullPath !== rootPath && !fullPath.startsWith(rootPrefix)) {
    failures.push(`${context}: リポジトリ外のパスは使用できません: ${relativePath}`);

    return null;
  }

  if (!existsSync(fullPath)) {
    failures.push(`${context}: ファイルが存在しません: ${relativePath}`);

    return null;
  }

  let stat;

  try {
    stat = statSync(fullPath);
  } catch (error) {
    failures.push(
      `${context}: ファイルを確認できません: ${relativePath} (${error instanceof Error ? error.message : String(error)})`,
    );

    return null;
  }

  if (!stat.isFile()) {
    failures.push(`${context}: ファイルではありません: ${relativePath}`);

    return null;
  }

  return fullPath;
}

function readManifestDependencies(root, failures) {
  const goModules = new Set();
  const jsDependencies = new Set();
  let goVersion = null;
  const goModPath = join(root, "go.mod");

  if (existsSync(goModPath)) {
    try {
      const content = readFileSync(goModPath, "utf8");
      const versionMatch = content.match(/^go\s+(\S+)/mu);

      if (versionMatch) {
        goVersion = `go ${versionMatch[1]}`;
      }

      const pattern = /^\s*(?:require\s+)?([^\s]+)\s+(v[^\s]+)(?:\s|\/\/|$)/gmu;

      for (const match of content.matchAll(pattern)) {
        const candidate = match[1];

        if (candidate !== undefined && !candidate.startsWith("//")) {
          goModules.add(candidate);
        }
      }
    } catch (error) {
      failures.push(
        `go.mod: 読み込めません (${error instanceof Error ? error.message : String(error)})`,
      );
    }
  }

  for (const relativePath of PACKAGE_JSON_FILES) {
    const path = join(root, relativePath);

    if (!existsSync(path)) {
      continue;
    }

    try {
      const data = JSON.parse(readFileSync(path, "utf8"));

      if (!isPlainObject(data)) {
        failures.push(`${relativePath}: JSON オブジェクトではありません。`);
        continue;
      }

      for (const section of DEPENDENCY_SECTIONS) {
        const deps = data[section];

        if (!isPlainObject(deps)) {
          continue;
        }

        for (const name of Object.keys(deps)) {
          jsDependencies.add(name);
        }
      }
    } catch (error) {
      failures.push(
        `${relativePath}: JSON を解析できません (${error instanceof Error ? error.message : String(error)})`,
      );
    }
  }

  return {
    goModules,
    goVersion,
    jsDependencies,
  };
}

function isToolchainDependency(dependency) {
  return /^go\s+\S+$/u.test(dependency);
}

function isDependencyPresent(dependency, manifests) {
  if (isToolchainDependency(dependency)) {
    return manifests.goVersion === dependency;
  }

  return manifests.goModules.has(dependency) || manifests.jsDependencies.has(dependency);
}

function countStatuses(entries, statuses) {
  const counts = Object.fromEntries(statuses.map((status) => [status, 0]));

  for (const entry of entries) {
    if (statuses.includes(entry.status)) {
      counts[entry.status] += 1;
    }
  }

  return counts;
}

function formatCounts(counts) {
  return Object.entries(counts)
    .map(([status, count]) => `${status}=${count}`)
    .join(", ");
}

/**
 * Validate docs/requirements.json ledger entries, IDs, statuses, paths, and
 * traceability rules.
 * @param {unknown} ledger
 * @param {string} [root]
 * @returns {{ requirements: Array<Record<string, unknown>>, counts: Record<string, number> }}
 * @throws {Error} When schema, uniqueness, path existence, or status rules fail.
 */
function validateRequirementsLedger(ledger, root = ROOT) {
  if (!isPlainObject(ledger) || !Array.isArray(ledger.requirements)) {
    throw new Error("docs/requirements.json: requirements 配列がありません。");
  }

  const failures = [];
  const seenIds = new Set();
  const requirements = [];

  for (const [index, entry] of ledger.requirements.entries()) {
    const label = `requirements[${index}]`;

    if (!isPlainObject(entry)) {
      failures.push(`${label}: オブジェクトが必要です。`);
      continue;
    }

    requirements.push(entry);
    const id = typeof entry.id === "string" ? entry.id.trim() : "";
    const context = id === "" ? label : id;

    if (id === "") {
      failures.push(`${label}.id: 空でない文字列が必要です。`);
    } else if (seenIds.has(id)) {
      failures.push(`${context}: 要件 ID が重複しています: ${id}`);
    } else {
      seenIds.add(id);
    }

    if (typeof entry.title !== "string" || entry.title.trim() === "") {
      failures.push(`${context}.title: 空でない文字列が必要です。`);
    }

    if (typeof entry.summary !== "string" || entry.summary.trim() === "") {
      failures.push(`${context}.summary: 空でない文字列が必要です。`);
    }

    if (!REQUIREMENT_STATUS_SET.has(entry.status)) {
      failures.push(
        `${context}.status: 不正な値です: ${JSON.stringify(entry.status)}（許可: ${REQUIREMENT_STATUSES.join(", ")}）`,
      );
    }

    if (typeof entry.notes !== "string") {
      failures.push(`${context}.notes: 文字列が必要です。`);
    }

    if (typeof entry.release_blocking !== "boolean") {
      failures.push(`${context}.release_blocking: 真偽値が必要です。`);
    }

    if (typeof entry.approval_required !== "boolean") {
      failures.push(`${context}.approval_required: 真偽値が必要です。`);
    }

    const files = readStringArrayField(entry, "files", context, failures);
    const tests = readStringArrayField(entry, "tests", context, failures);
    const evidence = readStringArrayField(entry, "evidence", context, failures);

    if (entry.status === "implemented") {
      if (files.length === 0) {
        failures.push(`${context}: implemented 要件はファイルを 1 件以上必要です。`);
      }

      if (tests.length === 0 && evidence.length === 0) {
        failures.push(`${context}: implemented 要件はテストまたは根拠を 1 件以上必要です。`);
      }
    } else if (
      (entry.status === "partial" || entry.status === "blocked" || entry.status === "planned") &&
      (typeof entry.notes !== "string" || entry.notes.trim() === "")
    ) {
      failures.push(`${context}: ${entry.status} 要件は notes で制限や理由を説明してください。`);
    }

    for (const file of files) {
      validateRelativeFile(root, file, `${context}.files`, failures);
    }

    for (const test of tests) {
      validateRelativeFile(root, test, `${context}.tests`, failures);
    }
  }

  if (failures.length > 0) {
    throw new Error(
      `要件台帳の検証に失敗しました（${failures.length} 件）:\n${failures.map((failure) => `- ${failure}`).join("\n")}`,
    );
  }

  return {
    counts: countStatuses(requirements, REQUIREMENT_STATUSES),
    requirements,
  };
}

/**
 * Validate docs/stack-status.json against Go and pnpm dependency manifests and
 * source import evidence.
 * @param {unknown} statusData
 * @param {string} [root]
 * @returns {{ entries: Array<Record<string, unknown>>, counts: Record<string, number> }}
 * @throws {Error} When schema, dependency presence, or import evidence fails.
 */
function validateStackStatus(statusData, root = ROOT) {
  if (!isPlainObject(statusData) || !Array.isArray(statusData.stack)) {
    throw new Error("docs/stack-status.json: stack 配列がありません。");
  }

  const failures = [];
  const manifests = readManifestDependencies(root, failures);
  const seenNames = new Set();
  const entries = [];

  for (const [index, entry] of statusData.stack.entries()) {
    const label = `stack[${index}]`;

    if (!isPlainObject(entry)) {
      failures.push(`${label}: オブジェクトが必要です。`);
      continue;
    }

    entries.push(entry);
    const name = typeof entry.name === "string" ? entry.name.trim() : "";
    const context = name === "" ? label : name;

    if (name === "") {
      failures.push(`${label}.name: 空でない文字列が必要です。`);
    } else if (seenNames.has(name)) {
      failures.push(`${context}: 技術名が重複しています: ${name}`);
    } else {
      seenNames.add(name);
    }

    if (typeof entry.required !== "boolean") {
      failures.push(`${context}.required: 真偽値が必要です。`);
    }

    if (!STACK_STATUS_SET.has(entry.status)) {
      failures.push(
        `${context}.status: 不正な値です: ${JSON.stringify(entry.status)}（許可: ${STACK_STATUSES.join(", ")}）`,
      );
    }

    if (typeof entry.approval_required !== "boolean") {
      failures.push(`${context}.approval_required: 真偽値が必要です。`);
    }

    if (typeof entry.notes !== "string" || entry.notes.trim() === "") {
      failures.push(`${context}.notes: 空でない文字列が必要です。`);
    }

    const dependencies = readStringOrArrayField(entry, "dependency", context, failures);
    const evidencePaths = readStringOrArrayField(entry, "import_evidence", context, failures, {
      allowNull: true,
    });

    if (entry.status === "implemented" || entry.status === "partial") {
      if (dependencies.length === 0) {
        failures.push(`${context}: ${entry.status} は dependency を必要です。`);
      }

      if (evidencePaths.length === 0) {
        failures.push(`${context}: ${entry.status} は import_evidence を必要です。`);
      }

      for (const dependency of dependencies) {
        if (!isDependencyPresent(dependency, manifests)) {
          failures.push(
            `${context}: dependency が見つかりません: ${dependency}（go.mod / package.json / apps/web/package.json）`,
          );
        }
      }
    } else if (entry.status === "not-adopted") {
      const present = dependencies.filter((dependency) =>
        isDependencyPresent(dependency, manifests),
      );

      if (present.length > 0) {
        failures.push(
          `${context}: not-adopted ですが dependency が存在します: ${present.join(", ")}`,
        );
      }
    }

    const evidenceContents = [];
    let hasGoEvidence = false;

    for (const evidencePath of evidencePaths) {
      const fullPath = validateRelativeFile(
        root,
        evidencePath,
        `${context}.import_evidence`,
        failures,
      );

      if (fullPath === null) {
        continue;
      }

      if (evidencePath.endsWith(".go") || evidencePath.endsWith("go.mod")) {
        hasGoEvidence = true;
      }

      try {
        evidenceContents.push(readFileSync(fullPath, "utf8"));
      } catch (error) {
        failures.push(
          `${context}: import_evidence を読み込めません: ${evidencePath} (${error instanceof Error ? error.message : String(error)})`,
        );
      }
    }

    if (
      (entry.status === "implemented" || entry.status === "partial") &&
      evidencePaths.length > 0
    ) {
      for (const dependency of dependencies) {
        if (isToolchainDependency(dependency)) {
          if (!hasGoEvidence) {
            failures.push(
              `${context}: import_evidence に Go ソースファイルが必要です: ${dependency}`,
            );
          }
        } else if (!evidenceContents.some((content) => content.includes(dependency))) {
          failures.push(`${context}: import_evidence に ${dependency} への参照が見つかりません。`);
        }
      }
    }
  }

  if (failures.length > 0) {
    throw new Error(
      `技術スタック適合の検証に失敗しました（${failures.length} 件）:\n${failures.map((failure) => `- ${failure}`).join("\n")}`,
    );
  }

  return {
    counts: countStatuses(entries, STACK_STATUSES),
    entries,
  };
}

/**
 * Load and validate both the requirements ledger and stack status ledger.
 * @param {string} [root]
 * @returns {Record<string, unknown>}
 * @throws {Error} When either ledger is missing or inconsistent.
 */
function checkConsistency(root = ROOT) {
  const ledger = readJsonFile(join(root, REQUIREMENTS_FILE));
  const statusData = readJsonFile(join(root, STACK_STATUS_FILE));
  const requirementsResult = validateRequirementsLedger(ledger, root);
  const stackResult = validateStackStatus(statusData, root);

  return {
    ledger,
    stackData: statusData,
    stackTotal: stackResult.entries.length,
    stackCounts: stackResult.counts,
    requirements: requirementsResult.requirements,
    stackEntries: stackResult.entries,
    stackApprovals: stackResult.entries.filter((entry) => entry.approval_required === true),
    requirementTotal: requirementsResult.requirements.length,
    requirementCounts: requirementsResult.counts,
    nonImplementedStack: stackResult.entries.filter((entry) => entry.status !== "implemented"),
    requirementApprovals: requirementsResult.requirements.filter(
      (requirement) => requirement.approval_required === true,
    ),
    nonImplementedRequirements: requirementsResult.requirements.filter(
      (requirement) => requirement.status !== "implemented",
    ),
  };
}

/**
 * Compute release-gate blockers from a requirements ledger and optional stack status ledger.
 * @param {unknown} ledger
 * @param {unknown} [stackData]
 * @returns {Array<Record<string, unknown>>}
 */
function getReleaseBlockers(ledger, stackData) {
  const requirements = Array.isArray(ledger)
    ? ledger
    : isPlainObject(ledger) && Array.isArray(ledger.requirements)
      ? ledger.requirements
      : [];

  const requirementBlockers = requirements.filter(
    (requirement) =>
      isPlainObject(requirement) &&
      requirement.release_blocking === true &&
      (requirement.status !== "implemented" || requirement.approval_required === true),
  );

  const stackEntries = Array.isArray(stackData)
    ? stackData
    : isPlainObject(stackData) && Array.isArray(stackData.stack)
      ? stackData.stack
      : isPlainObject(stackData) && Array.isArray(stackData.entries)
        ? stackData.entries
        : [];

  const stackBlockers = stackEntries
    .filter(
      (entry) =>
        isPlainObject(entry) &&
        (entry.approval_required === true ||
          (entry.required === true && entry.status === "not-adopted")),
    )
    .map((entry) => ({
      ...entry,
      id: typeof entry.name === "string" ? `stack:${entry.name}` : "stack:unknown",
      title: typeof entry.name === "string" ? entry.name : "技術スタック項目",
    }));

  return [...requirementBlockers, ...stackBlockers];
}

function writeLine(stream, line) {
  stream.write(`${line}\n`);
}

function printHelp(stream = process.stdout) {
  writeLine(
    stream,
    `使い方: node scripts/check-requirements.mjs [--release]

docs/requirements.json と docs/stack-status.json を検証し、要件 ID・実装ファイル・テスト・根拠と
技術スタック採用状況の整合性を確認します。

オプション:
  --release  リリースゲートを実行し、release_blocking 要件に未実装・partial・blocked・
             承認待ちがあれば非ゼロで終了します。
  -h, --help このヘルプを表示します。`,
  );
}

function parseArgs(args) {
  let help = false;
  let release = false;

  for (const arg of args) {
    if (arg === "-h" || arg === "--help") {
      help = true;
      continue;
    }

    if (arg === "--release") {
      release = true;
      continue;
    }

    throw new Error(`不明な引数です: ${arg}`);
  }

  return {
    help,
    release,
  };
}

/**
 * Execute the CLI with injectable arguments, root, and output streams.
 * @param {string[]} args
 * @param {{ root?: string, stdout?: { write: (text: string) => unknown }, stderr?: { write: (text: string) => unknown } }} [options]
 * @returns {number} Process exit code.
 */
function runCli(args, options = {}) {
  const root = options.root ?? ROOT;
  const stdout = options.stdout ?? process.stdout;
  const stderr = options.stderr ?? process.stderr;
  let parsed;

  try {
    parsed = parseArgs(args);
  } catch (error) {
    writeLine(stderr, error instanceof Error ? error.message : String(error));

    return 2;
  }

  if (parsed.help) {
    printHelp(stdout);

    return 0;
  }

  let summary;

  try {
    summary = checkConsistency(root);
  } catch (error) {
    writeLine(stderr, error instanceof Error ? error.message : String(error));

    return 1;
  }

  if (parsed.release) {
    const blockers = getReleaseBlockers(summary.ledger, summary.stackData);

    if (blockers.length > 0) {
      writeLine(stderr, `リリースゲート: 不合格（ブロッカー ${blockers.length} 件）`);

      for (const blocker of blockers) {
        writeLine(
          stderr,
          `- ${blocker.id} [${blocker.status}] ${blocker.title} (release_blocking=true, approval_required=${blocker.approval_required})`,
        );
        writeLine(stderr, `  ${blocker.notes}`);
      }

      return 1;
    }

    writeLine(stdout, "リリースゲート: 合格（リリース阻止要件なし）");

    return 0;
  }

  writeLine(
    stdout,
    `要件台帳: ${summary.requirementTotal} 件 (${formatCounts(summary.requirementCounts)})`,
  );

  if (summary.nonImplementedRequirements.length > 0) {
    writeLine(stdout, "未実装・部分・ブロック・計画中の要件:");

    for (const requirement of summary.nonImplementedRequirements) {
      writeLine(stdout, `- ${requirement.id} [${requirement.status}] ${requirement.title}`);
    }
  }

  if (summary.requirementApprovals.length > 0) {
    writeLine(stdout, "承認が必要な要件:");

    for (const requirement of summary.requirementApprovals) {
      writeLine(stdout, `- ${requirement.id}: ${requirement.notes}`);
    }
  }

  writeLine(
    stdout,
    `技術スタック: ${summary.stackTotal} 行 (${formatCounts(summary.stackCounts)})`,
  );

  if (summary.nonImplementedStack.length > 0) {
    writeLine(stdout, "未実装・部分・計画中・不採用の技術スタック:");

    for (const entry of summary.nonImplementedStack) {
      writeLine(stdout, `- ${entry.name} [${entry.status}]`);
    }
  }

  if (summary.stackApprovals.length > 0) {
    writeLine(stdout, "承認が必要な技術スタック:");

    for (const entry of summary.stackApprovals) {
      writeLine(stdout, `- ${entry.name}: ${entry.notes}`);
    }
  }

  return 0;
}

if (isMainModule(import.meta.filename)) {
  process.exitCode = runCli(process.argv.slice(2));
}

export {
  runCli,
  checkConsistency,
  getReleaseBlockers,
  validateStackStatus,
  validateRequirementsLedger,
};
