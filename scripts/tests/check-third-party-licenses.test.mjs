import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import {
  rmSync,
  mkdirSync,
  renameSync,
  unlinkSync,
  copyFileSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { test, describe } from "node:test";

import { ROOT } from "../lib/project-paths.mjs";

function runLicenseGate() {
  return spawnSync(process.execPath, ["scripts/check-licenses.mjs"], {
    cwd: ROOT,
    encoding: "utf8",
  });
}

function gateOutput(result) {
  return `${result.stdout ?? ""}\n${result.stderr ?? ""}`;
}

void describe("check-licenses third_party coverage", () => {
  void test("現行リポジトリではライセンスゲートが成功する", () => {
    const result = runLicenseGate();

    assert.equal(result.status, 0, gateOutput(result));
  });

  void test("third_party 配下にライセンス欠落の第三者コードがあれば失敗する", (t) => {
    const dummyDir = join(ROOT, "third_party", `license-gate-dummy-${randomUUID()}`);
    mkdirSync(dummyDir, { recursive: true });
    writeFileSync(
      join(dummyDir, "vendored.go"),
      "package vendoreddummy\n\n// Vendored third-party code without any license file.\n",
      "utf8",
    );
    t.after(() =>
      rmSync(dummyDir, {
        force: true,
        recursive: true,
      }),
    );

    const result = runLicenseGate();

    assert.notEqual(
      result.status,
      0,
      `ライセンス欠落の third_party が通過した: ${gateOutput(result)}`,
    );
    assert.match(gateOutput(result), /third_party/u);
  });

  void test("sqlite-vec のライセンス本文が欠落すれば失敗する", (t) => {
    const licensePath = join(ROOT, "third_party", "sqlite-vec", "LICENSE-MIT");
    const backupPath = join(ROOT, "third_party", "sqlite-vec", "LICENSE-MIT.gate-test-backup");
    copyFileSync(licensePath, backupPath);
    unlinkSync(licensePath);
    t.after(() => {
      renameSync(backupPath, licensePath);
    });

    const result = runLicenseGate();

    assert.notEqual(result.status, 0, `LICENSE-MIT 欠落が通過した: ${gateOutput(result)}`);
  });

  void test("sqlite-vec の来歴バージョンが整合しなければ失敗する", (t) => {
    const readmePath = join(ROOT, "third_party", "sqlite-vec", "README.md");
    const original = readFileSync(readmePath, "utf8");
    writeFileSync(readmePath, original.replaceAll("v0.1.9", "v9.9.9"), "utf8");
    t.after(() => writeFileSync(readmePath, original, "utf8"));

    const result = runLicenseGate();

    assert.notEqual(result.status, 0, `来歴バージョン不整合が通過した: ${gateOutput(result)}`);
  });

  void test("第三者通知の欠落があれば失敗する", (t) => {
    const noticesPath = join(ROOT, "third_party", "licenses", "go-modules.txt");
    const backupPath = join(ROOT, "third_party", "licenses", "go-modules.txt.gate-test-backup");
    copyFileSync(noticesPath, backupPath);
    unlinkSync(noticesPath);
    t.after(() => {
      renameSync(backupPath, noticesPath);
    });

    const result = runLicenseGate();

    assert.notEqual(result.status, 0, `第三者通知欠落が通過した: ${gateOutput(result)}`);
  });
});
