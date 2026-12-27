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
const s3Source = readFileSync(resolve(testsDir, "..", "src", "screens", "s3-page.tsx"), "utf8");

function putObjectResponse() {
  return create(PutObjectResponseSchema, {});
}

void describe("Stage 5d: S3 アップロードフォームのバリデーション統合（solid-form）", () => {
  test("s3 画面が @tanstack/solid-form を利用する", () => {
    // Assert
    expect(s3Source.includes("@tanstack/solid-form"), "solid-form の import").toBe(true);
    expect(
      /createForm|createFormHook|<Field\b|AppForm/u.test(s3Source),
      "フォーム API の使用",
    ).toBe(true);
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
