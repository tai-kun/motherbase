import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import {
  HostMetricsSchema,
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

import { App } from "../src/app.js";
import { click, waitFor, findLink, findButton } from "./_dom.js";
import { fakeUser, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

const srcDir = resolve(import.meta.dirname, "..", "src");

const ROUTE_CONTRACTS = [
  {
    id: "overview",
    label: "概要",
  },
  {
    id: "config",
    label: "設定",
  },
  {
    id: "workloads",
    label: "ワークロード",
  },
  {
    id: "sqlite",
    label: "SQLite",
  },
  {
    id: "secrets",
    label: "シークレット",
  },
  {
    id: "logs",
    label: "ログ",
  },
  {
    id: "kv",
    label: "KV",
  },
  {
    id: "s3",
    label: "S3",
  },
  {
    id: "tokens",
    label: "API トークン",
  },
  {
    id: "passkeys",
    label: "パスキー",
  },
] as const;

function srcSources(): ReadonlyMap<string, string> {
  const files = readdirSync(srcDir, {
    encoding: "utf8",
    recursive: true,
  }).filter((file) => /\.(ts|tsx)$/u.test(file));

  return new Map(files.map((file) => [file, readFileSync(join(srcDir, file), "utf8")]));
}

function authenticatedStatus() {
  return create(GetAuthStatusResponseSchema, {
    mode: "builtin",
    user: fakeUser(),
    oidcEnabled: false,
    authenticated: true,
    setupRequired: false,
    passkeyEnabled: false,
    passwordEnabled: true,
    perimeterProvider: "none",
  });
}

function stubShellClients() {
  const clients = createFakeClients();
  clients.auth.getAuthStatus = vi.fn(async () => authenticatedStatus());
  clients.auth.whoAmI = vi.fn(async () =>
    create(WhoAmIResponseSchema, {
      user: fakeUser(),
      authKind: "session",
      authenticated: true,
    }),
  );
  clients.auth.listAPITokens = vi.fn(async () =>
    create(ListAPITokensResponseSchema, { tokens: [] }),
  );
  clients.config.getConfig = vi.fn(async () =>
    create(GetConfigResponseSchema, { config: fakeConfigRevision() }),
  );
  clients.host.getHostMetrics = vi.fn(async () =>
    create(GetHostMetricsResponseSchema, { metrics: create(HostMetricsSchema, {}) }),
  );
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, { workloads: [] }),
  );
  clients.logs.listLogs = vi.fn(async () => create(ListLogsResponseSchema, { entries: [] }));
  clients.sqlite.listDatabases = vi.fn(async () =>
    create(ListDatabasesResponseSchema, { databases: [] }),
  );
  clients.secrets.listSecrets = vi.fn(async () =>
    create(ListSecretsResponseSchema, { secrets: [] }),
  );
  clients.s3.listBuckets = vi.fn(async () => create(ListBucketsResponseSchema, { buckets: [] }));

  return clients;
}

void describe("Stage 5b Router 契約", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    window.history.replaceState(null, "", "/");
    document.title = "MotherBase";
    vi.restoreAllMocks();
  });

  test("src は @tanstack/solid-router で駆動し、自作 hashchange ルーティングを廃止している", () => {
    // Arrange
    const sources = srcSources();
    const routerSources = [...sources.values()].filter((source) =>
      source.includes(`from "@tanstack/solid-router"`),
    );
    const routerCode = routerSources.join("\n");
    const hashchangeFiles = [...sources.entries()].flatMap(([file, source]) =>
      source.includes('addEventListener("hashchange"') ? [file] : [],
    );

    // Assert
    expect(
      routerSources.length,
      "src 内に @tanstack/solid-router を import するファイルがない",
    ).toBeGreaterThan(0);
    expect(routerCode, "createRouter が実使用されていない").toContain("createRouter(");
    expect(routerCode, "RouterProvider / Router コンポーネントが描画されていない").toMatch(
      /RouterProvider|<Router\b/u,
    );
    expect(
      hashchangeFiles,
      `自作 hashchange ルーティングが残っている: ${hashchangeFiles.join(", ")}`,
    ).toEqual([]);
  });

  test.for(ROUTE_CONTRACTS)(
    "deep link #/$id は $label ページを表示する",
    { timeout: 10_000 },
    async ({ id, label }) => {
      // Arrange
      window.history.replaceState(null, "", `/#/${id}`);
      const clients = stubShellClients();
      const view = mount(() => <App clients={clients} />);

      // Act / Assert
      await waitFor(() => {
        expect(view.container.querySelector("h1")?.textContent).toBe(label);
      });
      expect(window.location.hash).toBe(`#/${id}`);
      await waitFor(() => {
        expect(document.title).toBe(`${label} - MotherBase`);
      });
    },
  );

  test("ナビゲーションリンクは #/ 形式のハッシュ URL を遷移させアクティブ状態を示す", async () => {
    // Arrange
    const clients = stubShellClients();
    const view = mount(() => <App clients={clients} />);
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("概要");
    });

    // Assert
    for (const { id, label } of ROUTE_CONTRACTS) {
      const href = findLink(view.container, label).getAttribute("href") ?? "";
      const resolved = new URL(href, window.location.origin);
      expect(resolved.hash, `ナビゲーション先が #/${id} と不一致: ${href}`).toBe(`#/${id}`);
      expect(resolved.pathname, `ハッシュ形式の URL でない: ${href}`).toBe("/");
    }

    // Act
    click(findLink(view.container, "設定"));

    // Assert
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("設定");
    });
    expect(window.location.hash).toBe("#/config");
    expect(findLink(view.container, "設定").getAttribute("aria-current")).toBe("page");
    expect(findLink(view.container, "概要").getAttribute("aria-current")).toBeNull();

    // Act
    click(findLink(view.container, "MotherBase"));

    // Assert
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("概要");
    });
    expect(window.location.hash).toBe("#/overview");
  });

  test("未知のルートは 404 ページで明示的に扱われ URL を書き換えない", async () => {
    // Arrange
    window.history.replaceState(null, "", "/#/does-not-exist");
    const clients = stubShellClients();
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("ページが見つかりません");
    });
    expect(view.container.textContent).toContain("404");
    expect(window.location.hash, "未知ルートの URL が概要の URL へ書き換えられた").toBe(
      "#/does-not-exist",
    );
    await waitFor(() => {
      expect(document.title).toBe("ページが見つかりません - MotherBase");
    });

    // 404 ページから既知ルートへ遷移できる
    click(findLink(view.container, "概要へ戻る"));
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("概要");
    });
    expect(window.location.hash).toBe("#/overview");
  });

  test("モバイル判定のサイドバー操作とスキップリンクが維持される", async () => {
    // Arrange
    const matchingMedia = window.matchMedia("(min-width: 0px)");
    vi.spyOn(window, "matchMedia").mockReturnValue(matchingMedia);
    const clients = stubShellClients();
    const view = mount(() => <App clients={clients} />);
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(true);

    // Act
    click(findButton(view.container, "ナビゲーションを開く"));

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(false);

    // Act
    click(findButton(view.container, "ナビゲーションを閉じる"));

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(true);

    // Act
    click(findLink(view.container, "本文へスキップ"));

    // Assert
    expect(document.activeElement).toBe(view.container.querySelector("main"));
  });
});
