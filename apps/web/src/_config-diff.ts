import type { ConfigChange } from "@motherbase/api";

import { configChangeInfo } from "./_labels.js";
import type { LabelInfo } from "./_labels.js";

export interface FormattedConfigChange {
  readonly key: string;
  readonly kind: LabelInfo;
  readonly path: string;
  readonly summary: string;
  readonly before: string;
  readonly after: string;
  readonly hasBefore: boolean;
  readonly hasAfter: boolean;
}

/** 設定変更の一覧を表示用に整形します。 */
export function formatConfigChanges(changes: readonly ConfigChange[]): FormattedConfigChange[] {
  return changes.map((change, index) => {
    const path = change.path.trim() === "" ? "—" : change.path;
    const before = change.before;
    const after = change.after;

    return {
      key: `${index}:${change.path}:${change.kind}`,
      kind: configChangeInfo(change.kind),
      path,
      after,
      before,
      summary:
        change.summary.trim() === ""
          ? `${configChangeInfo(change.kind).label}: ${path}`
          : change.summary,
      hasAfter: after !== "",
      hasBefore: before !== "",
    };
  });
}

/** 設定スキーマのダウンロード用ファイル名を生成します。 */
export function schemaFilename(revision: bigint | number): string {
  return `motherbase-schema-r${String(revision)}.json`;
}

/** 差分テキストが空の場合に表示用のメッセージを返します。 */
export function diffTextOrEmpty(diff: string): string {
  const trimmed = diff.trim();

  return trimmed === "" ? "差分はありません。" : diff;
}
