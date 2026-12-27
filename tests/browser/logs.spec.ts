import { readFileSync, writeFileSync } from "node:fs";

import type { Page, Locator } from "playwright/test";

import {
  gotoRoute,
  expectRoute,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull, pushConfigCli } from "./_seed.ts";
import { test, expect } from "./_server.ts";
import type { BackendHandle } from "./_server.ts";

function logListCard(page: Page): Locator {
  return page.locator('section[aria-labelledby="log-list-heading"]');
}

async function fetchHistory(page: Page): Promise<void> {
  await Promise.all([
    page.waitForResponse(
      (response) =>
        response.url().endsWith("/motherbase.v1.LogService/ListLogs") &&
        response.request().method() === "POST",
    ),
    page
      .getByRole("button", {
        name: "履歴を取得",
        exact: true,
      })
      .click(),
  ]);
  await expect(
    page.getByRole("button", {
      name: "履歴を取得",
      exact: true,
    }),
  ).toBeEnabled();
}

async function rowIds(page: Page): Promise<number[]> {
  return page.locator("ol li").evaluateAll((rows) =>
    rows.map((row) => {
      const match = /#(\d+)/u.exec(row.textContent ?? "");

      return match?.[1] === undefined ? -1 : Number.parseInt(match[1], 10);
    }),
  );
}

async function maxRowId(page: Page): Promise<number> {
  const ids = await rowIds(page);

  return ids.length === 0 ? 0 : Math.max(...ids);
}

async function navigateViaSidebar(page: Page, route: "logs" | "overview"): Promise<void> {
  const sidebar = page.locator("#app-sidebar");
  const link = sidebar.locator(`a[href="/#/${route}"]`);
  if ((await sidebar.getAttribute("aria-hidden")) === "true") {
    await page
      .getByRole("button", {
        name: "ナビゲーションを開く",
        exact: true,
      })
      .click();
    await expect(sidebar).not.toHaveAttribute("aria-hidden", "true");
    await expect(link).toBeVisible();
  }
  await link.click();
  const labels = {
    logs: "ログ",
    overview: "概要",
  } as const;
  await expect(
    page.getByRole("heading", {
      name: labels[route],
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
}

function configLogTrigger(handle: BackendHandle): () => number {
  const seeded = handle.seeded;
  if (seeded === null) {
    throw new Error("seedFull() must run before configLogTrigger()");
  }
  let index = 0;

  return () => {
    index += 1;
    const current = readFileSync(seeded.configPath, "utf8");
    const next = current.replace(/env: [^\n]+/u, `env: render-log-${String(index)}`);
    writeFileSync(seeded.configPath, next);

    return pushConfigCli(handle, seeded.configPath, `live log ${String(index)}`).revision;
  };
}

test("logs history rows, attributes, filters, no-match messages, clear buffer, and screenshot", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(/ResizeObserver loop completed with undelivered notifications/u);

  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "logs");
  await expectRoute(page, "logs");
  const listCard = logListCard(page);
  await expect(listCard).toContainText(/\d+ \/ \d+ 件を表示（最終受信 ID: #\d+）/u);

  const configRow = page.locator("ol li").filter({ hasText: "configuration pushed" }).first();
  await expect(configRow).toBeVisible();
  const time = configRow.locator("time");
  await expect(time).toHaveAttribute("datetime", /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/u);
  await expect(time).toHaveText(/^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u);
  const infoBadge = configRow.getByText("INFO", { exact: true });
  await expect(infoBadge).toBeVisible();
  await expectModuleClass(infoBadge, /badge-info/u);
  await expect(configRow.locator('[title="ワークロード"]')).toHaveText("—");
  await expect(configRow.locator('[title="ソース"]')).toHaveText("control");
  await expect(configRow.locator("span").filter({ hasText: /^#\d+$/u })).toHaveCount(1);

  // Act / Assert: attributes toggle expands pretty JSON.
  const attrsButton = configRow.getByRole("button", {
    name: "属性を表示",
    exact: true,
  });
  await expect(attrsButton).toHaveAttribute("aria-expanded", "false");
  await attrsButton.click();
  const hideButton = configRow.getByRole("button", {
    name: "属性を隠す",
    exact: true,
  });
  await expect(hideButton).toHaveAttribute("aria-expanded", "true");
  const attrsPre = configRow.locator("pre");
  await expect(attrsPre).toBeVisible();
  await expect(attrsPre).toContainText('"revision": 1');
  await expect(attrsPre).toContainText('"spec_changed": true');
  await hideButton.click();
  await expect(
    configRow.getByRole("button", {
      name: "属性を表示",
      exact: true,
    }),
  ).toHaveAttribute("aria-expanded", "false");
  await expect(attrsPre).toHaveCount(0);

  await page.evaluate(() => window.scrollTo(0, 0));
  await expectNoHOverflow(page);
  await expectScreenshot(page, "logs-list", {
    mask: [page.locator("ol li time")],
  });

  // Act / Assert: workload options include the real workload and filter works.
  const workloadSelect = page.locator("#log-workload");
  const workloadOptions = await workloadSelect.locator("option").allTextContents();
  expect(workloadOptions).toContain("すべて");
  expect(workloadOptions).toContain("ui-demo");
  await workloadSelect.selectOption("ui-demo");
  await fetchHistory(page);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.getByText("ログがありません", { exact: true })).toBeVisible();
  await expect(page.getByText(/条件に一致するログがありません。/u)).toBeVisible();
  await expect(listCard).toContainText(/0 \/ 0 件を表示（最終受信 ID: #0）/u);

  // Act / Assert: ERROR filter either shows only ERROR badges or empty state.
  await workloadSelect.selectOption("");
  const levelSelect = page.locator("#log-level");
  await levelSelect.selectOption("error");
  await fetchHistory(page);
  await expect(page.getByRole("alert")).toHaveCount(0);
  const errorRows = page.locator("ol li");
  if ((await errorRows.count()) === 0) {
    await expect(page.getByText(/条件に一致するログがありません。/u)).toBeVisible();
  } else {
    for (let index = 0; index < (await errorRows.count()); index += 1) {
      await expect(errorRows.nth(index).getByText("ERROR", { exact: true })).toBeVisible();
    }
  }

  // Act / Assert: FATAL is accepted by the server and does not alert.
  await levelSelect.selectOption("fatal");
  await fetchHistory(page);
  await expect(page.getByRole("alert")).toHaveCount(0);
  const fatalRows = page.locator("ol li");
  if ((await fatalRows.count()) === 0) {
    await expect(page.getByText(/条件に一致するログがありません。/u)).toBeVisible();
  } else {
    for (let index = 0; index < (await fatalRows.count()); index += 1) {
      await expect(fatalRows.nth(index).getByText("FATAL", { exact: true })).toBeVisible();
    }
  }

  // Act / Assert: query matches and no-match messages.
  await levelSelect.selectOption("");
  const queryInput = page.locator("#log-query");
  await queryInput.fill("configuration");
  await fetchHistory(page);
  await expect(page.getByRole("alert")).toHaveCount(0);
  const matchedRows = page.locator("ol li").filter({ hasText: "configuration pushed" });
  await expect(matchedRows.first()).toBeVisible();
  await queryInput.fill("no-such-render-log-entry");
  await fetchHistory(page);
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(page.getByText("ログがありません", { exact: true })).toBeVisible();
  await expect(page.getByText(/一致するログがありません/u)).toBeVisible();

  // Act / Assert: clear buffer empties entries but keeps last seen id.
  await queryInput.fill("");
  await fetchHistory(page);
  const beforeClearIds = await rowIds(page);
  const lastSeenBeforeClear = Math.max(...beforeClearIds);
  const clearButton = page.getByRole("button", {
    name: "バッファーをクリア",
    exact: true,
  });
  await expect(clearButton).toBeEnabled();
  await clearButton.click();
  await expect(page.getByText("ログがありません", { exact: true })).toBeVisible();
  await expect(listCard).toContainText(
    new RegExp(`0 / 0 件を表示（最終受信 ID: #${String(lastSeenBeforeClear)}）`, "u"),
  );
  await expect(clearButton).toBeDisabled();
});

test("logs live tail start, trigger, pause, resume deduplication, stop, and route return", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  // Arrange
  // Aborting the live stream on pause/stop/route change surfaces as a failed request.
  diagnostics.allow(/\[requestfailed\].*\/motherbase\.v1\.LogService\/WatchLogs:/u);
  // WebKit reports the virtualizer's measure-driven relayout as a benign loop notification.
  diagnostics.allow(/ResizeObserver loop completed with undelivered notifications/u);
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "logs");
  await expectRoute(page, "logs");
  await expect(
    page.locator("ol li").filter({ hasText: "configuration pushed" }).first(),
  ).toBeVisible();
  await expect(page.getByText("ライブ停止中", { exact: true })).toBeVisible();
  const trigger = configLogTrigger(handle);
  const initialMax = await maxRowId(page);

  // Act: start live tail.
  await page
    .getByRole("button", {
      name: "ライブ開始",
      exact: true,
    })
    .click();
  // Assert
  await expect(page.getByText(/接続中…|ライブ接続中/u)).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "ライブ停止",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "一時停止",
      exact: true,
    }),
  ).toBeEnabled();

  // Act: trigger a real control log and wait for it to stream in.
  trigger();
  // Assert
  await expect.poll(async () => maxRowId(page), { timeout: 15_000 }).toBeGreaterThan(initialMax);
  await expect(page.getByText("ライブ接続中", { exact: true })).toBeVisible();
  const afterTriggerIds = await rowIds(page);
  const firstLiveId = Math.max(...afterTriggerIds);
  expect(afterTriggerIds.filter((id) => id === firstLiveId)).toHaveLength(1);
  const firstLiveRow = page.locator("ol li").filter({ hasText: `#${String(firstLiveId)}` });
  await expect(firstLiveRow).toContainText("configuration pushed");

  // Act: pause, trigger another real log, and verify no appends while paused.
  await page
    .getByRole("button", {
      name: "一時停止",
      exact: true,
    })
    .click();
  await expect(page.getByText("一時停止中", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "再開",
      exact: true,
    }),
  ).toBeVisible();
  await page.waitForTimeout(300);
  trigger();
  await page.waitForTimeout(2000);
  const pausedIds = await rowIds(page);
  expect(Math.max(...pausedIds)).toBe(firstLiveId);

  // Act: resume and verify backlog arrives once with no duplicate ids.
  await page
    .getByRole("button", {
      name: "再開",
      exact: true,
    })
    .click();
  await expect(page.getByText("ライブ接続中", { exact: true })).toBeVisible();
  await expect.poll(async () => maxRowId(page), { timeout: 15_000 }).toBeGreaterThan(firstLiveId);
  const resumedIds = await rowIds(page);
  const resumedLiveId = Math.max(...resumedIds);
  expect(resumedLiveId).toBeGreaterThan(firstLiveId);
  expect(resumedIds.filter((id) => id === firstLiveId)).toHaveLength(1);
  expect(resumedIds.filter((id) => id === resumedLiveId)).toHaveLength(1);
  expect(new Set(resumedIds).size).toBe(resumedIds.length);

  // Act: stop live tail, trigger another log, and verify it does not append.
  await page
    .getByRole("button", {
      name: "ライブ停止",
      exact: true,
    })
    .click();
  await expect(page.getByText("ライブ停止中", { exact: true })).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "ライブ開始",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "一時停止",
      exact: true,
    }),
  ).toBeDisabled();
  await page.waitForTimeout(300);
  trigger();
  await page.waitForTimeout(2000);
  const stoppedIds = await rowIds(page);
  expect(Math.max(...stoppedIds)).toBe(resumedLiveId);

  // Act: start live again to receive backlog, then route away and return.
  await page
    .getByRole("button", {
      name: "ライブ開始",
      exact: true,
    })
    .click();
  await expect(page.getByText("ライブ接続中", { exact: true })).toBeVisible();
  await expect.poll(async () => maxRowId(page), { timeout: 15_000 }).toBeGreaterThan(resumedLiveId);
  const backloggedMax = await maxRowId(page);
  await navigateViaSidebar(page, "overview");
  await expectRoute(page, "overview");
  await navigateViaSidebar(page, "logs");
  await expectRoute(page, "logs");

  // Assert
  await expect(
    page.locator("ol li").filter({ hasText: "configuration pushed" }).first(),
  ).toBeVisible();
  await expect(page.getByText("ライブ停止中", { exact: true })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect
    .poll(async () => maxRowId(page), { timeout: 15_000 })
    .toBeGreaterThanOrEqual(backloggedMax);
  const finalIds = await rowIds(page);
  expect(new Set(finalIds).size).toBe(finalIds.length);
});

test("logs list virtualizes many entries with in-list scrolling and query filtering", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  // WebKit reports the virtualizer's measure-driven relayout as a benign loop
  // notification, and Firefox warns about the scroll-linked absolute rows.
  diagnostics.allow(/ResizeObserver loop completed with undelivered notifications/u);
  diagnostics.allow(/scroll-linked positioning effect/u);

  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  const trigger = configLogTrigger(handle);
  for (let index = 0; index < 30; index += 1) {
    trigger();
  }
  await gotoRoute(page, "logs");
  await expectRoute(page, "logs");
  const list = page.locator("ol");
  const rows = page.locator("ol li");
  const counter = page
    .locator('section[aria-labelledby="log-list-heading"]')
    .getByText(/件を表示（最終受信 ID/u);
  await expect
    .poll(async () => counter.textContent(), { timeout: 15_000 })
    .toMatch(/31 \/ 31 件を表示/u);

  // Assert: the virtualizer renders only a window of the 31 entries.
  const rendered = await rows.count();
  expect(rendered).toBeGreaterThan(0);
  expect(rendered, "virtualizer must not mount every log row").toBeLessThan(31);
  await expectNoHOverflow(page);
  const listMetrics = await list.evaluate((element) => ({
    overflowY: getComputedStyle(element).overflowY,
    clientHeight: element.clientHeight,
    scrollHeight: element.scrollHeight,
  }));
  expect(listMetrics.overflowY).toBe("auto");
  expect(listMetrics.clientHeight).toBeLessThanOrEqual(560);
  await expect
    .poll(async () => list.evaluate((element) => element.scrollHeight), { timeout: 15_000 })
    .toBeGreaterThan(listMetrics.clientHeight);

  // Act / Assert: scrolling inside the list reveals the newest row and swaps the rendered
  // window. Rows taller than the estimate (narrow viewports) grow the total size while
  // scrolling, so repeat the scroll until the bottom stays reached.
  const idsBeforeScroll = await rowIds(page);
  await expect
    .poll(
      async () =>
        list.evaluate((element) => {
          element.scrollTo(0, element.scrollHeight);
          return element.scrollTop + element.clientHeight - element.scrollHeight;
        }),
      { timeout: 15_000 },
    )
    .toBeGreaterThanOrEqual(-5);
  await expect.poll(async () => maxRowId(page), { timeout: 15_000 }).toBe(31);
  const idsAfterScroll = await rowIds(page);
  expect(
    idsAfterScroll.filter((id) => !idsBeforeScroll.includes(id)),
    "scrolling must mount rows outside the initial window",
  ).not.toHaveLength(0);
  // Act / Assert: scrolling back to the top restores the oldest rows.
  await list.evaluate((element) => element.scrollTo(0, 0));
  await expect.poll(async () => Math.min(...(await rowIds(page))), { timeout: 15_000 }).toBe(1);

  // Act / Assert: the search query narrows the virtualized list client-side.
  const queryInput = page.locator("#log-query");
  await queryInput.fill("7");
  await expect
    .poll(async () => counter.textContent(), { timeout: 15_000 })
    .toMatch(/3 \/ 31 件を表示/u);
  const filteredScrollHeight = await list.evaluate((element) => element.scrollHeight);
  expect(filteredScrollHeight).toBeLessThan(listMetrics.scrollHeight);
  await queryInput.fill("no-such-render-log-entry");
  await expect(page.getByText("一致するログがありません", { exact: true })).toBeVisible();
  await expect
    .poll(async () => counter.textContent(), { timeout: 15_000 })
    .toMatch(/0 \/ 31 件を表示/u);

  // Act / Assert: clearing the query restores the full list.
  await queryInput.fill("");
  await expect
    .poll(async () => counter.textContent(), { timeout: 15_000 })
    .toMatch(/31 \/ 31 件を表示/u);
  await expect(
    page.locator("ol li").filter({ hasText: "configuration pushed" }).first(),
  ).toBeVisible();
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});
