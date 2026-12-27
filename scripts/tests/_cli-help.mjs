import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";

import { ROOT } from "../lib/project-paths.mjs";

export function assertCliHelp(scriptName, patterns = []) {
  const result = spawnSync(process.execPath, [`scripts/${scriptName}`, "--help"], {
    cwd: ROOT,
    encoding: "utf8",
  });

  assert.strictEqual(result.status, 0);
  assert.match(result.stdout, /使い方/u);
  for (const pattern of patterns) {
    assert.match(result.stdout, pattern);
  }
  assert.strictEqual(result.stderr, "");
}
