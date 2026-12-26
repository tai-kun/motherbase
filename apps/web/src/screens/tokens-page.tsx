import { Code } from "@connectrpc/connect";
import type { APIToken, MotherbaseClients } from "@motherbase/api";
import { Role } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { useQuery } from "@tanstack/solid-query";
import { For, Show, createMemo, createSignal } from "solid-js";

import { hasErrorCode, describeError } from "../_errors.js";
import { formatTimestamp } from "../_format.js";
import { roleLabel } from "../_labels.js";
import { queryDataOrNull, tokensQueryOptions } from "../_queries.js";
import { Badge, Modal, Banner, EmptyState, ErrorState, LoadingState } from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./tokens-page.module.css";

export interface TokensPageProps {
  readonly clients: MotherbaseClients;
}

const TOKEN_ROLES = [Role.VIEWER, Role.OPERATOR, Role.ADMIN] as const;
type TokenRole = (typeof TOKEN_ROLES)[number];

interface CreatedToken {
  readonly name: string;
  readonly prefix: string;
  readonly role: Role;
  readonly secret: string;
}

interface PageNotice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

function isRevoked(token: APIToken): boolean {
  return token.revokedAt.trim() !== "";
}

/** API トークンの一覧・作成・失効を行う画面です。 */
export function TokensPage(props: TokensPageProps): JSX.Element {
  const [notice, setNotice] = createSignal<PageNotice | null>(null);
  const [dismissedErrorAt, setDismissedErrorAt] = createSignal(-1);

  const tokensQuery = useQuery(() => tokensQueryOptions(props.clients));
  const tokens = () => queryDataOrNull(tokensQuery);
  const loading = () => tokensQuery.isFetching;
  const permissionDenied = () =>
    tokensQuery.isError && hasErrorCode(tokensQuery.error, Code.PermissionDenied);
  const error = createMemo(() => {
    if (!tokensQuery.isError) {
      return null;
    }
    if (hasErrorCode(tokensQuery.error, Code.PermissionDenied)) {
      return "API トークンの管理には管理者権限が必要です。";
    }

    return describeError(tokensQuery.error);
  });
  const bannerError = createMemo(() => {
    if (!tokensQuery.isError || tokensQuery.errorUpdatedAt === dismissedErrorAt()) {
      return null;
    }

    return error();
  });

  const [name, setName] = createSignal("");
  const [role, setRole] = createSignal<TokenRole>(Role.VIEWER);
  const [creating, setCreating] = createSignal(false);
  const [formError, setFormError] = createSignal<string | null>(null);
  const [created, setCreated] = createSignal<CreatedToken | null>(null);
  const [copyError, setCopyError] = createSignal<string | null>(null);
  const [copied, setCopied] = createSignal(false);

  const [revokeTarget, setRevokeTarget] = createSignal<APIToken | null>(null);
  const [revokeBusy, setRevokeBusy] = createSignal(false);
  const [revokeError, setRevokeError] = createSignal<string | null>(null);

  const loadTokens = async (): Promise<void> => {
    await tokensQuery.refetch();
  };

  const handleCreate = async (event: SubmitEvent): Promise<void> => {
    event.preventDefault();
    const tokenName = name().trim();
    if (tokenName === "") {
      setFormError("トークン名を入力してください。");

      return;
    }
    setCreating(true);
    setFormError(null);
    setNotice(null);
    setCopyError(null);
    setCopied(false);
    try {
      const selectedRole: TokenRole = role();
      const response = await props.clients.auth.createAPIToken({
        name: tokenName,
        role: selectedRole,
      });
      if (response.secret.trim() === "") {
        throw new Error("API トークンのシークレットを取得できませんでした。");
      }
      setCreated({
        name: response.token?.name || tokenName,
        role: response.token?.role ?? selectedRole,
        prefix: response.token?.prefix ?? "",
        secret: response.secret,
      });
      setName("");
      await loadTokens();
    } catch (error_) {
      setFormError(describeError(error_));
    } finally {
      setCreating(false);
    }
  };

  const handleCopySecret = async (): Promise<void> => {
    const current = created();
    if (current === null) {
      return;
    }
    try {
      if (typeof navigator === "undefined" || navigator.clipboard === undefined) {
        throw new Error("clipboard unavailable");
      }
      await navigator.clipboard.writeText(current.secret);
      setCopyError(null);
      setCopied(true);
    } catch {
      setCopied(false);
      setCopyError("クリップボードにコピーできませんでした。手動で選択してコピーしてください。");
    }
  };

  const dismissCreated = (): void => {
    setCreated(null);
    setCopyError(null);
    setCopied(false);
  };

  const openRevoke = (token: APIToken): void => {
    setRevokeError(null);
    setRevokeTarget(token);
  };

  const handleRevoke = async (): Promise<void> => {
    const target = revokeTarget();
    if (target === null) {
      return;
    }
    setRevokeBusy(true);
    setRevokeError(null);
    try {
      await props.clients.auth.revokeAPIToken({ id: target.id });
      setRevokeTarget(null);
      setNotice({
        text: `API トークン「${target.name}」を失効しました。`,
        tone: "success",
      });
      await loadTokens();
    } catch (error_) {
      setRevokeError(describeError(error_));
    } finally {
      setRevokeBusy(false);
    }
  };

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>API トークン</h1>
          <p class={shared["pageDescription"]}>
            API トークンの発行と失効を行います。シークレットは作成時に一度だけ表示されます。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <button
            type="button"
            class={shared["button"]}
            disabled={loading()}
            onClick={() => void loadTokens()}
          >
            {loading() ? "更新中…" : "更新"}
          </button>
        </div>
      </header>

      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>

      <Show when={permissionDenied()}>
        <ErrorState message={error() ?? ""} onRetry={() => void loadTokens()} />
      </Show>

      <Show when={!permissionDenied()}>
        <Show when={bannerError() !== null && tokens() !== null}>
          <Banner tone="error" onDismiss={() => setDismissedErrorAt(tokensQuery.errorUpdatedAt)}>
            {bannerError()}
          </Banner>
        </Show>

        <Show when={created()}>
          {(current) => (
            <section
              role="status"
              class={styles["secretPanel"]}
              aria-labelledby="created-token-heading"
            >
              <div class={styles["secretHeader"]}>
                <h2 id="created-token-heading" class={shared["cardTitle"]}>
                  API トークンを作成しました
                </h2>
                <Badge tone="warning">シークレットは一度だけ表示</Badge>
              </div>
              <Banner tone="warning">
                このシークレットはこの画面を離れると再表示できません。安全な場所に保存してください。
              </Banner>
              <dl class={shared["metaGrid"]}>
                <div class={shared["metaItem"]}>
                  <dt class={shared["metaTerm"]}>名前</dt>
                  <dd class={shared["metaValue"]}>{current().name}</dd>
                </div>
                <div class={shared["metaItem"]}>
                  <dt class={shared["metaTerm"]}>ロール</dt>
                  <dd class={shared["metaValue"]}>{roleLabel(current().role)}</dd>
                </div>
                <div class={shared["metaItem"]}>
                  <dt class={shared["metaTerm"]}>プレフィックス</dt>
                  <dd class={[shared["metaValue"], shared["mono"], shared["breakAll"]]}>
                    {current().prefix || "—"}
                  </dd>
                </div>
              </dl>
              <pre class={[shared["codeBlock"], shared["codeBlockWrap"]]}>{current().secret}</pre>
              <Show when={copyError()}>
                <p role="alert" class={styles["secretError"]}>
                  {copyError()}
                </p>
              </Show>
              <div class={styles["secretActions"]}>
                <button
                  type="button"
                  class={shared["button"]}
                  onClick={() => void handleCopySecret()}
                >
                  {copied() ? "コピーしました" : "シークレットをコピー"}
                </button>
                <button type="button" class={shared["button"]} onClick={dismissCreated}>
                  閉じる
                </button>
              </div>
            </section>
          )}
        </Show>

        <section class={shared["card"]} aria-labelledby="token-create-heading">
          <div class={shared["cardHeader"]}>
            <div>
              <h2 id="token-create-heading" class={shared["cardTitle"]}>
                トークンを作成
              </h2>
              <p class={shared["cardSubtitle"]}>
                ロールは既定で閲覧者（最小権限）が選択されています。必要な権限を明示的に選んでください。
              </p>
            </div>
          </div>
          <div class={shared["cardBody"]}>
            <Show when={formError()}>
              <Banner tone="error" onDismiss={() => setFormError(null)}>
                {formError()}
              </Banner>
            </Show>
            <form class={shared["toolbar"]} onSubmit={(event) => void handleCreate(event)}>
              <div class={shared["field"]}>
                <label for="token-name" class={shared["fieldLabel"]}>
                  トークン名
                </label>
                <input
                  id="token-name"
                  name="name"
                  type="text"
                  class={shared["input"]}
                  value={name()}
                  disabled={creating()}
                  placeholder="例: ci-deploy"
                  autocomplete="off"
                  onInput={(event) => setName(event.currentTarget.value)}
                />
              </div>
              <div class={shared["field"]}>
                <label for="token-role" class={shared["fieldLabel"]}>
                  ロール
                </label>
                <select
                  id="token-role"
                  name="role"
                  class={shared["select"]}
                  value={role().toString()}
                  disabled={creating()}
                  onChange={(event) => {
                    const selected = TOKEN_ROLES.find(
                      (item) => item.toString() === event.currentTarget.value,
                    );
                    if (selected !== undefined) {
                      setRole(selected);
                    }
                  }}
                >
                  <For each={TOKEN_ROLES}>
                    {(item) => <option value={item.toString()}>{roleLabel(item)}</option>}
                  </For>
                </select>
              </div>
              <div class={shared["pageActions"]}>
                <button
                  type="submit"
                  class={[shared["button"], shared["buttonPrimary"]]}
                  disabled={creating()}
                >
                  {creating() ? "作成中…" : "トークンを作成"}
                </button>
              </div>
            </form>
          </div>
        </section>

        <section class={shared["card"]} aria-labelledby="token-list-heading">
          <div class={shared["cardHeader"]}>
            <div>
              <h2 id="token-list-heading" class={shared["cardTitle"]}>
                登録済みトークン
              </h2>
              <p class={shared["cardSubtitle"]}>シークレット値は一覧に表示されません。</p>
            </div>
            <span class={shared["muted"]}>{tokens()?.length ?? 0} 件</span>
          </div>
          <div class={shared["cardBody"]}>
            <Show when={error() !== null && tokens() === null}>
              <ErrorState message={error() ?? ""} onRetry={() => void loadTokens()} />
            </Show>
            <Show when={tokens() === null && loading() && error() === null}>
              <LoadingState label="API トークンを取得しています…" />
            </Show>
            <Show when={tokens() !== null}>
              <Show
                when={(tokens()?.length ?? 0) > 0}
                fallback={
                  <EmptyState
                    title="API トークンがまだありません"
                    description={
                      <p>上のフォームから最初のトークンを作成すると、ここに表示されます。</p>
                    }
                  />
                }
              >
                <div class={shared["tableWrap"]}>
                  <table class={shared["table"]}>
                    <caption class={shared["srOnly"]}>API トークン一覧</caption>
                    <thead>
                      <tr>
                        <th scope="col">名前</th>
                        <th scope="col">ロール</th>
                        <th scope="col">プレフィックス</th>
                        <th scope="col">作成日時</th>
                        <th scope="col">最終使用</th>
                        <th scope="col">状態</th>
                        <th scope="col">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={tokens() ?? []}>
                        {(token) => (
                          <tr>
                            <td>{token.name}</td>
                            <td>{roleLabel(token.role)}</td>
                            <td class={shared["mono"]}>{token.prefix || "—"}</td>
                            <td>{formatTimestamp(token.createdAt)}</td>
                            <td>{formatTimestamp(token.lastUsedAt)}</td>
                            <td>
                              <Show
                                when={isRevoked(token)}
                                fallback={<Badge tone="success">有効</Badge>}
                              >
                                <Badge tone="neutral">失効済み</Badge>
                              </Show>
                            </td>
                            <td>
                              <Show
                                when={!isRevoked(token)}
                                fallback={<span class={shared["muted"]}>—</span>}
                              >
                                <button
                                  type="button"
                                  class={[
                                    shared["button"],
                                    shared["buttonDanger"],
                                    shared["buttonSmall"],
                                  ]}
                                  onClick={() => openRevoke(token)}
                                >
                                  失効…
                                </button>
                              </Show>
                            </td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </div>
              </Show>
            </Show>
          </div>
        </section>
      </Show>

      <Show when={revokeTarget()}>
        {(target) => (
          <Modal
            tone="danger"
            title="API トークンの失効"
            footer={
              <>
                <button
                  type="button"
                  class={shared["button"]}
                  disabled={revokeBusy()}
                  onClick={() => setRevokeTarget(null)}
                >
                  キャンセル
                </button>
                <button
                  type="button"
                  class={[shared["button"], shared["buttonDanger"]]}
                  disabled={revokeBusy()}
                  onClick={() => void handleRevoke()}
                >
                  {revokeBusy() ? "失効中…" : "失効する"}
                </button>
              </>
            }
            onClose={() => {
              if (!revokeBusy()) {
                setRevokeTarget(null);
              }
            }}
          >
            <Show when={revokeError()}>
              <Banner tone="error">{revokeError()}</Banner>
            </Show>
            <p>
              API トークン「<strong>{target().name}</strong>
              」（プレフィックス: {target().prefix || "—"}
              ）を失効します。この操作は元に戻せません。
            </p>
          </Modal>
        )}
      </Show>
    </div>
  );
}
