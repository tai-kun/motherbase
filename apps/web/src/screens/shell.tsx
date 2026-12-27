import type {
  ConfigRevision,
  WhoAmIResponse,
  MotherbaseClients,
  GetAuthStatusResponse,
} from "@motherbase/api";
import { Role } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { createHotkey } from "@tanstack/solid-hotkeys";
import { useQuery, QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import {
  Link,
  Outlet,
  Navigate,
  createRoute,
  useNavigate,
  createRouter,
  RouterProvider,
  useRouterState,
  createRootRoute,
  createHashHistory,
} from "@tanstack/solid-router";
import {
  For,
  lazy,
  Show,
  Loading,
  onSettled,
  createMemo,
  createEffect,
  createSignal,
} from "solid-js";

import { describeError } from "../_errors.js";
import { roleLabel, authKindLabel, authModeLabel, perimeterProviderLabel } from "../_labels.js";
import {
  queryKeys,
  createQueryError,
  configQueryOptions,
  whoAmIQueryOptions,
} from "../_queries.js";
import { isRouteId, routeMeta, ROUTE_META, DEFAULT_ROUTE } from "../_routing.js";
import type { RouteId } from "../_routing.js";
import { setThemePreference, useThemePreference } from "../_theme.client.js";
import type { ThemePreference } from "../_theme.client.js";
import { Badge, Banner, Button, Select, LoadingState } from "../components/ui.js";
import { KvPage } from "./kv-page.js";
import { LogsPage } from "./logs-page.js";
import { NotFoundPage } from "./not-found-page.js";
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

const THEME_OPTIONS = [
  {
    label: "システム",
    value: "system",
  },
  {
    label: "ライト",
    value: "light",
  },
  {
    label: "ダーク",
    value: "dark",
  },
] as const;

function isThemePreference(value: string): value is ThemePreference {
  return value === "system" || value === "light" || value === "dark";
}

export interface ShellProps {
  readonly clients: MotherbaseClients;
  readonly status: GetAuthStatusResponse;
  readonly onRefreshAuth: () => Promise<void>;
}

interface ShellChromeProps extends ShellProps {
  readonly children: JSX.Element;
}

function titleForPath(pathname: string): string {
  const segment = pathname.replace(/^\/+/u, "").split("/")[0] ?? "";
  if (segment === "") {
    return `${routeMeta(DEFAULT_ROUTE).label} - MotherBase`;
  }
  if (isRouteId(segment)) {
    return `${routeMeta(segment).label} - MotherBase`;
  }

  return "ページが見つかりません - MotherBase";
}

function routePath(route: RouteId): string {
  return `/${route}`;
}

function updateDocumentTitle(title: string): void {
  document.title = title;
}

function focusSidebar(): void {
  const sidebar = document.getElementById("app-sidebar");
  const firstFocusable = sidebar?.querySelector<HTMLElement>(
    'a[href], button:not([disabled]), [tabindex]:not([tabindex="-1"])',
  );
  (firstFocusable ?? sidebar)?.focus();
}

function focusMenuToggle(): void {
  document.getElementById("app-sidebar-toggle")?.focus();
}

function OverviewRoute(props: { readonly clients: MotherbaseClients }): JSX.Element {
  const navigate = useNavigate();

  return (
    <OverviewPage clients={props.clients} onOpenConfig={() => void navigate({ to: "/config" })} />
  );
}

function ShellChrome(props: ShellChromeProps): JSX.Element {
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const mobileQuery =
    typeof window.matchMedia === "function" ? window.matchMedia("(max-width: 900px)") : null;
  const [navOpen, setNavOpen] = createSignal(false);
  const [isMobile, setIsMobile] = createSignal(mobileQuery?.matches ?? false);
  const [loggingOut, setLoggingOut] = createSignal(false);
  const [logoutError, setLogoutError] = createSignal<string | null>(null);
  const themePreference = useThemePreference();

  const whoAmIQuery = useQuery(() => whoAmIQueryOptions(props.clients));
  const configQuery = useQuery(() => configQueryOptions(props.clients));
  const revisionErrorBanner = createQueryError(configQuery);

  const whoAmI = (): WhoAmIResponse | null => (whoAmIQuery.isSuccess ? whoAmIQuery.data : null);
  const revisionError = (): string | null =>
    configQuery.isError ? describeError(configQuery.error) : null;

  const handleMobileChange = (event: MediaQueryListEvent): void => {
    setIsMobile(event.matches);
  };

  const closeMobileNav = (): void => {
    if (!navOpen()) {
      return;
    }
    const sidebar = document.getElementById("app-sidebar");
    const active = document.activeElement;
    const focusTrapped =
      isMobile() &&
      sidebar !== null &&
      active !== null &&
      (active === sidebar || sidebar.contains(active));
    if (focusTrapped) {
      focusMenuToggle();
    }
    setNavOpen(false);
  };

  createEffect(
    () => titleForPath(pathname()),
    (title) => {
      updateDocumentTitle(title);
    },
  );

  createEffect(
    () => navOpen(),
    (open) => {
      if (open) {
        focusSidebar();
      }
    },
  );

  createEffect(
    () => pathname(),
    () => {
      setNavOpen(false);
    },
  );

  createHotkey(
    "Escape",
    () => {
      closeMobileNav();
    },
    {
      target: window,
      enabled: () => navOpen(),
    },
  );

  onSettled(() => {
    mobileQuery?.addEventListener("change", handleMobileChange);

    return () => {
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
    if (configQuery.isError) {
      return "設定 Rev. —";
    }
    if (configQuery.isPending) {
      return "設定 Rev. …";
    }
    if (!configQuery.isSuccess) {
      return "設定 Rev. …";
    }
    const current = configQuery.data;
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
          <Button
            id="app-sidebar-toggle"
            class={styles["menuButton"]}
            variant="plain"
            onClick={() => {
              if (navOpen()) {
                closeMobileNav();
              } else {
                setNavOpen(true);
              }
            }}
            aria-label={navOpen() ? "ナビゲーションを閉じる" : "ナビゲーションを開く"}
            aria-controls="app-sidebar"
            aria-expanded={navOpen() ? "true" : "false"}
          >
            ☰
          </Button>
          <Link
            to="/overview"
            class={styles["brand"]}
            activeProps={{}}
            onClick={() => setNavOpen(false)}
          >
            <span class={styles["brandMark"]} aria-hidden="true">
              M
            </span>
            <span class={styles["brandName"]}>MotherBase</span>
          </Link>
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
              <Select
                id="theme-preference"
                label="テーマ"
                value={themePreference()}
                options={THEME_OPTIONS}
                onValueChange={(value) => {
                  if (isThemePreference(value)) {
                    setThemePreference(value);
                  }
                }}
              />
              <Show when={logoutError()}>
                <p role="alert" class={styles["menuError"]}>
                  {logoutError()}
                </p>
              </Show>
              <Button
                class={styles["logoutButton"]}
                variant="danger"
                disabled={loggingOut()}
                onClick={() => void handleLogout()}
              >
                {loggingOut() ? "ログアウト中…" : "ログアウト"}
              </Button>
            </div>
          </details>
        </div>
      </header>

      <div class={styles["body"]}>
        <Show when={navOpen()}>
          <Button
            class={styles["navBackdrop"]}
            variant="plain"
            onClick={() => {
              focusMenuToggle();
              setNavOpen(false);
            }}
            aria-label="ナビゲーションを閉じる"
          />
        </Show>
        <aside
          id="app-sidebar"
          class={[styles["sidebar"], navOpen() ? styles["sidebarOpen"] : undefined]}
          inert={sidebarHidden() ? true : undefined}
          tabindex="-1"
          aria-label="メインナビゲーション"
          aria-hidden={sidebarHidden() ? "true" : undefined}
        >
          <nav class={styles["nav"]}>
            <ul class={styles["navList"]}>
              <For each={ROUTE_META}>
                {(item) => (
                  <li>
                    <Link
                      to={routePath(item.id)}
                      class={styles["navLink"]}
                      activeProps={{ class: styles["navLinkActive"] }}
                      onClick={() => closeMobileNav()}
                    >
                      <span class={styles["navIcon"]} aria-hidden="true">
                        {item.icon}
                      </span>
                      <span>{item.label}</span>
                    </Link>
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
            {props.children}
          </Loading>
        </main>
      </div>
      <Show when={revisionErrorBanner.message()}>
        <div class={styles["globalNotice"]}>
          <Banner tone="warning" onDismiss={revisionErrorBanner.dismiss}>
            設定リビジョンを取得できませんでした: {revisionErrorBanner.message()}
          </Banner>
        </div>
      </Show>
    </div>
  );
}

function createShellRouteTree(props: ShellProps, queryClient: QueryClient) {
  const rootRoute = createRootRoute({
    component: () => <Outlet />,
    shellComponent: (shell) => <ShellChrome {...props}>{shell.children}</ShellChrome>,
    notFoundComponent: () => <NotFoundPage />,
  });

  const indexRoute = createRoute({
    path: "/",
    component: () => <Navigate to="/overview" replace />,
    getParentRoute: () => rootRoute,
  });
  const overviewRoute = createRoute({
    path: "/overview",
    component: () => <OverviewRoute clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const configRoute = createRoute({
    path: "/config",
    component: () => (
      <ConfigPage
        clients={props.clients}
        onRevision={(config: ConfigRevision | undefined) => {
          queryClient.setQueryData<ConfigRevision | null>(queryKeys.config, config ?? null);
        }}
      />
    ),
    getParentRoute: () => rootRoute,
  });
  const workloadsRoute = createRoute({
    path: "/workloads",
    component: () => (
      <WorkloadsPage
        clients={props.clients}
        onRevision={(config: ConfigRevision | undefined) => {
          queryClient.setQueryData<ConfigRevision | null>(queryKeys.config, config ?? null);
        }}
      />
    ),
    getParentRoute: () => rootRoute,
  });
  const sqliteRoute = createRoute({
    path: "/sqlite",
    component: () => <SqlitePage clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const secretsRoute = createRoute({
    path: "/secrets",
    component: () => <SecretsPage clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const logsRoute = createRoute({
    path: "/logs",
    component: () => <LogsPage clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const kvRoute = createRoute({
    path: "/kv",
    component: () => <KvPage clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const s3Route = createRoute({
    path: "/s3",
    component: () => <S3Page clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const tokensRoute = createRoute({
    path: "/tokens",
    component: () => <TokensPage clients={props.clients} />,
    getParentRoute: () => rootRoute,
  });
  const passkeysRoute = createRoute({
    path: "/passkeys",
    component: () => (
      <PasskeysPage clients={props.clients} currentUsername={props.status.user?.username} />
    ),
    getParentRoute: () => rootRoute,
  });

  return rootRoute.addChildren([
    indexRoute,
    overviewRoute,
    configRoute,
    workloadsRoute,
    sqliteRoute,
    secretsRoute,
    logsRoute,
    kvRoute,
    s3Route,
    tokensRoute,
    passkeysRoute,
  ]);
}

/** 認証後のアプリケーションシェル（トップバー・サイドバー・ページ切り替え）です。 */
export function Shell(props: ShellProps): JSX.Element {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        refetchOnWindowFocus: false,
      },
    },
  });
  const router = createRouter({
    history: createHashHistory(),
    routeTree: createShellRouteTree(props, queryClient),
  });

  return (
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  );
}
