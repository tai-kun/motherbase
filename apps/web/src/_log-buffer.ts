import type { LogEntry } from "@motherbase/api";

import type { LabelInfo } from "./_labels.js";

export const LOG_BUFFER_LIMIT = 500;
export const DEFAULT_RETRY_BASE_MS = 1000;
export const DEFAULT_RETRY_MAX_MS = 30_000;

/** ログエントリを ID 順に統合し、上限件数を超えた分を古い順から破棄します。 */
export function mergeLogEntries(
  existing: readonly LogEntry[],
  incoming: readonly LogEntry[],
  limit = LOG_BUFFER_LIMIT,
): LogEntry[] {
  if (incoming.length === 0) {
    return existing.length > limit ? existing.slice(existing.length - limit) : [...existing];
  }
  const byId = new Map<string, LogEntry>();
  for (const entry of existing) {
    byId.set(entry.id.toString(), entry);
  }
  for (const entry of incoming) {
    byId.set(entry.id.toString(), entry);
  }
  const merged = [...byId.values()].sort((left, right) => {
    if (left.id < right.id) {
      return -1;
    }
    if (left.id > right.id) {
      return 1;
    }

    return 0;
  });
  if (merged.length > limit) {
    return merged.slice(merged.length - limit);
  }

  return merged;
}

/** ログエントリ一覧のうち最大の ID を返します。空の場合は fallback を返します。 */
export function maxLogId(entries: readonly LogEntry[], fallback = 0n): bigint {
  let max = fallback;
  for (const entry of entries) {
    if (entry.id > max) {
      max = entry.id;
    }
  }

  return max;
}

/** ライブ受信ログが検索クエリに一致するか判定します。 */
export function matchesLogQuery(entry: LogEntry, query: string): boolean {
  const needle = query.trim().toLowerCase();
  if (needle === "") {
    return true;
  }
  const haystack = [entry.message, entry.source, entry.workload, entry.level, entry.attrsJson]
    .join("\n")
    .toLowerCase();

  return haystack.includes(needle);
}

/** 属性 JSON を展開表示用に整形します。空・null・空オブジェクトの場合は空文字を返します。 */
export function formatAttrsJson(raw: string): string {
  const trimmed = raw.trim();
  if (trimmed === "" || trimmed === "null" || trimmed === "{}") {
    return "";
  }
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (parsed === null || (typeof parsed === "object" && Object.keys(parsed).length === 0)) {
      return "";
    }

    return JSON.stringify(parsed, null, 2);
  } catch {
    return trimmed;
  }
}

/** 再接続の待機時間を指数バックオフで計算します。 */
export function reconnectDelay(
  attempt: number,
  baseMs = DEFAULT_RETRY_BASE_MS,
  maxMs = DEFAULT_RETRY_MAX_MS,
): number {
  const safeAttempt = Math.max(0, Math.floor(attempt));

  return Math.min(maxMs, baseMs * 2 ** Math.min(safeAttempt, 30));
}

export type LogStreamState = "idle" | "connecting" | "live" | "retrying";

export interface LogStreamStatus {
  readonly state: LogStreamState;
  readonly retryInMs?: number;
  readonly error?: unknown;
}

export type LiveMode = "off" | "streaming" | "paused";

/** ライブ追尾のモードと接続状態から表示用のラベルを生成します。 */
export function liveStatusLabel(mode: LiveMode, status: LogStreamStatus): LabelInfo {
  if (mode === "off") {
    return {
      tone: "neutral",
      label: "ライブ停止中",
    };
  }
  if (mode === "paused") {
    return {
      tone: "warning",
      label: "一時停止中",
    };
  }
  if (status.state === "live") {
    return {
      tone: "success",
      label: "ライブ接続中",
    };
  }
  if (status.state === "retrying") {
    const seconds = Math.ceil((status.retryInMs ?? 0) / 1000);

    return {
      tone: "warning",
      label: `再接続待ち (${seconds.toString()} 秒)`,
    };
  }

  return {
    tone: "info",
    label: "接続中…",
  };
}

export interface LogStreamManagerOptions {
  /** 指定した afterId 以降のログを配信するストリームを開きます。 */
  readonly watch: (
    afterId: bigint,
    signal: AbortSignal,
    onOpen: () => void,
  ) => AsyncIterable<LogEntry>;
  /** 受信したエントリを通知します。 */
  readonly onEntries: (entries: readonly LogEntry[]) => void;
  /** 接続状態の変化を通知します。 */
  readonly onStatus: (status: LogStreamStatus) => void;
}

function isAbortLike(error: unknown, signal: AbortSignal): boolean {
  if (signal.aborted) {
    return true;
  }
  if (!(error instanceof Error)) {
    return false;
  }

  return (
    error.name === "AbortError" ||
    (error.name === "ConnectError" && error.message.includes("canceled"))
  );
}

/** サーバーストリーミングのログ接続を管理し、切断時は最後の ID から再接続します。 */
export class LogStreamManager {
  private readonly options: LogStreamManagerOptions;
  private cursor = 0n;
  private attempt = 0;
  private active = false;
  private disposed = false;
  private controller: AbortController | undefined;
  private retryTimer: ReturnType<typeof setTimeout> | undefined;
  private retryResolve: (() => void) | undefined;
  private runId = 0;

  constructor(options: LogStreamManagerOptions) {
    this.options = options;
  }

  /** ストリームを開始（またはカーソルを更新して再開）します。 */
  start(afterId?: bigint): void {
    if (this.disposed) {
      return;
    }
    if (afterId !== undefined) {
      this.cursor = afterId;
    }
    this.stopInternal();
    this.active = true;
    this.attempt = 0;
    const runId = this.runId;
    void this.run(runId);
  }

  /** 接続を一時停止します。カーソルは保持され、再開時に再利用されます。 */
  pause(): void {
    if (this.disposed) {
      return;
    }
    this.active = false;
    this.stopInternal();
    this.options.onStatus({ state: "idle" });
  }

  /** 接続を停止して初期状態に戻します。 */
  stop(): void {
    this.active = false;
    this.stopInternal();
    if (!this.disposed) {
      this.options.onStatus({ state: "idle" });
    }
  }

  /** 管理オブジェクトを破棄し、進行中の接続とタイマーをすべて停止します。 */
  dispose(): void {
    if (this.disposed) {
      return;
    }
    this.active = false;
    this.disposed = true;
    this.stopInternal();
  }

  private stopInternal(): void {
    this.runId += 1;
    this.controller?.abort();
    this.controller = undefined;
    if (this.retryTimer !== undefined) {
      clearTimeout(this.retryTimer);
      this.retryTimer = undefined;
    }
    this.retryResolve?.();
    this.retryResolve = undefined;
  }

  private waitForRetry(delayMs: number): Promise<void> {
    return new Promise((resolve) => {
      this.retryResolve = resolve;
      this.retryTimer = setTimeout(() => {
        this.retryTimer = undefined;
        this.retryResolve = undefined;
        resolve();
      }, delayMs);
    });
  }

  private async run(runId: number): Promise<void> {
    const isCurrent = (): boolean => this.active && !this.disposed && runId === this.runId;
    while (isCurrent()) {
      const controller = new AbortController();
      this.controller = controller;
      this.options.onStatus({ state: "connecting" });
      let failure: unknown;
      let emittedLive = false;
      const markLive = (): void => {
        if (emittedLive || !isCurrent() || controller.signal.aborted) {
          return;
        }
        emittedLive = true;
        this.options.onStatus({ state: "live" });
      };
      try {
        const stream = this.options.watch(this.cursor, controller.signal, markLive);
        for await (const entry of stream) {
          if (!isCurrent() || controller.signal.aborted) {
            break;
          }
          if (entry.id > this.cursor) {
            this.cursor = entry.id;
          }
          this.attempt = 0;
          markLive();
          if (!isCurrent() || controller.signal.aborted) {
            break;
          }
          this.options.onEntries([entry]);
        }
      } catch (error) {
        if (!isCurrent() || isAbortLike(error, controller.signal)) {
          return;
        }
        failure = error;
      }
      if (!isCurrent()) {
        return;
      }
      const delayMs = reconnectDelay(this.attempt);
      this.attempt += 1;
      this.options.onStatus({
        error: failure,
        state: "retrying",
        retryInMs: delayMs,
      });
      await this.waitForRetry(delayMs);
    }
  }
}
