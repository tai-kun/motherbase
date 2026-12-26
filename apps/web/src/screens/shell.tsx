import type {
  ConfigRevision,
  WhoAmIResponse,
  MotherbaseClients,
  GetAuthStatusResponse,
} from "@motherbase/api";
import { Role } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import {
  For,
  lazy,
  Show,
  Match,
  Switch,
  Loading,
  onSettled,
  createMemo,
  createEffect,
  createSignal,
} from "solid-js";

import { describeError } from "../_errors.js";
import { roleLabel, authKindLabel, authModeLabel, perimeterProviderLabel } from "../_labels.js";
import { parseHash, routeMeta, ROUTE_META, isRouteHash, routeToHash } from "../_routing.js";
import type { RouteId } from "../_routing.js";
import { Badge, Banner, LoadingState } from "../components/ui.js";
import { KvPage } from "./kv-page.js";
import { LogsPage } from "./logs-page.js";
import { OverviewPage } from "./overview-page.js";
import { PasskeysPage } from "./passkeys-page.js";
import { S3Page } from "./s3-page.js";
import { SecretsPage } from "./secrets-page.js";
import { TokensPage } from "./tokens-page.js";
import { WorkloadsPage } from "./workloads-page.js";

import shared from "../components/page.module.css";
import styles from "./shell.module.css";

const ConfigPage = lazy(() => import("./config-page.js"), { export: "ConfigPage" });
const SqlitePage = lazy(() => import("./sqlite-page.js"), { export: "SqlitePage" });

export interface ShellProps {
  readonly clients: MotherbaseClients;
  readonly status: GetAuthStatusResponse;
  readonly onRefreshAuth: () => Promise<void>;
}

function updateDocumentTitle(route: RouteId): void {
  document.title = `${routeMeta(route).label} - MotherBase`;
}

/** 認証後のアプリケーションシェル（トップバー・サイドバー・ページ切り替え）です。 */
export function Shell(props: ShellProps): JSX.Element {
  const mobileQuery =
    typeof window.matchMedia === "function" ? window.matchMedia("(max-width: 900px)") : null;
  const [route, setRoute] = createSignal<RouteId>(parseHash(window.location.hash));
  const [navOpen, setNavOpen] = createSignal(false);
  const [isMobile, setIsMobile] = createSignal(mobileQuery?.matches ?? false);
  const [whoAmI, setWhoAmI] = createSignal<WhoAmIResponse | null>(null);
  const [configRevision, setConfigRevision] = createSignal<ConfigRevision | null | undefined>(
    undefined,
  );
  const [revisionError, setRevisionError] = createSignal<string | null>(null);
  const [loggingOut, setLoggingOut] = createSignal(false);
  const [logoutError, setLogoutError] = createSignal<string | null>(null);

  const navigate = (next: RouteId): void => {
    setRoute(next);
    setNavOpen(false);
    const target = routeToHash(next);
    if (window.location.hash !== target) {
      window.location.hash = target;
    }
  };

  const handleHashChange = (): void => {
    const next = parseHash(window.location.hash);
    setRoute(next);
    setNavOpen(false);
    if (!isRouteHash(window.location.hash)) {
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${window.location.search}${routeToHash(next)}`,
      );
    }
  };

  const handleMobileChange = (event: MediaQueryListEvent): void => {
    setIsMobile(event.matches);
  };

  const handleWindowKeydown = (event: KeyboardEvent): void => {
    if (event.key === "Escape" && navOpen()) {
      setNavOpen(false);
    }
  };

  createEffect(
    () => route(),
    (current) => {
      updateDocumentTitle(current);
    },
  );

  onSettled(() => {
    window.addEventListener("hashchange", handleHashChange);
    window.addEventListener("keydown", handleWindowKeydown);
    mobileQuery?.addEventListener("change", handleMobileChange);
    if (!isRouteHash(window.location.hash)) {
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${window.location.search}${routeToHash(route())}`,
      );
    }
    void props.clients.auth
      .whoAmI({})
      .then((response) => {
        setWhoAmI(response);
      })
      .catch(() => undefined);
    void props.clients.config
      .getConfig({})
      .then((response) => {
        setConfigRevision(response.config ?? null);
        setRevisionError(null);
      })
      .catch((error: unknown) => {
        setRevisionError(describeError(error));
      });

    return () => {
      window.removeEventListener("hashchange", handleHashChange);
      window.removeEventListener("keydown", handleWindowKeydown);
      mobileQuery?.removeEventListener("change", handleMobileChange);
    };
  });

  const displayUser = createMemo(() => whoAmI()?.user ?? props.status.user);
  const displayRole = createMemo(() => displayUser()?.role ?? Role.UNSPECIFIED);
  const authKindText = createMemo(() => {
    const info = whoAmI();

    return info === null ? "—" : authKindLabel(info.authKind);
  });
  const revisionText = createMemo(() => {
    if (revisionError() !== null) {
      return "設定 Rev. —";
    }
    const current = configRevision();
    if (current === undefined) {
      return "設定 Rev. …";
    }
    if (current === null) {
      return "設定 Rev. —";
    }

    return `設定 Rev. #${current.revision.toString()}`;
  });
  const revisionTitle = createMemo(() => revisionError() ?? "現在の設定リビジョン");
  const perimeterActive = createMemo(
    () => props.status.mode === "perimeter" || props.status.perimeterProvider !== "none",
  );
  const sidebarHidden = createMemo(() => isMobile() && !navOpen());

  const handleLogout = async (): Promise<void> => {
    setLoggingOut(true);
    setLogoutError(null);
    try {
      await props.clients.auth.logout({});
      await props.onRefreshAuth();
    } catch (error) {
      setLogoutError(describeError(error));
    } finally {
      setLoggingOut(false);
    }
  };

  return (
    <div class={styles["shell"]}>
      <a
        href="#main-content"
        class={styles["skipLink"]}
        onClick={(event) => {
          event.preventDefault();
          document.getElementById("main-content")?.focus();
        }}
      >
        本文へスキップ
      </a>
      <header class={styles["topbar"]}>
        <div class={styles["topbarLeft"]}>
          <button
            type="button"
            class={styles["menuButton"]}
            onClick={() => setNavOpen((previous) => !previous)}
            aria-label={navOpen() ? "ナビゲーションを閉じる" : "ナビゲーションを開く"}
            aria-controls="app-sidebar"
            aria-expanded={navOpen() ? "true" : "false"}
          >
            ☰
          </button>
          <a
            href={routeToHash("overview")}
            class={styles["brand"]}
            onClick={(event) => {
              event.preventDefault();
              navigate("overview");
            }}
          >
            <span class={styles["brandMark"]} aria-hidden="true">
              M
            </span>
            <span class={styles["brandName"]}>MotherBase</span>
          </a>
        </div>
        <div class={styles["topbarRight"]}>
          <span class={styles["revisionChip"]} title={revisionTitle()}>
            {revisionText()}
          </span>
          <details class={styles["userMenu"]}>
            <summary class={styles["userSummary"]} aria-label="ユーザーメニュー">
              <span class={styles["avatar"]} aria-hidden="true">
                {(displayUser()?.username.trim().slice(0, 1) || "?").toUpperCase()}
              </span>
              <span class={styles["userName"]}>{displayUser()?.username || "ユーザー"}</span>
              <span class={styles["userRole"]}>{roleLabel(displayRole())}</span>
              <span class={styles["caret"]} aria-hidden="true">
                ▾
              </span>
            </summary>
            <div class={styles["userPanel"]}>
              <div class={styles["userPanelHeader"]}>
                <strong>{displayUser()?.username || "ユーザー"}</strong>
                <span class={shared["muted"]}>{roleLabel(displayRole())}</span>
              </div>
              <dl class={styles["userMeta"]}>
                <div>
                  <dt>認証方式</dt>
                  <dd>{authKindText()}</dd>
                </div>
                <div>
                  <dt>認証モード</dt>
                  <dd>{authModeLabel(props.status.mode)}</dd>
                </div>
              </dl>
              <Show when={logoutError()}>
                <p role="alert" class={styles["menuError"]}>
                  {logoutError()}
                </p>
              </Show>
              <button
                type="button"
                class={[shared["button"], shared["buttonDanger"], styles["logoutButton"]]}
                disabled={loggingOut()}
                onClick={() => void handleLogout()}
              >
                {loggingOut() ? "ログアウト中…" : "ログアウト"}
              </button>
            </div>
          </details>
        </div>
      </header>

      <div class={styles["body"]}>
        <Show when={navOpen()}>
          <button
            type="button"
            class={styles["navBackdrop"]}
            onClick={() => setNavOpen(false)}
            aria-label="ナビゲーションを閉じる"
          />
        </Show>
        <aside
          id="app-sidebar"
          class={[styles["sidebar"], navOpen() ? styles["sidebarOpen"] : undefined]}
          inert={sidebarHidden() ? true : undefined}
          aria-label="メインナビゲーション"
          aria-hidden={sidebarHidden() ? "true" : undefined}
        >
          <nav class={styles["nav"]}>
            <ul class={styles["navList"]}>
              <For each={ROUTE_META}>
                {(item) => (
                  <li>
                    <a
                      href={routeToHash(item.id)}
                      class={[
                        styles["navLink"],
                        route() === item.id ? styles["navLinkActive"] : undefined,
                      ]}
                      onClick={(event) => {
                        event.preventDefault();
                        navigate(item.id);
                      }}
                      aria-current={route() === item.id ? "page" : undefined}
                    >
                      <span class={styles["navIcon"]} aria-hidden="true">
                        {item.icon}
                      </span>
                      <span>{item.label}</span>
                    </a>
                  </li>
                )}
              </For>
            </ul>
          </nav>
          <div class={styles["sidebarFooter"]}>
            <Show when={props.status.user}>
              {(user) => (
                <div class={styles["sidebarUser"]}>
                  <span class={styles["sidebarUserName"]}>{user().username}</span>
                  <span class={shared["muted"]}>{roleLabel(user().role)}</span>
                </div>
              )}
            </Show>
            <div class={styles["sidebarStatus"]}>
              <Badge tone={props.status.mode === "perimeter" ? "warning" : "neutral"}>
                {authModeLabel(props.status.mode)}
              </Badge>
              <Show when={perimeterActive()}>
                <span class={styles["providerName"]}>
                  {perimeterProviderLabel(props.status.perimeterProvider)}
                </span>
              </Show>
            </div>
            <span class={styles["version"]}>MotherBase M1</span>
          </div>
        </aside>

        <main id="main-content" class={styles["main"]} tabindex="-1">
          <Loading fallback={<LoadingState label="ページを読み込んでいます…" />}>
            <Switch fallback={<OverviewPage clients={props.clients} />}>
              <Match when={route() === "config"}>
                <ConfigPage
                  clients={props.clients}
                  onRevision={(config) => {
                    setConfigRevision(config ?? null);
                    setRevisionError(null);
                  }}
                />
              </Match>
              <Match when={route() === "workloads"}>
                <WorkloadsPage
                  clients={props.clients}
                  onRevision={(config) => {
                    setConfigRevision(config ?? null);
                    setRevisionError(null);
                  }}
                />
              </Match>
              <Match when={route() === "sqlite"}>
                <SqlitePage clients={props.clients} />
              </Match>
              <Match when={route() === "secrets"}>
                <SecretsPage clients={props.clients} />
              </Match>
              <Match when={route() === "logs"}>
                <LogsPage clients={props.clients} />
              </Match>
              <Match when={route() === "kv"}>
                <KvPage clients={props.clients} />
              </Match>
              <Match when={route() === "s3"}>
                <S3Page clients={props.clients} />
              </Match>
              <Match when={route() === "tokens"}>
                <TokensPage clients={props.clients} />
              </Match>
              <Match when={route() === "passkeys"}>
                <PasskeysPage
                  clients={props.clients}
                  currentUsername={props.status.user?.username}
                />
              </Match>
            </Switch>
          </Loading>
        </main>
      </div>
      <Show when={revisionError()}>
        <div class={styles["globalNotice"]}>
          <Banner tone="warning" onDismiss={() => setRevisionError(null)}>
            設定リビジョンを取得できませんでした: {revisionError()}
          </Banner>
        </div>
      </Show>
    </div>
  );
}
