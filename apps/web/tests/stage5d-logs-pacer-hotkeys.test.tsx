import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import {
  LogEntrySchema,
  SecretMetadataSchema,
  ListLogsResponseSchema,
  ListSecretsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { LogsPage } from "../src/screens/logs-page.js";
import { SecretsPage } from "../src/screens/secrets-page.js";
import { click, waitFor, findButton, dispatchKey, setFieldValue, inputBySelector } from "./_dom.js";
import { createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const screensDir = resolve(testsDir, "..", "src", "screens");
const logsSource = readFileSync(resolve(screensDir, "logs-page.tsx"), "utf8");
const shellSource = readFileSync(resolve(screensDir, "shell.tsx"), "utf8");
const uiSource = readFileSync(resolve(testsDir, "..", "src", "components", "ui.tsx"), "utf8");

function logEntryOf(id: bigint, message: string) {
  return create(LogEntrySchema, {
    id,
    level: "info",
    source: "app",
    message,
    workload: "web",
    attrsJson: "{}",
    timestamp: "2026-01-02T03:04:05Z",
  });
}

function secretMetadata(name: string) {
  return create(SecretMetadataSchema, {
    name,
    updatedAt: "2026-01-02T03:04:05Z",
    generation: 1,
    activeVersion: 1,
    previousVersion: 0,
  });
}

void describe("Stage 5d: ログ検索の debounce（solid-pacer）", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("logs 画面が @tanstack/solid-pacer を利用する", () => {
    // Assert
    expect(logsSource.includes("@tanstack/solid-pacer"), "solid-pacer の import").toBe(true);
    expect(
      /createDebounce|createThrottle|createQueuer|createBatcher/u.test(logsSource),
      "pacer プリミティブの使用",
    ).toBe(true);
  });

  test("検索クエリの反映は debounce され、既存の「履歴を取得」経路を壊さない", async () => {
    // Arrange
    vi.useFakeTimers();
    const clients = createFakeClients();
    const listLogs = vi.fn<typeof clients.logs.listLogs>(async (request) =>
      create(ListLogsResponseSchema, {
        entries:
          request.query === "needle"
            ? [logEntryOf(2n, "needle line")]
            : [logEntryOf(1n, "started service"), logEntryOf(2n, "needle line")],
      }),
    );
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await vi.advanceTimersByTimeAsync(0);
    expect(view.container.textContent).toContain("2 / 2 件を表示");
    expect(listLogs).toHaveBeenCalledTimes(1);

    // Act: 入力直後は即時反映しない（debounce）
    setFieldValue(inputBySelector(view.container, "#log-query"), "needle");
    await vi.advanceTimersByTimeAsync(0);
    expect(view.container.textContent).toContain("2 / 2 件を表示");
    expect(listLogs).toHaveBeenCalledTimes(1);

    // Act: debounce 経過後にクライアント側フィルターが反映される（追加の取得はしない）
    await vi.advanceTimersByTimeAsync(1000);
    expect(view.container.textContent).toContain("1 / 2 件を表示");
    expect(view.container.textContent).not.toContain("started service");
    expect(listLogs).toHaveBeenCalledTimes(1);

    // Act: 入力を空に戻すと全件表示に戻る
    setFieldValue(inputBySelector(view.container, "#log-query"), "");
    await vi.advanceTimersByTimeAsync(1000);
    expect(view.container.textContent).toContain("2 / 2 件を表示");
    expect(listLogs).toHaveBeenCalledTimes(1);

    // Act: 既存の「履歴を取得」ボタン経路は即時にサーバーへ問い合わせる
    setFieldValue(inputBySelector(view.container, "#log-query"), "needle");
    await vi.advanceTimersByTimeAsync(1000);
    click(findButton(view.container, "履歴を取得"));
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(0);
    expect(listLogs).toHaveBeenLastCalledWith(
      expect.objectContaining({
        level: "",
        query: "needle",
        workload: "",
      }),
    );
    view.unmount();
  });
});

void describe("Stage 5d: キーボード操作の公式経路化（solid-hotkeys）", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("logs 画面と既存キーボード操作が @tanstack/solid-hotkeys を利用する", () => {
    // Assert
    expect(logsSource.includes("@tanstack/solid-hotkeys"), "logs: solid-hotkeys の import").toBe(
      true,
    );
    expect(/createHotkey|defineHotkey|useAppHotkeys/u.test(logsSource), "logs: hotkey 登録").toBe(
      true,
    );
    const shellOrUiUsesHotkeys =
      shellSource.includes("@tanstack/solid-hotkeys") ||
      uiSource.includes("@tanstack/solid-hotkeys");
    expect(shellOrUiUsesHotkeys, "既存 Escape 操作の公式経路化").toBe(true);
  });

  test("「/」でログ検索入力へフォーカスが移動する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.logs.listLogs = vi.fn(async () => create(ListLogsResponseSchema, { entries: [] }));
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await waitFor(() => {
      expect(inputBySelector(view.container, "#log-query")).toBeTruthy();
    });
    expect(document.activeElement).not.toBe(inputBySelector(view.container, "#log-query"));

    // Act
    dispatchKey(document.body, { key: "/" });

    // Assert
    expect(document.activeElement).toBe(inputBySelector(view.container, "#log-query"));
    view.unmount();
  });

  test("既存の Escape 操作（削除モーダルを閉じる）を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.secrets.listSecrets = vi.fn(async () =>
      create(ListSecretsResponseSchema, { secrets: [secretMetadata("DB_PASSWORD")] }),
    );
    const view = mountWithQueryClient(() => <SecretsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("DB_PASSWORD");
    });

    // Act / Assert
    click(findButton(view.container, "削除…"));
    expect(document.body.textContent).toContain("シークレットの削除");
    dispatchKey(window, { key: "Escape" });
    expect(document.body.textContent).not.toContain("シークレットの削除");
    view.unmount();
  });
});
