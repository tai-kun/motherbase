import { Role } from "@motherbase/api";
import { test, expect, describe } from "vite-plus/test";

import {
  roleLabel,
  logLevelInfo,
  runtimeLabel,
  authKindLabel,
  authModeLabel,
  visibilityLabel,
  configChangeInfo,
  workloadStatusInfo,
  perimeterProviderLabel,
} from "../src/_labels.js";

void describe("workloadStatusInfo", () => {
  test.for([
    {
      tone: "success",
      label: "稼働中",
      status: "deployed",
    },
    {
      tone: "info",
      label: "保留中",
      status: "PENDING",
    },
    {
      tone: "danger",
      label: "エラー",
      status: "error",
    },
    {
      tone: "warning",
      label: "成果物なし",
      status: "missing_artifact",
    },
    {
      tone: "neutral",
      label: "未対応",
      status: "unsupported",
    },
    {
      tone: "neutral",
      label: "custom",
      status: "custom",
    },
    {
      tone: "neutral",
      label: "不明",
      status: "  ",
    },
  ])("$status -> $label", ({ tone, label, status }) => {
    // Act / Assert
    expect(workloadStatusInfo(status)).toEqual({
      tone,
      label,
    });
  });
});

void describe("logLevelInfo", () => {
  test.for([
    {
      tone: "neutral",
      label: "TRACE",
      level: "trace",
    },
    {
      tone: "neutral",
      label: "DEBUG",
      level: "debug",
    },
    {
      tone: "info",
      label: "INFO",
      level: "info",
    },
    {
      tone: "warning",
      label: "WARN",
      level: "warn",
    },
    {
      tone: "warning",
      label: "WARN",
      level: "warning",
    },
    {
      tone: "danger",
      label: "ERROR",
      level: "error",
    },
    {
      tone: "danger",
      label: "FATAL",
      level: "fatal",
    },
    {
      tone: "neutral",
      label: "NOTICE",
      level: "notice",
    },
    {
      tone: "neutral",
      label: "LOG",
      level: "",
    },
  ])("$level -> $label", ({ tone, label, level }) => {
    // Act / Assert
    expect(logLevelInfo(level)).toEqual({
      tone,
      label,
    });
  });
});

void describe("表示名変換", () => {
  test("roleLabel は各ロールを日本語にする", () => {
    // Assert
    expect(roleLabel(Role.ADMIN)).toBe("管理者");
    expect(roleLabel(Role.OPERATOR)).toBe("オペレーター");
    expect(roleLabel(Role.VIEWER)).toBe("閲覧者");
    expect(roleLabel(Role.UNSPECIFIED)).toBe("不明");
  });

  test.for([
    {
      kind: "session",
      expected: "セッション",
    },
    {
      kind: "api_token",
      expected: "API トークン",
    },
    {
      kind: "perimeter",
      expected: "ペリメーター",
    },
    {
      kind: "capability",
      expected: "ケーパビリティ",
    },
    {
      kind: "custom",
      expected: "custom",
    },
    {
      kind: "",
      expected: "不明",
    },
  ])("authKindLabel($kind) -> $expected", ({ kind, expected }) => {
    // Act / Assert
    expect(authKindLabel(kind)).toBe(expected);
  });

  test.for([
    {
      mode: "other",
      expected: "other",
    },
    {
      mode: "",
      expected: "不明",
    },
  ])("authModeLabel($mode) -> $expected", ({ mode, expected }) => {
    // Act / Assert
    expect(authModeLabel(mode)).toBe(expected);
  });

  test.for([
    {
      expected: "なし",
      provider: "none",
    },
    {
      expected: "なし",
      provider: "",
    },
    {
      expected: "custom",
      provider: "custom",
    },
  ])("perimeterProviderLabel($provider) -> $expected", ({ expected, provider }) => {
    // Act / Assert
    expect(perimeterProviderLabel(provider)).toBe(expected);
  });

  test.for([
    {
      runtime: "static",
      expected: "静的ファイル",
    },
    {
      runtime: "",
      expected: "—",
    },
    {
      runtime: "custom",
      expected: "custom",
    },
  ])("runtimeLabel($runtime) -> $expected", ({ runtime, expected }) => {
    // Act / Assert
    expect(runtimeLabel(runtime)).toBe(expected);
  });

  test.for([
    {
      expected: "—",
      visibility: "",
    },
    {
      expected: "custom",
      visibility: "custom",
    },
  ])("visibilityLabel($visibility) -> $expected", ({ expected, visibility }) => {
    // Act / Assert
    expect(visibilityLabel(visibility)).toBe(expected);
  });

  test("configChangeInfo は変更種別を変換する", () => {
    // Assert
    expect(configChangeInfo("add")).toEqual({
      tone: "success",
      label: "追加",
    });
    expect(configChangeInfo("remove")).toEqual({
      tone: "danger",
      label: "削除",
    });
    expect(configChangeInfo("change")).toEqual({
      tone: "warning",
      label: "変更",
    });
    expect(configChangeInfo("")).toEqual({
      tone: "neutral",
      label: "変更",
    });
    expect(configChangeInfo("rename")).toEqual({
      tone: "neutral",
      label: "rename",
    });
  });
});
