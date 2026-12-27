import { Code, ConnectError } from "@connectrpc/connect";
import { test, expect, describe } from "vite-plus/test";

import {
  hasErrorCode,
  describeError,
  isConflictError,
  UserFacingError,
  isUnauthenticatedError,
} from "../src/_errors.js";

void describe("describeError", () => {
  test("ConnectError のコードを日本語メッセージに変換する", () => {
    // Arrange
    const error = new ConnectError("not found", Code.NotFound);

    // Act
    const message = describeError(error);

    // Assert
    expect(message).toBe("対象が見つかりません。 (not found)");
  });

  test("rawMessage が空の場合はコードのメッセージだけを返す", () => {
    // Arrange
    const error = new ConnectError("", Code.Unavailable);

    // Act
    const message = describeError(error);

    // Assert
    expect(message).toBe("サーバーに接続できません。起動状態を確認してください。");
  });

  test("rawMessage がコードのメッセージと同じ場合は重複させない", () => {
    // Arrange
    const error = new ConnectError("認証が必要です。ログインしてください。", Code.Unauthenticated);

    // Act
    const message = describeError(error);

    // Assert
    expect(message).toBe("認証が必要です。ログインしてください。");
  });

  test("未知のコードは不明メッセージにフォールバックする", () => {
    // Arrange
    // @ts-expect-error 未知のコードを意図的に渡す
    const error = new ConnectError("weird", 99);

    // Act / Assert
    expect(describeError(error)).toBe("不明なエラーが発生しました。 (weird)");
  });

  test("別インスタンスの ConnectError 風オブジェクトも変換する", () => {
    // Arrange
    const error = Object.assign(new Error("legacy"), {
      code: Code.PermissionDenied,
      name: "ConnectError",
      cause: undefined,
      details: [],
      metadata: new Headers(),
      rawMessage: "denied",
    });

    // Act / Assert
    expect(describeError(error)).toBe("この操作を行う権限がありません。 (denied)");
  });

  test("UserFacingError はメッセージをそのまま返す", () => {
    // Arrange
    const error = new UserFacingError("パスキーの操作がキャンセルされました。");

    // Act / Assert
    expect(describeError(error)).toBe("パスキーの操作がキャンセルされました。");
  });

  test("空メッセージの UserFacingError は汎用メッセージを返す", () => {
    // Arrange
    const error = new UserFacingError("   ");

    // Act / Assert
    expect(describeError(error)).toBe("予期しないエラーが発生しました。");
  });

  test("通常の Error はメッセージ付きで返す", () => {
    // Arrange
    const error = new Error("boom");

    // Act / Assert
    expect(describeError(error)).toBe("予期しないエラーが発生しました: boom");
  });

  test("空メッセージの Error は汎用メッセージを返す", () => {
    // Arrange
    const error = new Error("   ");

    // Act / Assert
    expect(describeError(error)).toBe("予期しないエラーが発生しました。");
  });

  test("Error でない値は汎用メッセージを返す", () => {
    // Act / Assert
    expect(describeError("oops")).toBe("予期しないエラーが発生しました。");
  });
});

void describe("判定ヘルパー", () => {
  test("hasErrorCode は一致するコードで true を返す", () => {
    // Arrange
    const error = new ConnectError("x", Code.Aborted);

    // Act / Assert
    expect(hasErrorCode(error, Code.Aborted, Code.FailedPrecondition)).toBe(true);
    expect(hasErrorCode(error, Code.NotFound)).toBe(false);
    expect(hasErrorCode(new Error("x"), Code.Aborted)).toBe(false);
  });

  test("認証・競合エラーを判定する", () => {
    // Act / Assert
    expect(isUnauthenticatedError(new ConnectError("x", Code.Unauthenticated))).toBe(true);
    expect(isUnauthenticatedError(new ConnectError("x", Code.Internal))).toBe(false);
    expect(isConflictError(new ConnectError("x", Code.Aborted))).toBe(true);
    expect(isConflictError(new ConnectError("x", Code.FailedPrecondition))).toBe(true);
    expect(isConflictError(new ConnectError("x", Code.AlreadyExists))).toBe(true);
    expect(isConflictError(new ConnectError("x", Code.NotFound))).toBe(false);
  });
});
