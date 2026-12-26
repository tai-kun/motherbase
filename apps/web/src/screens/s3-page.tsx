import type { BucketInfo, ObjectInfo, MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { For, Show, onSettled, createMemo, createSignal } from "solid-js";

import { textToBytes } from "../_base64.js";
import { ElementRef } from "../_element-ref.js";
import { describeError } from "../_errors.js";
import { formatBytes, shortDigest, formatTimestamp } from "../_format.js";
import { Badge, Modal, Banner, EmptyState, ErrorState, LoadingState } from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./s3-page.module.css";

export interface S3PageProps {
  readonly clients: MotherbaseClients;
}

interface DeleteTarget {
  readonly bucket: string;
  readonly key: string;
}

interface SignedUrlInfo {
  readonly bucket: string;
  readonly key: string;
  readonly url: string;
  readonly expiresAt: string;
}

interface Notice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

const SIGNED_URL_EXPIRES_SECONDS = 300n;

function resetFileInput(input: HTMLInputElement | undefined): void {
  if (input !== undefined) {
    input.value = "";
  }
}

/** S3 バケット・オブジェクトの一覧、アップロード、削除、署名 URL を扱う画面です。 */
export function S3Page(props: S3PageProps): JSX.Element {
  const [buckets, setBuckets] = createSignal<BucketInfo[] | null>(null);
  const [bucketsLoading, setBucketsLoading] = createSignal(true);
  const [bucketsError, setBucketsError] = createSignal<string | null>(null);
  const [selectedBucket, setSelectedBucket] = createSignal<string | null>(null);

  const [objects, setObjects] = createSignal<ObjectInfo[] | null>(null);
  const [objectsLoading, setObjectsLoading] = createSignal(false);
  const [objectsError, setObjectsError] = createSignal<string | null>(null);
  const [prefixInput, setPrefixInput] = createSignal("");

  const [notice, setNotice] = createSignal<Notice | null>(null);
  const [actionError, setActionError] = createSignal<string | null>(null);
  const [signedUrl, setSignedUrl] = createSignal<SignedUrlInfo | null>(null);
  const [signedBusyKey, setSignedBusyKey] = createSignal<string | null>(null);

  const [uploadKey, setUploadKey] = createSignal("");
  const [uploadContentType, setUploadContentType] = createSignal("");
  const [uploadText, setUploadText] = createSignal("");
  const [selectedFile, setSelectedFile] = createSignal<File | null>(null);
  const [uploadError, setUploadError] = createSignal<string | null>(null);
  const [uploadBusy, setUploadBusy] = createSignal(false);
  const fileInput = new ElementRef<HTMLInputElement>();

  const [deleteTarget, setDeleteTarget] = createSignal<DeleteTarget | null>(null);
  const [deleteBusy, setDeleteBusy] = createSignal(false);
  const [deleteError, setDeleteError] = createSignal<string | null>(null);

  const [objectsRequestSeq, setObjectsRequestSeq] = createSignal(0);
  const [bucketsRequestSeq, setBucketsRequestSeq] = createSignal(0);
  const [signedRequestSeq, setSignedRequestSeq] = createSignal(0);

  const selectedBucketInfo = createMemo(() => {
    const name = selectedBucket();

    return name === null ? null : (buckets()?.find((bucket) => bucket.name === name) ?? null);
  });

  const loadObjects = async (bucket: string, prefix: string): Promise<void> => {
    const requestId = objectsRequestSeq() + 1;
    setObjectsRequestSeq(requestId);
    const isCurrent = (): boolean =>
      requestId === objectsRequestSeq() && selectedBucket() === bucket;
    setObjects(null);
    setObjectsError(null);
    setObjectsLoading(true);
    try {
      const response = await props.clients.s3.listObjects({
        bucket,
        prefix,
      });
      if (isCurrent()) {
        setObjects(response.objects);
      }
    } catch (error) {
      if (isCurrent()) {
        setObjectsError(describeError(error));
      }
    } finally {
      if (isCurrent()) {
        setObjectsLoading(false);
      }
    }
  };

  const loadBuckets = async (): Promise<void> => {
    const requestId = bucketsRequestSeq() + 1;
    setBucketsRequestSeq(requestId);
    setBucketsLoading(true);
    try {
      const response = await props.clients.s3.listBuckets({});
      if (requestId !== bucketsRequestSeq()) {
        return;
      }
      setBuckets(response.buckets);
      setBucketsError(null);
      const current = selectedBucket();
      const stillExists =
        current !== null && response.buckets.some((bucket) => bucket.name === current);
      const nextName = stillExists ? current : (response.buckets[0]?.name ?? null);
      setSelectedBucket(nextName);
      if (nextName === null) {
        setObjectsRequestSeq((previous) => previous + 1);
        setObjects(null);
        setObjectsError(null);
        setObjectsLoading(false);
      } else {
        await loadObjects(nextName, stillExists ? prefixInput().trim() : "");
        if (!stillExists && requestId === bucketsRequestSeq()) {
          setPrefixInput("");
        }
      }
    } catch (error) {
      if (requestId === bucketsRequestSeq()) {
        setBucketsError(describeError(error));
      }
    } finally {
      if (requestId === bucketsRequestSeq()) {
        setBucketsLoading(false);
      }
    }
  };

  const clearUploadForm = (): void => {
    setUploadKey("");
    setUploadContentType("");
    setUploadText("");
    setSelectedFile(null);
    setUploadError(null);
    resetFileInput(fileInput.value);
  };

  onSettled(() => {
    void loadBuckets();
  });

  const selectBucket = (bucket: BucketInfo): void => {
    if (selectedBucket() === bucket.name) {
      return;
    }
    setObjectsRequestSeq((previous) => previous + 1);
    setSignedRequestSeq((previous) => previous + 1);
    setSelectedBucket(bucket.name);
    setPrefixInput("");
    setNotice(null);
    setActionError(null);
    setSignedUrl(null);
    setSignedBusyKey(null);
    clearUploadForm();
    setObjects(null);
    setObjectsError(null);
    setObjectsLoading(false);
    void loadObjects(bucket.name, "");
  };

  const refreshObjects = (): void => {
    const bucket = selectedBucket();
    if (bucket !== null) {
      void loadObjects(bucket, prefixInput().trim());
    }
  };

  const handleSignedUrl = async (object: ObjectInfo): Promise<void> => {
    const bucket = selectedBucket();
    if (bucket === null) {
      return;
    }
    const requestId = signedRequestSeq() + 1;
    setSignedRequestSeq(requestId);
    const isCurrent = (): boolean =>
      requestId === signedRequestSeq() && selectedBucket() === bucket;
    setActionError(null);
    setNotice(null);
    setSignedBusyKey(object.key);
    try {
      const response = await props.clients.s3.createSignedURL({
        key: object.key,
        bucket,
        method: "GET",
        contentType: "",
        expiresSeconds: SIGNED_URL_EXPIRES_SECONDS,
      });
      if (isCurrent()) {
        setSignedUrl({
          key: object.key,
          url: response.url,
          bucket,
          expiresAt: response.expiresAt,
        });
      }
    } catch (error) {
      if (isCurrent()) {
        setActionError(describeError(error));
      }
    } finally {
      if (requestId === signedRequestSeq()) {
        setSignedBusyKey(null);
      }
    }
  };

  const handleFileChange = (event: Event & { readonly currentTarget: HTMLInputElement }): void => {
    const file = event.currentTarget.files?.[0] ?? null;
    setSelectedFile(file);
  };

  const handleUpload = async (): Promise<void> => {
    const bucket = selectedBucket();
    if (bucket === null) {
      setUploadError("バケットを選択してください。");

      return;
    }
    const key = uploadKey().trim();
    if (key === "") {
      setUploadError("アップロードするキーを入力してください。");

      return;
    }
    setUploadBusy(true);
    setUploadError(null);
    setNotice(null);
    setActionError(null);
    try {
      const file = selectedFile();
      let content: Uint8Array;
      let contentType = uploadContentType().trim();
      if (file !== null) {
        content = new Uint8Array(await file.arrayBuffer());
        if (contentType === "") {
          contentType = file.type || "application/octet-stream";
        }
      } else {
        content = textToBytes(uploadText());
        if (contentType === "") {
          contentType = "text/plain";
        }
      }
      await props.clients.s3.putObject({
        key,
        bucket,
        content,
        contentType,
      });
      setNotice({
        text: `オブジェクト「${key}」をアップロードしました。`,
        tone: "success",
      });
      if (selectedBucket() === bucket) {
        setUploadKey("");
        setUploadText("");
        setUploadContentType("");
        setSelectedFile(null);
        resetFileInput(fileInput.value);
        await loadObjects(bucket, prefixInput().trim());
      }
    } catch (error) {
      if (selectedBucket() === bucket) {
        setUploadError(describeError(error));
      } else {
        setActionError(describeError(error));
      }
    } finally {
      setUploadBusy(false);
    }
  };

  const openDelete = (object: ObjectInfo): void => {
    const bucket = selectedBucket();
    if (bucket === null) {
      return;
    }
    setDeleteError(null);
    setDeleteTarget({
      key: object.key,
      bucket,
    });
  };

  const handleDelete = async (): Promise<void> => {
    const target = deleteTarget();
    if (target === null) {
      return;
    }
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await props.clients.s3.deleteObject({
        key: target.key,
        bucket: target.bucket,
      });
      setDeleteTarget(null);
      setNotice({
        text: `オブジェクト「${target.key}」を削除しました。`,
        tone: "success",
      });
      const currentSigned = signedUrl();
      if (
        currentSigned !== null &&
        currentSigned.bucket === target.bucket &&
        currentSigned.key === target.key
      ) {
        setSignedUrl(null);
      }
      if (selectedBucket() === target.bucket) {
        await loadObjects(target.bucket, prefixInput().trim());
      }
    } catch (error) {
      setDeleteError(describeError(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>S3</h1>
          <p class={shared["pageDescription"]}>
            バケット内のオブジェクトを確認し、アップロード・削除・署名 URL の発行を行います。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <button
            type="button"
            class={shared["button"]}
            disabled={bucketsLoading()}
            onClick={() => void loadBuckets()}
          >
            {bucketsLoading() ? "更新中…" : "更新"}
          </button>
        </div>
      </header>

      <Show when={actionError()}>
        <Banner tone="error" onDismiss={() => setActionError(null)}>
          {actionError()}
        </Banner>
      </Show>
      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>
      <Show when={bucketsError() !== null && buckets() !== null}>
        <Banner tone="error" onDismiss={() => setBucketsError(null)}>
          {bucketsError()}
        </Banner>
      </Show>

      <Show
        when={buckets() !== null || (!bucketsLoading() && bucketsError() === null)}
        fallback={
          <Show
            when={bucketsError() !== null && buckets() === null}
            fallback={<LoadingState label="バケットを取得しています…" />}
          >
            <ErrorState message={bucketsError() ?? ""} onRetry={() => void loadBuckets()} />
          </Show>
        }
      >
        <Show
          when={(buckets()?.length ?? 0) > 0}
          fallback={
            <div class={shared["card"]}>
              <div class={shared["cardBody"]}>
                <Show
                  when={buckets() !== null}
                  fallback={<LoadingState label="バケットを取得しています…" />}
                >
                  <EmptyState
                    title="バケットがまだありません"
                    description={
                      <p>
                        設定に S3 バケットを定義し、
                        <code class={shared["inlineCode"]}>mb push</code>{" "}
                        で配信するとここに表示されます。
                      </p>
                    }
                  />
                </Show>
              </div>
            </div>
          }
        >
          <div class={shared["gridSidebar"]}>
            <section class={shared["card"]} aria-labelledby="buckets-heading">
              <div class={shared["cardHeader"]}>
                <div>
                  <h2 id="buckets-heading" class={shared["cardTitle"]}>
                    バケット
                  </h2>
                  <p class={shared["cardSubtitle"]}>{buckets()?.length ?? 0} 件</p>
                </div>
              </div>
              <div class={shared["cardBody"]}>
                <ul class={styles["bucketList"]}>
                  <For each={buckets() ?? []}>
                    {(bucket) => (
                      <li>
                        <button
                          type="button"
                          class={[
                            styles["bucketItem"],
                            selectedBucket() === bucket.name
                              ? styles["bucketItemSelected"]
                              : undefined,
                          ]}
                          onClick={() => selectBucket(bucket)}
                          aria-pressed={selectedBucket() === bucket.name ? "true" : "false"}
                        >
                          <span class={styles["bucketName"]}>{bucket.name}</span>
                          <span class={styles["bucketMeta"]}>
                            {bucket.objectCount.toString()} オブジェクト・
                            {formatBytes(bucket.sizeBytes)}
                          </span>
                        </button>
                      </li>
                    )}
                  </For>
                </ul>
              </div>
            </section>

            <div class={shared["stack"]}>
              <Show when={selectedBucketInfo()}>
                {(bucket) => (
                  <>
                    <section class={shared["card"]} aria-labelledby="objects-heading">
                      <div class={shared["cardHeader"]}>
                        <div>
                          <h2 id="objects-heading" class={shared["cardTitle"]}>
                            {bucket().name}
                          </h2>
                          <p class={shared["cardSubtitle"]}>
                            {bucket().objectCount.toString()} オブジェクト・
                            {formatBytes(bucket().sizeBytes)}
                          </p>
                        </div>
                        <Badge tone="info">S3</Badge>
                      </div>
                      <div class={shared["cardBody"]}>
                        <div class={shared["toolbar"]}>
                          <div class={shared["field"]}>
                            <label for="s3-prefix" class={shared["fieldLabel"]}>
                              プレフィックス
                            </label>
                            <input
                              id="s3-prefix"
                              type="text"
                              class={shared["input"]}
                              value={prefixInput()}
                              placeholder="例: logs/2026/"
                              onInput={(event) => setPrefixInput(event.currentTarget.value)}
                            />
                          </div>
                          <div class={shared["pageActions"]}>
                            <button
                              type="button"
                              class={shared["button"]}
                              disabled={objectsLoading()}
                              onClick={() => refreshObjects()}
                            >
                              {objectsLoading() ? "取得中…" : "一覧を更新"}
                            </button>
                          </div>
                        </div>

                        <Show when={objectsError()}>
                          <ErrorState
                            message={objectsError() ?? ""}
                            onRetry={() => refreshObjects()}
                          />
                        </Show>

                        <Show
                          when={!objectsLoading() || objects() !== null}
                          fallback={<LoadingState label="オブジェクトを取得しています…" />}
                        >
                          <Show when={objectsError() === null}>
                            <Show
                              when={(objects()?.length ?? 0) > 0}
                              fallback={
                                <EmptyState
                                  title="オブジェクトがありません"
                                  description={
                                    <p>
                                      下のフォームからテキストや小さなファイルをアップロードできます。
                                    </p>
                                  }
                                />
                              }
                            >
                              <div class={shared["tableWrap"]}>
                                <table class={shared["table"]}>
                                  <caption class={shared["srOnly"]}>オブジェクト一覧</caption>
                                  <thead>
                                    <tr>
                                      <th scope="col">キー</th>
                                      <th scope="col">サイズ</th>
                                      <th scope="col">コンテンツタイプ</th>
                                      <th scope="col">更新時刻</th>
                                      <th scope="col">ETag</th>
                                      <th scope="col">操作</th>
                                    </tr>
                                  </thead>
                                  <tbody>
                                    <For each={objects() ?? []}>
                                      {(object) => (
                                        <tr>
                                          <td class={[shared["mono"], shared["breakAll"]]}>
                                            {object.key}
                                          </td>
                                          <td>{formatBytes(object.sizeBytes)}</td>
                                          <td>{object.contentType || "—"}</td>
                                          <td>{formatTimestamp(object.lastModified)}</td>
                                          <td class={shared["mono"]} title={object.etag}>
                                            {shortDigest(object.etag)}
                                          </td>
                                          <td>
                                            <div class={styles["rowActions"]}>
                                              <button
                                                type="button"
                                                class={[shared["button"], shared["buttonSmall"]]}
                                                disabled={signedBusyKey() !== null}
                                                onClick={() => void handleSignedUrl(object)}
                                              >
                                                {signedBusyKey() === object.key
                                                  ? "生成中…"
                                                  : "署名 URL"}
                                              </button>
                                              <button
                                                type="button"
                                                class={[
                                                  shared["button"],
                                                  shared["buttonDanger"],
                                                  shared["buttonSmall"],
                                                ]}
                                                onClick={() => openDelete(object)}
                                              >
                                                削除…
                                              </button>
                                            </div>
                                          </td>
                                        </tr>
                                      )}
                                    </For>
                                  </tbody>
                                </table>
                              </div>
                            </Show>
                          </Show>
                        </Show>

                        <Show when={signedUrl()}>
                          {(current) => (
                            <div class={styles["signedPanel"]}>
                              <div class={styles["signedHeader"]}>
                                <strong>署名 URL</strong>
                                <button
                                  type="button"
                                  class={[shared["button"], shared["buttonSmall"]]}
                                  onClick={() => setSignedUrl(null)}
                                >
                                  閉じる
                                </button>
                              </div>
                              <p class={shared["muted"]}>
                                {current().bucket} / {current().key}・有効期限{" "}
                                {formatTimestamp(current().expiresAt)}
                              </p>
                              <a
                                rel="noopener noreferrer"
                                href={current().url}
                                class={styles["signedLink"]}
                                target="_blank"
                              >
                                {current().url}
                              </a>
                            </div>
                          )}
                        </Show>
                      </div>
                    </section>

                    <section class={shared["card"]} aria-labelledby="upload-heading">
                      <div class={shared["cardHeader"]}>
                        <div>
                          <h2 id="upload-heading" class={shared["cardTitle"]}>
                            オブジェクトをアップロード
                          </h2>
                          <p class={shared["cardSubtitle"]}>
                            テキストまたは小さなファイルを {bucket().name} に保存します
                          </p>
                        </div>
                      </div>
                      <div class={shared["cardBody"]}>
                        <Show when={uploadError()}>
                          <Banner tone="error" onDismiss={() => setUploadError(null)}>
                            {uploadError()}
                          </Banner>
                        </Show>
                        <div class={shared["toolbar"]}>
                          <div class={shared["field"]}>
                            <label for="s3-upload-key" class={shared["fieldLabel"]}>
                              キー
                            </label>
                            <input
                              id="s3-upload-key"
                              type="text"
                              class={shared["input"]}
                              value={uploadKey()}
                              placeholder="例: notes/hello.txt"
                              onInput={(event) => setUploadKey(event.currentTarget.value)}
                            />
                          </div>
                          <div class={shared["field"]}>
                            <label for="s3-upload-type" class={shared["fieldLabel"]}>
                              コンテンツタイプ（任意）
                            </label>
                            <input
                              id="s3-upload-type"
                              type="text"
                              class={shared["input"]}
                              value={uploadContentType()}
                              placeholder="text/plain"
                              onInput={(event) => setUploadContentType(event.currentTarget.value)}
                            />
                          </div>
                        </div>
                        <div class={styles["uploadGrid"]}>
                          <div class={shared["field"]}>
                            <label for="s3-upload-text" class={shared["fieldLabel"]}>
                              テキスト内容
                            </label>
                            <textarea
                              id="s3-upload-text"
                              rows={4}
                              class={shared["textarea"]}
                              value={uploadText()}
                              placeholder="アップロードするテキスト"
                              onInput={(event) => setUploadText(event.currentTarget.value)}
                            />
                          </div>
                          <div class={shared["field"]}>
                            <label for="s3-upload-file" class={shared["fieldLabel"]}>
                              ファイル（小さいファイルのみ）
                            </label>
                            <input
                              id="s3-upload-file"
                              ref={fileInput.assign}
                              type="file"
                              class={styles["fileInput"]}
                              onChange={(event) => handleFileChange(event)}
                            />
                            <Show when={selectedFile()}>
                              {(file) => (
                                <p class={shared["muted"]}>
                                  選択中: {file().name}（{formatBytes(file().size)}）
                                </p>
                              )}
                            </Show>
                            <Show when={selectedFile() !== null}>
                              <button
                                type="button"
                                class={[shared["button"], shared["buttonSmall"]]}
                                onClick={() => {
                                  setSelectedFile(null);
                                  resetFileInput(fileInput.value);
                                }}
                              >
                                ファイル選択解除
                              </button>
                            </Show>
                          </div>
                        </div>
                        <div class={shared["pageActions"]}>
                          <button
                            type="button"
                            class={[shared["button"], shared["buttonPrimary"]]}
                            disabled={uploadBusy()}
                            onClick={() => void handleUpload()}
                          >
                            {uploadBusy() ? "アップロード中…" : "アップロード"}
                          </button>
                        </div>
                      </div>
                    </section>
                  </>
                )}
              </Show>
            </div>
          </div>
        </Show>
      </Show>

      <Show when={deleteTarget()}>
        {(target) => (
          <Modal
            tone="danger"
            title="オブジェクトの削除"
            footer={
              <>
                <button
                  type="button"
                  class={shared["button"]}
                  disabled={deleteBusy()}
                  onClick={() => setDeleteTarget(null)}
                >
                  キャンセル
                </button>
                <button
                  type="button"
                  class={[shared["button"], shared["buttonDanger"]]}
                  disabled={deleteBusy()}
                  onClick={() => void handleDelete()}
                >
                  {deleteBusy() ? "削除中…" : "削除する"}
                </button>
              </>
            }
            onClose={() => {
              if (!deleteBusy()) {
                setDeleteTarget(null);
              }
            }}
          >
            <Show when={deleteError()}>
              <Banner tone="error">{deleteError()}</Banner>
            </Show>
            <p>
              バケット「<strong>{target().bucket}</strong>」のオブジェクト「
              <strong>{target().key}</strong>」を削除します。この操作は元に戻せません。
            </p>
          </Modal>
        )}
      </Show>
    </div>
  );
}
