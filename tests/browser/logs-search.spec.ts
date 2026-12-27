import { readFileSync, writeFileSync } from "node:fs";

import { expect } from "playwright/test";
import type { Page } from "playwright/test";

import { gotoRoute, expectRoute } from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull, pushConfigCli } from "./_seed.ts";
import { test } from "./_server.ts";
import type { BackendHandle } from "./_server.ts";

function listCounter(page: Page) {
  return page
    .locator('section[aria-labelledby="log-list-heading"]')
    .getByText(/件を表示（最終受信 ID/u);
}

function triggerLogs(handle: BackendHandle, count: number): void {
  const seeded = handle.seeded;
  if (seeded === null) {
    throw new Error("seedFull() must run before triggerLogs()");
  }
  for (let index = 1; index <= count; index += 1) {
    const current = readFileSync(seeded.configPath, "utf8");
    writeFileSync(
      seeded.configPath,
      current.replace(/env: [^\n]+/u, `env: search-log-${String(index)}`),
    );
    pushConfigCli(handle, seeded.configPath, `search log ${String(index)}`);
  }
}

async function openSeededLogs(page: Page, handle: BackendHandle): Promise<void> {
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "logs");
  await expectRoute(page, "logs");
  await expect(listCounter(page)).toBeVisible();
}

test("log search filters after the debounce window and fetch flushes the pending query", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  triggerLogs(handle, 5);
  await loginViaUi(page, handle);
  await gotoRoute(page, "logs");
  await expectRoute(page, "logs");
  await expect
    .poll(async () => (await listCounter(page).textContent()) ?? "", { timeout: 15_000 })
    .toMatch(/6 \/ 6 件を表示/u);

  // Act / Assert: typing waits out the debounce before the client-side filter applies.
  const queryInput = page.locator("#log-query");
  const typedAt = Date.now();
  await queryInput.fill("debounced-no-match-query");
  await expect
    .poll(async () => (await listCounter(page).textContent()) ?? "", { timeout: 5000 })
    .toMatch(/0 \/ 6 件を表示/u);
  const elapsedMs = Date.now() - typedAt;
  expect(
    elapsedMs,
    `query filter applied after ${String(elapsedMs)}ms; the debounce window must stay >= 200ms`,
  ).toBeGreaterThanOrEqual(200);

  // Act / Assert: fetching history immediately flushes the pending debounced query into the RPC.
  await queryInput.fill("configuration");
  const [response] = await Promise.all([
    page.waitForResponse(
      (candidate) =>
        candidate.url().endsWith("/motherbase.v1.LogService/ListLogs") &&
        candidate.request().method() === "POST",
    ),
    page
      .getByRole("button", {
        name: "履歴を取得",
        exact: true,
      })
      .click(),
  ]);
  expect(response.request().postData() ?? "").toContain("configuration");
  await expect
    .poll(async () => (await listCounter(page).textContent()) ?? "", { timeout: 15_000 })
    .toMatch(/6 \/ 6 件を表示/u);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});

test("slash hotkey focuses the log query and typed slashes stay in the field", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await openSeededLogs(page, handle);
  const queryInput = page.locator("#log-query");
  await expect(queryInput).toHaveAttribute("aria-keyshortcuts", "/");
  await expect(queryInput).not.toBeFocused();
  await page.locator("#main-content").focus();
  await expect(queryInput).not.toBeFocused();

  // Act / Assert: pressing "/" focuses the search field.
  await page.keyboard.press("/");
  await expect(queryInput).toBeFocused();

  // Act / Assert: typing "/" inside the field inserts a character instead of retriggering.
  await page.keyboard.type("/");
  await expect(queryInput).toHaveValue("/");
  await expect(queryInput).toBeFocused();
  await queryInput.fill("");
  await expect
    .poll(async () => (await listCounter(page).textContent()) ?? "", { timeout: 5000 })
    .toMatch(/1 \/ 1 件を表示/u);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});
