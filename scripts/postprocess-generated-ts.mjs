#!/usr/bin/env node

import { promises as fs } from "node:fs";
import path from "node:path";

import { isMainModule } from "./lib/main-module.mjs";

const DEFAULT_GEN_DIR = path.resolve(import.meta.dirname, "..", "packages", "api", "src", "gen");

async function collectTsFiles(dir) {
  const entries = await fs.readdir(dir, { withFileTypes: true });
  const files = [];

  for (const entry of entries) {
    const entryPath = path.join(dir, entry.name);

    if (entry.isDirectory()) {
      files.push(...(await collectTsFiles(entryPath)));
    } else if (entry.isFile() && entry.name.endsWith(".ts")) {
      files.push(entryPath);
    }
  }

  return files;
}

function toKebabCaseFilename(filename) {
  return filename.replaceAll("_", "-");
}

function rewriteRelativeSpecifier(specifier) {
  const slashIndex = specifier.lastIndexOf("/");
  const directory = specifier.slice(0, slashIndex + 1);
  const filename = specifier.slice(slashIndex + 1);

  return `${directory}${toKebabCaseFilename(filename)}`;
}

function rewriteRelativeImports(content) {
  return content.replaceAll(
    /((?:from|import)\s*\(?\s*["'])(\.\.?\/[^"']+)(["'])/gu,
    (_match, prefix, specifier, quote) => `${prefix}${rewriteRelativeSpecifier(specifier)}${quote}`,
  );
}

async function renameGeneratedTsModules(genDir = DEFAULT_GEN_DIR) {
  const files = await collectTsFiles(genDir);
  let changedFiles = 0;

  for (const file of files) {
    const directory = path.dirname(file);
    const filename = path.basename(file);
    const nextFilename = toKebabCaseFilename(filename);

    if (nextFilename !== filename) {
      await fs.rename(file, path.join(directory, nextFilename));
      changedFiles += 1;
    }
  }

  for (const file of await collectTsFiles(genDir)) {
    const content = await fs.readFile(file, "utf8");
    const nextContent = rewriteRelativeImports(content);

    if (nextContent !== content) {
      await fs.writeFile(file, nextContent);
      changedFiles += 1;
    }
  }

  return changedFiles;
}

async function main(
  genDir = process.argv[2] === undefined ? DEFAULT_GEN_DIR : path.resolve(process.argv[2]),
) {
  const changedFiles = await renameGeneratedTsModules(genDir);

  console.log(`生成済み TypeScript のファイル名と import を正規化しました（${changedFiles} 件）。`);
}

if (isMainModule(import.meta.filename)) {
  try {
    await main();
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}

export {
  toKebabCaseFilename,
  rewriteRelativeImports,
  renameGeneratedTsModules,
  rewriteRelativeSpecifier,
};
