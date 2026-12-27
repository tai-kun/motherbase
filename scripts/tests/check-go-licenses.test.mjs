import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { rmSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test, describe } from "node:test";

import {
  analyzeModule,
  buildGoNotices,
  extractSpdxIds,
  isExemptModule,
  detectLicenseIds,
  parseGoListOutput,
  scanModuleLicenses,
} from "../check-go-licenses.mjs";
import { ROOT } from "../lib/project-paths.mjs";

const MIT_TEXT = `MIT License

Copyright (c) 2026 Test

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY.
`;

const APACHE_TEXT = `Apache License
Version 2.0, January 2004
http://www.apache.org/licenses/

TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION
`;

const BSD_3_TEXT = `Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met:

* Redistributions of source code must retain the above copyright notice.
* Redistributions in binary form must reproduce the above copyright notice.
* Neither the name of the copyright holder nor the names of its contributors may be used to endorse or promote products derived from this software.
`;

const BSD_2_TEXT = `Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met:

* Redistributions of source code must retain the above copyright notice.
* Redistributions in binary form must reproduce the above copyright notice.
`;

const ISC_TEXT = `ISC License

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.
`;

const MPL_TEXT = `Mozilla Public License Version 2.0

1. Definitions
`;

const GPL_TEXT = `GNU GENERAL PUBLIC LICENSE
Version 3, 29 June 2007
`;

function makeTempDir(t, prefix = "motherbase-go-license-") {
  const dir = mkdtempSync(join(tmpdir(), prefix));
  t.after(() =>
    rmSync(dir, {
      force: true,
      recursive: true,
    }),
  );
  return dir;
}

function writeFiles(dir, files) {
  for (const [name, content] of Object.entries(files)) {
    const path = join(dir, name);
    mkdirSync(join(path, ".."), { recursive: true });
    writeFileSync(path, content, "utf8");
  }
}

function makeSyntheticNolicProject(t) {
  const base = join(ROOT, ".tmp");
  mkdirSync(base, { recursive: true });
  const root = mkdtempSync(join(base, "go-license-nolic-"));
  t.after(() =>
    rmSync(root, {
      force: true,
      recursive: true,
    }),
  );

  writeFiles(root, {
    "go.mod": `module example.com/check

go 1.27.0

require example.com/nolic v0.0.0

replace example.com/nolic => ./nolic
`,
    "main.go": `package main

import _ "example.com/nolic"

func main() {}
`,
    "nolic/go.mod": `module example.com/nolic

go 1.27.0
`,
    "nolic/nolic.go": `package nolic
`,
  });

  return root;
}

function makeSyntheticAllowedProject(t, licenseText) {
  const base = join(ROOT, ".tmp");
  mkdirSync(base, { recursive: true });
  const root = mkdtempSync(join(base, "go-license-allowed-"));
  t.after(() =>
    rmSync(root, {
      force: true,
      recursive: true,
    }),
  );

  writeFiles(root, {
    "go.mod": `module example.com/check

go 1.27.0

require example.com/mitdep v0.0.0

replace example.com/mitdep => ./mitdep
`,
    "main.go": `package main

import _ "example.com/mitdep"

func main() {}
`,
    "mitdep/go.mod": `module example.com/mitdep

go 1.27.0
`,
    "mitdep/NOTICE": "mitdep notice\n",
    "mitdep/LICENSE": licenseText,
    "mitdep/mitdep.go": `package mitdep
`,
  });

  return root;
}

void describe("detectLicenseIds", () => {
  void test("MIT/Apache/BSD/ISC/MPL/CC0/MIT-0 を認識する", () => {
    assert.deepStrictEqual(detectLicenseIds(MIT_TEXT), ["MIT"]);
    assert.deepStrictEqual(detectLicenseIds(APACHE_TEXT), ["Apache-2.0"]);
    assert.deepStrictEqual(detectLicenseIds(BSD_3_TEXT), ["BSD-3-Clause"]);
    assert.deepStrictEqual(detectLicenseIds(BSD_2_TEXT), ["BSD-2-Clause"]);
    assert.deepStrictEqual(detectLicenseIds(ISC_TEXT), ["ISC"]);
    assert.deepStrictEqual(detectLicenseIds(MPL_TEXT), ["MPL-2.0"]);
    assert.deepStrictEqual(detectLicenseIds("CC0 1.0 Universal\n"), ["CC0-1.0"]);
    assert.deepStrictEqual(
      detectLicenseIds(
        `MIT No Attribution License\nPermission is hereby granted, free of charge ${"x"}\nTHE SOFTWARE IS PROVIDED "AS IS"`,
      ),
      ["MIT-0"],
    );
  });

  void test("複数ライセンスと SPDX 識別子を抽出する", () => {
    assert.deepStrictEqual(detectLicenseIds(`${MIT_TEXT}\n${APACHE_TEXT}`), ["Apache-2.0", "MIT"]);
    assert.deepStrictEqual(detectLicenseIds("SPDX-License-Identifier: MIT OR Apache-2.0\n"), [
      "Apache-2.0",
      "MIT",
    ]);
    assert.deepStrictEqual(detectLicenseIds(GPL_TEXT), ["GPL-3.0-only"]);
  });

  void test("未知の本文は空配列を返す", () => {
    assert.deepStrictEqual(detectLicenseIds("No license granted.\n"), []);
  });
});

void describe("extractSpdxIds", () => {
  void test("OR/AND/WITH を含む SPDX 式から ID を抽出する", () => {
    assert.deepStrictEqual(extractSpdxIds("(MIT OR Apache-2.0)"), ["MIT", "Apache-2.0"]);
    assert.deepStrictEqual(extractSpdxIds("GPL-2.0-only WITH Classpath-exception-2.0"), [
      "GPL-2.0-only",
    ]);
    assert.deepStrictEqual(extractSpdxIds("BSD-3-Clause+ AND MIT"), ["BSD-3-Clause", "MIT"]);
  });
});

void describe("parseGoListOutput", () => {
  void test("タブ区切りの go list 出力を重複排除して並べる", () => {
    const modules = parseGoListOutput(
      [
        "example.com/z\tv1.0.0\t/tmp/z\t",
        "example.com/a\tv1.2.3\t/tmp/a\t",
        "example.com/z\tv1.0.0\t/tmp/z\t",
        "",
      ].join("\n"),
    );

    assert.deepStrictEqual(modules, [
      {
        dir: "/tmp/a",
        path: "example.com/a",
        replace: "",
        version: "v1.2.3",
      },
      {
        dir: "/tmp/z",
        path: "example.com/z",
        replace: "",
        version: "v1.0.0",
      },
    ]);
  });
});

void describe("scanModuleLicenses", () => {
  void test("LICENSE/COPYING/NOTICE を収集してライセンス ID を検出する", (t) => {
    const dir = makeTempDir(t);
    writeFiles(dir, {
      NOTICE: "example notice\n",
      LICENSE: MIT_TEXT,
      "README.md": "x\n",
      "LICENSE-MIT": MIT_TEXT,
    });

    const scan = scanModuleLicenses(dir);

    assert.deepStrictEqual(scan.licenses, ["MIT"]);
    assert.deepStrictEqual(
      scan.licenseFiles.map((file) => file.name),
      ["LICENSE", "LICENSE-MIT"],
    );
    assert.deepStrictEqual(
      scan.noticeFiles.map((file) => file.name),
      ["NOTICE"],
    );
  });

  void test("ライセンスファイルが無いディレクトリを検出する", (t) => {
    const dir = makeTempDir(t);
    const scan = scanModuleLicenses(dir);

    assert.strictEqual(scan.licenseFiles.length, 0);
    assert.strictEqual(scan.licenses.length, 0);
  });
});

void describe("analyzeModule / checkGoModuleLicenses", () => {
  void test("許可リスト内のモジュールは allowed になる", (t) => {
    const dir = makeTempDir(t);
    writeFiles(dir, { LICENSE: MIT_TEXT });

    const result = analyzeModule({
      dir,
      path: "example.com/mit",
      version: "v1.0.0",
    });

    assert.strictEqual(result.status, "allowed");
    assert.deepStrictEqual(result.licenses, ["MIT"]);
  });

  void test("本文が認識できないモジュールは unknown で失敗する", (t) => {
    const dir = makeTempDir(t);
    writeFiles(dir, { LICENSE: "All rights reserved.\n" });

    const result = analyzeModule({
      dir,
      path: "example.com/unknown",
      version: "v1.0.0",
    });

    assert.strictEqual(result.status, "unknown");
  });

  void test("許可リスト外の GPL は disallowed で失敗する", (t) => {
    const dir = makeTempDir(t);
    writeFiles(dir, { LICENSE: GPL_TEXT });

    const result = analyzeModule({
      dir,
      path: "example.com/gpl",
      version: "v1.0.0",
    });

    assert.strictEqual(result.status, "disallowed");
    assert.deepStrictEqual(result.disallowed, ["GPL-3.0-only"]);
  });

  void test("存在しないディレクトリは unreadable で失敗する", (t) => {
    const missing = join(makeTempDir(t), "missing");
    const result = analyzeModule({
      dir: missing,
      path: "example.com/missing",
      version: "v1.0.0",
    });

    assert.strictEqual(result.status, "unreadable");
  });
});

void describe("isExemptModule", () => {
  void test("メインモジュールとローカル third_party を除外する", () => {
    assert.strictEqual(isExemptModule({ path: "github.com/tai-kun/motherbase" }), true);
    assert.strictEqual(
      isExemptModule({
        main: true,
        path: "example.com/main",
      }),
      true,
    );
    assert.strictEqual(
      isExemptModule(
        {
          dir: join(ROOT, "third_party", "vendored"),
          path: "example.com/vendored",
        },
        ROOT,
      ),
      true,
    );
    assert.strictEqual(
      isExemptModule(
        {
          dir: join(ROOT, "node_modules", "dep"),
          path: "example.com/dep",
        },
        ROOT,
      ),
      false,
    );
  });
});

void describe("buildGoNotices", () => {
  void test("モジュールごとのライセンス本文と NOTICE を含める", (t) => {
    const dir = makeTempDir(t);
    writeFiles(dir, {
      NOTICE: "notice text\n",
      LICENSE: MIT_TEXT,
    });
    const result = analyzeModule({
      dir,
      path: "example.com/mit",
      version: "v1.0.0",
    });

    const notices = buildGoNotices([result]);

    assert.match(notices, /Module: example\.com\/mit@v1\.0\.0/u);
    assert.match(notices, /--- LICENSE FILE: LICENSE ---/u);
    assert.match(notices, /Permission is hereby granted/u);
    assert.match(notices, /--- NOTICE FILE: NOTICE ---/u);
    assert.match(notices, /notice text/u);
  });
});

void describe("check-go-licenses CLI", () => {
  void test("合成 NOLIC モジュールで終了コード 1 になる", (t) => {
    const root = makeSyntheticNolicProject(t);

    const result = spawnSync(process.execPath, ["scripts/check-go-licenses.mjs", "--root", root], {
      cwd: ROOT,
      encoding: "utf8",
    });

    assert.strictEqual(result.status, 1);
    assert.match(result.stderr, /example\.com\/nolic/u);
    assert.match(result.stderr, /LICENSE\/COPYING\/UNLICENSE/u);
  });

  void test("--write-notices で合成モジュールの通知を書き出す", (t) => {
    const root = makeSyntheticAllowedProject(t, MIT_TEXT);

    const result = spawnSync(
      process.execPath,
      ["scripts/check-go-licenses.mjs", "--root", root, "--write-notices"],
      {
        cwd: ROOT,
        encoding: "utf8",
      },
    );

    assert.strictEqual(result.status, 0, result.stderr);
    const notices = readFileSync(join(root, "third_party", "licenses", "go-modules.txt"), "utf8");
    assert.match(notices, /Module: example\.com\/mitdep@v0\.0\.0/u);
    assert.match(notices, /Permission is hereby granted/u);
  });
});
