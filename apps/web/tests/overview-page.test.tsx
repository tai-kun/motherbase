import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  HostMetricsSchema,
  ConfigRevisionSchema,
  GetConfigResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { OverviewPage } from "../src/screens/overview-page.js";
import { click, waitFor, findButton } from "./_dom.js";
import { fakeWorkload, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

function metricsResponse(
  overrides: { hostname?: string; cpuPercent?: number; memoryUsed?: bigint } = {},
) {
  return create(GetHostMetricsResponseSchema, {
    metrics: create(HostMetricsSchema, {
      load1: 0.5,
      load5: 0.4,
      load15: 0.3,
      cpuCount: 8,
      hostname: overrides.hostname ?? "node-1",
      cpuPercent: overrides.cpuPercent ?? 42.5,
      collectedAt: "2026-01-02T03:04:05Z",
      diskUsedBytes: 85n,
      uptimeSeconds: 90_061n,
      diskTotalBytes: 100n,
      memoryUsedBytes: overrides.memoryUsed ?? 100n,
      memoryTotalBytes: 100n,
    }),
  });
}

describe("OverviewPage", () => {
  afterEach(() => {
    vi.useRealTimers();
    window.location.hash = "";
  });

  test("ホストメトリクス・ワークロード概要・設定リビジョンを表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.host.getHostMetrics = vi.fn(async () => metricsResponse());
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [
          fakeWorkload({
            name: "web",
            status: "deployed",
            runtime: "wasm",
            visibility: "public",
          }),
          fakeWorkload({
            name: "api",
            status: "pending",
            runtime: "container",
            visibility: "private",
          }),
          fakeWorkload({
            name: "worker",
            status: "error",
            runtime: "process",
            visibility: "internal",
          }),
          fakeWorkload({
            name: "old",
            status: "missing_artifact",
            runtime: "",
            visibility: "",
          }),
          fakeWorkload({
            name: "mystery",
            status: "unsupported",
            runtime: "custom",
            visibility: "custom",
          }),
          fakeWorkload({
            name: "extra",
            status: "custom",
          }),
        ],
      }),
    );
    clients.config.getConfig = vi.fn(async () =>
      create(GetConfigResponseSchema, {
        config: create(ConfigRevisionSchema, {
          etag: "abcdef0123456789",
          yaml: "workloads: {}\n",
          message: "deploy web",
          revision: 5n,
          updatedAt: "2026-01-02T03:04:05Z",
        }),
      }),
    );
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("ホストメトリクスを取得しています…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("node-1");
    });
    expect(view.container.textContent).toContain("稼働時間 1日 1時間 1分");
    expect(view.container.textContent).toContain("CPU 8 コア");
    expect(view.container.textContent).toContain("42.5%");
    expect(view.container.textContent).toContain("100 B / 100 B");
    expect(view.container.textContent).toContain("85.0%");
    expect(view.container.textContent).toContain("100.0%");
    expect(view.container.textContent).toContain("0.50");
    expect(view.container.textContent).toContain("0.40");
    expect(view.container.textContent).toContain("0.30");
    expect(view.container.textContent).toContain("直近 1 サンプル");
    expect(view.container.querySelectorAll('[role="progressbar"]')).toHaveLength(3);
    expect(view.container.textContent).toContain("web");
    expect(view.container.textContent).toContain("api");
    expect(view.container.textContent).toContain("Wasm・公開");
    expect(view.container.textContent).toContain("コンテナ・非公開");
    expect(view.container.textContent).toContain("プロセス・内部");
    expect(view.container.textContent).toContain("エラー");
    expect(view.container.textContent).toContain("#5");
    expect(view.container.textContent).toContain("deploy web");
    expect(view.container.textContent).toContain("abcdef012345…");

    click(findButton(view.container, "設定を開く"));
    expect(window.location.hash).toBe("#/config");
    click(findButton(view.container, "再読み込み"));
    await waitFor(() => {
      expect(clients.workloads.listWorkloads).toHaveBeenCalledTimes(2);
    });
  });

  test("空のワークロードと設定なしを表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.host.getHostMetrics = vi.fn(async () => metricsResponse());
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    clients.config.getConfig = vi.fn(async () => create(GetConfigResponseSchema, {}));
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("ワークロードはまだありません");
    });
    expect(view.container.textContent).toContain("mb push");
    expect(view.container.textContent).toContain("設定はまだありません。");
  });

  test("初回取得エラーと再試行を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const getMetrics = vi
      .fn<typeof clients.host.getHostMetrics>()
      .mockRejectedValueOnce(new ConnectError("host down", Code.Unavailable))
      .mockResolvedValueOnce(metricsResponse());
    clients.host.getHostMetrics = getMetrics;
    const listWorkloads = vi
      .fn<typeof clients.workloads.listWorkloads>()
      .mockRejectedValueOnce(new ConnectError("workloads down", Code.Unavailable))
      .mockResolvedValueOnce(create(ListWorkloadsResponseSchema, { workloads: [] }));
    clients.workloads.listWorkloads = listWorkloads;
    const getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockRejectedValueOnce(new ConnectError("config down", Code.Unavailable))
      .mockResolvedValueOnce(
        create(GetConfigResponseSchema, { config: fakeConfigRevision({ revision: 2n }) }),
      );
    clients.config.getConfig = getConfig;
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "サーバーに接続できません。起動状態を確認してください。 (host down)",
      );
    });
    expect(view.container.textContent).toContain("(workloads down)");
    expect(view.container.textContent).toContain("(config down)");
    const retryButtons = [...view.container.querySelectorAll("button")].filter(
      (button) => button.textContent === "再試行",
    );
    expect(retryButtons.length).toBeGreaterThanOrEqual(3);
    for (const button of retryButtons) {
      click(button);
    }
    await waitFor(() => {
      expect(view.container.textContent).toContain("node-1");
      expect(view.container.textContent).toContain("#2");
    });
    expect(view.container.textContent).toContain("ワークロードはまだありません");
  });

  test("メトリクスが空の場合はエラーとして扱う", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.host.getHostMetrics = vi.fn(async () => create(GetHostMetricsResponseSchema, {}));
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    clients.config.getConfig = vi.fn(async () => create(GetConfigResponseSchema, {}));
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("ホストメトリクスを取得できませんでした。");
    });
  });

  test("3 秒ごとにメトリクスを再取得し、失敗時は警告を表示する", async () => {
    // Arrange
    vi.useFakeTimers();
    const clients = createFakeClients();
    const getMetrics = vi
      .fn<typeof clients.host.getHostMetrics>()
      .mockResolvedValueOnce(metricsResponse({ hostname: "" }))
      .mockRejectedValueOnce(new ConnectError("poll failed", Code.Unavailable))
      .mockResolvedValue(metricsResponse({ cpuPercent: 99 }));
    clients.host.getHostMetrics = getMetrics;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    clients.config.getConfig = vi.fn(async () => create(GetConfigResponseSchema, {}));
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);

    // Act
    await vi.advanceTimersByTimeAsync(0);
    expect(view.container.textContent).toContain("ホスト名不明");
    await vi.advanceTimersByTimeAsync(3000);
    expect(view.container.textContent).toContain("(poll failed)");
    expect(view.container.querySelector('[role="progressbar"]')).not.toBeNull();
    await vi.advanceTimersByTimeAsync(3000);
    await vi.advanceTimersByTimeAsync(0);
    expect(getMetrics).toHaveBeenCalledTimes(3);
    expect(view.container.textContent).toContain("99.0%");
    expect(view.container.textContent).not.toContain("(poll failed)");
    click(findButton(view.container, "すべて更新"));
    await vi.advanceTimersByTimeAsync(0);
    expect(getMetrics).toHaveBeenCalledTimes(4);
    view.unmount();
    await vi.advanceTimersByTimeAsync(9000);

    // Assert
    expect(getMetrics).toHaveBeenCalledTimes(4);
  });
});
