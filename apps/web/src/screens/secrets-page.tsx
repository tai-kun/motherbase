import type { SecretMetadata, MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import type { FormOptions } from "@tanstack/solid-form";
import { useQuery } from "@tanstack/solid-query";
import type { ColumnDef } from "@tanstack/solid-table";
import { For, Show, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import { createForm } from "../_form.js";
import { formatTimestamp } from "../_format.js";
import { queryDataOrNull, secretsQueryOptions } from "../_queries.js";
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
  EmptyState,
  ErrorState,
  LoadingState,
} from "../components/ui.js";

import shared from "../components/page.module.css";

export interface SecretsPageProps {
  readonly clients: MotherbaseClients;
}

const SECRET_NAME_PATTERN = /^[A-Z_][A-Z0-9_]*$/u;

const secretTableFeatures = tableFeatures({});
const secretColumnHelper = createColumnHelper<typeof secretTableFeatures, SecretMetadata>();

interface SecretFormValues {
  readonly name: string;
  readonly value: string;
}

export type SecretFormOptions = FormOptions<
  SecretFormValues,
  [],
  unknown,
  void,
  unknown,
  undefined
>;

function validateSecretForm(values: SecretFormValues): string | null {
  const secretName = values.name.trim();
  const secretValue = values.value;
  if (secretName === "" || secretValue === "") {
    return "シークレット名と値を入力してください。";
  }
  if (!SECRET_NAME_PATTERN.test(secretName)) {
    return "シークレット名は大文字英字・数字・アンダースコアで入力してください（例: DATABASE_PASSWORD）。";
  }

  return null;
}

interface PageNotice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

/** シークレットのメタデータ表示・設定・ローテーション・削除を行う画面です。 */
export function SecretsPage(props: SecretsPageProps): JSX.Element {
  const [notice, setNotice] = createSignal<PageNotice | null>(null);

  const secretsQuery = useQuery(() => secretsQueryOptions(props.clients));
  const secrets = () => queryDataOrNull(secretsQuery);
  const loading = () => secretsQuery.isFetching;
  const error = () => (secretsQuery.isError ? describeError(secretsQuery.error) : null);

  const [formError, setFormError] = createSignal<string | null>(null);
  const [saving, setSaving] = createSignal(false);

  const [deleteTarget, setDeleteTarget] = createSignal<SecretMetadata | null>(null);
  const [deleteBusy, setDeleteBusy] = createSignal(false);
  const [deleteError, setDeleteError] = createSignal<string | null>(null);

  const loadSecrets = async (): Promise<void> => {
    await secretsQuery.refetch();
  };

  const submitSecret = async (values: SecretFormValues): Promise<void> => {
    try {
      const response = await props.clients.secrets.setSecret({
        name: values.name.trim(),
        value: values.value,
      });
      form.setFieldValue("value", "");
      const metadata = response.secret;
      if (metadata !== undefined) {
        setNotice({
          text: `シークレット「${metadata.name}」を保存しました（世代 ${metadata.generation.toString()} / 有効バージョン v${metadata.activeVersion.toString()}）。値は表示されません。`,
          tone: "success",
        });
      } else {
        setNotice({
          text: `シークレット「${values.name.trim()}」を保存しました。値は表示されません。`,
          tone: "success",
        });
      }
      await loadSecrets();
    } catch (error_) {
      setFormError(describeError(error_));
    } finally {
      setSaving(false);
    }
  };

  const form = createForm(() => ({
    validators: [
      {
        run: ({ value, createErrorMap }) => {
          const message = validateSecretForm(value);

          return message === null ? null : createErrorMap({ form: message });
        },
      },
    ],
    defaultValues: {
      name: "",
      value: "",
    },
  }));

  const handleSave = (event: SubmitEvent): void => {
    event.preventDefault();
    const values = form.state.values;
    const validationError = validateSecretForm(values);
    void form.handleSubmit();
    if (validationError !== null) {
      setFormError(validationError);

      return;
    }
    setSaving(true);
    setFormError(null);
    setNotice(null);
    void submitSecret(values);
  };

  const openDelete = (secret: SecretMetadata): void => {
    setDeleteError(null);
    setDeleteTarget(secret);
  };

  const handleDelete = async (): Promise<void> => {
    const target = deleteTarget();
    if (target === null) {
      return;
    }
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await props.clients.secrets.deleteSecret({ name: target.name });
      setDeleteTarget(null);
      setNotice({
        text: `シークレット「${target.name}」を削除しました。`,
        tone: "success",
      });
      await loadSecrets();
    } catch (error_) {
      setDeleteError(describeError(error_));
    } finally {
      setDeleteBusy(false);
    }
  };

  const columns: ColumnDef<typeof secretTableFeatures, SecretMetadata, unknown>[] =
    secretColumnHelper.columns([
      secretColumnHelper.accessor("name", {
        cell: (info) => <span class={shared["mono"]}>{info.getValue()}</span>,
        header: "名前",
      }),
      secretColumnHelper.accessor("activeVersion", {
        cell: (info) => <Badge tone="success">v{info.getValue().toString()}</Badge>,
        header: "有効バージョン",
      }),
      secretColumnHelper.accessor("previousVersion", {
        cell: (info) => (
          <Show when={info.getValue() > 0} fallback={<span class={shared["muted"]}>—</span>}>
            <Badge tone="neutral">v{info.getValue().toString()}</Badge>
          </Show>
        ),
        header: "前バージョン",
      }),
      secretColumnHelper.accessor("generation", {
        cell: (info) => <>#{info.getValue().toString()}</>,
        header: "世代",
      }),
      secretColumnHelper.accessor("updatedAt", {
        cell: (info) => <>{formatTimestamp(info.getValue())}</>,
        header: "更新時刻",
      }),
      secretColumnHelper.display({
        id: "actions",
        cell: (info) => (
          <Button size="small" variant="danger" onClick={() => openDelete(info.row.original)}>
            削除…
          </Button>
        ),
        header: "操作",
      }),
    ]);

  const table = createTable({
    features: secretTableFeatures,
    columns,
    get data() {
      return secrets() ?? [];
    },
  });

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>シークレット</h1>
          <p class={shared["pageDescription"]}>
            暗号化シークレットのメタデータを確認し、新しい値の設定やローテーションを行います。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <Button disabled={loading()} onClick={() => void loadSecrets()}>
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

      <section class={shared["card"]} aria-labelledby="secret-form-heading">
        <div class={shared["cardHeader"]}>
          <div>
            <h2 id="secret-form-heading" class={shared["cardTitle"]}>
              シークレットの設定・ローテーション
            </h2>
            <p class={shared["cardSubtitle"]}>
              保存すると新しい世代が追加され、現行と直前の 2 世代分の旧値を保持します。
            </p>
          </div>
        </div>
        <div class={shared["cardBody"]}>
          <Banner tone="info">
            シークレットの値は暗号化して保存され、保存後に画面へ再表示されることはありません。既存の名前で保存するとローテーション（新しい世代の追加）になります。
          </Banner>
          <Show when={formError()}>
            <Banner tone="error" onDismiss={() => setFormError(null)}>
              {formError()}
            </Banner>
          </Show>
          <form class={shared["stack"]} onSubmit={handleSave}>
            <div class={shared["toolbar"]}>
              <form.Field name="name">
                {(field) => (
                  <div class={shared["field"]}>
                    <Input
                      id="secret-name"
                      name="name"
                      type="text"
                      label="シークレット名"
                      title="大文字英字・数字・アンダースコア（先頭は英字または _）"
                      value={field().value}
                      pattern="[A-Z_][A-Z0-9_]*"
                      spellcheck={false}
                      placeholder="例: DATABASE_PASSWORD"
                      autocomplete="off"
                      onValueChange={(next) => field().handleChange(next)}
                    />
                    <span class={shared["muted"]}>
                      大文字英字・数字・アンダースコア（先頭は英字または _）
                    </span>
                  </div>
                )}
              </form.Field>
              <form.Field name="value">
                {(field) => (
                  <Input
                    id="secret-value"
                    name="value"
                    type="password"
                    label="値（保存後に表示されません）"
                    value={field().value}
                    placeholder="新しいシークレット値"
                    autocomplete="new-password"
                    onValueChange={(next) => field().handleChange(next)}
                  />
                )}
              </form.Field>
              <div class={shared["pageActions"]}>
                <Button type="submit" variant="primary" disabled={saving()}>
                  {saving() ? "保存中…" : "保存する"}
                </Button>
              </div>
            </div>
            <p class={shared["muted"]}>
              同じ名前で保存すると、有効バージョンが vN → v(N+1) に進み、直前のバージョンは 2
              世代分だけ保持されます。
            </p>
          </form>
        </div>
      </section>

      <section class={shared["card"]} aria-labelledby="secrets-heading">
        <div class={shared["cardHeader"]}>
          <div>
            <h2 id="secrets-heading" class={shared["cardTitle"]}>
              登録済みシークレット
            </h2>
            <p class={shared["cardSubtitle"]}>メタデータのみ表示します。値は取得できません。</p>
          </div>
          <span class={shared["muted"]}>{secrets()?.length ?? 0} 件</span>
        </div>
        <div class={shared["cardBody"]}>
          <Show when={error() !== null}>
            <ErrorState message={error() ?? ""} onRetry={() => void loadSecrets()} />
          </Show>
          <Show when={secrets() !== null}>
            <Show
              when={(secrets()?.length ?? 0) > 0}
              fallback={
                <EmptyState
                  title="シークレットがまだありません"
                  description={
                    <p>
                      上のフォームから最初のシークレットを保存すると、名前と世代情報がここに表示されます。
                    </p>
                  }
                />
              }
            >
              <div class={shared["tableWrap"]}>
                <table class={shared["table"]}>
                  <caption class={shared["srOnly"]}>シークレットのメタデータ一覧</caption>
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
                            {(cell) => <td>{renderCell(cell)}</td>}
                          </For>
                        </tr>
                      )}
                    </For>
                  </tbody>
                </table>
              </div>
            </Show>
          </Show>
          <Show when={secrets() === null && error() === null}>
            <LoadingState label="シークレットを取得しています…" />
          </Show>
        </div>
      </section>

      <Show when={deleteTarget()}>
        {(target) => (
          <Modal
            tone="danger"
            title="シークレットの削除"
            footer={
              <>
                <Button disabled={deleteBusy()} onClick={() => setDeleteTarget(null)}>
                  キャンセル
                </Button>
                <Button
                  variant="danger"
                  disabled={deleteBusy()}
                  onClick={() => void handleDelete()}
                >
                  {deleteBusy() ? "削除中…" : "削除する"}
                </Button>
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
              シークレット「<strong>{target().name}</strong>
              」をすべての世代ごと削除します。この操作は元に戻せません。
            </p>
          </Modal>
        )}
      </Show>
    </div>
  );
}
