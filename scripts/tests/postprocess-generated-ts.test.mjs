import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { promises as fs } from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { renameGeneratedTsModules } from "../postprocess-generated-ts.mjs";

test("生成済みファイルを kebab-case に改名し相対 import を書き換える", async () => {
  // Arrange
  const genDir = await fs.mkdtemp(path.join(os.tmpdir(), "motherbase-gen-"));
  const caseDir = path.join(genDir, "motherbase", "v1");
  await fs.mkdir(caseDir, { recursive: true });
  await fs.writeFile(
    path.join(caseDir, "common_pb.ts"),
    'export enum Role { ADMIN = 1 }\nimport { fileDesc } from "@bufbuild/protobuf/codegenv2";\n',
  );
  await fs.writeFile(
    path.join(caseDir, "auth_pb.ts"),
    'import { Role } from "./common_pb";\nexport type User = { role: Role };\n',
  );

  // Act
  const changedFiles = await renameGeneratedTsModules(genDir);
  const entries = (await fs.readdir(caseDir)).sort();
  const authContent = await fs.readFile(path.join(caseDir, "auth-pb.ts"), "utf8");
  const idempotentChanges = await renameGeneratedTsModules(genDir);

  // Assert
  assert.equal(changedFiles, 3);
  assert.deepEqual(entries, ["auth-pb.ts", "common-pb.ts"]);
  assert.match(authContent, /from "\.\/common-pb"/u);
  assert.equal(idempotentChanges, 0);

  await fs.rm(genDir, {
    force: true,
    recursive: true,
  });
});

test("CLI 引数で指定したディレクトリの生成済みファイルを正規化する", async () => {
  // Arrange
  const genDir = await fs.mkdtemp(path.join(os.tmpdir(), "motherbase-gen-cli-"));
  const caseDir = path.join(genDir, "motherbase", "v1");
  await fs.mkdir(caseDir, { recursive: true });
  await fs.writeFile(path.join(caseDir, "common_pb.ts"), "export enum Role { ADMIN = 1 }\n");
  const scriptPath = path.resolve(import.meta.dirname, "..", "postprocess-generated-ts.mjs");

  // Act
  const result = spawnSync(process.execPath, [scriptPath, genDir], { encoding: "utf8" });
  const entries = (await fs.readdir(caseDir)).sort();

  // Assert
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(entries, ["common-pb.ts"]);

  await fs.rm(genDir, {
    force: true,
    recursive: true,
  });
});
