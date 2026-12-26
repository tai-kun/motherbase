import { Role } from "@motherbase/api";

export type Tone = "neutral" | "info" | "success" | "warning" | "danger";

export interface LabelInfo {
  readonly label: string;
  readonly tone: Tone;
}

/** ワークロードの状態を日本語ラベルと表示トーンに変換します。 */
export function workloadStatusInfo(status: string): LabelInfo {
  switch (status.trim().toLowerCase()) {
    case "deployed": {
      return {
        tone: "success",
        label: "稼働中",
      };
    }
    case "pending": {
      return {
        tone: "info",
        label: "保留中",
      };
    }
    case "error": {
      return {
        tone: "danger",
        label: "エラー",
      };
    }
    case "missing_artifact": {
      return {
        tone: "warning",
        label: "成果物なし",
      };
    }
    case "unsupported": {
      return {
        tone: "neutral",
        label: "未対応",
      };
    }
    default: {
      const trimmed = status.trim();

      return {
        tone: "neutral",
        label: trimmed === "" ? "不明" : trimmed,
      };
    }
  }
}

/** ログレベルをラベルと表示トーンに変換します。 */
export function logLevelInfo(level: string): LabelInfo {
  const normalized = level.trim().toLowerCase();
  switch (normalized) {
    case "trace": {
      return {
        tone: "neutral",
        label: "TRACE",
      };
    }
    case "debug": {
      return {
        tone: "neutral",
        label: "DEBUG",
      };
    }
    case "info": {
      return {
        tone: "info",
        label: "INFO",
      };
    }
    case "warn":
    case "warning": {
      return {
        tone: "warning",
        label: "WARN",
      };
    }
    case "error": {
      return {
        tone: "danger",
        label: "ERROR",
      };
    }
    case "fatal": {
      return {
        tone: "danger",
        label: "FATAL",
      };
    }
    default: {
      const trimmed = level.trim().toUpperCase();

      return {
        tone: "neutral",
        label: trimmed === "" ? "LOG" : trimmed,
      };
    }
  }
}

/** ロールを日本語に変換します。 */
export function roleLabel(role: Role): string {
  switch (role) {
    case Role.ADMIN: {
      return "管理者";
    }
    case Role.OPERATOR: {
      return "オペレーター";
    }
    case Role.VIEWER: {
      return "閲覧者";
    }
    default: {
      return "不明";
    }
  }
}

/** 認証種別を日本語に変換します。 */
export function authKindLabel(authKind: string): string {
  switch (authKind.trim().toLowerCase()) {
    case "session": {
      return "セッション";
    }
    case "api_token": {
      return "API トークン";
    }
    case "perimeter": {
      return "ペリメーター";
    }
    case "capability": {
      return "ケーパビリティ";
    }
    default: {
      const trimmed = authKind.trim();

      return trimmed === "" ? "不明" : trimmed;
    }
  }
}

/** 認証モードを日本語に変換します。 */
export function authModeLabel(mode: string): string {
  switch (mode.trim().toLowerCase()) {
    case "builtin": {
      return "組み込み認証";
    }
    case "perimeter": {
      return "ペリメーター認証";
    }
    default: {
      const trimmed = mode.trim();

      return trimmed === "" ? "不明" : trimmed;
    }
  }
}

/** ペリメータープロバイダーを表示名に変換します。 */
export function perimeterProviderLabel(provider: string): string {
  switch (provider.trim().toLowerCase()) {
    case "cloudflare_access": {
      return "Cloudflare Access";
    }
    case "tailscale": {
      return "Tailscale";
    }
    case "none":
    case "": {
      return "なし";
    }
    default: {
      return provider.trim();
    }
  }
}

/** ランタイム名を表示用に整形します。 */
export function runtimeLabel(runtime: string): string {
  switch (runtime.trim().toLowerCase()) {
    case "wasm": {
      return "Wasm";
    }
    case "container": {
      return "コンテナ";
    }
    case "process": {
      return "プロセス";
    }
    case "static": {
      return "静的ファイル";
    }
    case "": {
      return "—";
    }
    default: {
      return runtime.trim();
    }
  }
}

/** 公開範囲を表示用に整形します。 */
export function visibilityLabel(visibility: string): string {
  switch (visibility.trim().toLowerCase()) {
    case "public": {
      return "公開";
    }
    case "private": {
      return "非公開";
    }
    case "internal": {
      return "内部";
    }
    case "": {
      return "—";
    }
    default: {
      return visibility.trim();
    }
  }
}

/** 設定変更の種別をラベルとトーンに変換します。 */
export function configChangeInfo(kind: string): LabelInfo {
  switch (kind.trim().toLowerCase()) {
    case "add": {
      return {
        tone: "success",
        label: "追加",
      };
    }
    case "remove": {
      return {
        tone: "danger",
        label: "削除",
      };
    }
    case "change": {
      return {
        tone: "warning",
        label: "変更",
      };
    }
    default: {
      const trimmed = kind.trim();

      return {
        tone: "neutral",
        label: trimmed === "" ? "変更" : trimmed,
      };
    }
  }
}
