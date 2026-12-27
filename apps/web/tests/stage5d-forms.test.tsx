import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import {
  PutObjectResponseSchema,
  ListBucketsResponseSchema,
  ListObjectsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { S3Page } from "../src/screens/s3-page.js";
import { click, waitFor, findButton, setFieldValue, inputBySelector } from "./_dom.js";
import { fakeBucket, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const srcDir = resolve(testsDir, "..", "src");
const secretsSource = readFileSync(resolve(srcDir, "screens", "secrets-page.tsx"), "utf8");
const formAdapterSource = readFileSync(resolve(srcDir, "_form.ts"), "utf8");

function putObjectResponse() {
  return create(PutObjectResponseSchema, {});
}

/** 指定パッケージへの import 文を抽出する（型 import かどうかの判定に使う）。 */
function importStatementsOf(source: string, specifier: string): string[] {
  return [
    ...source.matchAll(
      new RegExp(`import\\s+(type\\s+)?\\{[^;]*?\\}\\s+from\\s+"${specifier}"`, "gu"),
    ),
  ].map((match) => match[0]);
}

void describe("Stage 5d: フォームバリデーション統合（TanStack Form 互換アダプタ）", () => {
  test("_form.ts が公式 @tanstack/form-core を使用する共有オーナーである", () => {
    // Assert
    expect(
      /@tanstack\/form-core/u.test(formAdapterSource),
      "form-core（公式 core API）の使用",
    ).toBe(true);
    expect(
      /export\s+function\s+createForm\b/u.test(formAdapterSource),
      "createForm の export",
    ).toBe(true);

    // solid-* ラッパーは Solid 2 で import に失敗するため、型 import のみを許す
    const wrapperImports = importStatementsOf(formAdapterSource, "@tanstack/solid-form");
    for (const statement of wrapperImports) {
      expect(
        statement.startsWith("import type"),
        `solid-form への import は型のみであること: ${statement.slice(0, 60)}…`,
      ).toBe(true);
    }
    expect(
      /import\s+\{[^;]*?\}\s+from\s+"@tanstack\/solid-form"/u.test(formAdapterSource),
      "solid-form のランタイム import がないこと",
    ).toBe(false);
  });

  test("フォーム採用画面（secrets）は _form 経由で構築し、solid-form を直接 import しない", () => {
    // Assert
    expect(
      secretsSource.includes('from "../_form.js"'),
      "secrets: _form.js（共有オーナー）の import",
    ).toBe(true);
    const wrapperImports = importStatementsOf(secretsSource, "@tanstack/solid-form");
    for (const statement of wrapperImports) {
      expect(
        statement.startsWith("import type"),
        `secrets: solid-form は型 import のみであること`,
      ).toBe(true);
    }
    expect(
      /import\s+\{[^;]*?\}\s+from\s+"@tanstack\/solid-form"/u.test(secretsSource),
      "secrets: solid-form のランタイム import の禁止",
    ).toBe(false);
  });

  test("キー未入力の既存検証メッセージを維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    const putObject = vi.fn<typeof clients.s3.putObject>(async () => putObjectResponse());
    clients.s3.putObject = putObject;
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets")] }),
    );
    clients.s3.listObjects = vi.fn(async () => create(ListObjectsResponseSchema, { objects: [] }));
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("オブジェクトをアップロード");
    });

    // Act / Assert
    click(findButton(view.container, "アップロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("アップロードするキーを入力してください。");
    });
    expect(putObject).not.toHaveBeenCalled();
  });

  test("テキスト内容のアップロードが既存どおり成功する", async () => {
    // Arrange
    const clients = createFakeClients();
    const putObject = vi.fn<typeof clients.s3.putObject>(async () => putObjectResponse());
    clients.s3.putObject = putObject;
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets")] }),
    );
    clients.s3.listObjects = vi.fn(async () => create(ListObjectsResponseSchema, { objects: [] }));
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("オブジェクトをアップロード");
    });

    // Act
    setFieldValue(inputBySelector(view.container, "#s3-upload-key"), "notes/hello.txt");
    const textarea = view.container.querySelector<HTMLTextAreaElement>("#s3-upload-text");
    expect(textarea, "#s3-upload-text").not.toBeNull();
    setFieldValue(textarea!, "hello");
    click(findButton(view.container, "アップロード"));

    // Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "オブジェクト「notes/hello.txt」をアップロードしました。",
      );
    });
    expect(putObject).toHaveBeenCalledWith({
      key: "notes/hello.txt",
      bucket: "assets",
      content: new Uint8Array([104, 101, 108, 108, 111]),
      contentType: "text/plain",
    });
  });
});
