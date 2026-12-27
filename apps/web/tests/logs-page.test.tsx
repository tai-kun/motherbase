import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  LogEntrySchema,
  ListLogsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import type { LogEntry } from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { LogsPage } from "../src/screens/logs-page.js";
import {
  click,
  waitFor,
  findButton,
  setFieldValue,
  inputBySelector,
  selectBySelector,
} from "./_dom.js";
import { fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

interface EntryOptions {
  readonly level?: string;
  readonly source?: string;
  readonly workload?: string;
  readonly attrsJson?: string;
}

function logEntry(id: bigint, message: string, options: EntryOptions = {}): LogEntry {
  return create(LogEntrySchema, {
    id,
    level: options.level ?? "info",
    source: options.source ?? "app",
    message,
    workload: options.workload ?? "web",
    attrsJson: options.attrsJson ?? "{}",
    timestamp: "2026-01-02T03:04:05Z",
  });
}

interface WatchCall {
  readonly request: {
    readonly level: string;
    readonly afterId: bigint;
    readonly workload: string;
  };
  readonly signal: AbortSignal;
}

function createListResponse() {
  return create(ListLogsResponseSchema, { entries: [] });
}

function hangUntilAbort(signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve();
    } else {
      signal.addEventListener("abort", () => resolve());
    }
  });
}

function createHangingStream(signal: AbortSignal): AsyncIterable<LogEntry> {
  return {
    [Symbol.asyncIterator]: () => ({
      next: async (): Promise<IteratorResult<LogEntry>> => {
        await hangUntilAbort(signal);

        return {
          done: true,
          value: undefined,
        };
      },
    }),
  };
}

describe("LogsPage", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("履歴の検索・属性展開・クリア・フィルターを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const initialEntries = [
      logEntry(1n, "started service", { attrsJson: '{"a":1}' }),
      logEntry(2n, "failed request", {
        level: "error",
        source: "http",
        workload: "api",
        attrsJson: "{}",
      }),
    ];
    const listLogs = vi.fn<typeof clients.logs.listLogs>(async (request) =>
      create(ListLogsResponseSchema, {
        entries: request.query === "needle" ? [logEntry(3n, "needle line")] : initialEntries,
      }),
    );
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [fakeWorkload({ name: "web" }), fakeWorkload({ name: "api" })],
      }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("ログを取得しています…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("started service");
    });
    expect(listLogs).toHaveBeenCalledWith({
      level: "",
      limit: 200,
      query: "",
      afterId: 0n,
      beforeId: 0n,
      workload: "",
    });
    expect(view.container.textContent).toContain("INFO");
    expect(view.container.textContent).toContain("ERROR");
    expect(view.container.textContent).toContain("failed request");
    expect(view.container.textContent).toContain("#2");
    expect(view.container.textContent).toContain("最終受信 ID: #2");
    expect(selectBySelector(view.container, "#log-workload").options).toHaveLength(3);

    const attrsButtons = [...view.container.querySelectorAll("button")].filter(
      (button) => button.textContent === "属性を表示",
    );
    expect(attrsButtons).toHaveLength(1);
    click(attrsButtons[0] ?? document.body);
    expect(view.container.textContent).toContain("属性を隠す");
    expect(view.container.textContent).toContain('"a": 1');
    click(attrsButtons[0] ?? document.body);
    expect(view.container.textContent).not.toContain('"a": 1');

    setFieldValue(selectBySelector(view.container, "#log-workload"), "web");
    setFieldValue(selectBySelector(view.container, "#log-level"), "error");
    setFieldValue(inputBySelector(view.container, "#log-query"), "needle");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(listLogs).toHaveBeenLastCalledWith({
        level: "error",
        limit: 200,
        query: "needle",
        afterId: 0n,
        beforeId: 0n,
        workload: "web",
      });
    });
    await waitFor(() => {
      expect(view.container.textContent).toContain("needle line");
    });

    setFieldValue(inputBySelector(view.container, "#log-query"), "missing");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("一致するログがありません");
    });
    expect(view.container.textContent).toContain("0 / 2 件を表示");

    setFieldValue(inputBySelector(view.container, "#log-query"), "");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("failed request");
    });
    click(findButton(view.container, "バッファーをクリア"));
    expect(view.container.textContent).toContain("ログがありません");
    expect(findButton(view.container, "バッファーをクリア").disabled).toBe(true);
  });

  test("履歴取得エラーとワークロード一覧エラーを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listLogs = vi
      .fn<typeof clients.logs.listLogs>()
      .mockRejectedValueOnce(new ConnectError("logs down", Code.Unavailable))
      .mockResolvedValueOnce(create(ListLogsResponseSchema, { entries: [] }));
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi
      .fn<typeof clients.workloads.listWorkloads>()
      .mockRejectedValue(new ConnectError("workloads down", Code.Unavailable));
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("(logs down)");
    });
    expect(selectBySelector(view.container, "#log-workload").options).toHaveLength(1);
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("(logs down)");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("ログがありません");
    });
  });

  test("ライブ追尾の開始・一時停止・再開・停止・フィルター適用・アンマウントを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listLogs = vi
      .fn<typeof clients.logs.listLogs>()
      .mockResolvedValueOnce(
        create(ListLogsResponseSchema, {
          entries: [logEntry(1n, "one"), logEntry(2n, "two")],
        }),
      )
      .mockResolvedValueOnce(create(ListLogsResponseSchema, { entries: [logEntry(6n, "six")] }))
      .mockResolvedValueOnce(create(ListLogsResponseSchema, { entries: [logEntry(7n, "seven")] }));
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [fakeWorkload({ name: "web" })] }),
    );
    const watchCalls: WatchCall[] = [];
    const watchStreams = [
      [logEntry(3n, "three"), logEntry(4n, "four")],
      [logEntry(5n, "five")],
      [],
      [],
    ];
    type WatchRequest = Parameters<typeof clients.logs.watchLogs>[0];
    type WatchOptions = Parameters<typeof clients.logs.watchLogs>[1];
    clients.logs.watchLogs = vi.fn((request: WatchRequest, options?: WatchOptions) => {
      const signal = options?.signal ?? new AbortController().signal;
      options?.onHeader?.(new Headers());
      watchCalls.push({
        signal,
        request: {
          level: request.level ?? "",
          afterId: request.afterId ?? 0n,
          workload: request.workload ?? "",
        },
      });
      const entries = watchStreams[watchCalls.length - 1] ?? [];
      return {
        async *[Symbol.asyncIterator]() {
          for (const entry of entries) {
            yield entry;
          }
          await hangUntilAbort(signal);
        },
      };
    });
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("two");
    });
    expect(view.container.textContent).toContain("ライブ停止中");

    // Act
    click(findButton(view.container, "ライブ開始"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("four");
    });
    expect(watchCalls[0]?.request).toEqual({
      level: "",
      afterId: 2n,
      workload: "",
    });
    expect(view.container.textContent).toContain("ライブ接続中");

    click(findButton(view.container, "一時停止"));
    expect(watchCalls[0]?.signal.aborted).toBe(true);
    expect(view.container.textContent).toContain("一時停止中");
    click(findButton(view.container, "再開"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("five");
    });
    expect(watchCalls[1]?.request).toEqual({
      level: "",
      afterId: 4n,
      workload: "",
    });
    expect(view.container.textContent).toContain("ライブ接続中");

    setFieldValue(selectBySelector(view.container, "#log-workload"), "web");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("six");
    });
    expect(watchCalls[1]?.signal.aborted).toBe(true);
    expect(view.container.textContent).toContain("ライブ停止中");
    expect(listLogs).toHaveBeenLastCalledWith({
      level: "",
      limit: 200,
      query: "",
      afterId: 0n,
      beforeId: 0n,
      workload: "web",
    });

    setFieldValue(selectBySelector(view.container, "#log-level"), "warn");
    click(findButton(view.container, "ライブ開始"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("seven");
    });
    await waitFor(() => {
      expect(watchCalls).toHaveLength(3);
    });
    expect(listLogs).toHaveBeenLastCalledWith({
      level: "warn",
      limit: 200,
      query: "",
      afterId: 0n,
      beforeId: 0n,
      workload: "web",
    });
    expect(watchCalls[2]?.request).toEqual({
      level: "warn",
      afterId: 7n,
      workload: "web",
    });

    click(findButton(view.container, "ライブ停止"));
    expect(watchCalls[2]?.signal.aborted).toBe(true);
    expect(view.container.textContent).toContain("ライブ停止中");

    click(findButton(view.container, "ライブ開始"));
    await waitFor(() => {
      expect(watchCalls).toHaveLength(4);
    });
    view.unmount();
    expect(watchCalls[3]?.signal.aborted).toBe(true);
  });

  test("FATAL フィルターを小文字のまま履歴とライブへ送る", async () => {
    // Arrange
    const clients = createFakeClients();
    const listLogs = vi.fn<typeof clients.logs.listLogs>(async () =>
      create(ListLogsResponseSchema, { entries: [] }),
    );
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const watchCalls: WatchCall[] = [];
    type WatchRequest = Parameters<typeof clients.logs.watchLogs>[0];
    type WatchOptions = Parameters<typeof clients.logs.watchLogs>[1];
    clients.logs.watchLogs = vi.fn((request: WatchRequest, options?: WatchOptions) => {
      const signal = options?.signal ?? new AbortController().signal;
      options?.onHeader?.(new Headers());
      watchCalls.push({
        signal,
        request: {
          level: request.level ?? "",
          afterId: request.afterId ?? 0n,
          workload: request.workload ?? "",
        },
      });
      return createHangingStream(signal);
    });
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ログがありません");
    });

    // Act
    setFieldValue(selectBySelector(view.container, "#log-level"), "fatal");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(listLogs).toHaveBeenLastCalledWith({
        level: "fatal",
        limit: 200,
        query: "",
        afterId: 0n,
        beforeId: 0n,
        workload: "",
      });
    });
    click(findButton(view.container, "ライブ開始"));
    await waitFor(() => {
      expect(watchCalls).toHaveLength(1);
    });

    // Assert
    expect(watchCalls[0]?.request.level).toBe("fatal");
    expect(view.container.textContent).not.toContain("invalid log level");
    view.unmount();
  });

  test("ライブ開始の連打で履歴取得とストリーム開始を重複させない", async () => {
    // Arrange
    const clients = createFakeClients();
    let resolveHistory!: (value: ReturnType<typeof createListResponse>) => void;
    const listLogs = vi
      .fn<typeof clients.logs.listLogs>()
      .mockResolvedValueOnce(create(ListLogsResponseSchema, { entries: [] }))
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveHistory = resolve;
          }),
      );
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const watchCalls: WatchCall[] = [];
    type WatchRequest = Parameters<typeof clients.logs.watchLogs>[0];
    type WatchOptions = Parameters<typeof clients.logs.watchLogs>[1];
    clients.logs.watchLogs = vi.fn((request: WatchRequest, options?: WatchOptions) => {
      const signal = options?.signal ?? new AbortController().signal;
      options?.onHeader?.(new Headers());
      watchCalls.push({
        signal,
        request: {
          level: request.level ?? "",
          afterId: request.afterId ?? 0n,
          workload: request.workload ?? "",
        },
      });
      return createHangingStream(signal);
    });
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ログがありません");
    });
    setFieldValue(selectBySelector(view.container, "#log-level"), "warn");

    // Act
    const liveButton = findButton(view.container, "ライブ開始");
    click(liveButton);
    expect(liveButton.disabled).toBe(true);
    click(liveButton);
    expect(listLogs).toHaveBeenCalledTimes(2);
    resolveHistory(
      create(ListLogsResponseSchema, {
        entries: [logEntry(9n, "nine", { level: "warn" })],
      }),
    );
    await waitFor(() => {
      expect(watchCalls).toHaveLength(1);
    });

    // Assert
    expect(listLogs).toHaveBeenCalledTimes(2);
    expect(watchCalls[0]?.request).toEqual({
      level: "warn",
      afterId: 9n,
      workload: "",
    });
    expect(findButton(view.container, "ライブ停止").disabled).toBe(false);
    view.unmount();
  });

  test("ストリーム開始ヘッダー受信で最初のログを待たずにライブ接続中になる", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.logs.listLogs = vi.fn(async () => create(ListLogsResponseSchema, { entries: [] }));
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const watchCalls: WatchCall[] = [];
    type WatchRequest = Parameters<typeof clients.logs.watchLogs>[0];
    type WatchOptions = Parameters<typeof clients.logs.watchLogs>[1];
    clients.logs.watchLogs = vi.fn((request: WatchRequest, options?: WatchOptions) => {
      const signal = options?.signal ?? new AbortController().signal;
      options?.onHeader?.(new Headers());
      watchCalls.push({
        signal,
        request: {
          level: request.level ?? "",
          afterId: request.afterId ?? 0n,
          workload: request.workload ?? "",
        },
      });
      return createHangingStream(signal);
    });
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ログがありません");
    });

    // Act
    click(findButton(view.container, "ライブ開始"));
    await waitFor(() => {
      expect(watchCalls).toHaveLength(1);
    });

    // Assert
    expect(view.container.textContent).toContain("ライブ接続中");
    expect(view.container.textContent).not.toContain("接続中…");
    expect(view.container.textContent).toContain("ログがありません");
    view.unmount();
  });

  test("接続切断後に最後の ID から自動再接続する", async () => {
    // Arrange
    vi.useFakeTimers();
    const clients = createFakeClients();
    clients.logs.listLogs = vi.fn(async () =>
      create(ListLogsResponseSchema, { entries: [logEntry(10n, "initial")] }),
    );
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const watchCalls: WatchCall[] = [];
    type WatchRequest = Parameters<typeof clients.logs.watchLogs>[0];
    type WatchOptions = Parameters<typeof clients.logs.watchLogs>[1];
    clients.logs.watchLogs = vi.fn((request: WatchRequest, options?: WatchOptions) => {
      const signal = options?.signal ?? new AbortController().signal;
      options?.onHeader?.(new Headers());
      watchCalls.push({
        signal,
        request: {
          level: request.level ?? "",
          afterId: request.afterId ?? 0n,
          workload: request.workload ?? "",
        },
      });
      const attempt = watchCalls.length;
      return {
        async *[Symbol.asyncIterator]() {
          if (attempt === 1) {
            yield logEntry(11n, "eleven");
            throw new Error("stream broke");
          }
          yield logEntry(12n, "twelve");
          await hangUntilAbort(signal);
        },
      };
    });
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act
    await vi.advanceTimersByTimeAsync(0);
    expect(view.container.textContent).toContain("initial");
    click(findButton(view.container, "ライブ開始"));
    await vi.advanceTimersByTimeAsync(0);
    expect(view.container.textContent).toContain("eleven");
    expect(view.container.textContent).toContain("再接続待ち (1 秒)");
    expect(view.container.textContent).toContain("ライブ接続が切断されました。");
    expect(view.container.textContent).toContain("stream broke");
    expect(view.container.textContent).toContain("最終受信 ID: #11");

    await vi.advanceTimersByTimeAsync(1000);
    await vi.advanceTimersByTimeAsync(0);
    expect(watchCalls).toHaveLength(2);
    expect(watchCalls[1]?.request).toEqual({
      level: "",
      afterId: 11n,
      workload: "",
    });
    expect(view.container.textContent).toContain("twelve");
    expect(view.container.textContent).toContain("ライブ接続中");
    view.unmount();

    // Assert
    expect(watchCalls[1]?.signal.aborted).toBe(true);
  });
});
