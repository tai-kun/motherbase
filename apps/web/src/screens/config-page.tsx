import type { ConfigChange, ConfigRevision, MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { useQuery, useQueryClient } from "@tanstack/solid-query";
import { For, Show, createEffect, createSignal } from "solid-js";

import { schemaFilename, diffTextOrEmpty, formatConfigChanges } from "../_config-diff.js";
import { describeError, isConflictError } from "../_errors.js";
import { shortDigest, formatTimestamp } from "../_format.js";
import { configQueryOptions, configEditorQueryOptions } from "../_queries.js";
import { CodeEditor } from "../components/code-editor.js";
import { Badge, Modal, Banner, ErrorState, LoadingState } from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./config-page.module.css";

export interface ConfigPageProps {
  readonly clients: MotherbaseClients;
  readonly onRevision?: ((config: ConfigRevision | undefined) => void) | undefined;
}

interface DiffDisplay {
  readonly valid: boolean;
  readonly errors: readonly string[];
  readonly changes: readonly ConfigChange[];
  readonly diff: string;
}

interface Notice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
  readonly conflict?: boolean;
}

interface ConfigChangesProps {
  readonly result: DiffDisplay;
}

function ConfigChanges(props: ConfigChangesProps): JSX.Element {
  const formatted = () => formatConfigChanges(props.result.changes);

  return (
    <div class={shared["stack"]}>
      <Show when={props.result.errors.length > 0}>
        <div class={styles["validationErrors"]}>
          <h3 class={styles["sectionTitle"]}>検証エラー</h3>
          <ul>
            <For each={props.result.errors}>{(message) => <li>{message}</li>}</For>
          </ul>
        </div>
      </Show>
      <Show when={props.result.changes.length > 0}>
        <div class={styles["changesBlock"]}>
          <h3 class={styles["sectionTitle"]}>変更点</h3>
          <ul class={styles["changeList"]}>
            <For each={formatted()}>
              {(change) => (
                <li class={styles["changeItem"]}>
                  <div class={styles["changeHeader"]}>
                    <Badge tone={change.kind.tone}>{change.kind.label}</Badge>
                    <code class={styles["changePath"]}>{change.path}</code>
                    <span class={shared["muted"]}>{change.summary}</span>
                  </div>
                  <Show when={change.hasBefore || change.hasAfter}>
                    <div class={styles["changeValues"]}>
                      <Show when={change.hasBefore}>
                        <div>
                          <span class={styles["valueLabel"]}>変更前</span>
                          <pre class={shared["codeBlock"]}>{change.before}</pre>
                        </div>
                      </Show>
                      <Show when={change.hasAfter}>
                        <div>
                          <span class={styles["valueLabel"]}>変更後</span>
                          <pre class={shared["codeBlock"]}>{change.after}</pre>
                        </div>
                      </Show>
                    </div>
                  </Show>
                </li>
              )}
            </For>
          </ul>
        </div>
      </Show>
      <Show when={props.result.valid || props.result.diff.trim() !== ""}>
        <div class={styles["changesBlock"]}>
          <h3 class={styles["sectionTitle"]}>テキスト差分</h3>
          <pre class={[shared["codeBlock"], shared["codeBlockWrap"]]}>
            {diffTextOrEmpty(props.result.diff)}
          </pre>
        </div>
      </Show>
    </div>
  );
}

/** YAML 設定の編集・検証・反映を行う画面です。 */
export function ConfigPage(props: ConfigPageProps): JSX.Element {
  const queryClient = useQueryClient();
  const [loaded, setLoaded] = createSignal<ConfigRevision | null>(null);
  const [yaml, setYaml] = createSignal("");
  const [savedYaml, setSavedYaml] = createSignal("");
  const [message, setMessage] = createSignal("");
  const [loading, setLoading] = createSignal(true);
  const [loadError, setLoadError] = createSignal<string | null>(null);
  const [busy, setBusy] = createSignal<"diff" | "push" | "schema" | null>(null);
  const [notice, setNotice] = createSignal<Notice | null>(null);
  const [result, setResult] = createSignal<DiffDisplay | null>(null);
  const [reloadConfirmOpen, setReloadConfirmOpen] = createSignal(false);

  const isDirty = (): boolean => yaml() !== savedYaml();

  const configQuery = useQuery(() => configEditorQueryOptions(props.clients));

  const applyConfig = (config: ConfigRevision | null): void => {
    setLoaded(config);
    setSavedYaml(config?.yaml ?? "");
    setYaml(config?.yaml ?? "");
    setLoadError(null);
    setResult(null);
    setNotice(null);
    props.onRevision?.(config ?? undefined);
  };

  let initialSynced = false;
  createEffect(
    () => {
      if (initialSynced) {
        return null;
      }
      if (configQuery.isSuccess) {
        return {
          kind: "success" as const,
          config: configQuery.data,
        };
      }
      if (configQuery.isError) {
        return {
          kind: "error" as const,
          error: configQuery.error,
        };
      }

      return null;
    },
    (result) => {
      if (result === null || initialSynced) {
        return;
      }
      initialSynced = true;
      if (result.kind === "error") {
        setLoadError(describeError(result.error));
        setLoading(false);
        return;
      }
      applyConfig(result.config);
      setLoading(false);
    },
  );

  const loadConfig = async (): Promise<void> => {
    setLoading(true);
    const result = await configQuery.refetch();
    if (!result.isSuccess) {
      if (result.isError) {
        setLoadError(describeError(result.error));
      }
      setLoading(false);
      return;
    }
    applyConfig(result.data ?? null);
    setLoading(false);
  };

  const requestReload = (): void => {
    if (isDirty()) {
      setReloadConfirmOpen(true);

      return;
    }
    void loadConfig();
  };

  const confirmReload = (): void => {
    setReloadConfirmOpen(false);
    void loadConfig();
  };

  const handleDiff = async (): Promise<void> => {
    setBusy("diff");
    setNotice(null);
    try {
      const response = await props.clients.config.diffConfig({ yaml: yaml() });
      setResult({
        diff: response.diff,
        valid: response.valid,
        errors: response.errors,
        changes: response.changes,
      });
      if (response.valid) {
        setNotice({
          text: "設定を検証しました。構文とスキーマに問題はありません。",
          tone: "success",
        });
      } else {
        setNotice({
          text: "設定の検証に失敗しました。エラー内容を確認してください。",
          tone: "error",
        });
      }
    } catch (error) {
      setNotice({
        text: describeError(error),
        tone: "error",
      });
    } finally {
      setBusy(null);
    }
  };

  const handlePush = async (): Promise<void> => {
    const submittedYaml = yaml();
    const messageSnapshot = message().trim();
    const baseRevision = loaded()?.revision ?? 0n;
    setBusy("push");
    setNotice(null);
    try {
      const response = await props.clients.config.pushConfig({
        yaml: submittedYaml,
        force: false,
        message: messageSnapshot,
        baseRevision,
        artifactDigests: {},
      });
      let nextConfig = response.config;
      if (nextConfig === undefined) {
        nextConfig = await queryClient
          .fetchQuery({
            ...configQueryOptions(props.clients),
            staleTime: 0,
          })
          .then((config) => config ?? undefined)
          .catch(() => undefined);
      }
      const editedDuringSubmit = yaml() !== submittedYaml;
      if (nextConfig !== undefined) {
        setLoaded(nextConfig);
        setSavedYaml(nextConfig.yaml);
        props.onRevision?.(nextConfig);
        if (!editedDuringSubmit) {
          setYaml(nextConfig.yaml);
        }
      }
      setResult({
        diff: response.diff,
        valid: true,
        errors: [],
        changes: response.changes,
      });
      setMessage("");
      if (editedDuringSubmit) {
        setNotice({
          text: "設定を反映しましたが、反映中の編集内容を保持しています。最新の設定を確認してから再度反映してください。",
          tone: "warning",
        });
      } else if (response.changed) {
        setNotice({
          text:
            nextConfig === undefined
              ? "設定を反映しましたが、最新のリビジョンを取得できませんでした。再読込してください。"
              : `設定をリビジョン #${nextConfig.revision.toString()} として反映しました。`,
          tone: nextConfig === undefined ? "warning" : "success",
        });
      } else {
        setNotice({
          text: "変更はありませんでした。設定は反映されていません。",
          tone: "info",
        });
      }
    } catch (error) {
      if (isConflictError(error)) {
        setNotice({
          text: `設定が競合しました。CLI など別の操作でリビジョンが更新されています。最新の設定を再読込してから反映してください。 (${describeError(error)})`,
          tone: "error",
          conflict: true,
        });
      } else {
        setNotice({
          text: describeError(error),
          tone: "error",
        });
      }
    } finally {
      setBusy(null);
    }
  };

  const handleSchemaDownload = async (): Promise<void> => {
    setBusy("schema");
    setNotice(null);
    try {
      const response = await props.clients.config.getSchema({});
      const blob = new Blob([response.schemaJson], { type: "application/json" });
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = schemaFilename(loaded()?.revision ?? 0);
      document.body.append(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      setNotice({
        text: "設定スキーマをダウンロードしました。",
        tone: "success",
      });
    } catch (error) {
      setNotice({
        text: describeError(error),
        tone: "error",
      });
    } finally {
      setBusy(null);
    }
  };

  const baseRevisionLabel = () => {
    const current = loaded();

    return current === null
      ? "新規 (ベースなし)"
      : `ベースリビジョン #${current.revision.toString()}`;
  };

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>設定</h1>
          <p class={shared["pageDescription"]}>
            YAML 設定を編集し、検証してから反映します。CLI と Web UI
            の同時更新はベースリビジョンで検出されます。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <Badge tone="info">{baseRevisionLabel()}</Badge>
          <button
            type="button"
            class={shared["button"]}
            disabled={busy() !== null || loading()}
            onClick={() => requestReload()}
          >
            再読込
          </button>
          <button
            type="button"
            class={shared["button"]}
            disabled={busy() !== null || loading()}
            onClick={() => void handleSchemaDownload()}
          >
            {busy() === "schema" ? "取得中…" : "スキーマをダウンロード"}
          </button>
        </div>
      </header>

      <Show when={loadError() !== null && loaded() !== null}>
        <Banner tone="error" onDismiss={() => setLoadError(null)}>
          {loadError()}
        </Banner>
      </Show>
      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
            <Show when={current().conflict === true}>
              {" "}
              <button
                type="button"
                class={[shared["button"], shared["buttonSmall"]]}
                onClick={() => requestReload()}
              >
                最新の設定を再読込
              </button>
            </Show>
          </Banner>
        )}
      </Show>

      <Show
        when={loaded() !== null || (!loading() && loadError() === null)}
        fallback={
          <Show
            when={loadError() !== null && loaded() === null}
            fallback={<LoadingState label="設定を読み込んでいます…" />}
          >
            <ErrorState message={loadError() ?? ""} onRetry={() => void loadConfig()} />
          </Show>
        }
      >
        <section class={shared["card"]}>
          <div class={shared["cardHeader"]}>
            <div>
              <h2 class={shared["cardTitle"]}>設定 YAML</h2>
              <p class={styles["metaLine"]}>
                <Show when={loaded()} fallback="まだ設定がありません">
                  {(current) => (
                    <>
                      <span>リビジョン #{current().revision.toString()}</span>
                      <span aria-hidden="true">・</span>
                      <span>更新 {formatTimestamp(current().updatedAt)}</span>
                      <span aria-hidden="true">・</span>
                      <span class={shared["mono"]}>ETag {shortDigest(current().etag)}</span>
                    </>
                  )}
                </Show>
              </p>
            </div>
            <Show when={loaded()}>
              {(current) => <Badge tone="neutral">メッセージ: {current().message || "—"}</Badge>}
            </Show>
          </div>
          <div class={shared["cardBody"]}>
            <CodeEditor
              value={yaml()}
              language="yaml"
              readOnly={busy() === "push"}
              ariaLabel="設定 YAML エディター"
              onChange={(value) => setYaml(value)}
            />
            <Show when={loaded()}>
              {(current) => (
                <details class={styles["details"]}>
                  <summary>現在のリビジョンの詳細</summary>
                  <dl class={shared["metaGrid"]}>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>ベースリビジョン</dt>
                      <dd class={shared["metaValue"]}>#{current().revision.toString()}</dd>
                    </div>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>更新時刻</dt>
                      <dd class={shared["metaValue"]}>{formatTimestamp(current().updatedAt)}</dd>
                    </div>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>メッセージ</dt>
                      <dd class={shared["metaValue"]}>{current().message || "—"}</dd>
                    </div>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>ETag</dt>
                      <dd class={[shared["metaValue"], shared["mono"], shared["breakAll"]]}>
                        {current().etag || "—"}
                      </dd>
                    </div>
                  </dl>
                </details>
              )}
            </Show>
            <div class={styles["pushRow"]}>
              <div class={shared["field"]}>
                <label for="config-message" class={shared["fieldLabel"]}>
                  変更メッセージ
                </label>
                <input
                  id="config-message"
                  name="message"
                  type="text"
                  class={shared["input"]}
                  value={message()}
                  disabled={busy() === "push"}
                  placeholder="例: Web ワークロードのメモリ上限を調整"
                  onInput={(event) => setMessage(event.currentTarget.value)}
                />
              </div>
              <div class={styles["pushActions"]}>
                <button
                  type="button"
                  class={shared["button"]}
                  disabled={busy() !== null}
                  onClick={() => void handleDiff()}
                >
                  {busy() === "diff" ? "検証中…" : "検証・差分"}
                </button>
                <button
                  type="button"
                  class={[shared["button"], shared["buttonPrimary"]]}
                  disabled={busy() !== null}
                  onClick={() => void handlePush()}
                >
                  {busy() === "push" ? "反映中…" : "反映"}
                </button>
              </div>
            </div>
          </div>
        </section>

        <Show when={result()}>
          {(current) => (
            <section class={shared["card"]}>
              <div class={shared["cardHeader"]}>
                <div>
                  <h2 class={shared["cardTitle"]}>
                    {current().valid ? "検証結果と差分" : "検証結果"}
                  </h2>
                  <p class={shared["cardSubtitle"]}>
                    ベースリビジョン #{loaded()?.revision.toString() ?? "0"} に対して比較しています
                  </p>
                </div>
                <Badge tone={current().valid ? "success" : "danger"}>
                  {current().valid ? "有効" : "要修正"}
                </Badge>
              </div>
              <div class={shared["cardBody"]}>
                <ConfigChanges result={current()} />
              </div>
            </section>
          )}
        </Show>
      </Show>

      <Show when={reloadConfirmOpen()}>
        <Modal
          title="未保存の編集を破棄しますか？"
          footer={
            <>
              <button
                type="button"
                class={shared["button"]}
                onClick={() => setReloadConfirmOpen(false)}
              >
                キャンセル
              </button>
              <button
                type="button"
                class={[shared["button"], shared["buttonDanger"]]}
                onClick={confirmReload}
              >
                破棄して再読込
              </button>
            </>
          }
          onClose={() => setReloadConfirmOpen(false)}
        >
          <p>
            エディターに未反映の編集があります。再読込するとローカルの編集内容は破棄され、サーバーの最新設定に置き換わります。
          </p>
        </Modal>
      </Show>
    </div>
  );
}
