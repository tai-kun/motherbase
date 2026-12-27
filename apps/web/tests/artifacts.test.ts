import { test, expect, describe } from "vite-plus/test";

import {
  validateArtifactUpload,
  resolveArtifactMediaType,
  ARTIFACT_MAX_UPLOAD_BYTES,
} from "../src/_artifacts.js";

void describe("成果物アップロードヘルパー", () => {
  test("ファイル名・サイズ・メディアタイプ・ランタイム種別を検証する", () => {
    // Assert
    expect(
      validateArtifactUpload(
        {
          name: "",
          size: 10,
        },
        "",
        "wasm",
      ),
    ).toBe("アップロードするファイルを選択してください。");
    expect(
      validateArtifactUpload(
        {
          name: "a/b.wasm",
          size: 10,
        },
        "",
        "wasm",
      ),
    ).toBe("ファイル名が不正です。");
    expect(
      validateArtifactUpload(
        {
          name: "empty.wasm",
          size: 0,
        },
        "",
        "wasm",
      ),
    ).toBe("空のファイルはアップロードできません。");
    expect(
      validateArtifactUpload(
        {
          name: "big.wasm",
          size: ARTIFACT_MAX_UPLOAD_BYTES + 1,
        },
        "",
        "wasm",
      ),
    ).toBe("ファイルサイズが上限（256.0 MiB）を超えています。");
    expect(
      validateArtifactUpload(
        {
          name: "app.wasm",
          size: 10,
        },
        "bad",
        "wasm",
      ),
    ).toBe("メディアタイプは type/subtype 形式で入力してください。");
    expect(
      validateArtifactUpload(
        {
          name: "app.wasm",
          size: 10,
        },
        "",
        "oci-pod",
      ),
    ).toBe("oci-pod ワークロードは成果物アップロードに対応していません。");
    expect(
      validateArtifactUpload(
        {
          name: "app.js",
          size: 10,
        },
        "",
        "wasm-isolate",
      ),
    ).toBe("Wasm ワークロードには .wasm ファイルを選択してください。");
    expect(
      validateArtifactUpload(
        {
          name: "app.wasm",
          size: 10,
        },
        "",
        "js-isolate",
      ),
    ).toBe("JavaScript ワークロードには .js または .mjs ファイルを選択してください。");
    expect(
      validateArtifactUpload(
        {
          name: "app.wasm",
          size: 10,
        },
        "",
        "wasm",
      ),
    ).toBeNull();
    expect(
      validateArtifactUpload(
        {
          name: "app.js",
          size: 10,
        },
        "",
        "js-isolate",
      ),
    ).toBeNull();
    expect(
      validateArtifactUpload(
        {
          name: "app.mjs",
          size: 10,
        },
        "",
        "js-pod",
      ),
    ).toBeNull();
    expect(
      validateArtifactUpload(
        {
          name: "app.bin",
          size: 10,
        },
        "",
        "go-pod",
      ),
    ).toBeNull();
  });

  test("メディアタイプを上書き値・宣言値・拡張子から決定する", () => {
    // Assert
    expect(
      resolveArtifactMediaType(
        {
          name: "app.js",
          size: 1,
          type: "",
        },
        " custom/type ",
      ),
    ).toBe("custom/type");
    expect(
      resolveArtifactMediaType(
        {
          name: "app.js",
          size: 1,
          type: "text/x-js",
        },
        "",
      ),
    ).toBe("text/x-js");
    expect(
      resolveArtifactMediaType(
        {
          name: "app.js",
          size: 1,
          type: "",
        },
        "",
      ),
    ).toBe("text/javascript");
    expect(
      resolveArtifactMediaType(
        {
          name: "app.mjs",
          size: 1,
          type: "",
        },
        "",
      ),
    ).toBe("text/javascript");
    expect(
      resolveArtifactMediaType(
        {
          name: "app.wasm",
          size: 1,
          type: "",
        },
        "",
      ),
    ).toBe("application/wasm");
    expect(
      resolveArtifactMediaType(
        {
          name: "app.bin",
          size: 1,
          type: "",
        },
        "",
      ),
    ).toBe("application/octet-stream");
    expect(
      resolveArtifactMediaType(
        {
          name: "app",
          size: 1,
          type: "",
        },
        "",
      ),
    ).toBe("application/octet-stream");
  });
});
