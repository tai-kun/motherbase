import type { Artifact, WorkloadStatus } from "@motherbase/api";

import { shortDigest } from "./_format.js";
import type { Tone } from "./_labels.js";
import { workloadStatusInfo } from "./_labels.js";

export interface WorkloadSummaryCard {
  readonly key: string;
  readonly label: string;
  readonly tone: Tone;
  readonly count: number;
}

const SUMMARY_DEFINITIONS: readonly {
  readonly key: string;
  readonly tone: Tone;
  readonly label: string;
  readonly status: string;
}[] = [
  {
    key: "deployed",
    tone: "success",
    label: "稼働中",
    status: "deployed",
  },
  {
    key: "pending",
    tone: "info",
    label: "保留中",
    status: "pending",
  },
  {
    key: "error",
    tone: "danger",
    label: "エラー",
    status: "error",
  },
  {
    key: "missing_artifact",
    tone: "warning",
    label: "成果物なし",
    status: "missing_artifact",
  },
  {
    key: "unsupported",
    tone: "neutral",
    label: "未対応",
    status: "unsupported",
  },
];

/** ワークロードの状態別件数を集計します。 */
export function summarizeWorkloads(workloads: readonly WorkloadStatus[]): WorkloadSummaryCard[] {
  const counts = new Map<string, number>();
  for (const workload of workloads) {
    const status = workload.status.trim().toLowerCase();
    counts.set(status, (counts.get(status) ?? 0) + 1);
  }
  const cards = SUMMARY_DEFINITIONS.map((definition) => ({
    key: definition.key,
    tone: definition.tone,
    count: counts.get(definition.status) ?? 0,
    label: definition.label,
  }));
  const known = new Set(SUMMARY_DEFINITIONS.map((definition) => definition.status));
  let otherCount = 0;
  for (const [status, count] of counts) {
    if (!known.has(status)) {
      otherCount += count;
    }
  }
  if (otherCount > 0) {
    cards.push({
      key: "other",
      tone: "neutral",
      count: otherCount,
      label: "その他",
    });
  }

  return cards;
}

export interface RollbackOption {
  readonly value: bigint;
  readonly label: string;
}

/** ロールバック先の選択肢（直前の世代と過去の成果物世代）を生成します。 */
export function rollbackGenerationOptions(
  workload: WorkloadStatus,
  artifacts: readonly Artifact[],
): RollbackOption[] {
  const options: RollbackOption[] = [
    {
      label: "直前の世代（自動選択）",
      value: 0n,
    },
  ];
  const seen = new Set<string>();
  const older = artifacts
    .filter(
      (artifact) => artifact.generation > 0n && artifact.generation < workload.activeGeneration,
    )
    .sort((left, right) =>
      left.generation < right.generation ? 1 : left.generation > right.generation ? -1 : 0,
    );
  for (const artifact of older) {
    const key = artifact.generation.toString();
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    const digest = shortDigest(artifact.digest);
    options.push({
      label: `世代 ${key}（${artifact.filename || "成果物"}・${digest}）`,
      value: artifact.generation,
    });
  }

  return options;
}

/** ワークロードのレプリカ状況を表示用に整形します。 */
export function formatReplicas(workload: WorkloadStatus): string {
  if (workload.desiredReplicas <= 0 && workload.readyReplicas <= 0) {
    return "—";
  }

  return `${workload.readyReplicas.toString()} / ${workload.desiredReplicas.toString()}`;
}

/** ワークロード一覧の状態ラベルを安全に取得します。 */
export function workloadStatusLabel(status: string): string {
  return workloadStatusInfo(status).label;
}
