import { create } from "@bufbuild/protobuf";
import { LogEntrySchema } from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import {
  maxLogId,
  reconnectDelay,
  formatAttrsJson,
  liveStatusLabel,
  matchesLogQuery,
  mergeLogEntries,
  LogStreamManager,
} from "../src/_log-buffer.js";
import type { LogStreamStatus } from "../src/_log-buffer.js";

function entry(id: bigint, message = `msg-${id.toString()}`) {
  return create(LogEntrySchema, {
    id,
    level: "info",
    source: "app",
    message,
    workload: "web",
    attrsJson: '{"request_id":"r1"}',
    timestamp: "2026-01-01T00:00:00Z",
  });
}

void describe("ログバッファー関数", () => {
  test("ID 順に統合し重複を排除する", () => {
    // Arrange
    const existing = [entry(2n), entry(1n)];
    const incoming = [entry(2n, "updated"), entry(3n)];

    // Act
    const merged = mergeLogEntries(existing, incoming);

    // Assert
    expect(merged.map((item) => item.id)).toEqual([1n, 2n, 3n]);
    expect(merged[1]?.message).toBe("updated");

    const first = entry(1n, "one");
    const second = entry(1n, "two");
    const overwritten = mergeLogEntries([first], [second]);
    expect(overwritten).toHaveLength(1);
    expect(overwritten[0]?.message).toBe("two");
  });

  test("空の追加は既存を複製し、上限超過分を切り捨てる", () => {
    // Arrange
    const existing = [entry(1n), entry(2n), entry(3n)];

    // Act
    const mergedEmpty = mergeLogEntries(existing, []);
    const limited = mergeLogEntries(existing, [], 2);

    // Assert
    expect(mergedEmpty).toEqual(existing);
    expect(mergedEmpty).not.toBe(existing);
    expect(limited.map((item) => item.id)).toEqual([2n, 3n]);
  });

  test("上限を超えた分は古い順から破棄する", () => {
    // Arrange
    const incoming = [entry(1n), entry(2n), entry(3n), entry(4n)];

    // Act
    const merged = mergeLogEntries([], incoming, 2);

    // Assert
    expect(merged.map((item) => item.id)).toEqual([3n, 4n]);
  });

  test("maxLogId は最大 ID またはフォールバックを返す", () => {
    // Assert
    expect(maxLogId([])).toBe(0n);
    expect(maxLogId([], 9n)).toBe(9n);
    expect(maxLogId([entry(1n), entry(5n), entry(3n)], 2n)).toBe(5n);
    expect(maxLogId([entry(1n)], 9n)).toBe(9n);
  });

  test("matchesLogQuery はメッセージや属性を大文字小文字を無視して検索する", () => {
    // Arrange
    const item = entry(1n, "Database Connected");

    // Assert
    expect(matchesLogQuery(item, "")).toBe(true);
    expect(matchesLogQuery(item, "  ")).toBe(true);
    expect(matchesLogQuery(item, "database")).toBe(true);
    expect(matchesLogQuery(item, "r1")).toBe(true);
    expect(matchesLogQuery(item, "web")).toBe(true);
    expect(matchesLogQuery(item, "missing")).toBe(false);
  });

  test("属性 JSON を整形する", () => {
    // Assert
    expect(formatAttrsJson("")).toBe("");
    expect(formatAttrsJson("null")).toBe("");
    expect(formatAttrsJson("{}")).toBe("");
    expect(formatAttrsJson("[]")).toBe("");
    expect(formatAttrsJson("[1]")).toBe("[\n  1\n]");
    expect(formatAttrsJson('{"b":2,"a":1}')).toBe('{\n  "b": 2,\n  "a": 1\n}');
    expect(formatAttrsJson("not-json")).toBe("not-json");
  });

  test("reconnectDelay は指数バックオフと上限を適用する", () => {
    // Assert
    expect(reconnectDelay(0)).toBe(1000);
    expect(reconnectDelay(1)).toBe(2000);
    expect(reconnectDelay(4, 100, 1000)).toBe(1000);
    expect(reconnectDelay(-3, 100, 1000)).toBe(100);
    expect(reconnectDelay(100, 100, 5000)).toBe(5000);
  });

  test("liveStatusLabel はモードと接続状態をラベルにする", () => {
    // Arrange
    const idle: LogStreamStatus = { state: "idle" };

    // Assert
    expect(liveStatusLabel("off", idle)).toEqual({
      tone: "neutral",
      label: "ライブ停止中",
    });
    expect(liveStatusLabel("paused", idle)).toEqual({
      tone: "warning",
      label: "一時停止中",
    });
    expect(liveStatusLabel("streaming", { state: "live" })).toEqual({
      tone: "success",
      label: "ライブ接続中",
    });
    expect(
      liveStatusLabel("streaming", {
        state: "retrying",
        retryInMs: 1500,
      }),
    ).toEqual({
      tone: "warning",
      label: "再接続待ち (2 秒)",
    });
    expect(liveStatusLabel("streaming", { state: "retrying" })).toEqual({
      tone: "warning",
      label: "再接続待ち (0 秒)",
    });
    expect(liveStatusLabel("streaming", { state: "connecting" })).toEqual({
      tone: "info",
      label: "接続中…",
    });
  });
});

function createHangingWatch(
  afterId: bigint,
  signal: AbortSignal,
  onStart: (afterId: bigint) => void,
): AsyncIterable<ReturnType<typeof entry>> {
  return {
    [Symbol.asyncIterator]: () => {
      onStart(afterId);

      return {
        next: () =>
          new Promise((resolve) => {
            const finish = (): void => {
              resolve({
                done: true,
                value: undefined,
              });
            };
            if (signal.aborted) {
              finish();
            } else {
              signal.addEventListener("abort", finish);
            }
          }),
      };
    },
  };
}

void describe("LogStreamManager", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("ストリームのエントリを通知し、カーソルと状態を更新する", async () => {
    // Arrange
    const received: bigint[] = [];
    const statuses: LogStreamStatus[] = [];
    const manager = new LogStreamManager({
      watch: (afterId, signal) => ({
        async *[Symbol.asyncIterator]() {
          expect(afterId).toBe(5n);
          yield entry(10n);
          yield entry(11n);
          await new Promise<void>((resolve) => {
            signal.addEventListener("abort", () => {
              resolve();
            });
          });
        },
      }),
      onStatus: (status) => {
        statuses.push(status);
      },
      onEntries: (entries) => {
        for (const item of entries) {
          received.push(item.id);
        }
      },
    });

    // Act
    manager.start(5n);
    await vi.waitFor(() => {
      expect(received).toEqual([10n, 11n]);
    });
    manager.dispose();

    // Assert
    expect(statuses.map((status) => status.state)).toEqual(["connecting", "live"]);
  });

  test("ストリーム開始通知で最初のログを待たずに live になる", async () => {
    // Arrange
    const statuses: LogStreamStatus[] = [];
    const manager = new LogStreamManager({
      watch: (afterId, signal, onOpen) => createHangingWatch(afterId, signal, onOpen),
      onStatus: (status) => {
        statuses.push(status);
      },
      onEntries: () => undefined,
    });

    // Act
    manager.start();
    await vi.waitFor(() => {
      expect(statuses.map((status) => status.state)).toEqual(["connecting", "live"]);
    });
    manager.dispose();

    // Assert
    expect(statuses.map((status) => status.state)).toEqual(["connecting", "live"]);
  });

  test("切断後に最終 ID から指数バックオフで再接続する", async () => {
    // Arrange
    vi.useFakeTimers();
    const calls: bigint[] = [];
    const received: bigint[] = [];
    const statuses: LogStreamStatus[] = [];
    let attempt = 0;
    const manager = new LogStreamManager({
      watch: (afterId, signal) => ({
        async *[Symbol.asyncIterator]() {
          calls.push(afterId);
          attempt += 1;
          if (attempt === 1) {
            yield entry(2n);
            throw new Error("connection reset");
          }
          if (attempt === 2) {
            yield entry(3n);
            await new Promise<void>((resolve) => {
              signal.addEventListener("abort", () => {
                resolve();
              });
            });
          }
        },
      }),
      onStatus: (status) => {
        statuses.push(status);
      },
      onEntries: (entries) => {
        for (const item of entries) {
          received.push(item.id);
        }
      },
    });

    // Act
    manager.start();
    await vi.advanceTimersByTimeAsync(0);
    const retrying = statuses.at(-1);
    await vi.advanceTimersByTimeAsync(1000);
    await vi.advanceTimersByTimeAsync(0);
    manager.dispose();

    // Assert
    expect(retrying?.state).toBe("retrying");
    expect(retrying?.retryInMs).toBe(1000);
    expect(retrying?.error).toBeInstanceOf(Error);
    expect(calls).toEqual([0n, 2n]);
    expect(received).toEqual([2n, 3n]);
  });

  test("pause はストリームを中断して idle を通知し、start でカーソルから再開する", async () => {
    // Arrange
    const calls: bigint[] = [];
    const statuses: LogStreamStatus[] = [];
    const received: bigint[] = [];
    const manager = new LogStreamManager({
      watch: (afterId, signal) => ({
        async *[Symbol.asyncIterator]() {
          calls.push(afterId);
          if (calls.length === 1) {
            yield entry(4n);
            await new Promise<void>((resolve) => {
              signal.addEventListener("abort", () => {
                resolve();
              });
            });
            return;
          }
          yield entry(5n);
          await new Promise<void>((resolve) => {
            signal.addEventListener("abort", () => {
              resolve();
            });
          });
        },
      }),
      onStatus: (status) => {
        statuses.push(status);
      },
      onEntries: (entries) => {
        for (const item of entries) {
          received.push(item.id);
        }
      },
    });

    // Act
    manager.start(1n);
    await vi.waitFor(() => {
      expect(received).toEqual([4n]);
    });
    manager.pause();
    const idleStatus = statuses.at(-1);
    manager.start();
    await vi.waitFor(() => {
      expect(received).toEqual([4n, 5n]);
    });
    manager.stop();
    const stoppedStatus = statuses.at(-1);
    manager.pause();
    manager.dispose();

    // Assert
    expect(idleStatus).toEqual({ state: "idle" });
    expect(stoppedStatus).toEqual({ state: "idle" });
    expect(calls).toEqual([1n, 4n]);
  });

  test("AbortError や Canceled は再接続しない", async () => {
    // Arrange
    let calls = 0;
    const statuses: LogStreamStatus[] = [];
    const manager = new LogStreamManager({
      watch: () => ({
        [Symbol.asyncIterator]: () => ({
          next: async () => {
            calls += 1;
            await Promise.resolve();
            if (calls === 1) {
              throw new DOMException("aborted", "AbortError");
            }
            const canceled = new Error("canceled");
            canceled.name = "ConnectError";
            throw canceled;
          },
        }),
      }),
      onStatus: (status) => {
        statuses.push(status);
      },
      onEntries: () => undefined,
    });

    // Act
    manager.start();
    await vi.waitFor(() => {
      expect(calls).toBe(1);
    });
    manager.start();
    await vi.waitFor(() => {
      expect(calls).toBe(2);
    });
    manager.dispose();

    // Assert
    expect(statuses.every((status) => status.state !== "retrying")).toBe(true);
  });

  test("stop と dispose は進行中の再接続タイマーを破棄する", async () => {
    // Arrange
    vi.useFakeTimers();
    const statuses: LogStreamStatus[] = [];
    const manager = new LogStreamManager({
      watch: () => ({
        [Symbol.asyncIterator]: () => ({
          next: async () => {
            await Promise.resolve();
            throw new Error("down");
          },
        }),
      }),
      onStatus: (status) => {
        statuses.push(status);
      },
      onEntries: () => undefined,
    });

    // Act
    manager.start();
    await vi.advanceTimersByTimeAsync(0);
    const retrying = statuses.at(-1);
    manager.stop();
    await vi.advanceTimersByTimeAsync(1000);
    manager.dispose();
    manager.dispose();

    // Assert
    expect(retrying?.state).toBe("retrying");
    expect(statuses.at(-1)).toEqual({ state: "idle" });
    expect(statuses).toHaveLength(3);

    let calls = 0;
    const pausedManager = new LogStreamManager({
      watch: () => {
        calls += 1;
        return {
          [Symbol.asyncIterator]: () => ({
            next: async () => {
              await Promise.resolve();
              throw new Error("failure");
            },
          }),
        };
      },
      onStatus: () => undefined,
      onEntries: () => undefined,
    });

    pausedManager.start();
    await vi.advanceTimersByTimeAsync(0);
    pausedManager.pause();
    pausedManager.pause();
    pausedManager.stop();
    pausedManager.dispose();
    await vi.advanceTimersByTimeAsync(1000);

    expect(calls).toBe(1);
  });

  test("dispose 後は start しても接続しない", () => {
    // Arrange
    let calls = 0;
    const manager = new LogStreamManager({
      watch: () => {
        calls += 1;
        return createHangingWatch(0n, new AbortController().signal, () => undefined);
      },
      onStatus: () => undefined,
      onEntries: () => undefined,
    });

    // Act
    manager.dispose();
    manager.start();
    manager.pause();
    manager.dispose();

    // Assert
    expect(calls).toBe(0);
  });

  test("dispose 後にストリームから届いたエントリは通知しない", async () => {
    // Arrange
    const received: bigint[] = [];
    let release!: () => void;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    let finished = false;
    const manager = new LogStreamManager({
      watch: () => ({
        async *[Symbol.asyncIterator]() {
          try {
            yield entry(1n);
            await gate;
            yield entry(2n);
          } finally {
            finished = true;
          }
        },
      }),
      onStatus: () => undefined,
      onEntries: (entries) => {
        for (const item of entries) {
          received.push(item.id);
        }
      },
    });

    // Act
    manager.start();
    await vi.waitFor(() => {
      expect(received).toEqual([1n]);
    });
    manager.dispose();
    release();
    await vi.waitFor(() => {
      expect(finished).toBe(true);
    });

    // Assert
    expect(received).toEqual([1n]);
  });
});
