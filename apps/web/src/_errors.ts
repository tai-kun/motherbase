import { Code, ConnectError } from "@connectrpc/connect";

const CODE_MESSAGES: Record<Code, string> = {
  [Code.Canceled]: "リクエストがキャンセルされました。",
  [Code.Unknown]: "不明なエラーが発生しました。",
  [Code.InvalidArgument]: "入力内容が正しくありません。",
  [Code.DeadlineExceeded]: "応答がタイムアウトしました。",
  [Code.NotFound]: "対象が見つかりません。",
  [Code.AlreadyExists]: "すでに存在します。",
  [Code.PermissionDenied]: "この操作を行う権限がありません。",
  [Code.ResourceExhausted]: "リソースが不足しています。しばらくしてから再試行してください。",
  [Code.FailedPrecondition]: "操作の前提条件を満たしていません。",
  [Code.Aborted]: "操作が競合しました。再試行してください。",
  [Code.OutOfRange]: "値が有効範囲外です。",
  [Code.Unimplemented]: "この機能はサーバーで実装されていません。",
  [Code.Internal]: "サーバー内部エラーが発生しました。",
  [Code.Unavailable]: "サーバーに接続できません。起動状態を確認してください。",
  [Code.DataLoss]: "データの整合性エラーが発生しました。",
  [Code.Unauthenticated]: "認証が必要です。ログインしてください。",
};

/** 利用者にそのまま表示するためのエラーです。 */
export class UserFacingError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "UserFacingError";
  }
}

/** エラーが指定した Connect ステータスコードのいずれかか判定します。 */
export function hasErrorCode(error: unknown, ...codes: readonly Code[]): boolean {
  return error instanceof ConnectError && codes.includes(error.code);
}

/** エラーを利用者向けの日本語メッセージに変換します。 */
export function describeError(error: unknown): string {
  if (error instanceof UserFacingError) {
    const detail = error.message.trim();

    return detail === "" ? "予期しないエラーが発生しました。" : detail;
  }

  if (error instanceof ConnectError) {
    const base = CODE_MESSAGES[error.code] ?? CODE_MESSAGES[Code.Unknown];
    const detail = error.rawMessage.trim();
    if (detail === "" || detail === base) {
      return base;
    }

    return `${base} (${detail})`;
  }

  if (error instanceof Error) {
    const detail = error.message.trim();

    return detail === ""
      ? "予期しないエラーが発生しました。"
      : `予期しないエラーが発生しました: ${detail}`;
  }

  return "予期しないエラーが発生しました。";
}

/** 認証エラーか判定します。 */
export function isUnauthenticatedError(error: unknown): boolean {
  return hasErrorCode(error, Code.Unauthenticated);
}

/** 設定の競合エラーか判定します。 */
export function isConflictError(error: unknown): boolean {
  return hasErrorCode(error, Code.Aborted, Code.FailedPrecondition, Code.AlreadyExists);
}
