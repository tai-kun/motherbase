import type { LogEntry, MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { createHotkey } from "@tanstack/solid-hotkeys";
import type { Debouncer } from "@tanstack/solid-pacer/debouncer";
import { useQuery } from "@tanstack/solid-query";
import type { VirtualItem } from "@tanstack/solid-virtual";
import {
  For,
  Show,
  flush,
  untrack,
  onSettled,
  createMemo,
  createEffect,
  createSignal,
} from "solid-js";

import { describeError } from "../_errors.js";
import { formatTimestamp } from "../_format.js";
import { logLevelInfo } from "../_labels.js";
import {
  maxLogId,
  formatAttrsJson,
  liveStatusLabel,
  matchesLogQuery,
  mergeLogEntries,
  LOG_BUFFER_LIMIT,
  LogStreamManager,
} from "../_log-buffer.js";
import type { LiveMode, LogStreamStatus } from "../_log-buffer.js";
import { createDebouncedSignal } from "../_pacer.js";
import {
  queryDataOrNull,
  LOGS_HISTORY_LIMIT,
  workloadsQueryOptions,
  logsHistoryQueryOptions,
} from "../_queries.js";
import type { LogsHistoryFilters } from "../_queries.js";
import { measureElement, createVirtualizer, observeElementRect } from "../_virtual.js";
import {
  Badge,
  Input,
  Banner,
  Button,
  Select,
  EmptyState,
  LoadingState,
} from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./logs-page.module.css";

export interface LogsPageProps {
  readonly clients: MotherbaseClients;
}

const LOG_ROW_ESTIMATE_SIZE = 84;
const LOG_LIST_VIEWPORT_HEIGHT = 560;

const LEVEL_FILTER_OPTIONS = [
  {
    label: "すべて",
    value: "",
  },
  {
    label: "DEBUG",
    value: "debug",
  },
  {
    label: "INFO",
    value: "info",
  },
  {
    label: "WARN",
    value: "warn",
  },
  {
    label: "ERROR",
    value: "error",
  },
  {
    label: "FATAL",
    value: "fatal",
  },
] as const;

/** 構造化ログの検索・ライブ追尾を行う画面です。 */
export function LogsPage(props: LogsPageProps): JSX.Element {
  const workloadsQuery = useQuery(() => workloadsQueryOptions(props.clients));
  const workloadOptions = createMemo(() => {
    const workloads = queryDataOrNull(workloadsQuery);

    return workloads === null ? [] : workloads.map((workload) => workload.name);
  });
  const workloadFilterOptions = createMemo(() => [
    {
      label: "すべて",
      value: "",
    },
    ...workloadOptions().map((name) => ({
      label: name,
      value: name,
    })),
  ]);
  const [workloadInput, setWorkloadInput] = createSignal("");
  const [levelInput, setLevelInput] = createSignal("");
  const [queryInput, setQueryInput] = createSignal("");
  const [debouncedQuery, setDebouncedQuery, queryDebouncer]: readonly [
    () => string,
    (value: string) => void,
    Debouncer<(value: string) => void>,
  ] = createDebouncedSignal("", {
    wait: 250,
  });

  const [appliedWorkload, setAppliedWorkload] = createSignal("");
  const [appliedLevel, setAppliedLevel] = createSignal("");
  const [appliedQuery, setAppliedQuery] = createSignal("");

  const [entries, setEntries] = createSignal<LogEntry[]>([]);
  const [lastSeenId, setLastSeenId] = createSignal(0n);
  const [historyLoading, setHistoryLoading] = createSignal(true);
  const [historyError, setHistoryError] = createSignal<string | null>(null);

  const [liveMode, setLiveMode] = createSignal<LiveMode>("off");
  const [liveBusy, setLiveBusy] = createSignal(false);
  const [streamStatus, setStreamStatus] = createSignal<LogStreamStatus>({ state: "idle" });
  const [expandedIds, setExpandedIds] = createSignal<ReadonlySet<string>>(new Set<string>());
  const [historyRequestSeq, setHistoryRequestSeq] = createSignal(0);

  const [pendingHistoryFilters, setPendingHistoryFilters] = createSignal<LogsHistoryFilters>({
    level: "",
    query: "",
    workload: "",
  });
  const historyQuery = useQuery(() =>
    logsHistoryQueryOptions(props.clients, historyRequestSeq(), pendingHistoryFilters()),
  );

  const manager = new LogStreamManager({
    watch: (afterId, signal, onOpen) =>
      props.clients.logs.watchLogs(
        {
          level: appliedLevel(),
          afterId,
          workload: appliedWorkload(),
        },
        {
          signal,
          onHeader: () => {
            onOpen();
          },
        },
      ),
    onStatus: (status) => {
      setStreamStatus(status);
    },
    onEntries: (received) => {
      setEntries((previous) => mergeLogEntries(previous, received, LOG_BUFFER_LIMIT));
      setLastSeenId((previous) => maxLogId(received, previous));
    },
  });

  let syncedToken = -1;
  let syncedUpdatedAt = -1;
  let handledErrorAt = -1;
  const [pendingHistory, setPendingHistory] = createSignal<{
    readonly token: number;
    readonly resolve: () => void;
  } | null>(null);
  const finishHistory = (token: number): void => {
    const current = pendingHistory();
    if (current?.token === token) {
      setPendingHistory(null);
      current.resolve();
    }
  };

  createEffect(
    () => {
      const token = historyRequestSeq();
      if (historyQuery.isError) {
        return {
          kind: "error" as const,
          token,
          errorUpdatedAt: historyQuery.errorUpdatedAt,
        };
      }
      if (historyQuery.isSuccess) {
        return {
          kind: "success" as const,
          token,
          dataUpdatedAt: historyQuery.dataUpdatedAt,
        };
      }

      return null;
    },
    (result) => {
      if (result === null) {
        return;
      }
      if (result.kind === "error") {
        if (result.errorUpdatedAt === handledErrorAt) {
          return;
        }
        handledErrorAt = result.errorUpdatedAt;
        const filters = untrack(() => pendingHistoryFilters());
        setAppliedWorkload(filters.workload);
        setAppliedLevel(filters.level);
        setAppliedQuery(filters.query);
        const error = untrack(() => historyQuery.error);
        setHistoryError(describeError(error));
        setHistoryLoading(false);
        finishHistory(result.token);
        return;
      }
      // refetchOnMount の再取得は同一トークン (queryKey) のまま再解決されるため、
      // dataUpdatedAt も含めて重複判定しないと再取得結果が握り潰される。
      if (syncedToken === result.token && syncedUpdatedAt === result.dataUpdatedAt) {
        return;
      }
      untrack(() => {
        const payload = historyQuery.data;
        if (payload.requestId !== result.token) {
          return;
        }
        const resync = syncedToken === result.token;
        syncedToken = result.token;
        syncedUpdatedAt = result.dataUpdatedAt;
        const received = payload.entries.map((entry) => ({ ...entry }));
        setAppliedWorkload(payload.filters.workload);
        setAppliedLevel(payload.filters.level);
        setAppliedQuery(payload.filters.query);
        if (resync) {
          setEntries((previous) => mergeLogEntries(previous, received, LOG_BUFFER_LIMIT));
          setLastSeenId((previous) => maxLogId(received, previous));
        } else {
          setEntries(received);
          setLastSeenId(maxLogId(received, 0n));
        }
        setHistoryLoading(false);
        setHistoryError(null);
        finishHistory(result.token);
      });
    },
  );

  const applyQueryInput = (value: string): void => {
    setQueryInput(value);
    setDebouncedQuery(value);
  };

  const readDebouncedQuery = (): string => {
    queryDebouncer.flush();
    flush();

    return debouncedQuery().trim();
  };

  const loadHistory = async (): Promise<void> => {
    const workload = workloadInput();
    const level = levelInput();
    const query = readDebouncedQuery();
    const token = historyRequestSeq() + 1;
    setPendingHistoryFilters({
      level,
      query,
      workload,
    });
    setHistoryRequestSeq(token);
    setHistoryLoading(true);
    setHistoryError(null);
    setExpandedIds(new Set<string>());
    const previous = pendingHistory();
    if (previous !== null) {
      setPendingHistory(null);
      previous.resolve();
    }
    await new Promise<void>((resolve) => {
      setPendingHistory({
        token,
        resolve,
      });
    });
  };

  onSettled(() => () => {
    manager.dispose();
  });

  const stopLive = (): void => {
    manager.stop();
    setLiveMode("off");
    setStreamStatus({ state: "idle" });
  };

  const startLive = (): void => {
    manager.start(lastSeenId());
    setLiveMode("streaming");
  };

  const handleApplyFilters = (): void => {
    if (liveMode() !== "off") {
      stopLive();
    }
    void loadHistory();
  };

  const handleToggleLive = async (): Promise<void> => {
    if (liveBusy()) {
      return;
    }
    if (liveMode() !== "off") {
      stopLive();

      return;
    }
    setLiveBusy(true);
    try {
      const workload = workloadInput();
      const level = levelInput();
      const query = readDebouncedQuery();
      const changed =
        workload !== appliedWorkload() || level !== appliedLevel() || query !== appliedQuery();
      if (changed) {
        await loadHistory();
      }
      startLive();
    } finally {
      setLiveBusy(false);
    }
  };

  const handlePauseResume = (): void => {
    if (liveMode() === "streaming") {
      manager.pause();
      setLiveMode("paused");
    } else if (liveMode() === "paused") {
      manager.start(lastSeenId());
      setLiveMode("streaming");
    }
  };

  const visibleEntries = createMemo(() => {
    const query = (historyLoading() ? appliedQuery() : debouncedQuery().trim()).trim();
    if (query === "") {
      return entries();
    }

    return entries().filter((entry) => matchesLogQuery(entry, query));
  });

  const [logListElement, setLogListElement] = createSignal<HTMLOListElement | null>(null);
  const virtualizer = createVirtualizer<HTMLOListElement, HTMLLIElement, string>({
    get count() {
      return visibleEntries().length;
    },
    getScrollElement: () => logListElement(),
    estimateSize: () => LOG_ROW_ESTIMATE_SIZE,
    overscan: 8,
    getItemKey: (index) => visibleEntries()[index]?.id.toString() ?? index.toString(),
    observeElementRect: (instance, callback) =>
      observeElementRect(instance, (rect) =>
        callback(
          rect.height > 0
            ? rect
            : {
                ...rect,
                height: LOG_LIST_VIEWPORT_HEIGHT,
              },
        ),
      ),
    measureElement: (element, entry, instance) => {
      const size = measureElement(element, entry, instance);

      return size > 0 ? size : LOG_ROW_ESTIMATE_SIZE;
    },
  });

  createHotkey(
    "/",
    () => {
      document.getElementById("log-query")?.focus();
    },
    {
      target: window,
      ignoreInputs: true,
    },
  );

  const statusInfo = createMemo(() => liveStatusLabel(liveMode(), streamStatus()));

  const toggleAttrs = (id: string): void => {
    setExpandedIds((previous) => {
      const next = new Set(previous);
      if (next.has(id)) {
        next.delete(id);
      } else {
        next.add(id);
      }

      return next;
    });
  };

  const retrySeconds = (): number => Math.ceil((streamStatus().retryInMs ?? 0) / 1000);

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>ログ</h1>
          <p class={shared["pageDescription"]}>
            構造化ログを条件で検索し、ライブ追尾で新しいログを確認します。自動再接続は最後に受信した
            ID から再開します。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <Badge tone={statusInfo().tone}>{statusInfo().label}</Badge>
        </div>
      </header>

      <section class={shared["card"]} aria-labelledby="log-filters-heading">
        <div class={shared["cardHeader"]}>
          <div>
            <h2 id="log-filters-heading" class={shared["cardTitle"]}>
              フィルターとライブ追尾
            </h2>
            <p class={shared["cardSubtitle"]}>
              履歴は最大 {LOGS_HISTORY_LIMIT} 件、ライブバッファーは最大 {LOG_BUFFER_LIMIT}{" "}
              件を保持します。
            </p>
          </div>
        </div>
        <div class={shared["cardBody"]}>
          <div class={shared["toolbar"]}>
            <Select
              id="log-workload"
              label="ワークロード"
              value={workloadInput()}
              options={workloadFilterOptions()}
              onValueChange={setWorkloadInput}
            />
            <Select
              id="log-level"
              label="レベル"
              value={levelInput()}
              options={LEVEL_FILTER_OPTIONS}
              onValueChange={setLevelInput}
            />
            <Input
              id="log-query"
              name="query"
              type="search"
              label="検索クエリ"
              value={queryInput()}
              placeholder="メッセージや属性を検索"
              onValueChange={applyQueryInput}
              aria-keyshortcuts="/"
            />
            <div class={styles["actions"]}>
              <Button disabled={historyLoading()} onClick={() => handleApplyFilters()}>
                {historyLoading() ? "取得中…" : "履歴を取得"}
              </Button>
              <Button
                variant="primary"
                disabled={liveBusy()}
                onClick={() => void handleToggleLive()}
              >
                {liveMode() === "off" ? "ライブ開始" : "ライブ停止"}
              </Button>
              <Button disabled={liveMode() === "off"} onClick={() => handlePauseResume()}>
                {liveMode() === "paused" ? "再開" : "一時停止"}
              </Button>
            </div>
          </div>
          <Show when={streamStatus().state === "retrying" && liveMode() === "streaming"}>
            <Banner tone="warning">
              ライブ接続が切断されました。{retrySeconds()} 秒後に最後のログ ID（#
              {lastSeenId().toString()}）から再接続します。
              <Show when={streamStatus().error}>
                {(caught) => <span> {describeError(caught())}</span>}
              </Show>
            </Banner>
          </Show>
          <Show when={historyError()}>
            <Banner tone="error" onDismiss={() => setHistoryError(null)}>
              {historyError()}
            </Banner>
          </Show>
        </div>
      </section>

      <section class={shared["card"]} aria-labelledby="log-list-heading">
        <div class={shared["cardHeader"]}>
          <div>
            <h2 id="log-list-heading" class={shared["cardTitle"]}>
              ログ一覧
            </h2>
            <p class={shared["cardSubtitle"]}>
              {visibleEntries().length} / {entries().length} 件を表示（最終受信 ID: #
              {lastSeenId().toString()}）
            </p>
          </div>
          <Button
            size="small"
            disabled={entries().length === 0}
            onClick={() => {
              setEntries([]);
              setExpandedIds(new Set<string>());
            }}
          >
            バッファーをクリア
          </Button>
        </div>
        <div class={[shared["cardBody"], shared["cardBodyFlush"]]}>
          <Show when={historyLoading() && entries().length === 0}>
            <LoadingState label="ログを取得しています…" />
          </Show>
          <Show when={!historyLoading() && entries().length === 0}>
            <div class={styles["emptyWrap"]}>
              <EmptyState
                title="ログがありません"
                description={
                  <p>
                    条件に一致するログがありません。フィルターを変更して履歴を取得するか、ライブ追尾を開始してください。
                  </p>
                }
              />
            </div>
          </Show>
          <Show when={visibleEntries().length === 0 && entries().length > 0}>
            <div class={styles["emptyWrap"]}>
              <EmptyState
                title="一致するログがありません"
                description={<p>検索クエリに一致するログがありません。</p>}
              />
            </div>
          </Show>
          <Show when={visibleEntries().length > 0}>
            <ol
              ref={setLogListElement}
              class={styles["logList"]}
              style={{
                height: `${virtualizer.getTotalSize()}px`,
                "--log-list-height": `${virtualizer.getTotalSize()}px`,
              }}
            >
              <For each={virtualizer.getVirtualItems()}>
                {(virtualRow: VirtualItem<string>) => {
                  const entry = () => visibleEntries()[virtualRow.index];

                  return (
                    <Show when={entry()}>
                      {(current) => {
                        const entryId = () => current().id.toString();
                        const attrs = () => formatAttrsJson(current().attrsJson);
                        const levelInfo = () => logLevelInfo(current().level);
                        const isExpanded = () => expandedIds().has(entryId());

                        return (
                          <li
                            ref={(node) => virtualizer.measureElement(node)}
                            class={styles["logRow"]}
                            style={{
                              top: "0",
                              left: "0",
                              width: "100%",
                              position: "absolute",
                              transform: `translateY(${virtualRow.start}px)`,
                            }}
                            data-index={virtualRow.index}
                          >
                            <div class={styles["logMeta"]}>
                              <time class={styles["logTime"]} datetime={current().timestamp}>
                                {formatTimestamp(current().timestamp)}
                              </time>
                              <Badge tone={levelInfo().tone}>{levelInfo().label}</Badge>
                              <span class={styles["logTag"]} title="ワークロード">
                                {current().workload || "—"}
                              </span>
                              <span class={styles["logTag"]} title="ソース">
                                {current().source || "—"}
                              </span>
                              <span class={styles["logId"]}>#{entryId()}</span>
                              <Show when={attrs() !== ""}>
                                <Button
                                  class={styles["attrsToggle"]}
                                  variant="plain"
                                  onClick={() => toggleAttrs(entryId())}
                                  aria-expanded={isExpanded() ? "true" : "false"}
                                >
                                  {isExpanded() ? "属性を隠す" : "属性を表示"}
                                </Button>
                              </Show>
                            </div>
                            <p class={styles["logMessage"]}>{current().message}</p>
                            <Show when={attrs() !== "" && isExpanded()}>
                              <pre class={styles["attrs"]}>{attrs()}</pre>
                            </Show>
                          </li>
                        );
                      }}
                    </Show>
                  );
                }}
              </For>
            </ol>
          </Show>
        </div>
      </section>
    </div>
  );
}
