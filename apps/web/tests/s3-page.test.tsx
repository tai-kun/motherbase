import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  ObjectInfoSchema,
  PutObjectResponseSchema,
  ListBucketsResponseSchema,
  ListObjectsResponseSchema,
  DeleteObjectResponseSchema,
  CreateSignedURLResponseSchema,
} from "@motherbase/api";
import { flush } from "solid-js";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { S3Page } from "../src/screens/s3-page.js";
import { click, waitFor, findButton, setFieldValue, inputBySelector } from "./_dom.js";
import { fakeBucket, fakeObject, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

function objectIn(bucket: string, key: string, contentType = "text/plain") {
  return create(ObjectInfoSchema, {
    key,
    etag: "abcdef0123456789",
    bucket,
    sizeBytes: 5n,
    contentType,
    lastModified: "2026-01-02T03:04:05Z",
  });
}

function setFileInput(input: HTMLInputElement, file: File): void {
  Object.defineProperty(input, "files", {
    value: [file],
    configurable: true,
  });
  input.dispatchEvent(new Event("change", { bubbles: true }));
  flush();
}

void describe("S3Page", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("バケット・オブジェクト一覧、署名 URL、テキストとファイルのアップロードを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, {
        buckets: [fakeBucket("assets"), fakeBucket("logs")],
      }),
    );
    const listObjects = vi.fn<typeof clients.s3.listObjects>(async (request) => {
      if (request.bucket === "logs") {
        return create(ListObjectsResponseSchema, { objects: [] });
      }
      if (request.prefix === "notes/") {
        return create(ListObjectsResponseSchema, {
          objects: [objectIn("assets", "notes/a.md", "text/markdown")],
        });
      }

      return create(ListObjectsResponseSchema, {
        objects: [fakeObject("hello.txt"), objectIn("assets", "empty.bin", "")],
      });
    });
    clients.s3.listObjects = listObjects;
    let resolveSigned!: (value: ReturnType<typeof createSignedResponse>) => void;
    const createSignedURL = vi
      .fn<typeof clients.s3.createSignedURL>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveSigned = resolve;
          }),
      )
      .mockRejectedValueOnce(new ConnectError("sign failed", Code.Internal));
    clients.s3.createSignedURL = createSignedURL;
    let resolveUpload!: (value: ReturnType<typeof createPutResponse>) => void;
    const putObject = vi
      .fn<typeof clients.s3.putObject>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveUpload = resolve;
          }),
      )
      .mockResolvedValueOnce(create(PutObjectResponseSchema, {}))
      .mockRejectedValueOnce(new ConnectError("upload failed", Code.InvalidArgument))
      .mockResolvedValueOnce(create(PutObjectResponseSchema, {}));
    clients.s3.putObject = putObject;
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("バケットを取得しています…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("hello.txt");
    });
    expect(listObjects).toHaveBeenCalledWith({
      bucket: "assets",
      prefix: "",
    });
    expect(view.container.textContent).toContain("2 オブジェクト・1.0 KiB");
    expect(view.container.textContent).toContain("empty.bin");
    expect(view.container.textContent).toContain("abcdef012345…");

    click(findButton(view.container, "署名 URL"));
    expect(findButton(view.container, "生成中…").disabled).toBe(true);
    resolveSigned(
      create(CreateSignedURLResponseSchema, {
        url: "https://example.test/signed",
        expiresAt: "2026-01-02T04:00:00Z",
      }),
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain("https://example.test/signed");
    });
    expect(createSignedURL).toHaveBeenLastCalledWith({
      key: "hello.txt",
      bucket: "assets",
      method: "GET",
      contentType: "",
      expiresSeconds: 300n,
    });
    expect(view.container.textContent).toContain("有効期限");
    click(findButton(view.container, "閉じる"));
    expect(view.container.textContent).not.toContain("https://example.test/signed");

    click(findButton(view.container, "署名 URL"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(sign failed)");
    });
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("(sign failed)");

    setFieldValue(inputBySelector(view.container, "#s3-prefix"), "notes/");
    click(findButton(view.container, "一覧を更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("notes/a.md");
    });
    expect(listObjects).toHaveBeenLastCalledWith({
      bucket: "assets",
      prefix: "notes/",
    });

    click(findButton(view.container, "アップロード"));
    expect(view.container.textContent).toContain("アップロードするキーを入力してください。");
    click(findButton(view.container, "通知を閉じる"));

    setFieldValue(inputBySelector(view.container, "#s3-upload-key"), " notes/new.txt ");
    setFieldValue(inputBySelector(view.container, "#s3-upload-text"), "hello");
    click(findButton(view.container, "アップロード"));
    expect(findButton(view.container, "アップロード中…").disabled).toBe(true);
    resolveUpload(create(PutObjectResponseSchema, {}));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "オブジェクト「notes/new.txt」をアップロードしました。",
      );
    });
    expect(putObject).toHaveBeenLastCalledWith({
      key: "notes/new.txt",
      bucket: "assets",
      content: new TextEncoder().encode("hello"),
      contentType: "text/plain",
    });
    expect(inputBySelector(view.container, "#s3-upload-key").value).toBe("");
    expect(inputBySelector(view.container, "#s3-upload-text").value).toBe("");

    const file = new File(["file-content"], "sample.txt", {
      type: "text/plain",
    });
    setFileInput(inputBySelector(view.container, "#s3-upload-file"), file);
    expect(view.container.textContent).toContain("選択中: sample.txt");
    setFieldValue(inputBySelector(view.container, "#s3-upload-key"), "sample.txt");
    setFieldValue(inputBySelector(view.container, "#s3-upload-type"), "text/custom");
    click(findButton(view.container, "アップロード"));
    await waitFor(() => {
      expect(putObject).toHaveBeenCalledTimes(2);
    });
    const fileCall = putObject.mock.calls[1]?.[0];
    expect(fileCall?.content).toEqual(new TextEncoder().encode("file-content"));
    expect(fileCall?.contentType).toBe("text/custom");
    await waitFor(() => {
      expect(view.container.textContent).not.toContain("選択中:");
    });

    setFileInput(inputBySelector(view.container, "#s3-upload-file"), file);
    await waitFor(() => {
      expect(view.container.textContent).toContain("選択中: sample.txt");
    });
    click(findButton(view.container, "ファイル選択解除"));
    expect(view.container.textContent).not.toContain("選択中");
    setFieldValue(inputBySelector(view.container, "#s3-upload-key"), "bad.txt");
    setFieldValue(inputBySelector(view.container, "#s3-upload-type"), "");
    click(findButton(view.container, "アップロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(upload failed)");
    });
    click(findButton(view.container, "通知を閉じる"));

    click(findButton(view.container, "logs"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("オブジェクトがありません");
    });
    expect(listObjects).toHaveBeenLastCalledWith({
      bucket: "logs",
      prefix: "",
    });
    const callsBeforeReselect = listObjects.mock.calls.length;
    click(findButton(view.container, "logs"));
    expect(listObjects).toHaveBeenCalledTimes(callsBeforeReselect);
  });

  test("オブジェクト削除の確認・エラー・成功を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets")] }),
    );
    const listObjects = vi.fn<typeof clients.s3.listObjects>(async () =>
      create(ListObjectsResponseSchema, { objects: [fakeObject("hello.txt")] }),
    );
    clients.s3.listObjects = listObjects;
    clients.s3.createSignedURL = async () =>
      create(CreateSignedURLResponseSchema, {
        url: "https://example.test/signed-delete",
        expiresAt: "2026-01-02T04:00:00Z",
      });
    const deleteObject = vi
      .fn<typeof clients.s3.deleteObject>()
      .mockRejectedValueOnce(new ConnectError("delete failed", Code.FailedPrecondition))
      .mockResolvedValueOnce(create(DeleteObjectResponseSchema, {}));
    clients.s3.deleteObject = deleteObject;
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("hello.txt");
    });

    // Act / Assert
    click(findButton(view.container, "署名 URL"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("signed-delete");
    });
    click(findButton(view.container, "削除…"));
    expect(document.body.textContent).toContain("オブジェクトの削除");
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    click(findButton(view.container, "削除…"));
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(document.body.textContent).toContain("(delete failed)");
    });
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("オブジェクト「hello.txt」を削除しました。");
    });
    expect(deleteObject).toHaveBeenLastCalledWith({
      key: "hello.txt",
      bucket: "assets",
    });
    expect(view.container.textContent).not.toContain("signed-delete");
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(listObjects).toHaveBeenCalledTimes(2);
  });

  test("バケット切替中に古い一覧や署名 URL の応答が現在の表示を上書きしない", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, {
        buckets: [fakeBucket("assets"), fakeBucket("logs")],
      }),
    );
    type ListObjectsResponse = Awaited<ReturnType<typeof clients.s3.listObjects>>;
    let resolveAssets!: (value: ListObjectsResponse) => void;
    const listObjects = vi.fn<typeof clients.s3.listObjects>((request) => {
      if (request.bucket === "assets") {
        return new Promise((resolve) => {
          resolveAssets = resolve;
        });
      }

      return Promise.resolve(
        create(ListObjectsResponseSchema, {
          objects: [objectIn("logs", "log.txt")],
        }),
      );
    });
    clients.s3.listObjects = listObjects;
    let resolveSigned!: (value: ReturnType<typeof createSignedResponse>) => void;
    clients.s3.createSignedURL = vi.fn<typeof clients.s3.createSignedURL>(
      () =>
        new Promise((resolve) => {
          resolveSigned = resolve;
        }),
    );
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(listObjects).toHaveBeenCalledWith({
        bucket: "assets",
        prefix: "",
      });
    });

    // Act
    click(findButton(view.container, "logs"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("log.txt");
    });
    resolveAssets(
      create(ListObjectsResponseSchema, {
        objects: [objectIn("assets", "stale.txt")],
      }),
    );
    await Promise.resolve();
    flush();

    // Assert
    expect(view.container.textContent).toContain("log.txt");
    expect(view.container.textContent).not.toContain("stale.txt");
    expect(view.container.textContent).not.toContain("オブジェクトを取得しています…");

    click(findButton(view.container, "署名 URL"));
    click(findButton(view.container, "assets"));
    resolveSigned(
      create(CreateSignedURLResponseSchema, {
        url: "https://example.test/stale-signed",
        expiresAt: "2026-01-02T04:00:00Z",
      }),
    );
    await Promise.resolve();
    flush();

    expect(view.container.textContent).not.toContain("stale-signed");
  });

  test("アップロード中に別バケットへ切り替えても新しいバケットの表示と入力を壊さない", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, {
        buckets: [fakeBucket("assets"), fakeBucket("logs")],
      }),
    );
    const listObjects = vi.fn<typeof clients.s3.listObjects>(async (request) =>
      create(ListObjectsResponseSchema, {
        objects:
          request.bucket === "logs"
            ? [objectIn("logs", "log.txt")]
            : [objectIn("assets", "hello.txt")],
      }),
    );
    clients.s3.listObjects = listObjects;
    let resolveUpload!: (value: ReturnType<typeof createPutResponse>) => void;
    clients.s3.putObject = vi.fn<typeof clients.s3.putObject>(
      () =>
        new Promise((resolve) => {
          resolveUpload = resolve;
        }),
    );
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("hello.txt");
    });
    setFieldValue(inputBySelector(view.container, "#s3-upload-key"), "new.txt");
    setFieldValue(inputBySelector(view.container, "#s3-upload-text"), "data");

    // Act
    click(findButton(view.container, "アップロード"));
    expect(findButton(view.container, "アップロード中…").disabled).toBe(true);
    click(findButton(view.container, "logs"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("log.txt");
    });
    setFieldValue(inputBySelector(view.container, "#s3-upload-key"), "keep.txt");
    resolveUpload(create(PutObjectResponseSchema, {}));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "オブジェクト「new.txt」をアップロードしました。",
      );
    });

    // Assert
    expect(view.container.textContent).toContain("log.txt");
    expect(view.container.textContent).not.toContain("hello.txt");
    expect(inputBySelector(view.container, "#s3-upload-key").value).toBe("keep.txt");
    expect(listObjects.mock.calls.filter(([request]) => request.bucket === "assets")).toHaveLength(
      1,
    );
  });

  test("削除中に別バケットへ切り替えても新しいバケットの一覧を再読込しない", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, {
        buckets: [fakeBucket("assets"), fakeBucket("logs")],
      }),
    );
    const listObjects = vi.fn<typeof clients.s3.listObjects>(async (request) =>
      create(ListObjectsResponseSchema, {
        objects:
          request.bucket === "logs"
            ? [objectIn("logs", "log.txt")]
            : [objectIn("assets", "hello.txt")],
      }),
    );
    clients.s3.listObjects = listObjects;
    let resolveDelete!: (value: ReturnType<typeof createDeleteResponse>) => void;
    clients.s3.deleteObject = vi.fn<typeof clients.s3.deleteObject>(
      () =>
        new Promise((resolve) => {
          resolveDelete = resolve;
        }),
    );
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("hello.txt");
    });

    // Act
    click(findButton(view.container, "削除…"));
    click(findButton(view.container, "logs"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("log.txt");
    });
    click(findButton(document.body, "削除する"));
    resolveDelete(createDeleteResponse());
    await waitFor(() => {
      expect(view.container.textContent).toContain("オブジェクト「hello.txt」を削除しました。");
    });

    // Assert
    expect(view.container.textContent).toContain("log.txt");
    expect(listObjects.mock.calls.filter(([request]) => request.bucket === "assets")).toHaveLength(
      1,
    );
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });

  test("空状態・バケット取得エラー・オブジェクト取得エラーを処理する", async () => {
    // Arrange
    const emptyClients = createFakeClients();
    emptyClients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, { buckets: [] }),
    );
    const emptyView = mountWithQueryClient(() => <S3Page clients={emptyClients} />);
    await waitFor(() => {
      expect(emptyView.container.textContent).toContain("バケットがまだありません");
    });
    expect(emptyView.container.textContent).toContain("mb push");
    emptyView.unmount();

    const clients = createFakeClients();
    const listBuckets = vi
      .fn<typeof clients.s3.listBuckets>()
      .mockRejectedValueOnce(new ConnectError("buckets down", Code.Unavailable))
      .mockResolvedValueOnce(create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets")] }))
      .mockResolvedValueOnce(create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets")] }))
      .mockRejectedValueOnce(new ConnectError("buckets refresh failed", Code.Unavailable));
    clients.s3.listBuckets = listBuckets;
    const listObjects = vi
      .fn<typeof clients.s3.listObjects>()
      .mockRejectedValueOnce(new ConnectError("objects down", Code.Unavailable))
      .mockResolvedValueOnce(
        create(ListObjectsResponseSchema, { objects: [fakeObject("hello.txt")] }),
      )
      .mockResolvedValueOnce(
        create(ListObjectsResponseSchema, { objects: [fakeObject("hello.txt")] }),
      );
    clients.s3.listObjects = listObjects;
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);

    // Act
    await waitFor(() => {
      expect(view.container.textContent).toContain("(buckets down)");
    });
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(objects down)");
    });
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("hello.txt");
    });
    setFieldValue(inputBySelector(view.container, "#s3-prefix"), "notes/");
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(listObjects).toHaveBeenLastCalledWith({
        bucket: "assets",
        prefix: "notes/",
      });
    });
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(buckets refresh failed)");
    });
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("(buckets refresh failed)");
    expect(listBuckets).toHaveBeenCalledTimes(4);
  });
});

function createSignedResponse() {
  return create(CreateSignedURLResponseSchema, {
    url: "https://example.test/signed",
    expiresAt: "2026-01-02T04:00:00Z",
  });
}

function createPutResponse() {
  return create(PutObjectResponseSchema, {});
}

function createDeleteResponse() {
  return create(DeleteObjectResponseSchema, {});
}
