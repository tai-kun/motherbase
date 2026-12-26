import type { MotherbaseClients, GetAuthStatusResponse } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { Show, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import { authModeLabel, perimeterProviderLabel } from "../_labels.js";
import { loginWithPasskey } from "../_passkey.client.js";
import { relativeRedirectTarget } from "../_routing.js";
import { Banner, LoadingState } from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./auth-screen.module.css";

export interface AuthScreenProps {
  readonly status: GetAuthStatusResponse;
  readonly clients: MotherbaseClients;
  readonly notice?: string | null;
  readonly onRefresh: () => Promise<void>;
  readonly onSetupComplete: () => void;
}

interface SetupAdminFormProps {
  readonly clients: MotherbaseClients;
  readonly onComplete: () => void;
}

function SetupAdminForm(props: SetupAdminFormProps): JSX.Element {
  const [bootstrapToken, setBootstrapToken] = createSignal("");
  const [username, setUsername] = createSignal("");
  const [password, setPassword] = createSignal("");
  const [submitting, setSubmitting] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);

  const handleSubmit = async (event: SubmitEvent): Promise<void> => {
    event.preventDefault();
    const token = bootstrapToken().trim();
    const name = username().trim();
    if (token === "" || name === "" || password() === "") {
      setError("ブートストラップトークン、ユーザー名、パスワードをすべて入力してください。");

      return;
    }
    setSubmitting(true);
    setError(null);
    try {
      await props.clients.auth.setupAdmin({
        password: password(),
        username: name,
        bootstrapToken: token,
      });
      setPassword("");
      props.onComplete();
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <form class={styles["form"]} onSubmit={(event) => void handleSubmit(event)}>
      <h2 class={styles["cardTitle"]}>初期管理者の作成</h2>
      <p class={styles["cardLead"]}>
        セットアップを完了するには、サーバー起動時に表示されたブートストラップトークンと管理者情報を入力してください。
      </p>
      <Show when={error()}>
        <Banner tone="error">{error()}</Banner>
      </Show>
      <div class={shared["field"]}>
        <label for="setup-token" class={shared["fieldLabel"]}>
          ブートストラップトークン
        </label>
        <input
          id="setup-token"
          name="bootstrapToken"
          type="password"
          class={shared["input"]}
          value={bootstrapToken()}
          required
          placeholder="起動ログのセットアップトークン"
          autocomplete="off"
          onInput={(event) => setBootstrapToken(event.currentTarget.value)}
        />
      </div>
      <div class={shared["field"]}>
        <label for="setup-username" class={shared["fieldLabel"]}>
          管理者ユーザー名
        </label>
        <input
          id="setup-username"
          name="username"
          type="text"
          class={shared["input"]}
          value={username()}
          required
          placeholder="admin"
          autocomplete="username"
          onInput={(event) => setUsername(event.currentTarget.value)}
        />
      </div>
      <div class={shared["field"]}>
        <label for="setup-password" class={shared["fieldLabel"]}>
          パスワード
        </label>
        <input
          id="setup-password"
          name="password"
          type="password"
          class={shared["input"]}
          value={password()}
          required
          autocomplete="new-password"
          onInput={(event) => setPassword(event.currentTarget.value)}
        />
      </div>
      <button
        type="submit"
        class={[shared["button"], shared["buttonPrimary"], styles["submit"]]}
        disabled={submitting()}
      >
        {submitting() ? "作成中…" : "管理者を作成"}
      </button>
    </form>
  );
}

interface LoginPanelProps {
  readonly status: GetAuthStatusResponse;
  readonly clients: MotherbaseClients;
  readonly onRefresh: () => Promise<void>;
}

function LoginPanel(props: LoginPanelProps): JSX.Element {
  const [username, setUsername] = createSignal("");
  const [password, setPassword] = createSignal("");
  const [submitting, setSubmitting] = createSignal(false);
  const [passkeyBusy, setPasskeyBusy] = createSignal(false);
  const [oidcBusy, setOidcBusy] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);

  const handlePasswordLogin = async (event: SubmitEvent): Promise<void> => {
    event.preventDefault();
    const name = username().trim();
    if (name === "" || password() === "") {
      setError("ユーザー名とパスワードを入力してください。");

      return;
    }
    setSubmitting(true);
    setError(null);
    try {
      await props.clients.auth.passwordLogin({
        password: password(),
        username: name,
      });
      setPassword("");
      await props.onRefresh();
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setSubmitting(false);
    }
  };

  const handlePasskeyLogin = async (): Promise<void> => {
    setPasskeyBusy(true);
    setError(null);
    try {
      await loginWithPasskey(props.clients, username().trim());
      await props.onRefresh();
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setPasskeyBusy(false);
    }
  };

  const handleOidcLogin = async (): Promise<void> => {
    setOidcBusy(true);
    setError(null);
    try {
      const result = await props.clients.auth.oIDCLoginURL({
        redirectTo: relativeRedirectTarget(window.location),
      });
      if (result.url.trim() === "") {
        throw new Error("OIDC ログイン URL を取得できませんでした。");
      }
      window.location.assign(result.url);
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setOidcBusy(false);
    }
  };

  return (
    <div class={styles["form"]}>
      <div>
        <h2 class={styles["cardTitle"]}>サインイン</h2>
        <p class={styles["cardLead"]}>MotherBase の管理画面へようこそ。</p>
      </div>
      <Show when={props.status.mode === "perimeter" || props.status.perimeterProvider !== "none"}>
        <Banner tone="info">
          <strong>{authModeLabel(props.status.mode)}</strong>で動作しています。プロバイダー:{" "}
          {perimeterProviderLabel(props.status.perimeterProvider)}
          <Show when={!props.status.authenticated}>
            <span>。認証は前段のプロキシーで行われます。</span>
          </Show>
        </Banner>
      </Show>
      <Show when={error()}>
        <Banner tone="error">{error()}</Banner>
      </Show>
      <Show when={props.status.passwordEnabled}>
        <form class={styles["form"]} onSubmit={(event) => void handlePasswordLogin(event)}>
          <div class={shared["field"]}>
            <label for="login-username" class={shared["fieldLabel"]}>
              ユーザー名
            </label>
            <input
              id="login-username"
              name="username"
              type="text"
              class={shared["input"]}
              value={username()}
              placeholder="admin"
              autocomplete="username"
              onInput={(event) => setUsername(event.currentTarget.value)}
            />
          </div>
          <div class={shared["field"]}>
            <label for="login-password" class={shared["fieldLabel"]}>
              パスワード
            </label>
            <input
              id="login-password"
              name="password"
              type="password"
              class={shared["input"]}
              value={password()}
              autocomplete="current-password"
              onInput={(event) => setPassword(event.currentTarget.value)}
            />
          </div>
          <button
            type="submit"
            class={[shared["button"], shared["buttonPrimary"], styles["submit"]]}
            disabled={submitting()}
          >
            {submitting() ? "サインイン中…" : "サインイン"}
          </button>
        </form>
      </Show>
      <Show when={!props.status.passwordEnabled}>
        <p class={styles["note"]}>パスワードログインはこのサーバーで無効になっています。</p>
      </Show>
      <Show when={props.status.passkeyEnabled || props.status.oidcEnabled}>
        <div class={styles["alternatives"]}>
          <div class={styles["divider"]}>
            <span>または</span>
          </div>
          <Show when={props.status.passkeyEnabled}>
            <button
              type="button"
              class={[shared["button"], styles["altButton"]]}
              disabled={passkeyBusy()}
              onClick={() => void handlePasskeyLogin()}
            >
              {passkeyBusy() ? "パスキーを確認中…" : "パスキーでサインイン"}
            </button>
          </Show>
          <Show when={props.status.oidcEnabled}>
            <button
              type="button"
              class={[shared["button"], styles["altButton"]]}
              disabled={oidcBusy()}
              onClick={() => void handleOidcLogin()}
            >
              {oidcBusy() ? "リダイレクト中…" : "OIDC でサインイン"}
            </button>
          </Show>
        </div>
      </Show>
    </div>
  );
}

/** セットアップ・ログイン画面を表示します。 */
export function AuthScreen(props: AuthScreenProps): JSX.Element {
  return (
    <main class={styles["screen"]}>
      <section class={styles["brandPanel"]} aria-label="MotherBase">
        <div class={styles["brandMark"]} aria-hidden="true">
          M
        </div>
        <div>
          <p class={styles["eyebrow"]}>単一バイナリー・ホスト基盤</p>
          <h1 class={styles["brandTitle"]}>MotherBase</h1>
          <p class={styles["brandLead"]}>
            設定の反映、ワークロードの配備、データベースとシークレットの管理をひとつの画面から。
          </p>
        </div>
        <ul class={styles["featureList"]}>
          <li>YAML 設定の検証と世代管理</li>
          <li>成果物のロールバックと状態確認</li>
          <li>SQLite・シークレット・ログの運用</li>
        </ul>
      </section>
      <section class={styles["cardPanel"]}>
        <div class={styles["card"]}>
          <div class={styles["cardHeader"]}>
            <div class={styles["brandInline"]}>
              <span class={styles["brandInlineMark"]} aria-hidden="true">
                M
              </span>
              <span>MotherBase</span>
            </div>
            <Show when={props.status.setupRequired}>
              <span class={styles["badge"]}>セットアップ</span>
            </Show>
          </div>
          <Show when={props.notice}>
            <div class={styles["cardBanner"]}>
              <Banner tone="success">{props.notice}</Banner>
            </div>
          </Show>
          <div class={styles["cardBody"]}>
            <Show
              when={props.status.setupRequired}
              fallback={
                <LoginPanel
                  status={props.status}
                  clients={props.clients}
                  onRefresh={props.onRefresh}
                />
              }
            >
              <SetupAdminForm clients={props.clients} onComplete={props.onSetupComplete} />
            </Show>
          </div>
          <footer class={styles["cardFooter"]}>
            <span>MotherBase M1</span>
            <span>{authModeLabel(props.status.mode)}</span>
          </footer>
        </div>
      </section>
    </main>
  );
}

/** 認証状態の確認中に表示する画面です。 */
export function AuthLoadingScreen(): JSX.Element {
  return (
    <main class={styles["screenCentered"]}>
      <div class={styles["loadingCard"]}>
        <div class={styles["brandInline"]}>
          <span class={styles["brandInlineMark"]} aria-hidden="true">
            M
          </span>
          <span>MotherBase</span>
        </div>
        <LoadingState label="認証状態を確認しています…" />
      </div>
    </main>
  );
}
