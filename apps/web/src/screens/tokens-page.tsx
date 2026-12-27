import { Code } from "@connectrpc/connect";
import type { APIToken, MotherbaseClients } from "@motherbase/api";
import { Role } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { useQuery } from "@tanstack/solid-query";
import type { ColumnDef } from "@tanstack/solid-table";
import { For, Show, createMemo, createSignal } from "solid-js";

import { hasErrorCode, describeError } from "../_errors.js";
import { formatTimestamp } from "../_format.js";
import { roleLabel } from "../_labels.js";
import { queryDataOrNull, tokensQueryOptions } from "../_queries.js";
import {
  renderCell,
  createTable,
  renderHeader,
  tableFeatures,
  createColumnHelper,
} from "../_table.js";
import {
  Badge,
  Input,
  Modal,
  Banner,
  Button,
  Select,
  EmptyState,
  ErrorState,
  LoadingState,
} from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./tokens-page.module.css";

export interface TokensPageProps {
  readonly clients: MotherbaseClients;
}

const TOKEN_ROLES = [Role.VIEWER, Role.OPERATOR, Role.ADMIN] as const;
type TokenRole = (typeof TOKEN_ROLES)[number];
const TOKEN_OPTIONS = TOKEN_ROLES.map((item) => ({
  label: roleLabel(item),
  value: item.toString(),
}));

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

const tokenTableFeatures = tableFeatures({});
const tokenColumnHelper = createColumnHelper<typeof tokenTableFeatures, APIToken>();

function isRevoked(token: APIToken): boolean {
  return token.revokedAt.trim() !== "";
}

function tokenCellClass(columnId: string): string | undefined {
  return columnId === "prefix" ? shared["mono"] : undefined;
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

  const columns: ColumnDef<typeof tokenTableFeatures, APIToken, unknown>[] =
    tokenColumnHelper.columns([
      tokenColumnHelper.accessor("name", {
        cell: (info) => info.getValue(),
        header: "名前",
      }),
      tokenColumnHelper.accessor("role", {
        cell: (info) => roleLabel(info.getValue()),
        header: "ロール",
      }),
      tokenColumnHelper.accessor("prefix", {
        cell: (info) => info.getValue() || "—",
        header: "プレフィックス",
      }),
      tokenColumnHelper.accessor("createdAt", {
        cell: (info) => formatTimestamp(info.getValue()),
        header: "作成日時",
      }),
      tokenColumnHelper.accessor("lastUsedAt", {
        cell: (info) => formatTimestamp(info.getValue()),
        header: "最終使用",
      }),
      tokenColumnHelper.display({
        id: "status",
        cell: (info) => (
          <Show when={isRevoked(info.row.original)} fallback={<Badge tone="success">有効</Badge>}>
            <Badge tone="neutral">失効済み</Badge>
          </Show>
        ),
        header: "状態",
      }),
      tokenColumnHelper.display({
        id: "actions",
        cell: (info) => (
          <Show
            when={!isRevoked(info.row.original)}
            fallback={<span class={shared["muted"]}>—</span>}
          >
            <Button size="small" variant="danger" onClick={() => openRevoke(info.row.original)}>
              失効…
            </Button>
          </Show>
        ),
        header: "操作",
      }),
    ]);

  const table = createTable({
    features: tokenTableFeatures,
    columns,
    get data() {
      return tokens() ?? [];
    },
  });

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
          <Button disabled={loading()} onClick={() => void loadTokens()}>
            {loading() ? "更新中…" : "更新"}
          </Button>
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
                <Button onClick={() => void handleCopySecret()}>
                  {copied() ? "コピーしました" : "シークレットをコピー"}
                </Button>
                <Button onClick={dismissCreated}>閉じる</Button>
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
              <Input
                id="token-name"
                name="name"
                type="text"
                label="トークン名"
                value={name()}
                disabled={creating()}
                placeholder="例: ci-deploy"
                autocomplete="off"
                onValueChange={setName}
              />
              <Select
                id="token-role"
                name="role"
                label="ロール"
                value={role().toString()}
                options={TOKEN_OPTIONS}
                disabled={creating()}
                onValueChange={(value) => {
                  const selected = TOKEN_ROLES.find((item) => item.toString() === value);
                  if (selected !== undefined) {
                    setRole(selected);
                  }
                }}
              />
              <div class={shared["pageActions"]}>
                <Button type="submit" variant="primary" disabled={creating()}>
                  {creating() ? "作成中…" : "トークンを作成"}
                </Button>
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
                      <For each={table.getHeaderGroups()}>
                        {(headerGroup) => (
                          <tr>
                            <For each={headerGroup.headers}>
                              {(header) => <th scope="col">{renderHeader(header)}</th>}
                            </For>
                          </tr>
                        )}
                      </For>
                    </thead>
                    <tbody>
                      <For each={table.getRowModel().rows}>
                        {(row) => (
                          <tr>
                            <For each={row.getAllCells()}>
                              {(cell) => (
                                <td class={tokenCellClass(cell.column.id)}>{renderCell(cell)}</td>
                              )}
                            </For>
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
                <Button disabled={revokeBusy()} onClick={() => setRevokeTarget(null)}>
                  キャンセル
                </Button>
                <Button
                  variant="danger"
                  disabled={revokeBusy()}
                  onClick={() => void handleRevoke()}
                >
                  {revokeBusy() ? "失効中…" : "失効する"}
                </Button>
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
