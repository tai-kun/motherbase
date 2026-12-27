import { create } from "@bufbuild/protobuf";
import type { MotherbaseClients, GetAuthStatusResponse } from "@motherbase/api";
import { GetAuthStatusResponseSchema } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { Show, onSettled, createMemo, createSignal } from "solid-js";

import { UnauthenticatedGate, guardUnauthenticatedClients } from "./_client-guard.js";
import { describeError } from "./_errors.js";
import { getClients } from "./client.client.js";
import { ErrorState } from "./components/ui.js";
import { AuthScreen, AuthLoadingScreen } from "./screens/auth-screen.js";
import { Shell } from "./screens/shell.js";

import shared from "./components/page.module.css";
import authStyles from "./screens/auth-screen.module.css";

export interface AppProps {
  readonly clients?: MotherbaseClients;
}

interface BootErrorScreenProps {
  readonly message: string;
  readonly onRetry: () => void;
}

function BootErrorScreen(props: BootErrorScreenProps): JSX.Element {
  return (
    <main class={authStyles["screenCentered"]}>
      <div class={authStyles["loadingCard"]}>
        <div class={authStyles["brandInline"]}>
          <span class={authStyles["brandInlineMark"]} aria-hidden="true">
            M
          </span>
          <span>MotherBase</span>
        </div>
        <div class={shared["stackSmall"]}>
          <p class={shared["secondary"]}>サーバーとの通信に失敗しました。</p>
          <ErrorState message={props.message} onRetry={props.onRetry} />
        </div>
      </div>
    </main>
  );
}

/** MotherBase 管理画面のルートコンポーネントです。 */
export function App(props: AppProps): JSX.Element {
  const rawClients = createMemo(() => props.clients ?? getClients());
  const [status, setStatus] = createSignal<GetAuthStatusResponse | null>(null);
  const [loading, setLoading] = createSignal(true);
  const [bootError, setBootError] = createSignal<string | null>(null);
  const [notice, setNotice] = createSignal<string | null>(null);

  const refreshAuth = async (): Promise<void> => {
    try {
      const response = await rawClients().auth.getAuthStatus({});
      setStatus(response);
      setBootError(null);
      if (response.authenticated) {
        setNotice(null);
      }
    } catch (error) {
      setStatus(null);
      setBootError(describeError(error));
      throw error;
    }
  };

  function handleUnauthenticated(): Promise<void> {
    const previous = status();
    if (previous === null || !previous.authenticated) {
      return Promise.resolve();
    }
    setStatus(
      create(GetAuthStatusResponseSchema, {
        mode: previous.mode,
        oidcEnabled: previous.oidcEnabled,
        authenticated: false,
        setupRequired: false,
        passkeyEnabled: previous.passkeyEnabled,
        passwordEnabled: previous.passwordEnabled,
        perimeterProvider: previous.perimeterProvider,
      }),
    );
    setBootError(null);
    setNotice("セッションの有効期限が切れました。再度サインインしてください。");

    return refreshAuth().catch(() => undefined);
  }

  const unauthenticatedGate = new UnauthenticatedGate(() => handleUnauthenticated());
  const clients = createMemo(() =>
    guardUnauthenticatedClients(rawClients(), () => unauthenticatedGate.notify()),
  );

  const loadInitial = async (): Promise<void> => {
    await refreshAuth().catch(() => undefined);
    setLoading(false);
  };

  onSettled(() => {
    void loadInitial();
  });

  const handleRetry = (): void => {
    setLoading(true);
    void loadInitial();
  };

  const handleSetupComplete = (): void => {
    void refreshAuth()
      .then(() => {
        if (status()?.authenticated !== true) {
          setNotice("管理者を作成しました。管理者アカウントでサインインしてください。");
        }
      })
      .catch(() => undefined);
  };

  return (
    <Show when={!loading()} fallback={<AuthLoadingScreen />}>
      <Show
        when={status()}
        fallback={
          <BootErrorScreen
            message={bootError() ?? "認証状態を取得できませんでした。"}
            onRetry={handleRetry}
          />
        }
      >
        {(currentStatus) => (
          <Show
            when={currentStatus().authenticated}
            fallback={
              <AuthScreen
                notice={notice()}
                status={currentStatus()}
                clients={clients()}
                onRefresh={refreshAuth}
                onSetupComplete={handleSetupComplete}
              />
            }
          >
            <Shell status={currentStatus()} clients={clients()} onRefreshAuth={refreshAuth} />
          </Show>
        )}
      </Show>
    </Show>
  );
}
