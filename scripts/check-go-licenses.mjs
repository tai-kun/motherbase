#!/usr/bin/env node

import { spawnSync } from "node:child_process";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { sep, join, resolve, relative } from "node:path";

import { ALLOWED_LICENSES, isAllowedLicenseExpression } from "./check-licenses.mjs";
import { isMainModule } from "./lib/main-module.mjs";
import { ROOT } from "./lib/project-paths.mjs";

const MAIN_MODULE_PATH = "github.com/tai-kun/motherbase";
const GO_ALLOWED_LICENSES = new Set([...ALLOWED_LICENSES, "MIT-0"]);
const LICENSE_FILE_PATTERN = /^(?:LICEN[CS]E|COPYING|COPYRIGHT|UNLICENSE)(?:[._-].*)?$/iu;
const NOTICE_FILE_PATTERN = /^NOTICE(?:[._-].*)?$/iu;
const SPDX_IDENTIFIER_PATTERN = /SPDX-License-Identifier:\s*(.+)/giu;

function printHelp() {
  console.log(`使い方: node scripts/check-go-licenses.mjs [--write-notices] [--root <dir>]

go list -deps ./... から Go のビルド依存モジュールを取得し、モジュールキャッシュ内の
LICENSE/COPYING/NOTICE ファイルとライセンス本文を検査します。許可リスト外・不明・
ライセンスファイルなしのモジュールがあれば失敗します。--write-notices を指定すると
third_party/licenses/go-modules.txt にライセンス本文を書き出します。`);
}

function extractSpdxIds(expression) {
  const tokens = expression
    .replaceAll(/[()]/gu, " ")
    .split(/\s+/u)
    .filter((token) => token !== "");
  const ids = [];
  let skipException = false;

  for (const token of tokens) {
    const upper = token.toUpperCase();

    if (upper === "OR" || upper === "AND") {
      skipException = false;
      continue;
    }

    if (upper === "WITH") {
      skipException = true;
      continue;
    }

    if (skipException) {
      skipException = false;
      continue;
    }

    ids.push(token.replace(/\+$/u, ""));
  }

  return ids;
}

function detectLicenseIds(text) {
  const ids = new Set();
  const normalized = text.replaceAll(/\s+/gu, " ").trim();

  for (const match of text.matchAll(SPDX_IDENTIFIER_PATTERN)) {
    const expression = match[1]
      .replace(/\*\/\s*$/u, "")
      .replace(/-->\s*$/u, "")
      .trim();

    for (const id of extractSpdxIds(expression)) {
      ids.add(id);
    }
  }

  if (/MIT No Attribution/iu.test(normalized)) {
    ids.add("MIT-0");
  } else if (
    /Permission is hereby granted, free of charge, to any person obtaining a copy/iu.test(
      normalized,
    ) &&
    /THE SOFTWARE IS PROVIDED ["“]?AS IS["”]?/iu.test(normalized)
  ) {
    ids.add("MIT");
  }

  if (
    /Apache License,? Version 2\.0/iu.test(normalized) ||
    /Licensed under the Apache License,? Version 2\.0/iu.test(normalized) ||
    /apache\.org\/licenses\/LICENSE-2\.0/iu.test(normalized)
  ) {
    ids.add("Apache-2.0");
  }

  const hasBsdRedistribution =
    /Redistribution and use in source and binary forms, with or without modification/iu.test(
      normalized,
    ) ||
    (/Redistributions of source code must retain/iu.test(normalized) &&
      /Redistributions in binary form must reproduce/iu.test(normalized));

  if (hasBsdRedistribution) {
    if (
      /Neither the name|may not be used to endorse or promote products derived/iu.test(normalized)
    ) {
      ids.add("BSD-3-Clause");
    } else {
      ids.add("BSD-2-Clause");
    }
  }

  if (
    /Permission to use, copy, modify, and(?:\/or)? distribute this software for any purpose with or without fee is hereby granted/iu.test(
      normalized,
    )
  ) {
    if (
      /provided that the above copyright notice and this permission notice appear in all copies/iu.test(
        normalized,
      )
    ) {
      ids.add("ISC");
    } else {
      ids.add("0BSD");
    }
  }

  if (/Mozilla Public License Version 2\.0/iu.test(normalized) || /MPL-2\.0/u.test(normalized)) {
    ids.add("MPL-2.0");
  }

  if (/CC0 1\.0 Universal/iu.test(normalized)) {
    ids.add("CC0-1.0");
  }

  if (/This is free and unencumbered software released into the public domain/iu.test(normalized)) {
    ids.add("Unlicense");
  }

  if (/Blue Oak Model License/iu.test(normalized)) {
    ids.add("BlueOak-1.0.0");
  }

  if (
    /This software is provided 'as-is', without any express or implied warranty/iu.test(
      normalized,
    ) &&
    /Altered source versions must be plainly marked/iu.test(normalized)
  ) {
    ids.add("Zlib");
  }

  if (/Python License, Version 2\.0/iu.test(normalized)) {
    ids.add("Python-2.0");
  }

  if (/GNU AFFERO GENERAL PUBLIC LICENSE Version 3/iu.test(normalized)) {
    ids.add("AGPL-3.0-only");
  }

  if (/GNU GENERAL PUBLIC LICENSE Version 3/iu.test(normalized)) {
    ids.add("GPL-3.0-only");
  }

  if (/GNU GENERAL PUBLIC LICENSE Version 2/iu.test(normalized)) {
    ids.add("GPL-2.0-only");
  }

  if (/GNU LESSER GENERAL PUBLIC LICENSE Version 3/iu.test(normalized)) {
    ids.add("LGPL-3.0-only");
  }

  if (/GNU LESSER GENERAL PUBLIC LICENSE Version 2\.1/iu.test(normalized)) {
    ids.add("LGPL-2.1-only");
  }

  if (/Server Side Public License/iu.test(normalized)) {
    ids.add("SSPL-1.0");
  }

  return [...ids].toSorted((a, b) => a.localeCompare(b, "en"));
}

function listModuleFiles(moduleDir) {
  let entries;

  try {
    entries = readdirSync(moduleDir, { withFileTypes: true });
  } catch (error) {
    return {
      unreadable: error instanceof Error ? error.message : String(error),
      noticeFiles: [],
      licenseFiles: [],
    };
  }

  entries.sort((a, b) => a.name.localeCompare(b.name, "en"));

  const licenseFiles = [];
  const noticeFiles = [];

  for (const entry of entries) {
    if (!entry.isFile()) {
      continue;
    }

    const filePath = join(moduleDir, entry.name);

    if (LICENSE_FILE_PATTERN.test(entry.name)) {
      licenseFiles.push({
        name: entry.name,
        text: readFileSync(filePath, "utf8"),
      });
    } else if (NOTICE_FILE_PATTERN.test(entry.name)) {
      noticeFiles.push({
        name: entry.name,
        text: readFileSync(filePath, "utf8"),
      });
    }
  }

  return {
    noticeFiles,
    licenseFiles,
  };
}

function scanModuleLicenses(moduleDir) {
  if (typeof moduleDir !== "string" || moduleDir === "") {
    return {
      licenses: [],
      unreadable: "モジュールディレクトリが不明です",
      noticeFiles: [],
      licenseFiles: [],
    };
  }

  const listed = listModuleFiles(moduleDir);

  if (listed.unreadable !== undefined) {
    return {
      licenses: [],
      unreadable: listed.unreadable,
      noticeFiles: [],
      licenseFiles: [],
    };
  }

  const licenseFiles = listed.licenseFiles.map((file) => ({
    ...file,
    licenses: detectLicenseIds(file.text),
  }));
  const licenses = [...new Set(licenseFiles.flatMap((file) => file.licenses))].toSorted((a, b) =>
    a.localeCompare(b, "en"),
  );

  return {
    licenses,
    noticeFiles: listed.noticeFiles,
    licenseFiles,
  };
}

function isExemptModule(module, root = ROOT) {
  if (typeof module !== "object" || module === null) {
    return false;
  }

  if (module.main === true || module.path === MAIN_MODULE_PATH) {
    return true;
  }

  if (typeof module.dir !== "string" || module.dir === "") {
    return false;
  }

  const rel = relative(root, module.dir);

  return rel === "third_party" || rel.startsWith(`third_party${sep}`);
}

function analyzeModule(module, allowed = GO_ALLOWED_LICENSES) {
  const scan = scanModuleLicenses(module?.dir);
  const base = {
    ...module,
    ...scan,
  };

  if (scan.unreadable !== undefined) {
    return {
      ...base,
      status: "unreadable",
      reason: `モジュールディレクトリを読み取れません: ${scan.unreadable}`,
    };
  }

  if (scan.licenseFiles.length === 0) {
    return {
      ...base,
      status: "no-license",
      reason: "LICENSE/COPYING/UNLICENSE ファイルが見つかりません",
    };
  }

  if (scan.licenses.length === 0) {
    return {
      ...base,
      status: "unknown",
      reason: "ライセンス本文を認識できません",
    };
  }

  const disallowed = scan.licenses.filter((id) => !isAllowedLicenseExpression(id, allowed));

  if (disallowed.length > 0) {
    return {
      ...base,
      status: "disallowed",
      disallowed,
      reason: `許可リスト外のライセンス: ${disallowed.join(", ")}`,
    };
  }

  return {
    ...base,
    status: "allowed",
    reason: "",
  };
}

function parseGoListOutput(output) {
  const seen = new Map();

  for (const line of output.split(/\r?\n/u)) {
    if (line.trim() === "") {
      continue;
    }

    const [path, version = "", dir = "", replace = ""] = line.split("\t");

    if (!path) {
      continue;
    }

    const key = `${path}\u0000${version}\u0000${dir}\u0000${replace}`;

    if (!seen.has(key)) {
      seen.set(key, {
        dir,
        path,
        replace,
        version,
      });
    }
  }

  return [...seen.values()].toSorted(
    (a, b) => a.path.localeCompare(b.path, "en") || a.version.localeCompare(b.version, "en"),
  );
}

function readGoBuildModules(root = ROOT) {
  const format =
    "{{if .Module}}{{if not .Module.Main}}{{.Module.Path}}\t{{.Module.Version}}\t{{.Module.Dir}}\t{{if .Module.Replace}}{{.Module.Replace.Path}}{{end}}{{end}}{{end}}";
  const result = spawnSync("go", ["list", "-deps", "-f", format, "./..."], {
    cwd: root,
    encoding: "utf8",
    maxBuffer: 20 * 1024 * 1024,
  });

  if (result.error !== undefined) {
    throw new Error(`go list を起動できませんでした: ${result.error.message}`);
  }

  if (result.status !== 0) {
    const detail = `${result.stderr ?? ""}\n${result.stdout ?? ""}`.trim();
    throw new Error(
      `go list -deps が失敗しました（終了コード: ${result.status ?? "不明"}）。${detail === "" ? "" : `\n${detail}`}`,
    );
  }

  return parseGoListOutput(result.stdout);
}

function checkGoModuleLicenses(modules, { root = ROOT, allowed = GO_ALLOWED_LICENSES } = {}) {
  const results = [];
  const exempt = [];

  for (const module of modules) {
    if (isExemptModule(module, root)) {
      exempt.push(module);
      continue;
    }

    results.push(analyzeModule(module, allowed));
  }

  return {
    exempt,
    results,
    violations: results.filter((result) => result.status !== "allowed"),
  };
}

function checkGoLicenses({
  root = ROOT,
  allowed = GO_ALLOWED_LICENSES,
  listModules = readGoBuildModules,
} = {}) {
  const modules = listModules(root);

  return checkGoModuleLicenses(modules, {
    root,
    allowed,
  });
}

function ensureTrailingNewline(text) {
  return text.endsWith("\n") ? text : `${text}\n`;
}

function buildGoNotices(results) {
  const lines = [
    "MotherBase Go module third-party licenses and notices",
    "Generated by scripts/check-go-licenses.mjs --write-notices.",
    "",
    "This file aggregates the LICENSE/COPYING/NOTICE files of Go modules used by the",
    "MotherBase build (`go list -deps ./...`). License texts are reproduced verbatim.",
    "",
  ];

  for (const result of results.toSorted(
    (a, b) => a.path.localeCompare(b.path, "en") || a.version.localeCompare(b.version, "en"),
  )) {
    lines.push(
      "=".repeat(80),
      `Module: ${result.path}${result.version === "" ? "" : `@${result.version}`}`,
      `License IDs: ${result.licenses.join(", ")}`,
      "",
    );

    for (const file of result.licenseFiles.toSorted((a, b) => a.name.localeCompare(b.name, "en"))) {
      lines.push(
        `--- LICENSE FILE: ${file.name} ---`,
        ensureTrailingNewline(file.text).trimEnd(),
        "",
      );
    }

    for (const file of result.noticeFiles.toSorted((a, b) => a.name.localeCompare(b.name, "en"))) {
      lines.push(
        `--- NOTICE FILE: ${file.name} ---`,
        ensureTrailingNewline(file.text).trimEnd(),
        "",
      );
    }
  }

  return `${lines.join("\n").trimEnd()}\n`;
}

function writeGoNotices(root, noticesText) {
  const outputPath = join(root, "third_party", "licenses", "go-modules.txt");
  mkdirSync(join(root, "third_party", "licenses"), { recursive: true });
  writeFileSync(outputPath, noticesText, "utf8");
  return outputPath;
}

function formatViolation(result) {
  const version = result.version === "" ? "" : `@${result.version}`;
  const location = result.dir === "" ? "" : ` (${result.dir})`;

  return `  - ${result.path}${version}${location}: ${result.reason}`;
}

function parseArgs(args) {
  let writeNotices = false;
  let root = ROOT;

  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];

    if (arg === "-h" || arg === "--help") {
      return { help: true };
    }

    if (arg === "--write-notices") {
      writeNotices = true;
      continue;
    }

    if (arg === "--root") {
      const value = args[i + 1];

      if (value === undefined) {
        throw new Error("--root にはディレクトリが必要です。");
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
    writeNotices,
  };
}

function main() {
  const options = parseArgs(process.argv.slice(2));

  if (options.help) {
    printHelp();
    return;
  }

  const { exempt, results, violations } = checkGoLicenses({ root: options.root });

  if (violations.length > 0) {
    console.error(`Go 依存モジュールのライセンス違反が ${violations.length} 件検出されました:`);

    for (const violation of violations) {
      console.error(formatViolation(violation));
    }

    process.exitCode = 1;
    return;
  }

  const licenseNames = [...new Set(results.flatMap((result) => result.licenses))].toSorted((a, b) =>
    a.localeCompare(b, "en"),
  );
  let suffix = "";

  if (options.writeNotices) {
    const outputPath = writeGoNotices(options.root, buildGoNotices(results));
    suffix = ` ${relative(process.cwd(), outputPath) || outputPath} に書き出しました。`;
  }

  const exemptSuffix =
    exempt.length > 0 ? `（ローカル third_party 等の除外 ${exempt.length} 件）` : "";
  console.log(
    `Go のビルド依存モジュール ${results.length} 件のライセンスはすべて許可リスト内です（${licenseNames.join(", ")}）。${exemptSuffix}${suffix}`,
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

export {
  analyzeModule,
  buildGoNotices,
  extractSpdxIds,
  isExemptModule,
  writeGoNotices,
  checkGoLicenses,
  formatViolation,
  detectLicenseIds,
  parseGoListOutput,
  readGoBuildModules,
  scanModuleLicenses,
  GO_ALLOWED_LICENSES,
  checkGoModuleLicenses,
};
