import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import {
  LogEntrySchema,
  ListLogsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import type { LogEntry } from "@motherbase/api";
import { flush } from "solid-js";
import { vi, test, expect, describe } from "vite-plus/test";

import { LogsPage } from "../src/screens/logs-page.js";
import { click, waitFor, findButton } from "./_dom.js";
import { createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const logsSource = readFileSync(resolve(testsDir, "..", "src", "screens", "logs-page.tsx"), "utf8");

const HISTORY_SIZE = 200;

function logEntry(id: bigint, message: string): LogEntry {
  return create(LogEntrySchema, {
    id,
    level: "info",
    source: "app",
    message,
    workload: "web",
    attrsJson: '{"a":1}',
    timestamp: "2026-01-02T03:04:05Z",
  });
}

function renderedRowCount(root: ParentNode): number {
  return root.querySelectorAll("li").length;
}

function scrollToBottom(root: ParentNode): void {
  const list = root.querySelector("ol");
  if (list === null) {
    throw new Error("ログ一覧の ol 要素が見つかりません");
  }
  const elements: Element[] = [list];
  if (list.parentElement !== null) {
    elements.push(list.parentElement);
  }
  for (const element of elements) {
    element.scrollTop = 10_000_000;
    element.dispatchEvent(new Event("scroll"));
  }
  window.scrollTo(0, 10_000_000);
  window.dispatchEvent(new Event("scroll"));
  flush();
}

void describe("Stage 5d: ログ履歴リストの仮想化（solid-virtual）", () => {
  test("logs 画面が @tanstack/solid-virtual を利用する", () => {
    // Assert
    expect(logsSource.includes("@tanstack/solid-virtual"), "solid-virtual の import").toBe(true);
    expect(/createVirtualizer|createWindowVirtualizer/u.test(logsSource), "仮想化 API の使用").toBe(
      true,
    );
  });

  test("多数のログでも描画 DOM を仮想化で上限内に保ち、スクロールで末尾を表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    const entries = Array.from({ length: HISTORY_SIZE }, (_, index) =>
      logEntry(BigInt(index + 1), `log message ${index + 1}`),
    );
    const listLogs = vi.fn<typeof clients.logs.listLogs>(async () =>
      create(ListLogsResponseSchema, { entries }),
    );
    clients.logs.listLogs = listLogs;
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain(`${HISTORY_SIZE} / ${HISTORY_SIZE} 件を表示`);
    });
    const count = renderedRowCount(view.container);
    expect(count, "仮想化により全件レンダリングしない").toBeLessThan(HISTORY_SIZE);
    expect(count, "先頭ウィンドウは表示される").toBeGreaterThan(0);
    expect(count, "描画数はビューポート＋オーバースキャンの上限内").toBeLessThanOrEqual(80);
    expect(view.container.textContent).toContain("log message 1");

    // Act: 行内操作（属性展開）が仮想化後も機能する
    click(findButton(view.container, "属性を表示"));
    expect(view.container.textContent).toContain('"a": 1');
    click(findButton(view.container, "属性を隠す"));
    expect(view.container.textContent).not.toContain('"a": 1');

    // Act: スクロールで末尾のログが描画される
    scrollToBottom(view.container);
    await waitFor(() => {
      expect(view.container.textContent).toContain("log message 200");
    });
    view.unmount();
  });

  test("仮想化されても検索クエリの件数表示と絞り込み結果を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    const entries = [
      logEntry(1n, "started service"),
      logEntry(2n, "needle line"),
      logEntry(3n, "other line"),
    ];
    clients.logs.listLogs = vi.fn<typeof clients.logs.listLogs>(async (request) =>
      create(ListLogsResponseSchema, {
        entries: request.query === "needle" ? [logEntry(2n, "needle line")] : entries,
      }),
    );
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("3 / 3 件を表示");
    });

    // Act / Assert
    expect(renderedRowCount(view.container)).toBeLessThanOrEqual(80);
    expect(view.container.textContent).toContain("needle line");
    view.unmount();
  });
});
