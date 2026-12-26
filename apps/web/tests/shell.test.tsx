import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  HostMetricsSchema,
  LogoutResponseSchema,
  WhoAmIResponseSchema,
  ListLogsResponseSchema,
  GetConfigResponseSchema,
  ListBucketsResponseSchema,
  ListSecretsResponseSchema,
  GetAuthStatusResponseSchema,
  ListAPITokensResponseSchema,
  ListDatabasesResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach, beforeEach } from "vite-plus/test";

import { Shell } from "../src/screens/shell.js";
import { click, waitFor, findLink, findButton, flushAsync, dispatchKey } from "./_dom.js";
import { fakeUser, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

interface StatusOverrides {
  readonly mode?: string;
  readonly perimeterProvider?: string;
  readonly withUser?: boolean;
}

function authenticatedStatus(overrides: StatusOverrides = {}) {
  return create(GetAuthStatusResponseSchema, {
    mode: overrides.mode ?? "builtin",
    user: overrides.withUser === false ? undefined : fakeUser(),
    oidcEnabled: false,
    authenticated: true,
    setupRequired: false,
    passkeyEnabled: false,
    passwordEnabled: true,
    perimeterProvider: overrides.perimeterProvider ?? "none",
  });
}

function summaryOf(root: ParentNode): HTMLElement {
  const summary = root.querySelector<HTMLElement>("summary");
  if (summary === null) {
    throw new Error("summary が見つかりません");
  }

  return summary;
}

void describe("Shell", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    window.history.replaceState(null, "", "/");
    document.title = "MotherBase";
    vi.restoreAllMocks();
  });

  test("トップバー・サイドバー・リビジョン・ユーザー情報を表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    let resolveConfig!: (value: ReturnType<typeof createConfigResponse>) => void;
    const pendingConfig = new Promise<ReturnType<typeof createConfigResponse>>((resolve) => {
      resolveConfig = resolve;
    });
    clients.config.getConfig = vi.fn<typeof clients.config.getConfig>(() => pendingConfig);
    const whoAmI = vi.fn<typeof clients.auth.whoAmI>(async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      }),
    );
    clients.auth.whoAmI = whoAmI;
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. …");
    });
    expect(view.container.textContent).toContain("MotherBase");
    expect(view.container.textContent).toContain("組み込み認証");
    for (const label of [
      "概要",
      "設定",
      "ワークロード",
      "SQLite",
      "シークレット",
      "ログ",
      "KV",
      "S3",
      "API トークン",
      "パスキー",
    ]) {
      expect(view.container.textContent).toContain(label);
    }
    await waitFor(() => {
      expect(document.title).toBe("概要 - MotherBase");
    });
    resolveConfig(createConfigResponse(3n));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. #3");
    });
    expect(view.container.textContent).toContain("admin");
    expect(whoAmI).toHaveBeenCalledTimes(1);
    const details = view.container.querySelector("details");
    expect(details).not.toBeNull();
    if (details !== null) {
      details.open = true;
    }
    await waitFor(() => {
      expect(view.container.textContent).toContain("セッション");
    });
    expect(view.container.textContent).toContain("管理者");
  });

  test("設定なし・whoAmI 失敗時は Rev. — とユーザー表示を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.whoAmI = vi
      .fn<typeof clients.auth.whoAmI>()
      .mockRejectedValue(new ConnectError("who", Code.Unavailable));
    clients.config.getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockResolvedValue(create(GetConfigResponseSchema, {}));
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. —");
    });
    expect(view.container.textContent).toContain("admin");
  });

  test("設定取得エラー時はバナーを表示し閉じられ認証方式は不明になる", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.whoAmI = vi.fn<typeof clients.auth.whoAmI>(async () =>
      create(WhoAmIResponseSchema, {
        authKind: "",
        authenticated: true,
      }),
    );
    clients.config.getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockRejectedValue(new ConnectError("cfg down", Code.Unavailable));
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "設定リビジョンを取得できませんでした: サーバーに接続できません。起動状態を確認してください。 (cfg down)",
      );
    });
    const chip = view.container.querySelector<HTMLElement>('[title*="cfg down"]');
    expect(chip?.textContent).toContain("設定 Rev. —");
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("設定リビジョンを取得できませんでした");
    click(summaryOf(view.container));
    await waitFor(() => {
      expect(view.container.textContent).toContain("不明");
    });
    expect(view.container.textContent).toContain("認証方式");
  });

  test("perimeter モードを表示し、ユーザー未指定でもフォールバックする", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        authKind: "perimeter",
        authenticated: true,
      });
    clients.config.getConfig = async () => createConfigResponse(11n);
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell
        status={authenticatedStatus({
          mode: "perimeter",
          withUser: false,
          perimeterProvider: "cloudflare_access",
        })}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. #11");
    });
    expect(view.container.textContent).toContain("ペリメーター認証");
    expect(view.container.textContent).toContain("Cloudflare Access");
    expect(view.container.textContent).toContain("ユーザー");
    expect(view.container.textContent).toContain("ペリメーター");
  });

  test("ナビゲーション・ブランド・ハッシュ変更・モバイルメニューを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockResolvedValueOnce(createConfigResponse(1n))
      .mockResolvedValue(createConfigResponse(9n));
    clients.config.getConfig = getConfig;
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    stubOverviewData(clients);
    clients.logs.listLogs = vi.fn(async () => create(ListLogsResponseSchema, { entries: [] }));
    clients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, { databases: [] }),
    );
    clients.secrets.listSecrets = vi.fn(async () =>
      create(ListSecretsResponseSchema, { secrets: [] }),
    );
    clients.s3.listBuckets = vi.fn(async () => create(ListBucketsResponseSchema, { buckets: [] }));
    clients.auth.listAPITokens = vi.fn(async () =>
      create(ListAPITokensResponseSchema, { tokens: [] }),
    );
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. #1");
    });
    expect(window.location.hash).toBe("#/overview");
    const heading = () => view.container.querySelector("h1")?.textContent ?? "";
    click(findLink(view.container, "本文へスキップ"));
    expect(document.activeElement).toBe(view.container.querySelector("main"));
    expect(window.location.hash).toBe("#/overview");

    // Act / Assert
    click(findLink(view.container, "設定"));
    await waitFor(() => {
      expect(heading()).toBe("設定");
    });
    expect(window.location.hash).toBe("#/config");
    await waitFor(() => {
      expect(document.title).toBe("設定 - MotherBase");
    });
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. #9");
    });
    click(findLink(view.container, "設定"));
    expect(heading()).toBe("設定");
    click(findLink(view.container, "ワークロード"));
    await waitFor(() => {
      expect(heading()).toBe("ワークロード");
    });
    click(findLink(view.container, "SQLite"));
    await waitFor(() => {
      expect(heading()).toBe("SQLite");
    });
    click(findLink(view.container, "シークレット"));
    await waitFor(() => {
      expect(heading()).toBe("シークレット");
    });
    click(findLink(view.container, "ログ"));
    await waitFor(() => {
      expect(heading()).toBe("ログ");
    });
    click(findLink(view.container, "KV"));
    await waitFor(() => {
      expect(heading()).toBe("KV");
    });
    click(findLink(view.container, "S3"));
    await waitFor(() => {
      expect(heading()).toBe("S3");
    });
    click(findLink(view.container, "API トークン"));
    await waitFor(() => {
      expect(heading()).toBe("API トークン");
    });
    click(findLink(view.container, "パスキー"));
    await waitFor(() => {
      expect(heading()).toBe("パスキー");
    });
    click(findLink(view.container, "概要"));
    await waitFor(() => {
      expect(heading()).toBe("概要");
    });
    click(findLink(view.container, "MotherBase"));
    expect(window.location.hash).toBe("#/overview");

    window.history.back();
    await waitFor(() => {
      expect(heading()).toBe("パスキー");
    });
    window.history.forward();
    await waitFor(() => {
      expect(heading()).toBe("概要");
    });
    expect(window.location.hash).toBe("#/overview");

    click(findButton(view.container, "ナビゲーションを開く"));
    const aside = view.container.querySelector("#app-sidebar");
    expect(aside?.className).toContain("sidebarOpen");
    click(findButton(view.container, "ナビゲーションを閉じる"));
    expect(aside?.className).not.toContain("sidebarOpen");
    click(findButton(view.container, "ナビゲーションを開く"));
    click(findLink(view.container, "ログ"));
    await waitFor(() => {
      expect(heading()).toBe("ログ");
    });
    expect(aside?.className).not.toContain("sidebarOpen");
  });

  test("初期ハッシュがルート以外なら置き換えずに直接表示する", async () => {
    // Arrange
    window.location.hash = "#/logs";
    const clients = createFakeClients();
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () => createConfigResponse(1n);
    clients.logs.listLogs = vi.fn(async () => create(ListLogsResponseSchema, { entries: [] }));
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("ログ");
    });
    expect(window.location.hash).toBe("#/logs");
    await waitFor(() => {
      expect(document.title).toBe("ログ - MotherBase");
    });
  });

  test("未知のハッシュは 404 ページを表示し URL を書き換えない", async () => {
    // Arrange
    window.location.hash = "#/does-not-exist";
    const clients = createFakeClients();
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () => createConfigResponse(1n);
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("ページが見つかりません");
    });
    expect(window.location.hash).toBe("#/does-not-exist");
    await waitFor(() => {
      expect(document.title).toBe("ページが見つかりません - MotherBase");
    });
    expect(view.container.textContent).toContain("404");

    // 既知ルートのハッシュは通常どおり該当ページを表示する
    click(findLink(view.container, "概要へ戻る"));
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("概要");
    });
    expect(window.location.hash).toBe("#/overview");

    // 別の未知ハッシュでも同様に 404 を表示する
    window.history.replaceState(null, "", "/#/still-unknown");
    const secondView = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));

    // Assert
    await waitFor(() => {
      expect(secondView.container.querySelector("h1")?.textContent).toBe("ページが見つかりません");
    });
    expect(window.location.hash).toBe("#/still-unknown");
  });

  test("モバイルの閉じたサイドバーを不活性化し Escape で閉じる", async () => {
    // Arrange
    const matchingMedia = window.matchMedia("(min-width: 0px)");
    expect(matchingMedia.matches).toBe(true);
    vi.spyOn(window, "matchMedia").mockReturnValue(matchingMedia);
    const clients = createFakeClients();
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () => createConfigResponse(1n);
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell
        status={authenticatedStatus()}
        clients={clients}
        onRefreshAuth={async () => undefined}
      />
    ));
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    expect(aside?.hasAttribute("inert")).toBe(true);
    expect(aside?.getAttribute("aria-hidden")).toBe("true");
    expect(findButton(view.container, "ナビゲーションを開く")).toBeTruthy();

    // Act
    click(findButton(view.container, "ナビゲーションを開く"));

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(false);
    expect(aside?.getAttribute("aria-hidden")).toBeNull();
    const closeButton = findButton(view.container, "ナビゲーションを閉じる");
    expect(closeButton.getAttribute("aria-expanded")).toBe("true");
    dispatchKey(window, { key: "Escape" });
    expect(aside?.hasAttribute("inert")).toBe(true);
    expect(aside?.getAttribute("aria-hidden")).toBe("true");
    expect(findButton(view.container, "ナビゲーションを開く")).toBeTruthy();
  });

  test("ログアウトの成功・失敗と処理中表示を扱う", async () => {
    // Arrange
    const clients = createFakeClients();
    let resolveLogout!: (value: ReturnType<typeof createLogoutResponse>) => void;
    const onRefreshAuth = vi.fn(async () => undefined);
    const logout = vi
      .fn<typeof clients.auth.logout>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveLogout = resolve;
          }),
      )
      .mockRejectedValueOnce(new ConnectError("logout failed", Code.Unavailable));
    clients.auth.logout = logout;
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () => createConfigResponse(1n);
    stubOverviewData(clients);
    const view = mount(() => (
      <Shell status={authenticatedStatus()} clients={clients} onRefreshAuth={onRefreshAuth} />
    ));
    await flushAsync();

    // Act
    click(findButton(view.container, "ログアウト"));
    expect(findButton(view.container, "ログアウト中…").disabled).toBe(true);
    resolveLogout(create(LogoutResponseSchema, {}));
    await waitFor(() => {
      expect(onRefreshAuth).toHaveBeenCalledTimes(1);
    });
    await waitFor(() => {
      expect(findButton(view.container, "ログアウト").disabled).toBe(false);
    });
    click(findButton(view.container, "ログアウト"));
    await waitFor(() => {
      expect(view.container.querySelector('[role="alert"]')?.textContent).toContain(
        "サーバーに接続できません。起動状態を確認してください。 (logout failed)",
      );
    });

    // Assert
    expect(logout).toHaveBeenCalledTimes(2);
    const details = view.container.querySelector("details");
    if (details !== null) {
      dispatchKey(details, { key: "Escape" });
    }
    expect(onRefreshAuth).toHaveBeenCalledTimes(1);
  });
});

function createConfigResponse(revision: bigint) {
  return create(GetConfigResponseSchema, { config: fakeConfigRevision({ revision }) });
}

function createLogoutResponse() {
  return create(LogoutResponseSchema, {});
}

function stubOverviewData(clients: ReturnType<typeof createFakeClients>): void {
  clients.host.getHostMetrics = vi.fn(async () =>
    create(GetHostMetricsResponseSchema, { metrics: create(HostMetricsSchema, {}) }),
  );
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, { workloads: [] }),
  );
}
