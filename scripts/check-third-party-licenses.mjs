#!/usr/bin/env node

import { createHash } from "node:crypto";
import { lstatSync, existsSync, readdirSync, readFileSync } from "node:fs";
import { sep, join, resolve, basename, relative } from "node:path";

import { detectLicenseIds } from "./check-go-licenses.mjs";
import { ALLOWED_LICENSES, isAllowedLicenseExpression } from "./check-licenses.mjs";
import { isMainModule } from "./lib/main-module.mjs";
import { ROOT } from "./lib/project-paths.mjs";

const THIRD_PARTY_ALLOWED_LICENSES = new Set([...ALLOWED_LICENSES, "MIT-0"]);
const LICENSE_FILE_PATTERN = /^(?:LICEN[CS]E|COPYING|UNLICENSE)(?:[._-].*)?$/iu;
const PROVENANCE_JSON = "PROVENANCE.json";
const PROVENANCE_MD = "PROVENANCE.md";
const SHA256_PATTERN = /^[0-9a-f]{64}$/u;
const SHA3_256_PATTERN = /^[0-9a-f]{64}$/u;
const COMMIT_PATTERN = /^[0-9a-f]{40}$/u;

const SQLITE_VEC_REPOSITORY = "https://github.com/asg017/sqlite-vec";
const SQLITE_VEC_LICENSE_HASHES = new Map([
  ["LICENSE-MIT", "6ce72bbe12d975bd5286e5ab0a064c069693300c47bccbc57bec18485f1621ea"],
  ["LICENSE-APACHE", "a38070a94d4afd9cd710e3ce67bd1de78097cfe1784c1f0109ac95d3c196bfdc"],
]);
const SQLITE_VEC_AMALGAMATION = {
  url: "https://github.com/asg017/sqlite-vec/releases/download/v0.1.9/sqlite-vec-0.1.9-amalgamation.tar.gz",
  name: "sqlite-vec-0.1.9-amalgamation.tar.gz",
  sha256: "3acd67cb4aff080c7050926fd3cf8227905fe5b7ee3829d8ee5024ab1283cf61",
};
const SQLITE_AMALGAMATION = {
  url: "https://www.sqlite.org/2024/sqlite-amalgamation-3450300.zip",
  name: "sqlite-amalgamation-3450300.zip",
  sha256: "ea170e73e447703e8359308ca2e4366a3ae0c4304a8665896f068c736781c651",
  sha3_256: "c514a2640102a43adb1ea17056df3e6772c3b5aea94e0e64d5c819156f540952",
};
const SQLITE3EXT_HEADER = {
  url: "https://raw.githubusercontent.com/sqlite/sqlite/version-3.45.3/src/sqlite3ext.h",
  name: "sqlite3ext.h",
  sha256: "b184dd1586d935133d37ad76fa353faf0a1021ff2fdedeedcc3498fff74bbb94",
  version: "3.45.3",
};
const SQLITE_VEC_REQUIRED_OUTPUTS = ["vec0/vec0.go", "vec0/libc.go"];
const SQLITE_VEC_REQUIRED_SOURCES = ["build/main.c", "build/compat.h"];
const SQLITE_VEC_DOC_FILES = new Set([
  "NOTICE",
  "PROVENANCE.json",
  "README.md",
  "SQLITE-NOTICE.md",
]);
const SQLITE_VEC_FORBIDDEN_ORIGIN = /luist18/iu;

function printHelp() {
  console.log(`使い方: node scripts/check-third-party-licenses.mjs [--root <dir>]

third_party/ 配下のライセンス文書と来歴をオフラインで検証します。
third_party/sqlite-vec は PROVENANCE.json のバージョン・上流・ライセンス・
ソース成果物・ツールチェーン・ファイル SHA-256 を検査し、third_party/licenses
配下の各通知ディレクトリーはライセンス本文と来歴文書を検査します。
ライセンス欠落、未記録ファイル、ハッシュ不一致、上流来歴の不整合は失敗します。`);
}

function toPosixPath(path) {
  return path.split(sep).join("/");
}

function sha256File(path) {
  return createHash("sha256").update(readFileSync(path)).digest("hex");
}

function isPlainObject(value) {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isNonEmptyString(value) {
  return typeof value === "string" && value.trim() !== "";
}

function isSafeRelativePath(path) {
  if (!isNonEmptyString(path) || path.includes("\\") || path.startsWith("/")) {
    return false;
  }

  return !path.split("/").includes("..") && !path.split("/").includes(".");
}

function listFilesRecursive(dir, violations, context) {
  const files = [];
  const entries = readdirSync(dir, { withFileTypes: true }).toSorted((a, b) =>
    a.name.localeCompare(b.name, "en"),
  );

  for (const entry of entries) {
    const fullPath = join(dir, entry.name);

    if (entry.isSymbolicLink()) {
      violations.push(
        `${context}: シンボリックリンクは許可されません: ${toPosixPath(relative(dir, fullPath))}`,
      );
      continue;
    }

    if (entry.isDirectory()) {
      files.push(...listFilesRecursive(fullPath, violations, context));
    } else if (entry.isFile()) {
      files.push(fullPath);
    } else {
      violations.push(
        `${context}: 通常ファイルまたはディレクトリー以外の要素です: ${toPosixPath(relative(dir, fullPath))}`,
      );
    }
  }

  return files;
}

function readJsonFile(path, violations, context) {
  try {
    return JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    violations.push(
      `${context}: JSON を解釈できません: ${error instanceof Error ? error.message : String(error)}`,
    );
    return null;
  }
}

function checkFileHash(baseDir, entry, violations, context, pathField = "path") {
  if (!isPlainObject(entry)) {
    violations.push(`${context}: ファイル記録がオブジェクトではありません。`);
    return null;
  }

  const relativePath = entry[pathField];

  if (!isSafeRelativePath(relativePath)) {
    violations.push(`${context}: 不正な相対パスです: ${String(relativePath)}`);
    return null;
  }

  if (!isNonEmptyString(entry.sha256) || !SHA256_PATTERN.test(entry.sha256)) {
    violations.push(`${context}: SHA-256 が 64 桁の小文字 16 進数ではありません: ${relativePath}`);
    return null;
  }

  const fullPath = join(baseDir, relativePath);

  if (!existsSync(fullPath) || !lstatSync(fullPath).isFile()) {
    violations.push(`${context}: ファイルが存在しません: ${relativePath}`);
    return null;
  }

  const actualHash = sha256File(fullPath);

  if (actualHash !== entry.sha256) {
    violations.push(
      `${context}: SHA-256 が一致しません: ${relativePath} (記録: ${entry.sha256}, 実測: ${actualHash})`,
    );
    return null;
  }

  return relativePath;
}

function collectLicenseFiles(dir) {
  return listFilesRecursive(dir, [], "license-scan")
    .filter((file) => LICENSE_FILE_PATTERN.test(basename(file)))
    .toSorted((a, b) => a.localeCompare(b, "en"));
}

function validateLicenseText(filePath, violations, context) {
  const ids = detectLicenseIds(readFileSync(filePath, "utf8"));
  const name = basename(filePath);

  if (ids.length === 0) {
    violations.push(`${context}: ライセンス本文を認識できません: ${name}`);
    return [];
  }

  for (const id of ids) {
    if (!isAllowedLicenseExpression(id, THIRD_PARTY_ALLOWED_LICENSES)) {
      violations.push(`${context}: 許可リスト外のライセンスです: ${name} (${id})`);
    }
  }

  return ids;
}

function validateLicenseSection(componentDir, license, violations, context) {
  if (!isPlainObject(license)) {
    violations.push(`${context}.license: オブジェクトが必要です。`);
    return null;
  }

  if (!isNonEmptyString(license.expression)) {
    violations.push(`${context}.license.expression: ライセンス式が必要です。`);
  } else if (!isAllowedLicenseExpression(license.expression, THIRD_PARTY_ALLOWED_LICENSES)) {
    violations.push(
      `${context}.license.expression: 許可リスト外のライセンス式です: ${license.expression}`,
    );
  }

  if (!Array.isArray(license.files) || license.files.length === 0) {
    violations.push(`${context}.license.files: 1 件以上のライセンスファイル記録が必要です。`);
    return null;
  }

  const recordedPaths = new Set();
  const detectedIds = new Set();

  for (const [index, entry] of license.files.entries()) {
    const entryContext = `${context}.license.files[${index}]`;
    const field = isPlainObject(entry) && "path" in entry ? "path" : "name";
    const relativePath = checkFileHash(componentDir, entry, violations, entryContext, field);

    if (relativePath === null) {
      continue;
    }

    recordedPaths.add(relativePath);
    const fullPath = join(componentDir, relativePath);

    if (!LICENSE_FILE_PATTERN.test(basename(relativePath))) {
      violations.push(`${entryContext}: ライセンスファイル名ではありません: ${relativePath}`);
    }

    for (const id of validateLicenseText(fullPath, violations, entryContext)) {
      detectedIds.add(id);
    }
  }

  const actualLicenseFiles = collectLicenseFiles(componentDir).map((file) =>
    toPosixPath(relative(componentDir, file)),
  );

  for (const relativePath of actualLicenseFiles) {
    if (!recordedPaths.has(relativePath)) {
      violations.push(
        `${context}: 来歴に記録されていないライセンスファイルがあります: ${relativePath}`,
      );
    }
  }

  return {
    detectedIds,
    recordedPaths,
  };
}

function validateGenericManifest(dir, violations, context) {
  const manifestPath = join(dir, PROVENANCE_JSON);

  if (!existsSync(manifestPath)) {
    violations.push(`${context}: ${PROVENANCE_JSON} が存在しません。`);
    return null;
  }

  const manifest = readJsonFile(manifestPath, violations, `${context}/${PROVENANCE_JSON}`);

  if (!isPlainObject(manifest)) {
    return null;
  }

  if (manifest.schemaVersion !== 1) {
    violations.push(`${context}: schemaVersion は 1 である必要があります。`);
  }

  if (!isNonEmptyString(manifest.component)) {
    violations.push(`${context}: component が必要です。`);
  }

  if (!isNonEmptyString(manifest.version)) {
    violations.push(`${context}: version が必要です。`);
  }

  validateLicenseSection(dir, manifest.license, violations, context);

  if (Array.isArray(manifest.files)) {
    for (const [index, entry] of manifest.files.entries()) {
      checkFileHash(dir, entry, violations, `${context}.files[${index}]`);
    }
  }

  return manifest;
}

function validateReadmeConsistency(componentDir, manifest, violations, context) {
  const readmePath = join(componentDir, "README.md");

  if (!existsSync(readmePath) || !lstatSync(readmePath).isFile()) {
    violations.push(`${context}: README.md が存在しないため来歴を照合できません。`);
    return;
  }

  const readme = readFileSync(readmePath, "utf8");

  if (readme.trim() === "") {
    violations.push(`${context}: README.md が空です。`);
    return;
  }

  const expectedValues = [
    ["version", manifest.version],
    ["license.expression", manifest.license?.expression],
  ];

  if (isPlainObject(manifest.upstream)) {
    expectedValues.push(
      ["upstream.repository", manifest.upstream.repository],
      ["upstream.tag", manifest.upstream.tag],
      ["upstream.commit", manifest.upstream.commit],
      ["upstream.buildDate", manifest.upstream.buildDate],
    );
  }

  if (manifest.source !== undefined) {
    expectedValues.push(["source", manifest.source]);
  }

  for (const [field, value] of expectedValues) {
    if (isNonEmptyString(value) && !readme.includes(value)) {
      violations.push(`${context}: README.md に ${field} の記載がありません: ${value}`);
    }
  }

  const allowedVersionTokens = new Set();

  if (isNonEmptyString(manifest.version)) {
    allowedVersionTokens.add(manifest.version);
  }

  for (const entry of Array.isArray(manifest.toolchain) ? manifest.toolchain : []) {
    if (
      isPlainObject(entry) &&
      isNonEmptyString(entry.version) &&
      /^v\d+\.\d+\.\d+$/u.test(entry.version)
    ) {
      allowedVersionTokens.add(entry.version);
    }
  }

  for (const entry of Array.isArray(manifest.headers) ? manifest.headers : []) {
    if (
      isPlainObject(entry) &&
      isNonEmptyString(entry.version) &&
      /^v\d+\.\d+\.\d+$/u.test(entry.version)
    ) {
      allowedVersionTokens.add(entry.version);
    }
  }

  for (const match of readme.matchAll(/\bv\d+\.\d+\.\d+\b/gu)) {
    if (!allowedVersionTokens.has(match[0])) {
      violations.push(
        `${context}: README.md のバージョン記載が ${PROVENANCE_JSON} と整合しません: ${match[0]}`,
      );
    }
  }
}

function validateManifestSourceArtifacts(manifest, version, violations) {
  const artifacts = manifest.sourceArtifacts;

  if (!Array.isArray(artifacts) || artifacts.length === 0) {
    violations.push("third_party/sqlite-vec: sourceArtifacts が必要です。");
    return;
  }

  for (const [index, artifact] of artifacts.entries()) {
    const context = `third_party/sqlite-vec: sourceArtifacts[${index}]`;

    if (!isPlainObject(artifact) || !isNonEmptyString(artifact.name)) {
      violations.push(`${context}: name が必要です。`);
      continue;
    }

    if (typeof artifact.url !== "string") {
      violations.push(`${context}: url が必要です。`);
      continue;
    }

    if (SQLITE_VEC_FORBIDDEN_ORIGIN.test(artifact.url)) {
      violations.push(`${context}: 禁止された来歴 URL です: ${artifact.url}`);
    }

    let url;

    try {
      url = new URL(artifact.url);
    } catch {
      violations.push(`${context}: URL を解釈できません: ${artifact.url}`);
      continue;
    }

    const isOfficialSqliteVec =
      url.protocol === "https:" &&
      url.hostname === "github.com" &&
      url.pathname.startsWith(`/asg017/sqlite-vec/releases/download/${version}/`);
    const isOfficialSqlite =
      url.protocol === "https:" &&
      url.hostname === "www.sqlite.org" &&
      /^\/20\d\d\/sqlite-(?:amalgamation|src)-\d+\.zip$/u.test(url.pathname);

    if (!isOfficialSqliteVec && !isOfficialSqlite) {
      violations.push(`${context}: 公式 sqlite-vec/SQLite 以外の配布元です: ${artifact.url}`);
    }

    if (!isNonEmptyString(artifact.sha256) || !SHA256_PATTERN.test(artifact.sha256)) {
      violations.push(`${context}: sha256 が不正です。`);
    }

    if ("sha3_256" in artifact) {
      if (!isNonEmptyString(artifact.sha3_256) || !SHA3_256_PATTERN.test(artifact.sha3_256)) {
        violations.push(`${context}: sha3_256 が不正です。`);
      }
    }
  }

  for (const required of [SQLITE_VEC_AMALGAMATION, SQLITE_AMALGAMATION]) {
    const found = artifacts.find(
      (artifact) =>
        isPlainObject(artifact) &&
        artifact.name === required.name &&
        artifact.url === required.url &&
        artifact.sha256 === required.sha256 &&
        (required.sha3_256 === undefined || artifact.sha3_256 === required.sha3_256),
    );

    if (found === undefined) {
      violations.push(
        `third_party/sqlite-vec: 必須ソース成果物の記録がありません: ${required.name} (${required.url})`,
      );
    }
  }
}

function validateManifestHeaders(manifest, violations) {
  const headers = manifest.headers;

  if (!Array.isArray(headers) || headers.length === 0) {
    violations.push("third_party/sqlite-vec: headers が必要です。");
    return;
  }

  for (const [index, header] of headers.entries()) {
    const context = `third_party/sqlite-vec: headers[${index}]`;

    if (
      !isPlainObject(header) ||
      !isNonEmptyString(header.name) ||
      !isNonEmptyString(header.version)
    ) {
      violations.push(`${context}: name と version が必要です。`);
      continue;
    }

    if (typeof header.url !== "string") {
      violations.push(`${context}: url が必要です。`);
      continue;
    }

    let url;

    try {
      url = new URL(header.url);
    } catch {
      violations.push(`${context}: URL を解釈できません: ${header.url}`);
      continue;
    }

    const isOfficialSqliteHeader =
      url.protocol === "https:" &&
      url.hostname === "raw.githubusercontent.com" &&
      url.pathname.startsWith("/sqlite/sqlite/version-") &&
      url.pathname.endsWith("/src/sqlite3ext.h");

    if (!isOfficialSqliteHeader) {
      violations.push(`${context}: 公式 SQLite ヘッダー配布元ではありません: ${header.url}`);
    }

    if (!isNonEmptyString(header.sha256) || !SHA256_PATTERN.test(header.sha256)) {
      violations.push(`${context}: sha256 が不正です。`);
    }

    if (
      header.name === SQLITE3EXT_HEADER.name &&
      header.version === SQLITE3EXT_HEADER.version &&
      header.url === SQLITE3EXT_HEADER.url &&
      header.sha256 !== SQLITE3EXT_HEADER.sha256
    ) {
      violations.push(`${context}: sqlite3ext.h の SHA-256 が既知の公式値と一致しません。`);
    }
  }

  const found = headers.some(
    (header) =>
      isPlainObject(header) &&
      header.name === SQLITE3EXT_HEADER.name &&
      header.version === SQLITE3EXT_HEADER.version &&
      header.url === SQLITE3EXT_HEADER.url &&
      header.sha256 === SQLITE3EXT_HEADER.sha256,
  );

  if (!found) {
    violations.push(
      `third_party/sqlite-vec: 必須ヘッダー記録がありません: ${SQLITE3EXT_HEADER.name} ${SQLITE3EXT_HEADER.version}`,
    );
  }
}

function validateManifestToolchain(manifest, violations) {
  if (!Array.isArray(manifest.toolchain) || manifest.toolchain.length === 0) {
    violations.push("third_party/sqlite-vec: toolchain が必要です。");
    return new Map();
  }

  const versions = new Map();

  for (const [index, entry] of manifest.toolchain.entries()) {
    const context = `third_party/sqlite-vec: toolchain[${index}]`;

    if (
      !isPlainObject(entry) ||
      !isNonEmptyString(entry.name) ||
      !isNonEmptyString(entry.version)
    ) {
      violations.push(`${context}: name と version が必要です。`);
      continue;
    }

    if (
      !isNonEmptyString(entry.license) ||
      !isAllowedLicenseExpression(entry.license, THIRD_PARTY_ALLOWED_LICENSES)
    ) {
      violations.push(`${context}: 許可リスト内の license が必要です。`);
    }

    versions.set(entry.name, entry.version);
  }

  for (const requiredName of ["wasi-sdk", "binaryen", "wasm2go", "libc-gen"]) {
    if (!versions.has(requiredName)) {
      violations.push(`third_party/sqlite-vec: ツールチェーン記録がありません: ${requiredName}`);
    }
  }

  return versions;
}

function validateBuildFiles(componentDir, manifest, violations) {
  const build = manifest.build;

  if (!isPlainObject(build)) {
    violations.push("third_party/sqlite-vec: build が必要です。");
    return null;
  }

  if (!Array.isArray(build.sourceFiles) || !Array.isArray(build.outputFiles)) {
    violations.push("third_party/sqlite-vec: build.sourceFiles と build.outputFiles が必要です。");
    return null;
  }

  const sourcePaths = new Set();
  const outputPaths = new Set();

  for (const [index, entry] of build.sourceFiles.entries()) {
    const relativePath = checkFileHash(
      componentDir,
      entry,
      violations,
      `third_party/sqlite-vec: build.sourceFiles[${index}]`,
    );

    if (relativePath !== null) {
      sourcePaths.add(relativePath);
    }
  }

  for (const [index, entry] of build.outputFiles.entries()) {
    const relativePath = checkFileHash(
      componentDir,
      entry,
      violations,
      `third_party/sqlite-vec: build.outputFiles[${index}]`,
    );

    if (relativePath !== null) {
      outputPaths.add(relativePath);
    }
  }

  for (const required of SQLITE_VEC_REQUIRED_SOURCES) {
    if (!sourcePaths.has(required)) {
      violations.push(`third_party/sqlite-vec: 必須ビルドソースが記録されていません: ${required}`);
    }
  }

  for (const required of SQLITE_VEC_REQUIRED_OUTPUTS) {
    if (!outputPaths.has(required)) {
      violations.push(`third_party/sqlite-vec: 必須生成物が記録されていません: ${required}`);
    }
  }

  const buildDir = join(componentDir, "build");

  if (!existsSync(buildDir)) {
    violations.push("third_party/sqlite-vec: build/ が存在しません。");
  } else {
    for (const file of listFilesRecursive(buildDir, violations, "third_party/sqlite-vec/build")) {
      const relativePath = toPosixPath(relative(componentDir, file));

      if (!sourcePaths.has(relativePath)) {
        violations.push(
          `third_party/sqlite-vec: 来歴に記録されていないビルドソースです: ${relativePath}`,
        );
      }
    }
  }

  const vec0Dir = join(componentDir, "vec0");

  if (!existsSync(vec0Dir)) {
    violations.push("third_party/sqlite-vec: vec0/ が存在しません。");
  } else {
    for (const file of listFilesRecursive(vec0Dir, violations, "third_party/sqlite-vec/vec0")) {
      const relativePath = toPosixPath(relative(componentDir, file));

      if (!outputPaths.has(relativePath)) {
        violations.push(
          `third_party/sqlite-vec: 来歴に記録されていない生成物です: ${relativePath}`,
        );
      }
    }
  }

  return {
    outputPaths,
    sourcePaths,
  };
}

function validateSqliteVec(root, violations) {
  const componentDir = join(root, "third_party", "sqlite-vec");
  const context = "third_party/sqlite-vec";

  if (!existsSync(componentDir)) {
    violations.push(`${context}: ディレクトリーが存在しません。`);
    return null;
  }

  for (const docName of ["README.md", "NOTICE", "SQLITE-NOTICE.md"]) {
    const docPath = join(componentDir, docName);

    if (
      !existsSync(docPath) ||
      !lstatSync(docPath).isFile() ||
      readFileSync(docPath, "utf8").trim() === ""
    ) {
      violations.push(`${context}: 必須文書がありません: ${docName}`);
    }
  }

  const manifestPath = join(componentDir, PROVENANCE_JSON);

  if (!existsSync(manifestPath)) {
    violations.push(`${context}: ${PROVENANCE_JSON} が存在しません。`);
    return null;
  }

  const manifestText = readFileSync(manifestPath, "utf8");

  if (SQLITE_VEC_FORBIDDEN_ORIGIN.test(manifestText)) {
    violations.push(`${context}: 禁止された旧来歴の記載があります: ${PROVENANCE_JSON}`);
  }

  const manifest = readJsonFile(manifestPath, violations, `${context}/${PROVENANCE_JSON}`);

  if (!isPlainObject(manifest)) {
    return null;
  }

  if (manifest.schemaVersion !== 1) {
    violations.push(`${context}: schemaVersion は 1 である必要があります。`);
  }

  if (manifest.component !== "sqlite-vec") {
    violations.push(`${context}: component は sqlite-vec である必要があります。`);
  }

  if (!isNonEmptyString(manifest.version) || !/^v\d+\.\d+\.\d+$/u.test(manifest.version)) {
    violations.push(`${context}: version が不正です。`);
  }

  const upstream = manifest.upstream;

  if (!isPlainObject(upstream)) {
    violations.push(`${context}: upstream が必要です。`);
  } else {
    if (upstream.repository !== SQLITE_VEC_REPOSITORY) {
      violations.push(`${context}: upstream.repository が公式 asg017/sqlite-vec ではありません。`);
    }

    if (upstream.tag !== manifest.version) {
      violations.push(`${context}: upstream.tag が version と一致しません。`);
    }

    if (!isNonEmptyString(upstream.commit) || !COMMIT_PATTERN.test(upstream.commit)) {
      violations.push(`${context}: upstream.commit が 40 桁の小文字 16 進数ではありません。`);
    }

    if (!isNonEmptyString(upstream.buildDate)) {
      violations.push(`${context}: upstream.buildDate が必要です。`);
    }
  }

  const licenseInfo = validateLicenseSection(componentDir, manifest.license, violations, context);

  if (licenseInfo !== null) {
    for (const [fileName, expectedHash] of SQLITE_VEC_LICENSE_HASHES) {
      const filePath = join(componentDir, fileName);
      const recorded = manifest.license.files.find(
        (entry) => isPlainObject(entry) && (entry.path === fileName || entry.name === fileName),
      );

      if (recorded === undefined) {
        violations.push(`${context}: 必須ライセンスファイルが記録されていません: ${fileName}`);
        continue;
      }

      if (!existsSync(filePath)) {
        violations.push(`${context}: 必須ライセンスファイルがありません: ${fileName}`);
        continue;
      }

      if (sha256File(filePath) !== expectedHash) {
        violations.push(`${context}: 上流ライセンス本文の SHA-256 が一致しません: ${fileName}`);
      }
    }

    if (!licenseInfo.detectedIds.has("MIT") || !licenseInfo.detectedIds.has("Apache-2.0")) {
      violations.push(`${context}: MIT と Apache-2.0 の両ライセンス本文が必要です。`);
    }
  }

  if (!isPlainObject(manifest.embeddedMetadata)) {
    violations.push(`${context}: embeddedMetadata が必要です。`);
  } else {
    if (manifest.embeddedMetadata.version !== manifest.version) {
      violations.push(`${context}: embeddedMetadata.version が一致しません。`);
    }

    if (!isPlainObject(upstream) || manifest.embeddedMetadata.commit !== upstream.commit) {
      violations.push(`${context}: embeddedMetadata.commit が upstream.commit と一致しません。`);
    }

    if (!isPlainObject(upstream) || manifest.embeddedMetadata.date !== upstream.buildDate) {
      violations.push(`${context}: embeddedMetadata.date が upstream.buildDate と一致しません。`);
    }
  }

  validateReadmeConsistency(componentDir, manifest, violations, context);
  validateManifestSourceArtifacts(manifest, manifest.version, violations);
  validateManifestHeaders(manifest, violations);
  const toolchainVersions = validateManifestToolchain(manifest, violations);
  const buildFiles = validateBuildFiles(componentDir, manifest, violations);

  const vec0Text = existsSync(join(componentDir, "vec0", "vec0.go"))
    ? readFileSync(join(componentDir, "vec0", "vec0.go"), "utf8")
    : "";
  const libcText = existsSync(join(componentDir, "vec0", "libc.go"))
    ? readFileSync(join(componentDir, "vec0", "libc.go"), "utf8")
    : "";

  const wasm2goVersion = toolchainVersions.get("wasm2go");
  const libcGenVersion = toolchainVersions.get("libc-gen");

  if (!vec0Text.startsWith(`// Code generated by wasm2go ${wasm2goVersion}. DO NOT EDIT.\n`)) {
    violations.push(`${context}: vec0/vec0.go の生成ヘッダーがツールチェーン記録と一致しません。`);
  }

  if (!libcText.startsWith(`// Code generated by libc-gen ${libcGenVersion}. DO NOT EDIT.\n`)) {
    violations.push(`${context}: vec0/libc.go の生成ヘッダーがツールチェーン記録と一致しません。`);
  }

  for (const [fileName, text] of [
    ["vec0/vec0.go", vec0Text],
    ["vec0/libc.go", libcText],
  ]) {
    for (const requiredText of [
      "asg017/sqlite-vec",
      String(manifest.version),
      String(manifest.upstream?.commit ?? ""),
      String(manifest.license?.expression ?? ""),
    ]) {
      if (requiredText !== "" && !text.includes(requiredText)) {
        violations.push(
          `${context}: ${fileName} に来歴ヘッダーの記載がありません: ${requiredText}`,
        );
      }
    }
  }

  if (isPlainObject(manifest.embeddedMetadata)) {
    for (const metadataText of [
      `Version: ${manifest.embeddedMetadata.version}`,
      `Date: ${manifest.embeddedMetadata.date}`,
      `Commit: ${manifest.embeddedMetadata.commit}`,
    ]) {
      if (!vec0Text.includes(metadataText)) {
        violations.push(
          `${context}: vec0/vec0.go に組み込みバージョン情報がありません: ${metadataText}`,
        );
      }
    }
  }

  const listedFiles = new Set();
  const licensePaths = licenseInfo?.recordedPaths ?? new Set();

  for (const relativePath of licensePaths) {
    listedFiles.add(relativePath);
  }

  for (const relativePath of buildFiles?.sourcePaths ?? []) {
    listedFiles.add(relativePath);
  }

  for (const relativePath of buildFiles?.outputPaths ?? []) {
    listedFiles.add(relativePath);
  }

  for (const file of listFilesRecursive(componentDir, violations, context)) {
    const relativePath = toPosixPath(relative(componentDir, file));

    if (SQLITE_VEC_DOC_FILES.has(relativePath) || listedFiles.has(relativePath)) {
      continue;
    }

    violations.push(`${context}: 来歴に記録されていないファイルがあります: ${relativePath}`);
  }

  for (const file of listFilesRecursive(componentDir, [], context)) {
    if (SQLITE_VEC_FORBIDDEN_ORIGIN.test(readFileSync(file, "utf8"))) {
      violations.push(
        `${context}: 禁止された旧来歴の記載があります: ${toPosixPath(relative(componentDir, file))}`,
      );
    }
  }

  return manifest;
}

function validateNoticeDirectory(dir, violations, context) {
  const licenseFiles = collectLicenseFiles(dir);

  if (licenseFiles.length === 0) {
    violations.push(`${context}: ライセンスファイルがありません。`);
  } else {
    for (const file of licenseFiles) {
      validateLicenseText(file, violations, context);
    }
  }

  const jsonPath = join(dir, PROVENANCE_JSON);
  const mdPath = join(dir, PROVENANCE_MD);

  if (existsSync(jsonPath)) {
    validateGenericManifest(dir, violations, context);
  } else if (existsSync(mdPath)) {
    if (readFileSync(mdPath, "utf8").trim() === "") {
      violations.push(`${context}: ${PROVENANCE_MD} が空です。`);
    }
  } else {
    violations.push(`${context}: ${PROVENANCE_JSON} または ${PROVENANCE_MD} がありません。`);
  }

  for (const file of listFilesRecursive(dir, violations, context)) {
    const name = basename(file);

    if (
      !LICENSE_FILE_PATTERN.test(name) &&
      name !== PROVENANCE_JSON &&
      name !== PROVENANCE_MD &&
      name !== "PATENTS" &&
      name !== "README.md" &&
      name !== "NOTICE"
    ) {
      violations.push(
        `${context}: 想定外のファイルがあります: ${toPosixPath(relative(dir, file))}`,
      );
    }
  }
}

function validateLicensesDirectory(root, violations) {
  const licensesDir = join(root, "third_party", "licenses");
  const context = "third_party/licenses";

  if (!existsSync(licensesDir)) {
    violations.push(`${context}: ディレクトリーが存在しません。`);
    return [];
  }

  const goModulesPath = join(licensesDir, "go-modules.txt");

  if (!existsSync(goModulesPath) || !lstatSync(goModulesPath).isFile()) {
    violations.push(`${context}: go-modules.txt がありません。`);
  } else {
    const text = readFileSync(goModulesPath, "utf8");

    if (!text.startsWith("MotherBase Go module third-party licenses and notices\n")) {
      violations.push(`${context}: go-modules.txt に生成ヘッダーがありません。`);
    }

    if (!text.includes("Generated by scripts/check-go-licenses.mjs")) {
      violations.push(`${context}: go-modules.txt が生成スクリプトを明記していません。`);
    }

    if (!text.includes("\nModule: ")) {
      violations.push(`${context}: go-modules.txt にモジュール記録がありません。`);
    }

    if (/luist18/iu.test(text)) {
      violations.push(`${context}: go-modules.txt に廃止対象モジュールが残っています。`);
    }

    for (const id of detectLicenseIds(text)) {
      if (!isAllowedLicenseExpression(id, THIRD_PARTY_ALLOWED_LICENSES)) {
        violations.push(`${context}: go-modules.txt に許可リスト外のライセンスがあります: ${id}`);
      }
    }
  }

  const validated = [];

  for (const entry of readdirSync(licensesDir, { withFileTypes: true }).toSorted((a, b) =>
    a.name.localeCompare(b.name, "en"),
  )) {
    if (entry.name === "go-modules.txt" && entry.isFile()) {
      continue;
    }

    if (!entry.isDirectory()) {
      violations.push(`${context}: ディレクトリー以外の要素が想定外です: ${entry.name}`);
      continue;
    }

    const dirContext = `${context}/${entry.name}`;
    validateNoticeDirectory(join(licensesDir, entry.name), violations, dirContext);
    validated.push(entry.name);
  }

  return validated;
}

function validateUnknownThirdPartyComponents(root, violations) {
  const thirdPartyDir = join(root, "third_party");
  const handled = new Set(["licenses", "sqlite-vec"]);

  for (const entry of readdirSync(thirdPartyDir, { withFileTypes: true }).toSorted((a, b) =>
    a.name.localeCompare(b.name, "en"),
  )) {
    if (handled.has(entry.name)) {
      continue;
    }

    if (!entry.isDirectory()) {
      violations.push(`third_party: 想定外のファイルがあります: ${entry.name}`);
      continue;
    }

    const dirContext = `third_party/${entry.name}`;
    const componentDir = join(thirdPartyDir, entry.name);
    const manifest = validateGenericManifest(componentDir, violations, dirContext);

    if (isPlainObject(manifest)) {
      validateReadmeConsistency(componentDir, manifest, violations, dirContext);
    }
  }
}

function validateGoModOrigin(root, violations) {
  for (const fileName of ["go.mod", "go.sum"]) {
    const filePath = join(root, fileName);

    if (!existsSync(filePath)) {
      violations.push(`${fileName}: ファイルが存在しません。`);
      continue;
    }

    if (SQLITE_VEC_FORBIDDEN_ORIGIN.test(readFileSync(filePath, "utf8"))) {
      violations.push(`${fileName}: 廃止対象の luist18 モジュール参照が残っています。`);
    }
  }
}

function checkThirdPartyLicenses({ root = ROOT } = {}) {
  const resolvedRoot = resolve(root);
  const violations = [];
  const sqliteVec = validateSqliteVec(resolvedRoot, violations);
  const licenseDirs = validateLicensesDirectory(resolvedRoot, violations);

  validateUnknownThirdPartyComponents(resolvedRoot, violations);
  validateGoModOrigin(resolvedRoot, violations);

  return {
    sqliteVec,
    violations,
    licenseDirs,
  };
}

function parseArgs(args) {
  let root = ROOT;

  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];

    if (arg === "-h" || arg === "--help") {
      return { help: true };
    }

    if (arg === "--root") {
      const value = args[i + 1];

      if (value === undefined) {
        throw new Error("--root にはディレクトリーが必要です。");
      }

      root = resolve(value);
      i += 1;
      continue;
    }

    throw new Error(`不明な引数です: ${arg}`);
  }

  return {
    help: false,
    root,
  };
}

function main() {
  const options = parseArgs(process.argv.slice(2));

  if (options.help) {
    printHelp();
    return;
  }

  const { sqliteVec, violations, licenseDirs } = checkThirdPartyLicenses({ root: options.root });

  if (violations.length > 0) {
    console.error(`third_party のライセンス・来歴違反が ${violations.length} 件検出されました:`);

    for (const violation of violations) {
      console.error(`  - ${violation}`);
    }

    process.exitCode = 1;
    return;
  }

  console.log(
    `third_party のライセンス・来歴検査に合格しました（sqlite-vec ${sqliteVec.version}, 通知ディレクトリー ${licenseDirs.length} 件）。`,
  );
}

if (isMainModule(import.meta.filename)) {
  try {
    main();
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}

export { validateSqliteVec, checkThirdPartyLicenses, validateLicensesDirectory };
