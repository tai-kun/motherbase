import type {
  HostMetrics,
  ConfigRevision,
  WorkloadStatus,
  MotherbaseClients,
} from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { For, Show, onSettled, createMemo, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import {
  percentOf,
  formatLoad,
  formatBytes,
  shortDigest,
  formatUptime,
  formatPercent,
  formatTimestamp,
} from "../_format.js";
import { runtimeLabel, visibilityLabel, workloadStatusInfo } from "../_labels.js";
import { appendHistory, sparklinePoints, sparklineAreaPoints } from "../_metrics.js";
import { routeToHash } from "../_routing.js";
import { summarizeWorkloads, workloadStatusLabel } from "../_workloads.js";
import { Badge, Banner, EmptyState, ErrorState, LoadingState } from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./overview.module.css";

export interface OverviewPageProps {
  readonly clients: MotherbaseClients;
}

interface ProgressBarProps {
  readonly label: string;
  readonly percent: number;
  readonly detail: string;
}

function ProgressBar(props: ProgressBarProps): JSX.Element {
  return (
    <div class={styles["progressGroup"]}>
      <div class={styles["progressHeader"]}>
        <span>{props.label}</span>
        <span class={styles["progressDetail"]}>{props.detail}</span>
      </div>
      <div
        role="progressbar"
        class={styles["progressTrack"]}
        aria-label={props.label}
        aria-valuemax={100}
        aria-valuemin={0}
        aria-valuenow={Math.round(props.percent)}
      >
        <div
          class={[
            styles["progressFill"],
            props.percent >= 90
              ? styles["progressDanger"]
              : props.percent >= 75
                ? styles["progressWarn"]
                : undefined,
          ]}
          style={{ width: `${props.percent.toFixed(1)}%` }}
        />
      </div>
    </div>
  );
}

/** ホスト状態・ワークロード概要・設定リビジョンを表示します。 */
export function OverviewPage(props: OverviewPageProps): JSX.Element {
  const [metrics, setMetrics] = createSignal<HostMetrics | null>(null);
  const [history, setHistory] = createSignal<number[]>([]);
  const [metricsError, setMetricsError] = createSignal<string | null>(null);

  const [workloads, setWorkloads] = createSignal<WorkloadStatus[] | null>(null);
  const [workloadsError, setWorkloadsError] = createSignal<string | null>(null);
  const [workloadsLoading, setWorkloadsLoading] = createSignal(true);

  const [config, setConfig] = createSignal<ConfigRevision | null>(null);
  const [configError, setConfigError] = createSignal<string | null>(null);
  const [configLoading, setConfigLoading] = createSignal(true);

  const [refreshing, setRefreshing] = createSignal(false);

  const fetchMetrics = async (): Promise<void> => {
    try {
      const response = await props.clients.host.getHostMetrics({});
      setMetricsError(null);
      const nextMetrics = response.metrics;
      if (nextMetrics === undefined) {
        setMetricsError("ホストメトリクスを取得できませんでした。");

        return;
      }
      setMetrics(nextMetrics);
      setHistory((previous) => appendHistory(previous, nextMetrics.cpuPercent));
    } catch (error) {
      setMetricsError(describeError(error));
    }
  };

  const fetchWorkloads = async (): Promise<void> => {
    setWorkloadsLoading(true);
    try {
      const response = await props.clients.workloads.listWorkloads({});
      setWorkloads(response.workloads);
      setWorkloadsError(null);
    } catch (error) {
      setWorkloadsError(describeError(error));
    } finally {
      setWorkloadsLoading(false);
    }
  };

  const fetchConfig = async (): Promise<void> => {
    setConfigLoading(true);
    try {
      const response = await props.clients.config.getConfig({});
      setConfig(response.config ?? null);
      setConfigError(null);
    } catch (error) {
      setConfigError(describeError(error));
    } finally {
      setConfigLoading(false);
    }
  };

  onSettled(() => {
    let disposed = false;
    const poll = async (): Promise<void> => {
      if (disposed) {
        return;
      }
      await fetchMetrics();
    };
    void poll();
    const interval = setInterval(() => {
      void poll();
    }, 3000);
    void fetchWorkloads();
    void fetchConfig();

    return () => {
      disposed = true;
      clearInterval(interval);
    };
  });

  const handleRefresh = async (): Promise<void> => {
    setRefreshing(true);
    await Promise.all([fetchMetrics(), fetchWorkloads(), fetchConfig()]);
    setRefreshing(false);
  };

  const cpuPercent = createMemo(() => metrics()?.cpuPercent ?? 0);
  const memoryPercent = createMemo(() => {
    const current = metrics();

    return current === null ? 0 : percentOf(current.memoryUsedBytes, current.memoryTotalBytes);
  });
  const diskPercent = createMemo(() => {
    const current = metrics();

    return current === null ? 0 : percentOf(current.diskUsedBytes, current.diskTotalBytes);
  });
  const workloadSummaries = createMemo(() => summarizeWorkloads(workloads() ?? []));
  const linePoints = createMemo(() => sparklinePoints(history()));
  const areaPoints = createMemo(() => sparklineAreaPoints(history()));

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>概要</h1>
          <p class={shared["pageDescription"]}>
            ホストの状態と MotherBase の現在の構成を確認します。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <button
            type="button"
            class={[shared["button"], shared["buttonPrimary"]]}
            disabled={refreshing()}
            onClick={() => void handleRefresh()}
          >
            {refreshing() ? "更新中…" : "すべて更新"}
          </button>
        </div>
      </header>

      <Show when={metricsError()}>
        <Banner tone={metrics() === null ? "error" : "warning"}>{metricsError()}</Banner>
      </Show>

      <section class={shared["card"]} aria-labelledby="host-heading">
        <div class={shared["cardHeader"]}>
          <div>
            <h2 id="host-heading" class={shared["cardTitle"]}>
              ホスト
            </h2>
            <p class={styles["hostMeta"]}>
              <Show when={metrics()} fallback="メトリクスを取得しています">
                {(current) => (
                  <>
                    <span class={styles["hostName"]}>{current().hostname || "ホスト名不明"}</span>
                    <span aria-hidden="true">・</span>
                    <span>稼働時間 {formatUptime(current().uptimeSeconds)}</span>
                    <span aria-hidden="true">・</span>
                    <span>CPU {current().cpuCount} コア</span>
                    <span aria-hidden="true">・</span>
                    <span>{formatTimestamp(current().collectedAt)} 更新</span>
                  </>
                )}
              </Show>
            </p>
          </div>
          <Show when={metrics()}>
            <span class={styles["liveIndicator"]}>
              <span class={styles["liveDot"]} aria-hidden="true" />3 秒ごとに更新
            </span>
          </Show>
        </div>
        <div class={shared["cardBody"]}>
          <Show
            when={metricsError() && metrics() === null}
            fallback={
              <Show
                when={metrics()}
                fallback={<LoadingState label="ホストメトリクスを取得しています…" />}
              >
                {(current) => (
                  <div class={styles["hostGrid"]}>
                    <div class={styles["cpuCard"]}>
                      <div class={styles["cpuHeader"]}>
                        <div>
                          <p class={styles["metricLabel"]}>CPU 使用率</p>
                          <p class={styles["cpuValue"]}>{formatPercent(cpuPercent())}</p>
                        </div>
                        <span class={styles["cpuCores"]}>{current().cpuCount} コア</span>
                      </div>
                      <ProgressBar
                        label="CPU 使用率"
                        detail={`${current().cpuCount} コア`}
                        percent={cpuPercent()}
                      />
                      <div class={styles["sparklineWrap"]}>
                        <svg
                          role="img"
                          class={styles["sparkline"]}
                          viewBox="0 0 240 56"
                          preserveAspectRatio="none"
                          aria-label="CPU 使用率の推移"
                        >
                          <polygon class={styles["sparkArea"]} points={areaPoints()} />
                          <polyline class={styles["sparkLine"]} points={linePoints()} />
                        </svg>
                        <span class={styles["sparkCaption"]}>直近 {history().length} サンプル</span>
                      </div>
                    </div>
                    <div class={styles["metricColumn"]}>
                      <div class={styles["metricBlock"]}>
                        <p class={styles["metricLabel"]}>メモリ</p>
                        <p class={styles["metricValue"]}>
                          {formatBytes(current().memoryUsedBytes)}{" "}
                          <span class={styles["metricTotal"]}>
                            / {formatBytes(current().memoryTotalBytes)}
                          </span>
                        </p>
                        <ProgressBar
                          label="メモリ使用率"
                          detail={formatPercent(memoryPercent())}
                          percent={memoryPercent()}
                        />
                      </div>
                      <div class={styles["metricBlock"]}>
                        <p class={styles["metricLabel"]}>ディスク</p>
                        <p class={styles["metricValue"]}>
                          {formatBytes(current().diskUsedBytes)}{" "}
                          <span class={styles["metricTotal"]}>
                            / {formatBytes(current().diskTotalBytes)}
                          </span>
                        </p>
                        <ProgressBar
                          label="ディスク使用率"
                          detail={formatPercent(diskPercent())}
                          percent={diskPercent()}
                        />
                      </div>
                    </div>
                    <div class={styles["loadCard"]}>
                      <p class={styles["metricLabel"]}>ロードアベレージ</p>
                      <div class={styles["loadGrid"]}>
                        <div>
                          <span class={styles["loadValue"]}>{formatLoad(current().load1)}</span>
                          <span class={styles["loadLabel"]}>1 分</span>
                        </div>
                        <div>
                          <span class={styles["loadValue"]}>{formatLoad(current().load5)}</span>
                          <span class={styles["loadLabel"]}>5 分</span>
                        </div>
                        <div>
                          <span class={styles["loadValue"]}>{formatLoad(current().load15)}</span>
                          <span class={styles["loadLabel"]}>15 分</span>
                        </div>
                      </div>
                    </div>
                  </div>
                )}
              </Show>
            }
          >
            <ErrorState message={metricsError() ?? ""} onRetry={() => void fetchMetrics()} />
          </Show>
        </div>
      </section>

      <div class={shared["gridTwo"]}>
        <section class={shared["card"]} aria-labelledby="workloads-heading">
          <div class={shared["cardHeader"]}>
            <div>
              <h2 id="workloads-heading" class={shared["cardTitle"]}>
                ワークロード
              </h2>
              <p class={shared["cardSubtitle"]}>状態別の件数と配備状況</p>
            </div>
            <button
              type="button"
              class={[shared["button"], shared["buttonSmall"]]}
              disabled={workloadsLoading()}
              onClick={() => void fetchWorkloads()}
            >
              再読み込み
            </button>
          </div>
          <div class={shared["cardBody"]}>
            <Show when={workloadsError()}>
              <ErrorState message={workloadsError() ?? ""} onRetry={() => void fetchWorkloads()} />
            </Show>
            <Show when={workloads()}>
              {(items) => (
                <Show
                  when={items().length > 0}
                  fallback={
                    <EmptyState
                      title="ワークロードはまだありません"
                      description={
                        <p>
                          設定にワークロードを追加し、
                          <code class={shared["inlineCode"]}>mb push</code>{" "}
                          で配信するとここに表示されます。
                        </p>
                      }
                    />
                  }
                >
                  <div class={styles["summaryGrid"]}>
                    <For each={workloadSummaries()}>
                      {(summary) => (
                        <div class={styles["summaryCard"]}>
                          <span class={styles["summaryLabel"]}>{summary.label}</span>
                          <span class={styles["summaryCount"]}>{summary.count}</span>
                        </div>
                      )}
                    </For>
                  </div>
                  <ul class={styles["workloadList"]}>
                    <For each={items()}>
                      {(workload) => (
                        <li class={styles["workloadRow"]}>
                          <div class={styles["workloadIdentity"]}>
                            <span class={styles["workloadName"]}>{workload.name}</span>
                            <span class={styles["workloadTags"]}>
                              {runtimeLabel(workload.runtime)}・
                              {visibilityLabel(workload.visibility)}
                            </span>
                          </div>
                          <Badge tone={workloadStatusInfo(workload.status).tone}>
                            {workloadStatusLabel(workload.status)}
                          </Badge>
                        </li>
                      )}
                    </For>
                  </ul>
                </Show>
              )}
            </Show>
            <Show when={workloads() === null && workloadsError() === null}>
              <LoadingState label="ワークロードを取得しています…" />
            </Show>
          </div>
        </section>

        <section class={shared["card"]} aria-labelledby="config-heading">
          <div class={shared["cardHeader"]}>
            <div>
              <h2 id="config-heading" class={shared["cardTitle"]}>
                設定リビジョン
              </h2>
              <p class={shared["cardSubtitle"]}>現在配信されている設定</p>
            </div>
            <button
              type="button"
              class={[shared["button"], shared["buttonSmall"]]}
              onClick={() => {
                window.location.hash = routeToHash("config");
              }}
            >
              設定を開く
            </button>
          </div>
          <div class={shared["cardBody"]}>
            <Show when={configError()}>
              <ErrorState message={configError() ?? ""} onRetry={() => void fetchConfig()} />
            </Show>
            <Show
              when={config()}
              fallback={
                <Show when={configLoading()}>
                  <LoadingState label="設定を取得しています…" />
                </Show>
              }
            >
              {(current) => (
                <dl class={shared["metaGrid"]}>
                  <div class={shared["metaItem"]}>
                    <dt class={shared["metaTerm"]}>リビジョン</dt>
                    <dd class={shared["metaValue"]}>#{current().revision.toString()}</dd>
                  </div>
                  <div class={shared["metaItem"]}>
                    <dt class={shared["metaTerm"]}>更新時刻</dt>
                    <dd class={shared["metaValue"]}>{formatTimestamp(current().updatedAt)}</dd>
                  </div>
                  <div class={shared["metaItem"]}>
                    <dt class={shared["metaTerm"]}>メッセージ</dt>
                    <dd class={shared["metaValue"]}>{current().message || "—"}</dd>
                  </div>
                  <div class={shared["metaItem"]}>
                    <dt class={shared["metaTerm"]}>ETag</dt>
                    <dd class={[shared["metaValue"], shared["mono"]]}>
                      {shortDigest(current().etag)}
                    </dd>
                  </div>
                </dl>
              )}
            </Show>
            <Show when={config() === null && !configLoading() && !configError()}>
              <p class={shared["muted"]}>設定はまだありません。</p>
            </Show>
          </div>
        </section>
      </div>
    </div>
  );
}
