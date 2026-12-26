import type { MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { Show, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import { registerPasskey } from "../_passkey.client.js";
import { Banner } from "../components/ui.js";

import shared from "../components/page.module.css";

export interface PasskeysPageProps {
  readonly clients: MotherbaseClients;
  readonly currentUsername?: string | undefined;
}

interface PageNotice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

/** 管理者がユーザーへパスキーを登録する画面です。 */
export function PasskeysPage(props: PasskeysPageProps): JSX.Element {
  const [username, setUsername] = createSignal("");
  const [displayName, setDisplayName] = createSignal("");
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [notice, setNotice] = createSignal<PageNotice | null>(null);

  const targetPlaceholder = () =>
    props.currentUsername === undefined || props.currentUsername === ""
      ? "空欄なら現在のユーザー"
      : `空欄なら現在のユーザー（${props.currentUsername}）`;

  const handleSubmit = async (event: SubmitEvent): Promise<void> => {
    event.preventDefault();
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const response = await registerPasskey(props.clients, {
        username: username(),
        displayName: displayName(),
      });
      const target =
        response.user?.username || username().trim() || props.currentUsername || "現在のユーザー";
      setNotice({
        text: `パスキーを登録しました（${target}）。次回からパスキーでサインインできます。`,
        tone: "success",
      });
      setUsername("");
      setDisplayName("");
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>パスキー</h1>
          <p class={shared["pageDescription"]}>
            ブラウザーの WebAuthn
            を使ってパスキーを登録します。登録後はサインイン画面からパスキーで認証できます。
          </p>
        </div>
      </header>

      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>

      <section class={shared["card"]} aria-labelledby="passkey-register-heading">
        <div class={shared["cardHeader"]}>
          <div>
            <h2 id="passkey-register-heading" class={shared["cardTitle"]}>
              パスキーを登録
            </h2>
            <p class={shared["cardSubtitle"]}>
              パスキーの登録は管理者権限が必要です。対象ユーザーを空欄にすると現在のユーザーへ登録します。
            </p>
          </div>
        </div>
        <div class={shared["cardBody"]}>
          <Banner tone="info">
            登録にはこのブラウザーと端末の WebAuthn（パスキー /
            セキュリティキー）対応が必要です。登録済みのパスキーはサインイン画面の「パスキーでサインイン」で利用できます。
          </Banner>
          <Show when={error()}>
            <Banner tone="error" onDismiss={() => setError(null)}>
              {error()}
            </Banner>
          </Show>
          <form class={shared["stack"]} onSubmit={(event) => void handleSubmit(event)}>
            <div class={shared["toolbar"]}>
              <div class={shared["field"]}>
                <label for="passkey-username" class={shared["fieldLabel"]}>
                  対象ユーザー名（任意）
                </label>
                <input
                  id="passkey-username"
                  name="username"
                  type="text"
                  class={shared["input"]}
                  value={username()}
                  disabled={busy()}
                  placeholder={targetPlaceholder()}
                  autocomplete="off"
                  onInput={(event) => setUsername(event.currentTarget.value)}
                />
              </div>
              <div class={shared["field"]}>
                <label for="passkey-display-name" class={shared["fieldLabel"]}>
                  表示名（任意）
                </label>
                <input
                  id="passkey-display-name"
                  name="displayName"
                  type="text"
                  class={shared["input"]}
                  value={displayName()}
                  disabled={busy()}
                  placeholder="例: Admin の MacBook"
                  autocomplete="off"
                  onInput={(event) => setDisplayName(event.currentTarget.value)}
                />
              </div>
              <div class={shared["pageActions"]}>
                <button
                  type="submit"
                  class={[shared["button"], shared["buttonPrimary"]]}
                  disabled={busy()}
                >
                  {busy() ? "パスキーを登録中…" : "パスキーを登録"}
                </button>
              </div>
            </div>
          </form>
          <p class={shared["muted"]}>
            ブラウザーが WebAuthn
            に対応していない場合や操作をキャンセルした場合は、エラー内容をこの画面に表示します。
          </p>
        </div>
      </section>
    </div>
  );
}
