import { create } from "@bufbuild/protobuf";
import {
  LogEntrySchema,
  ListLogsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import type { LogEntry, ListLogsResponse } from "@motherbase/api";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { LogsPage } from "../src/screens/logs-page.js";
import { waitFor } from "./_dom.js";
import { fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mount } from "./_render.js";
import type { MountedView } from "./_render.js";
import { cleanupViews } from "./_render.js";

function logEntry(id: bigint, message: string): LogEntry {
  return create(LogEntrySchema, {
    id,
    level: "info",
    source: "app",
    message,
    workload: "web",
    attrsJson: "{}",
    timestamp: "2026-01-02T03:04:05Z",
  });
}

function listResponse(entries: LogEntry[]): ListLogsResponse {
  return create(ListLogsResponseSchema, { entries });
}

function createPageQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        refetchOnWindowFocus: false,
      },
    },
  });
}

// Arrange
const clients = createFakeClients();
clients.workloads.listWorkloads = vi.fn(async () =>
  create(ListWorkloadsResponseSchema, {
    workloads: [fakeWorkload({ name: "web" })],
  }),
);
let listLogsCalls = 0;
let resolveRefetch: (() => void) | null = null;
const refetchResponse = listResponse([
  logEntry(1n, "first"),
  logEntry(2n, "second"),
  logEntry(3n, "third"),
  logEntry(4n, "fourth"),
]);
clients.logs.listLogs = vi.fn(async () => {
  listLogsCalls += 1;
  if (listLogsCalls === 2) {
    return new Promise<ListLogsResponse>((resolve) => {
      resolveRefetch = () => resolve(refetchResponse);
    });
  }

  return listResponse([logEntry(1n, "first")]);
});
const queryClient = createPageQueryClient();

afterEach(() => {
  cleanupViews();
});

const mountPage = (): MountedView =>
  mount(() => (
    <QueryClientProvider client={queryClient}>
      <LogsPage clients={clients} />
    </QueryClientProvider>
  ));

void describe("Stage 5e: logs resync regression (bug B)", () => {
  test("logs 画面再突入時に refetchOnMount の再取得結果で履歴が更新される", async () => {
    // Act: 1 回目のマウントで履歴を同期させた後、画面を離脱する
    const firstView = mountPage();
    await waitFor(() => {
      expect(firstView.container.textContent).toContain("最終受信 ID: #1");
    });
    firstView.unmount();

    // Act: 再突入。キャッシュ (stale) が即時表示され、refetchOnMount で再取得が走る
    const secondView = mountPage();
    await waitFor(() => {
      expect(secondView.container.textContent).toContain("最終受信 ID: #1");
    });
    expect(listLogsCalls).toBe(2);
    resolveRefetch?.();

    // Assert: 再取得完了後、履歴リストが最新データで更新される
    await waitFor(() => {
      expect(secondView.container.textContent).toContain("4 / 4 件を表示");
      expect(secondView.container.textContent).toContain("最終受信 ID: #4");
    });
    expect(secondView.container.textContent).toContain("#2");
    expect(secondView.container.textContent).toContain("#3");
    secondView.unmount();
  });
});
