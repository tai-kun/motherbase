import type { SecretMetadata, MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { For, Show, onSettled, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import { formatTimestamp } from "../_format.js";
import { Badge, Modal, Banner, EmptyState, ErrorState, LoadingState } from "../components/ui.js";

import shared from "../components/page.module.css";

export interface SecretsPageProps {
  readonly clients: MotherbaseClients;
}

const SECRET_NAME_PATTERN = /^[A-Z_][A-Z0-9_]*$/u;

interface PageNotice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

/** シークレットのメタデータ表示・設定・ローテーション・削除を行う画面です。 */
export function SecretsPage(props: SecretsPageProps): JSX.Element {
  const [secrets, setSecrets] = createSignal<SecretMetadata[] | null>(null);
  const [loading, setLoading] = createSignal(true);
  const [error, setError] = createSignal<string | null>(null);
  const [notice, setNotice] = createSignal<PageNotice | null>(null);

  const [name, setName] = createSignal("");
  const [value, setValue] = createSignal("");
  const [formError, setFormError] = createSignal<string | null>(null);
  const [saving, setSaving] = createSignal(false);

  const [deleteTarget, setDeleteTarget] = createSignal<SecretMetadata | null>(null);
  const [deleteBusy, setDeleteBusy] = createSignal(false);
  const [deleteError, setDeleteError] = createSignal<string | null>(null);

  const loadSecrets = async (): Promise<void> => {
    setLoading(true);
    try {
      const response = await props.clients.secrets.listSecrets({});
      setSecrets(response.secrets);
      setError(null);
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setLoading(false);
    }
  };

  onSettled(() => {
    void loadSecrets();
  });

  const handleSave = async (event: SubmitEvent): Promise<void> => {
    event.preventDefault();
    const secretName = name().trim();
    const secretValue = value();
    if (secretName === "" || secretValue === "") {
      setFormError("シークレット名と値を入力してください。");

      return;
    }
    if (!SECRET_NAME_PATTERN.test(secretName)) {
      setFormError(
        "シークレット名は大文字英字・数字・アンダースコアで入力してください（例: DATABASE_PASSWORD）。",
      );

      return;
    }
    setSaving(true);
    setFormError(null);
    setNotice(null);
    try {
      const response = await props.clients.secrets.setSecret({
        name: secretName,
        value: secretValue,
      });
      setValue("");
      const metadata = response.secret;
      if (metadata !== undefined) {
        setNotice({
          text: `シークレット「${metadata.name}」を保存しました（世代 ${metadata.generation.toString()} / 有効バージョン v${metadata.activeVersion.toString()}）。値は表示されません。`,
          tone: "success",
        });
      } else {
        setNotice({
          text: `シークレット「${secretName}」を保存しました。値は表示されません。`,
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
          <button
            type="button"
            class={shared["button"]}
            disabled={loading()}
            onClick={() => void loadSecrets()}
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
          <form class={shared["stack"]} onSubmit={(event) => void handleSave(event)}>
            <div class={shared["toolbar"]}>
              <div class={shared["field"]}>
                <label for="secret-name" class={shared["fieldLabel"]}>
                  シークレット名
                </label>
                <input
                  id="secret-name"
                  name="name"
                  type="text"
                  class={shared["input"]}
                  title="大文字英字・数字・アンダースコア（先頭は英字または _）"
                  value={name()}
                  pattern="[A-Z_][A-Z0-9_]*"
                  spellcheck={false}
                  placeholder="例: DATABASE_PASSWORD"
                  autocomplete="off"
                  onInput={(event) => setName(event.currentTarget.value)}
                />
                <span class={shared["muted"]}>
                  大文字英字・数字・アンダースコア（先頭は英字または _）
                </span>
              </div>
              <div class={shared["field"]}>
                <label for="secret-value" class={shared["fieldLabel"]}>
                  値（保存後に表示されません）
                </label>
                <input
                  id="secret-value"
                  name="value"
                  type="password"
                  class={shared["input"]}
                  value={value()}
                  placeholder="新しいシークレット値"
                  autocomplete="new-password"
                  onInput={(event) => setValue(event.currentTarget.value)}
                />
              </div>
              <div class={shared["pageActions"]}>
                <button
                  type="submit"
                  class={[shared["button"], shared["buttonPrimary"]]}
                  disabled={saving()}
                >
                  {saving() ? "保存中…" : "保存する"}
                </button>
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
          <Show when={error()}>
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
                    <tr>
                      <th scope="col">名前</th>
                      <th scope="col">有効バージョン</th>
                      <th scope="col">前バージョン</th>
                      <th scope="col">世代</th>
                      <th scope="col">更新時刻</th>
                      <th scope="col">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    <For each={secrets() ?? []}>
                      {(secret) => (
                        <tr>
                          <td>
                            <span class={shared["mono"]}>{secret.name}</span>
                          </td>
                          <td>
                            <Badge tone="success">v{secret.activeVersion.toString()}</Badge>
                          </td>
                          <td>
                            <Show
                              when={secret.previousVersion > 0}
                              fallback={<span class={shared["muted"]}>—</span>}
                            >
                              <Badge tone="neutral">v{secret.previousVersion.toString()}</Badge>
                            </Show>
                          </td>
                          <td>#{secret.generation.toString()}</td>
                          <td>{formatTimestamp(secret.updatedAt)}</td>
                          <td>
                            <button
                              type="button"
                              class={[
                                shared["button"],
                                shared["buttonDanger"],
                                shared["buttonSmall"],
                              ]}
                              onClick={() => openDelete(secret)}
                            >
                              削除…
                            </button>
                          </td>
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
              シークレット「<strong>{target().name}</strong>
              」をすべての世代ごと削除します。この操作は元に戻せません。
            </p>
          </Modal>
        )}
      </Show>
    </div>
  );
}
