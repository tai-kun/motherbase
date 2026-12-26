import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  HostMetricsSchema,
  WhoAmIResponseSchema,
  GetConfigResponseSchema,
  GetAuthStatusResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach, beforeEach } from "vite-plus/test";

import { App } from "../src/app.js";
import { waitFor, flushAsync } from "./_dom.js";
import { fakeUser, fakeWorkload, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

const srcDir = resolve(import.meta.dirname, "..", "src");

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

function unauthenticatedStatus() {
  return create(GetAuthStatusResponseSchema, {
    mode: "builtin",
    oidcEnabled: false,
    authenticated: false,
    setupRequired: false,
    passkeyEnabled: false,
    passwordEnabled: true,
    perimeterProvider: "none",
  });
}

function stubOverviewClients() {
  const clients = createFakeClients();
  clients.auth.getAuthStatus = vi.fn(async () => authenticatedStatus());
  clients.auth.whoAmI = vi.fn(async () =>
    create(WhoAmIResponseSchema, {
      user: fakeUser(),
      authKind: "session",
      authenticated: true,
    }),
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

  return clients;
}

void describe("Stage 5b Query 契約", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    window.history.replaceState(null, "", "/");
    document.title = "MotherBase";
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  test("src は @tanstack/solid-query でデータ取得を配線している", () => {
    // Arrange
    const sources = srcSources();
    const querySources = [...sources.values()].filter((source) =>
      source.includes(`from "@tanstack/solid-query"`),
    );
    const queryCode = querySources.join("\n");
    const screenQueryFiles = [...sources.entries()].flatMap(([file, source]) =>
      file.replaceAll("\\", "/").startsWith("screens/") &&
      source.includes(`from "@tanstack/solid-query"`)
        ? [file]
        : [],
    );

    // Assert
    expect(
      querySources.length,
      "src 内に @tanstack/solid-query を import するファイルがない",
    ).toBeGreaterThan(0);
    expect(queryCode, "QueryClient が生成されていない").toContain("new QueryClient(");
    expect(queryCode, "QueryClientProvider が配線されていない").toContain("QueryClientProvider");
    expect(queryCode, "useQuery 等の query フックが実使用されていない").toMatch(
      /use(?:Query|Queries|InfiniteQuery)\(/u,
    );
    expect(
      screenQueryFiles,
      "画面コンポーネントが @tanstack/solid-query を使用していない",
    ).not.toEqual([]);
  });

  test("overview は Query 経由の Connect クライアントデータを表示する", async () => {
    // Arrange
    const clients = stubOverviewClients();
    clients.host.getHostMetrics = vi.fn(async () =>
      create(GetHostMetricsResponseSchema, {
        metrics: create(HostMetricsSchema, {
          hostname: "query-host",
          cpuPercent: 25,
        }),
      }),
    );
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [fakeWorkload()] }),
    );
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("query-host");
    });
    expect(view.container.textContent).toContain("web");
    expect(clients.host.getHostMetrics).toHaveBeenCalled();
    expect(clients.workloads.listWorkloads).toHaveBeenCalled();
  });

  test("overview のメトリクスは定期再取得され、アンマウントで停止する", async () => {
    // Arrange
    vi.useFakeTimers();
    const clients = stubOverviewClients();
    const getMetrics = vi.fn<typeof clients.host.getHostMetrics>(async () =>
      create(GetHostMetricsResponseSchema, {
        metrics: create(HostMetricsSchema, { hostname: "poll-host" }),
      }),
    );
    clients.host.getHostMetrics = getMetrics;
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    await vi.advanceTimersByTimeAsync(100);
    expect(view.container.textContent).toContain("poll-host");
    expect(getMetrics).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(3000);
    expect(getMetrics.mock.calls.length).toBeGreaterThanOrEqual(2);

    // Act
    view.unmount();
    const stoppedAt = getMetrics.mock.calls.length;
    await vi.advanceTimersByTimeAsync(9000);

    // Assert
    expect(getMetrics.mock.calls.length).toBe(stoppedAt);
  });

  test("画面データ取得の Unauthenticated は単一 flight でログイン画面へ戻る", async () => {
    // Arrange
    const clients = stubOverviewClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockResolvedValueOnce(authenticatedStatus())
      .mockResolvedValueOnce(unauthenticatedStatus());
    clients.auth.getAuthStatus = getAuthStatus;
    const expired = new ConnectError("session expired", Code.Unauthenticated);
    const rejectExpired = vi.fn(async () => {
      throw expired;
    });
    clients.auth.whoAmI = rejectExpired;
    clients.config.getConfig = rejectExpired;
    clients.host.getHostMetrics = rejectExpired;
    clients.workloads.listWorkloads = rejectExpired;
    window.history.replaceState(null, "", "/#/overview");
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("セッションの有効期限が切れました");
    });
    expect(view.container.textContent).toContain("サインイン");
    expect(view.container.querySelector("#app-sidebar")).toBeNull();
    await waitFor(() => {
      expect(getAuthStatus).toHaveBeenCalledTimes(2);
    });
    await flushAsync();
    expect(getAuthStatus).toHaveBeenCalledTimes(2);
  });

  test("画面データ取得の失敗は握り潰されずエラーとして表示する", async () => {
    // Arrange
    const clients = stubOverviewClients();
    clients.host.getHostMetrics = vi
      .fn<typeof clients.host.getHostMetrics>()
      .mockRejectedValue(new ConnectError("metrics down", Code.Unavailable));
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    await vi.waitFor(
      () => {
        expect(view.container.textContent).toContain(
          "サーバーに接続できません。起動状態を確認してください。 (metrics down)",
        );
      },
      { timeout: 15_000 },
    );
    expect(clients.host.getHostMetrics).toHaveBeenCalled();
  });
});
