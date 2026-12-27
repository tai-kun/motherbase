import type { Artifact, ConfigRevision, WorkloadStatus, MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { useQuery, useQueryClient } from "@tanstack/solid-query";
import type { ColumnDef } from "@tanstack/solid-table";
import { For, Show, createMemo, createEffect, createSignal } from "solid-js";

import { validateArtifactUpload, resolveArtifactMediaType } from "../_artifacts.js";
import { ElementRef } from "../_element-ref.js";
import { describeError, isConflictError } from "../_errors.js";
import { formatBytes, shortDigest, formatTimestamp } from "../_format.js";
import { runtimeLabel, visibilityLabel, workloadStatusInfo } from "../_labels.js";
import {
  queryDataOrNull,
  createQueryError,
  configQueryOptions,
  artifactsQueryOptions,
  workloadsQueryOptions,
} from "../_queries.js";
import {
  renderCell,
  createTable,
  renderHeader,
  tableFeatures,
  createColumnHelper,
} from "../_table.js";
import { formatReplicas, workloadStatusLabel, rollbackGenerationOptions } from "../_workloads.js";
import {
  Badge,
  Input,
  Modal,
  Banner,
  Button,
  Select,
  EmptyState,
  ErrorState,
  LoadingState,
} from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./workloads-page.module.css";

export interface WorkloadsPageProps {
  readonly clients: MotherbaseClients;
  readonly onRevision?: ((config: ConfigRevision | undefined) => void) | undefined;
}

interface PageNotice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

interface PendingActivation {
  readonly workload: string;
  readonly filename: string;
  readonly digest: string;
  readonly generation: bigint;
}

interface ActivationError {
  readonly workload: string;
  readonly message: string;
}

const workloadTableFeatures = tableFeatures({});
const workloadColumnHelper = createColumnHelper<typeof workloadTableFeatures, WorkloadStatus>();
const artifactColumnHelper = createColumnHelper<typeof workloadTableFeatures, Artifact>();

function workloadCellClass(columnId: string): string | undefined {
  if (columnId === "activeDigest") {
    return shared["mono"];
  }
  if (columnId === "endpoint" || columnId === "message") {
    return shared["breakAll"];
  }

  return undefined;
}

function workloadCellTitle(columnId: string, workload: WorkloadStatus): string | undefined {
  return columnId === "activeDigest" ? workload.activeDigest : undefined;
}

function artifactCellClass(columnId: string): string | undefined {
  if (columnId === "filename") {
    return shared["breakAll"];
  }
  if (columnId === "digest") {
    return shared["mono"];
  }

  return undefined;
}

function artifactCellTitle(columnId: string, artifact: Artifact): string | undefined {
  return columnId === "digest" ? artifact.digest : undefined;
}

function resetFileInput(input: HTMLInputElement | undefined): void {
  if (input !== undefined) {
    input.value = "";
  }
}

/** ワークロードの状態・成果物・ロールバックを管理する画面です。 */
export function WorkloadsPage(props: WorkloadsPageProps): JSX.Element {
  const queryClient = useQueryClient();
  const [notice, setNotice] = createSignal<PageNotice | null>(null);
  const [selectedName, setSelectedName] = createSignal<string | null>(null);

  const workloadsQuery = useQuery(() => workloadsQueryOptions(props.clients));
  const workloadsErrorBanner = createQueryError(workloadsQuery);
  const workloads = () => queryDataOrNull(workloadsQuery);
  const currentName = createMemo<string | null>(() => {
    const list = workloads();
    const current = selectedName();
    if (list === null) {
      return current;
    }
    if (current !== null && list.some((item) => item.name === current)) {
      return current;
    }

    return list[0]?.name ?? null;
  });
  const artifactsQuery = useQuery(() => {
    const name = currentName();

    return {
      ...artifactsQueryOptions(props.clients, name ?? ""),
      enabled: name !== null,
    };
  });

  const loading = () => workloadsQuery.isFetching;
  const error = () => (workloadsQuery.isError ? describeError(workloadsQuery.error) : null);
  const artifacts = () => queryDataOrNull(artifactsQuery);
  const artifactsLoading = () => currentName() !== null && artifactsQuery.isPending;
  const artifactsError = () =>
    artifactsQuery.isError ? describeError(artifactsQuery.error) : null;

  const [rollbackOpen, setRollbackOpen] = createSignal(false);
  const [rollbackGeneration, setRollbackGeneration] = createSignal(0n);
  const [rollbackBusy, setRollbackBusy] = createSignal(false);
  const [rollbackError, setRollbackError] = createSignal<string | null>(null);

  const [uploadFile, setUploadFile] = createSignal<File | null>(null);
  const [uploadMediaType, setUploadMediaType] = createSignal("");
  const [uploadError, setUploadError] = createSignal<string | null>(null);
  const [uploadStage, setUploadStage] = createSignal<"idle" | "reading" | "uploading">("idle");
  const uploadFileInput = new ElementRef<HTMLInputElement>();
  const [pendingActivations, setPendingActivations] = createSignal<readonly PendingActivation[]>(
    [],
  );
  const [activatingWorkload, setActivatingWorkload] = createSignal<string | null>(null);
  const [activationError, setActivationError] = createSignal<ActivationError | null>(null);

  const clearUploadForm = (): void => {
    setUploadFile(null);
    setUploadMediaType("");
    setUploadError(null);
    resetFileInput(uploadFileInput.value);
  };

  let previousName: string | null | undefined = undefined;
  createEffect(
    () => currentName(),
    (name) => {
      if (previousName !== undefined && previousName !== name) {
        clearUploadForm();
      }
      previousName = name;
    },
  );

  const selectedWorkload = createMemo(() => {
    const name = currentName();

    return name === null ? null : (workloads()?.find((item) => item.name === name) ?? null);
  });

  const sortedArtifacts = createMemo(() => {
    const list = artifacts();

    return list === null
      ? []
      : [...list].sort((left, right) =>
          left.generation < right.generation ? 1 : left.generation > right.generation ? -1 : 0,
        );
  });

  const rollbackOptions = createMemo(() => {
    const workload = selectedWorkload();

    return workload === null ? [] : rollbackGenerationOptions(workload, artifacts() ?? []);
  });
  const rollbackSelectOptions = createMemo(() =>
    rollbackOptions().map((option) => ({
      label: option.label,
      value: option.value.toString(),
    })),
  );

  const pendingActivation = createMemo(() => {
    const workload = selectedWorkload();
    if (workload === null) {
      return null;
    }

    return pendingActivations().find((item) => item.workload === workload.name) ?? null;
  });

  const currentActivationError = createMemo(() => {
    const workload = selectedWorkload();
    const current = activationError();
    if (workload === null || current === null || current.workload !== workload.name) {
      return null;
    }

    return current.message;
  });

  const uploadControlsDisabled = (): boolean =>
    uploadStage() !== "idle" || activatingWorkload() !== null;

  const refreshWorkloads = async (): Promise<void> => {
    const previous = currentName();
    const result = await workloadsQuery.refetch();
    if (!result.isSuccess) {
      return;
    }
    const current = currentName();
    if (
      previous !== null &&
      current === previous &&
      result.data.some((item) => item.name === current)
    ) {
      await artifactsQuery.refetch();
    }
  };

  const handleSelect = (name: string): void => {
    if (currentName() === name) {
      return;
    }
    setSelectedName(name);
    setNotice(null);
    setRollbackError(null);
    clearUploadForm();
  };

  const handleUploadFileChange = (
    event: Event & { readonly currentTarget: HTMLInputElement },
  ): void => {
    setUploadFile(event.currentTarget.files?.[0] ?? null);
    setUploadError(null);
  };

  const handleUploadArtifact = async (): Promise<void> => {
    const workload = selectedWorkload();
    if (workload === null) {
      return;
    }
    const file = uploadFile();
    if (file === null) {
      setUploadError("アップロードするファイルを選択してください。");

      return;
    }
    const validation = validateArtifactUpload(
      {
        name: file.name,
        size: file.size,
        type: file.type,
      },
      uploadMediaType(),
      workload.runtime,
    );
    if (validation !== null) {
      setUploadError(validation);

      return;
    }
    const workloadName = workload.name;
    setUploadError(null);
    setNotice(null);
    setUploadStage("reading");
    try {
      const buffer = await file.arrayBuffer();
      if (buffer.byteLength === 0) {
        throw new Error("空のファイルはアップロードできません。");
      }
      const mediaType = resolveArtifactMediaType(
        {
          name: file.name,
          size: file.size,
          type: file.type,
        },
        uploadMediaType(),
      );
      setUploadStage("uploading");
      const response = await props.clients.artifacts.uploadArtifact({
        content: new Uint8Array(buffer),
        filename: file.name,
        workload: workloadName,
        mediaType,
      });
      const artifact = response.artifact;
      const generation =
        artifact === undefined ? "" : `（世代 #${artifact.generation.toString()}）`;
      if (artifact !== undefined && artifact.digest.trim() !== "") {
        const pending: PendingActivation = {
          digest: artifact.digest,
          filename: artifact.filename || file.name,
          workload: workloadName,
          generation: artifact.generation,
        };
        setPendingActivations((previous) => [
          ...previous.filter((item) => item.workload !== workloadName),
          pending,
        ]);
        setActivationError(null);
      }
      setNotice({
        text:
          artifact === undefined || artifact.digest.trim() === ""
            ? `成果物「${file.name}」をアップロードしました${generation}。有効化に必要な情報を取得できませんでした。`
            : `成果物「${file.name}」をアップロードしました${generation}。下の「有効化」から設定へ反映できます。`,
        tone: artifact === undefined || artifact.digest.trim() === "" ? "warning" : "success",
      });
      if (currentName() === workloadName) {
        clearUploadForm();
        await artifactsQuery.refetch();
      }
    } catch (error_) {
      const message = describeError(error_);
      if (currentName() === workloadName) {
        setUploadError(message);
      } else {
        setNotice({
          text: message,
          tone: "error",
        });
      }
    } finally {
      setUploadStage("idle");
    }
  };

  const handleActivate = async (target: PendingActivation): Promise<void> => {
    if (activatingWorkload() !== null) {
      return;
    }
    setActivatingWorkload(target.workload);
    setActivationError(null);
    setNotice(null);
    try {
      const config = await queryClient.fetchQuery({
        ...configQueryOptions(props.clients),
        staleTime: 0,
      });
      if (config === null || config.yaml.trim() === "") {
        if (currentName() === target.workload) {
          setActivationError({
            message:
              "現在の設定を取得できませんでした。設定がまだ反映されていない可能性があります。",
            workload: target.workload,
          });
        } else {
          setNotice({
            text: "現在の設定を取得できませんでした。",
            tone: "error",
          });
        }

        return;
      }
      const response = await props.clients.config.pushConfig({
        yaml: config.yaml,
        force: false,
        message: `成果物「${target.filename}」を有効化`,
        baseRevision: config.revision,
        artifactDigests: {
          [target.workload]: target.digest,
        },
      });
      const nextConfig = response.config;
      if (nextConfig !== undefined) {
        props.onRevision?.(nextConfig);
      }
      setPendingActivations((previous) =>
        previous.filter(
          (item) => item.workload !== target.workload || item.digest !== target.digest,
        ),
      );
      const revision = nextConfig?.revision ?? config.revision;
      setNotice({
        text: response.changed
          ? `成果物「${target.filename}」を有効化しました（リビジョン #${revision.toString()}）。`
          : `成果物「${target.filename}」はすでに有効です（設定の変更はありませんでした）。`,
        tone: response.changed ? "success" : "info",
      });
      await refreshWorkloads();
    } catch (error_) {
      const message = isConflictError(error_)
        ? `設定が競合しました。最新の設定を取得し直してから再度有効化してください。 (${describeError(error_)})`
        : describeError(error_);
      if (currentName() === target.workload) {
        setActivationError({
          message,
          workload: target.workload,
        });
      } else {
        setNotice({
          text: message,
          tone: "error",
        });
      }
    } finally {
      setActivatingWorkload(null);
    }
  };

  const workloadColumns: ColumnDef<typeof workloadTableFeatures, WorkloadStatus, unknown>[] =
    workloadColumnHelper.columns([
      workloadColumnHelper.accessor("name", {
        cell: (info) => (
          <Button
            class={styles["cellButton"]}
            variant="plain"
            onClick={(event) => {
              event.stopPropagation();
              handleSelect(info.getValue());
            }}
          >
            {info.getValue()}
          </Button>
        ),
        header: "名前",
      }),
      workloadColumnHelper.accessor("runtime", {
        cell: (info) => runtimeLabel(info.getValue()),
        header: "ランタイム",
      }),
      workloadColumnHelper.accessor("visibility", {
        cell: (info) => visibilityLabel(info.getValue()),
        header: "公開範囲",
      }),
      workloadColumnHelper.accessor("status", {
        cell: (info) => (
          <Badge tone={workloadStatusInfo(info.getValue()).tone}>
            {workloadStatusLabel(info.getValue())}
          </Badge>
        ),
        header: "状態",
      }),
      workloadColumnHelper.accessor("activeDigest", {
        cell: (info) => shortDigest(info.getValue()),
        header: "有効ダイジェスト",
      }),
      workloadColumnHelper.accessor("activeGeneration", {
        cell: (info) => <>#{info.getValue().toString()}</>,
        header: "世代",
      }),
      workloadColumnHelper.accessor("endpoint", {
        cell: (info) => info.getValue() || "—",
        header: "エンドポイント",
      }),
      workloadColumnHelper.display({
        id: "replicas",
        cell: (info) => formatReplicas(info.row.original),
        header: "レプリカ",
      }),
      workloadColumnHelper.accessor("message", {
        cell: (info) => info.getValue() || "—",
        header: "メッセージ",
      }),
    ]);

  const workloadTable = createTable({
    features: workloadTableFeatures,
    columns: workloadColumns,
    get data() {
      return workloads() ?? [];
    },
  });

  const artifactColumns: ColumnDef<typeof workloadTableFeatures, Artifact, unknown>[] =
    artifactColumnHelper.columns([
      artifactColumnHelper.display({
        id: "status",
        cell: (info) => (
          <Show when={info.row.original.active} fallback={<span class={shared["muted"]}>—</span>}>
            <Badge tone="success">有効</Badge>
          </Show>
        ),
        header: "状態",
      }),
      artifactColumnHelper.accessor("generation", {
        cell: (info) => <>#{info.getValue().toString()}</>,
        header: "世代",
      }),
      artifactColumnHelper.accessor("filename", {
        cell: (info) => info.getValue() || "—",
        header: "ファイル名",
      }),
      artifactColumnHelper.accessor("digest", {
        cell: (info) => shortDigest(info.getValue()),
        header: "ダイジェスト",
      }),
      artifactColumnHelper.accessor("sizeBytes", {
        cell: (info) => formatBytes(info.getValue()),
        header: "サイズ",
      }),
      artifactColumnHelper.accessor("createdAt", {
        cell: (info) => formatTimestamp(info.getValue()),
        header: "作成日時",
      }),
      artifactColumnHelper.accessor("mediaType", {
        cell: (info) => info.getValue() || "—",
        header: "メディアタイプ",
      }),
    ]);

  const artifactTable = createTable({
    features: workloadTableFeatures,
    columns: artifactColumns,
    get data() {
      return sortedArtifacts();
    },
  });

  const openRollback = (): void => {
    setRollbackGeneration(0n);
    setRollbackError(null);
    setRollbackOpen(true);
  };

  const handleRollback = async (): Promise<void> => {
    const workload = selectedWorkload();
    if (workload === null) {
      return;
    }
    setRollbackBusy(true);
    setRollbackError(null);
    try {
      const generation = rollbackGeneration();
      const response = await props.clients.workloads.rollbackWorkload({
        name: workload.name,
        generation,
      });
      setRollbackOpen(false);
      const targetLabel = generation === 0n ? "直前の世代" : `世代 #${generation.toString()}`;
      const active = response.workload?.activeGeneration;
      setNotice({
        text:
          active === undefined
            ? `${workload.name} を${targetLabel}へロールバックしました。`
            : `${workload.name} を${targetLabel}へロールバックしました（現在の有効世代: #${active.toString()}）。`,
        tone: "success",
      });
      await refreshWorkloads();
    } catch (error_) {
      setRollbackError(describeError(error_));
    } finally {
      setRollbackBusy(false);
    }
  };

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>ワークロード</h1>
          <p class={shared["pageDescription"]}>
            配備状況を確認し、成果物の世代やロールバックを管理します。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <Button disabled={loading()} onClick={() => void refreshWorkloads()}>
            {loading() ? "更新中…" : "更新"}
          </Button>
        </div>
      </header>

      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>
      <Show when={workloadsErrorBanner.message() !== null && workloads() !== null}>
        <Banner tone="error" onDismiss={workloadsErrorBanner.dismiss}>
          {workloadsErrorBanner.message()}
        </Banner>
      </Show>

      <Show
        when={workloads() !== null || (!loading() && error() === null)}
        fallback={
          <Show
            when={error() !== null && workloads() === null}
            fallback={<LoadingState label="ワークロードを取得しています…" />}
          >
            <ErrorState message={error() ?? ""} onRetry={() => void refreshWorkloads()} />
          </Show>
        }
      >
        <Show
          when={(workloads()?.length ?? 0) > 0}
          fallback={
            <div class={shared["card"]}>
              <div class={shared["cardBody"]}>
                <Show
                  when={workloads() !== null}
                  fallback={<LoadingState label="ワークロードを取得しています…" />}
                >
                  <EmptyState
                    title="ワークロードがまだありません"
                    description={
                      <div class={shared["stackSmall"]}>
                        <p>
                          ワークロードは設定ファイルに定義し、
                          <code class={shared["inlineCode"]}>mb push</code>{" "}
                          で設定と成果物を配信すると一覧に表示されます。
                        </p>
                        <pre class={shared["codeBlock"]}>
                          {"# 1. 設定にワークロードを追加\nmb push -f motherbase.yaml"}
                        </pre>
                      </div>
                    }
                  />
                </Show>
              </div>
            </div>
          }
        >
          <section class={shared["card"]} aria-labelledby="workload-table-heading">
            <div class={shared["cardHeader"]}>
              <div>
                <h2 id="workload-table-heading" class={shared["cardTitle"]}>
                  一覧
                </h2>
                <p class={shared["cardSubtitle"]}>
                  選択したワークロードの詳細と成果物を下に表示します。
                </p>
              </div>
              <span class={shared["muted"]}>{workloads()?.length ?? 0} 件</span>
            </div>
            <div class={shared["tableWrap"]}>
              <table class={shared["table"]}>
                <caption class={shared["srOnly"]}>ワークロード一覧</caption>
                <thead>
                  <For each={workloadTable.getHeaderGroups()}>
                    {(headerGroup) => (
                      <tr>
                        <For each={headerGroup.headers}>
                          {(header) => <th scope="col">{renderHeader(header)}</th>}
                        </For>
                      </tr>
                    )}
                  </For>
                </thead>
                <tbody>
                  <For each={workloadTable.getRowModel().rows}>
                    {(row) => (
                      <tr
                        class={styles["selectableRow"]}
                        onClick={() => handleSelect(row.original.name)}
                        aria-selected={currentName() === row.original.name ? "true" : "false"}
                      >
                        <For each={row.getAllCells()}>
                          {(cell) => (
                            <td
                              class={workloadCellClass(cell.column.id)}
                              title={workloadCellTitle(cell.column.id, cell.row.original)}
                            >
                              {renderCell(cell)}
                            </td>
                          )}
                        </For>
                      </tr>
                    )}
                  </For>
                </tbody>
              </table>
            </div>
          </section>

          <Show when={selectedWorkload()}>
            {(workload) => (
              <div class={shared["stack"]}>
                <section class={shared["card"]} aria-labelledby="workload-detail-heading">
                  <div class={shared["cardHeader"]}>
                    <div>
                      <h2 id="workload-detail-heading" class={shared["cardTitle"]}>
                        {workload().name}
                      </h2>
                      <p class={shared["cardSubtitle"]}>ワークロードの詳細</p>
                    </div>
                    <div class={shared["row"]}>
                      <Badge tone={workloadStatusInfo(workload().status).tone}>
                        {workloadStatusLabel(workload().status)}
                      </Badge>
                      <Button
                        variant="danger"
                        disabled={rollbackBusy() || workload().activeGeneration <= 0n}
                        onClick={() => openRollback()}
                      >
                        ロールバック…
                      </Button>
                    </div>
                  </div>
                  <div class={shared["cardBody"]}>
                    <dl class={shared["metaGrid"]}>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>ランタイム</dt>
                        <dd class={shared["metaValue"]}>{runtimeLabel(workload().runtime)}</dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>公開範囲</dt>
                        <dd class={shared["metaValue"]}>
                          {visibilityLabel(workload().visibility)}
                        </dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>有効世代</dt>
                        <dd class={shared["metaValue"]}>
                          #{workload().activeGeneration.toString()}
                        </dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>レプリカ (Ready / Desired)</dt>
                        <dd class={shared["metaValue"]}>{formatReplicas(workload())}</dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>有効ダイジェスト</dt>
                        <dd class={[shared["metaValue"], shared["mono"], shared["breakAll"]]}>
                          {workload().activeDigest || "—"}
                        </dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>エンドポイント</dt>
                        <dd class={[shared["metaValue"], shared["breakAll"]]}>
                          {workload().endpoint || "—"}
                        </dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>成果物パス</dt>
                        <dd class={[shared["metaValue"], shared["mono"], shared["breakAll"]]}>
                          {workload().artifactPath || "—"}
                        </dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>更新時刻</dt>
                        <dd class={shared["metaValue"]}>{formatTimestamp(workload().updatedAt)}</dd>
                      </div>
                    </dl>
                    <div>
                      <span class={styles["messageLabel"]}>メッセージ</span>
                      <p class={shared["breakAll"]}>{workload().message || "—"}</p>
                    </div>
                  </div>
                </section>

                <section class={shared["card"]} aria-labelledby="artifacts-heading">
                  <div class={shared["cardHeader"]}>
                    <div>
                      <h2 id="artifacts-heading" class={shared["cardTitle"]}>
                        成果物
                      </h2>
                      <p class={shared["cardSubtitle"]}>
                        有効な成果物にはマーカーが付きます。古い世代へロールバックできます。
                      </p>
                    </div>
                    <Button
                      size="small"
                      disabled={artifactsLoading()}
                      onClick={() => void artifactsQuery.refetch()}
                    >
                      {artifactsLoading() ? "読込中…" : "再読み込み"}
                    </Button>
                  </div>
                  <div class={shared["cardBody"]}>
                    <Show when={artifactsError()}>
                      <ErrorState
                        message={artifactsError() ?? ""}
                        onRetry={() => void artifactsQuery.refetch()}
                      />
                    </Show>
                    <Show
                      when={!artifactsLoading() || artifacts() !== null}
                      fallback={<LoadingState label="成果物を取得しています…" />}
                    >
                      <Show
                        when={sortedArtifacts().length > 0}
                        fallback={
                          <EmptyState
                            title="成果物がまだありません"
                            description={
                              <p>
                                下のフォームまたは <code class={shared["inlineCode"]}>mb push</code>{" "}
                                で成果物をアップロードすると、ここに世代ごとに表示されます。
                              </p>
                            }
                          />
                        }
                      >
                        <div class={shared["tableWrap"]}>
                          <table class={shared["table"]}>
                            <caption class={shared["srOnly"]}>成果物一覧</caption>
                            <thead>
                              <For each={artifactTable.getHeaderGroups()}>
                                {(headerGroup) => (
                                  <tr>
                                    <For each={headerGroup.headers}>
                                      {(header) => <th scope="col">{renderHeader(header)}</th>}
                                    </For>
                                  </tr>
                                )}
                              </For>
                            </thead>
                            <tbody>
                              <For each={artifactTable.getRowModel().rows}>
                                {(row) => (
                                  <tr>
                                    <For each={row.getAllCells()}>
                                      {(cell) => (
                                        <td
                                          class={artifactCellClass(cell.column.id)}
                                          title={artifactCellTitle(
                                            cell.column.id,
                                            cell.row.original,
                                          )}
                                        >
                                          {renderCell(cell)}
                                        </td>
                                      )}
                                    </For>
                                  </tr>
                                )}
                              </For>
                            </tbody>
                          </table>
                        </div>
                      </Show>
                    </Show>
                  </div>
                </section>

                <section class={shared["card"]} aria-labelledby="artifact-upload-heading">
                  <div class={shared["cardHeader"]}>
                    <div>
                      <h2 id="artifact-upload-heading" class={shared["cardTitle"]}>
                        成果物をアップロード
                      </h2>
                      <p class={shared["cardSubtitle"]}>
                        ローカルのファイルを読み込み、{workload().name}{" "}
                        の新しい成果物として保存します。
                      </p>
                    </div>
                  </div>
                  <div class={shared["cardBody"]}>
                    <Show when={uploadError()}>
                      <Banner tone="error" onDismiss={() => setUploadError(null)}>
                        {uploadError()}
                      </Banner>
                    </Show>
                    <div class={shared["toolbar"]}>
                      <div class={styles["fileField"]}>
                        <Input
                          id="artifact-upload-file"
                          ref={uploadFileInput.assign}
                          type="file"
                          label="ファイル"
                          disabled={uploadControlsDisabled()}
                          fieldClass={styles["nestedField"]}
                          onChange={(event) => handleUploadFileChange(event)}
                        />
                        <Show when={uploadFile()}>
                          {(file) => (
                            <p class={shared["muted"]}>
                              選択中: {file().name}（{formatBytes(file().size)}）
                            </p>
                          )}
                        </Show>
                      </div>
                      <Input
                        id="artifact-upload-media-type"
                        name="mediaType"
                        type="text"
                        label="メディアタイプ（任意）"
                        value={uploadMediaType()}
                        disabled={uploadControlsDisabled()}
                        spellcheck={false}
                        placeholder="空欄ならファイルから自動判定"
                        autocomplete="off"
                        onValueChange={setUploadMediaType}
                      />
                      <div class={shared["pageActions"]}>
                        <Button
                          variant="primary"
                          disabled={uploadControlsDisabled()}
                          onClick={() => void handleUploadArtifact()}
                        >
                          {uploadStage() !== "idle"
                            ? "アップロード中…"
                            : activatingWorkload() !== null
                              ? "有効化中…"
                              : "成果物をアップロード"}
                        </Button>
                      </div>
                    </div>
                    <Show when={uploadStage() !== "idle"}>
                      <LoadingState
                        label={
                          uploadStage() === "reading"
                            ? "ファイルを読み込み中…"
                            : "成果物をアップロード中…"
                        }
                      />
                    </Show>
                    <Show when={pendingActivation()}>
                      {(pending) => (
                        <div class={shared["stackSmall"]}>
                          <Banner tone="info">
                            アップロードした成果物「{pending().filename}」（世代 #
                            {pending().generation.toString()}・{shortDigest(pending().digest)}
                            ）はまだ有効ではありません。現在の設定を取得し、この成果物を有効化する設定リビジョンを反映します。
                          </Banner>
                          <Show when={currentActivationError()}>
                            <Banner tone="error" onDismiss={() => setActivationError(null)}>
                              {currentActivationError()}
                            </Banner>
                          </Show>
                          <div class={shared["row"]}>
                            <Button
                              variant="primary"
                              disabled={activatingWorkload() !== null || uploadStage() !== "idle"}
                              onClick={() => void handleActivate(pending())}
                            >
                              {activatingWorkload() === pending().workload ? "有効化中…" : "有効化"}
                            </Button>
                            <span class={shared["muted"]}>
                              設定画面の未保存編集とは独立して、サーバー上の現在の設定へ有効化を反映します。
                            </span>
                          </div>
                        </div>
                      )}
                    </Show>
                    <p class={shared["muted"]}>
                      サイズ上限は 256 MiB
                      です。アップロードした成果物は自動では有効になりません。アップロード後に表示される「有効化」から設定へ反映できます。
                    </p>
                  </div>
                </section>
              </div>
            )}
          </Show>
        </Show>
      </Show>

      <Show when={rollbackOpen() && selectedWorkload() !== null}>
        <Modal
          title="ロールバックの確認"
          footer={
            <>
              <Button disabled={rollbackBusy()} onClick={() => setRollbackOpen(false)}>
                キャンセル
              </Button>
              <Button
                variant="danger"
                disabled={rollbackBusy()}
                onClick={() => void handleRollback()}
              >
                {rollbackBusy() ? "実行中…" : "ロールバックを実行"}
              </Button>
            </>
          }
          onClose={() => {
            if (!rollbackBusy()) {
              setRollbackOpen(false);
            }
          }}
        >
          <Show when={rollbackError()}>
            <Banner tone="error">{rollbackError()}</Banner>
          </Show>
          <p>
            <strong>{selectedWorkload()?.name}</strong> をロールバックします。現在の有効世代は #
            {selectedWorkload()?.activeGeneration.toString() ?? "—"} です。
          </p>
          <Select
            id="rollback-generation"
            label="ロールバック先"
            value={rollbackGeneration().toString()}
            options={rollbackSelectOptions()}
            onValueChange={(value) => setRollbackGeneration(BigInt(value))}
          />
          <p class={shared["muted"]}>
            直前の世代はサーバーが現在の有効世代から自動的に選択します。古い成果物の世代を選ぶと、その成果物が再び有効になります。
          </p>
        </Modal>
      </Show>
    </div>
  );
}
