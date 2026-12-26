import type { Page, Locator } from "playwright/test";

import { gotoRoute, expectRoute, expectScreenshot, expectNoHOverflow } from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull } from "./_seed.ts";
import { test, expect } from "./_server.ts";

function metaValue(scope: Locator, term: string): Locator {
  return scope.locator("dl > div").filter({ hasText: term }).locator("dd");
}

function parseTokyoTimestamp(value: string): number {
  const match = /^(\d{4})\/(\d{2})\/(\d{2}) (\d{2}):(\d{2}):(\d{2})$/u.exec(value.trim());
  if (match === null) {
    throw new Error(`unexpected timestamp format: ${JSON.stringify(value)}`);
  }
  const iso = `${match[1] ?? ""}-${match[2] ?? ""}-${match[3] ?? ""}T${match[4] ?? ""}:${match[5] ?? ""}:${match[6] ?? ""}+09:00`;
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) {
    throw new Error(`unable to parse timestamp: ${JSON.stringify(value)}`);
  }

  return parsed;
}

function actionButton(page: Page, name: string): Locator {
  return page.getByRole("button", {
    name,
    exact: true,
  });
}

function statusBanner(page: Page, text: string): Locator {
  return page.locator('[role="status"]').filter({ hasText: text });
}

async function fillKvTarget(
  page: Page,
  namespace: string,
  key: string,
  ttl: string,
  value: string,
): Promise<void> {
  await page.locator("#kv-namespace").fill(namespace);
  await page.locator("#kv-key").fill(key);
  await page.locator("#kv-ttl").fill(ttl);
  await page.locator("#kv-value").fill(value);
}

async function fillLeaseTarget(
  page: Page,
  name: string,
  holder: string,
  ttl: string,
): Promise<void> {
  await page.locator("#lease-namespace").fill("jobs");
  await page.locator("#lease-name").fill(name);
  await page.locator("#lease-holder").fill(holder);
  await page.locator("#lease-ttl").fill(ttl);
}

test("KV text get/set, missing, TTL validation and expiry, binary base64, and delete", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "kv");
  await expectRoute(page, "kv");

  const kvCard = page.locator('section[aria-labelledby="kv-heading"]');
  const leaseCard = page.locator('section[aria-labelledby="lease-heading"]');
  const setRequests: string[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/motherbase.v1.KVService/Set")) {
      setRequests.push(request.url());
    }
  });

  // Act: invalid TTL is rejected client-side with no request.
  await fillKvTarget(page, "cache", "kv-text", "abc", "kv text value");
  await actionButton(page, "保存").click();
  // Assert
  await expect(page.getByRole("alert")).toContainText(
    "TTL は 0 以上の整数（秒）で入力してください。",
  );
  expect(setRequests).toHaveLength(0);
  await expect(
    kvCard.getByRole("button", {
      name: "取得",
      exact: true,
    }),
  ).toBeEnabled();

  // Act: save without expiry and get it back.
  await fillKvTarget(page, "cache", "kv-text", "0", "kv text value");
  await actionButton(page, "保存").click();
  // Assert
  await expect(statusBanner(page, "キー「kv-text」を保存しました")).toContainText(
    "キー「kv-text」を保存しました（有効期限: 無期限）。",
  );
  expect(setRequests).toHaveLength(1);
  await actionButton(page, "取得").click();
  await expect(kvCard.getByText("cache / kv-text", { exact: true })).toBeVisible();
  await expect(kvCard.getByText("発見", { exact: true })).toBeVisible();
  await expect(metaValue(kvCard, "サイズ")).toHaveText("13 B");
  await expect(metaValue(kvCard, "有効期限")).toHaveText("無期限");
  await expect(kvCard.getByText("値（UTF-8）", { exact: true })).toBeVisible();
  await expect(kvCard.locator("pre")).toHaveText("kv text value");

  // Act: missing key.
  await page.locator("#kv-key").fill("kv-missing");
  await actionButton(page, "取得").click();
  // Assert
  await expect(statusBanner(page, "キー「kv-missing」は名前空間")).toContainText(
    "キー「kv-missing」は名前空間「cache」に見つかりませんでした。",
  );
  await expect(kvCard.getByText("発見", { exact: true })).toHaveCount(0);
  await expect(kvCard.locator("pre")).toHaveCount(0);

  // Act: save with TTL and inspect formatting of expiry.
  await fillKvTarget(page, "cache", "kv-ttl", "60", "ttl value");
  await actionButton(page, "保存").click();
  // Assert
  const saveNotice = statusBanner(page, "キー「kv-ttl」を保存しました");
  await expect(saveNotice).toContainText("キー「kv-ttl」を保存しました（有効期限: ");
  const noticeText = (await saveNotice.textContent()) ?? "";
  const noticeMatch = /有効期限: ([^）]+)）/u.exec(noticeText);
  expect(noticeMatch?.[1]).toMatch(/^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u);
  const noticeExpiry = parseTokyoTimestamp(noticeMatch?.[1] ?? "");
  const nowAfterSave = Date.now();
  expect(noticeExpiry).toBeGreaterThan(nowAfterSave + 40_000);
  expect(noticeExpiry).toBeLessThan(nowAfterSave + 90_000);
  await actionButton(page, "取得").click();
  await expect(kvCard.getByText("cache / kv-ttl", { exact: true })).toBeVisible();
  await expect(metaValue(kvCard, "サイズ")).toHaveText("9 B");
  const expiryText = await metaValue(kvCard, "有効期限").textContent();
  expect(expiryText).toMatch(/^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u);
  const expiryEpoch = parseTokyoTimestamp(expiryText ?? "");
  expect(expiryEpoch).toBeGreaterThan(Date.now() + 35_000);
  expect(expiryEpoch).toBeLessThan(Date.now() + 90_000);
  await expect(kvCard.locator("pre")).toHaveText("ttl value");

  // Act: fetch seeded binary value.
  await page.locator("#kv-key").fill("render-bin");
  await page.locator("#kv-value").fill("");
  await actionButton(page, "取得").click();
  // Assert
  await expect(statusBanner(page, "この値は UTF-8 テキストではないため")).toContainText(
    "この値は UTF-8 テキストではないため Base64 で表示しています。",
  );
  await expect(kvCard.getByText("cache / render-bin", { exact: true })).toBeVisible();
  await expect(metaValue(kvCard, "サイズ")).toHaveText("3 B");
  await expect(kvCard.getByText("値（Base64 表示）", { exact: true })).toBeVisible();
  await expect(kvCard.locator("pre")).toHaveText("/wBB");
  await expect(kvCard).not.toContainText("\uFFFD");
  await expect(page.locator("#kv-value")).toHaveValue("");

  // Act: delete seeded key through confirmation modal.
  await page.locator("#kv-key").fill("render-key");
  await actionButton(page, "削除…").click();
  const dialog = page.getByRole("dialog", {
    name: "キーの削除",
    exact: true,
  });
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText(
    "名前空間「cache」のキー「render-key」を削除します。この操作は元に戻せません。",
  );
  await dialog
    .getByRole("button", {
      name: "削除する",
      exact: true,
    })
    .click();
  // Assert
  await expect(dialog).toHaveCount(0);
  await expect(statusBanner(page, "キー「render-key」を削除しました。")).toBeVisible();
  await actionButton(page, "取得").click();
  await expect(statusBanner(page, "キー「render-key」は名前空間")).toContainText(
    "キー「render-key」は名前空間「cache」に見つかりませんでした。",
  );
  await expect(kvCard.getByText("発見", { exact: true })).toHaveCount(0);
  await expect(leaseCard).toBeVisible();
});

test("KV lease validation, acquire, rival retention, renew, release, and masked screenshot", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "kv");
  await expectRoute(page, "kv");

  const kvCard = page.locator('section[aria-labelledby="kv-heading"]');
  const leaseCard = page.locator('section[aria-labelledby="lease-heading"]');
  const leaseRequests: string[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/motherbase.v1.KVService/LeaseAcquire")) {
      leaseRequests.push(request.url());
    }
  });
  const renewButton = actionButton(page, "更新");
  const releaseButton = actionButton(page, "解放");
  await expect(renewButton).toBeDisabled();
  await expect(releaseButton).toBeDisabled();

  // Act: invalid lease TTL values are rejected client-side without requests.
  for (const ttl of ["0", "", "abc"]) {
    await fillLeaseTarget(page, "render-lock", "worker-1", ttl);
    await actionButton(page, "リース取得").click();
    await expect(page.getByRole("alert")).toContainText(
      "リースの TTL は 1 以上の整数（秒）で入力してください。",
    );
    expect(leaseRequests).toHaveLength(0);
  }

  // Act: acquire a fresh lease.
  await fillLeaseTarget(page, "render-lock", "worker-1", "30");
  await actionButton(page, "リース取得").click();
  // Assert
  await expect(statusBanner(page, "リース「render-lock」を取得しました")).toBeVisible();
  expect(leaseRequests).toHaveLength(1);
  await expect(leaseCard.getByText("jobs / render-lock", { exact: true })).toBeVisible();
  await expect(leaseCard.getByText("保持中", { exact: true })).toBeVisible();
  const leaseIdValue = metaValue(leaseCard, "リース ID");
  const leaseId = ((await leaseIdValue.textContent()) ?? "").trim();
  expect(leaseId).not.toBe("");
  expect(leaseId).not.toBe("—");
  await expect(metaValue(leaseCard, "フェンシングトークン")).toHaveText("1");
  await expect(metaValue(leaseCard, "ホルダー")).toHaveText("worker-1");
  const initialExpiryText = ((await metaValue(leaseCard, "有効期限").textContent()) ?? "").trim();
  expect(initialExpiryText).toMatch(/^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u);
  const initialExpiryEpoch = parseTokyoTimestamp(initialExpiryText);
  expect(initialExpiryEpoch).toBeGreaterThan(Date.now() + 10_000);
  expect(initialExpiryEpoch).toBeLessThan(Date.now() + 40_000);
  await expect(renewButton).toBeEnabled();
  await expect(releaseButton).toBeEnabled();

  // Act: rival holder fails to acquire; current lease info must remain.
  await page.locator("#lease-holder").fill("worker-2");
  await actionButton(page, "リース取得").click();
  // Assert
  await expect(
    statusBanner(
      page,
      "リースを取得できませんでした（既に保持されています）。保持中のリース情報は維持しています。",
    ),
  ).toBeVisible();
  expect(leaseRequests).toHaveLength(2);
  await expect(leaseCard.getByText("保持中", { exact: true })).toBeVisible();
  await expect(leaseIdValue).toHaveText(leaseId);
  await expect(metaValue(leaseCard, "フェンシングトークン")).toHaveText("1");
  await expect(metaValue(leaseCard, "ホルダー")).toHaveText("worker-1");
  await expect(renewButton).toBeEnabled();
  await expect(releaseButton).toBeEnabled();

  // Act: renew extends the lease.
  await page.locator("#lease-ttl").fill("60");
  await renewButton.click();
  // Assert
  await expect(statusBanner(page, "リース「render-lock」を更新しました")).toBeVisible();
  await expect(leaseIdValue).toHaveText(leaseId);
  await expect(metaValue(leaseCard, "フェンシングトークン")).toHaveText("1");
  await expect(metaValue(leaseCard, "ホルダー")).toHaveText("worker-1");
  const renewedExpiryText = ((await metaValue(leaseCard, "有効期限").textContent()) ?? "").trim();
  const renewedExpiryEpoch = parseTokyoTimestamp(renewedExpiryText);
  expect(renewedExpiryEpoch).toBeGreaterThan(initialExpiryEpoch + 10_000);
  await expect(renewButton).toBeEnabled();
  await expect(releaseButton).toBeEnabled();

  // Act: populate KV result and capture masked screenshot before release.
  const closeNotice = page.getByRole("button", {
    name: "通知を閉じる",
    exact: true,
  });
  if ((await closeNotice.count()) > 0) {
    await closeNotice.click();
  }
  await fillKvTarget(page, "cache", "render-key", "0", "");
  await actionButton(page, "取得").click();
  await expect(kvCard.getByText("cache / render-key", { exact: true })).toBeVisible();
  await expect(kvCard.locator("pre")).toHaveText("render-value");
  await expectNoHOverflow(page);
  await page.evaluate(() => window.scrollTo(0, 0));
  await expectScreenshot(page, "kv-result", {
    mask: [leaseIdValue, metaValue(leaseCard, "有効期限")],
  });

  // Act: release the lease.
  await releaseButton.click();
  // Assert
  await expect(statusBanner(page, "リース「render-lock」を解放しました。")).toBeVisible();
  await expect(leaseCard.getByText("保持中", { exact: true })).toHaveCount(0);
  await expect(leaseCard.getByText("フェンシングトークン", { exact: true })).toHaveCount(0);
  await expect(renewButton).toBeDisabled();
  await expect(releaseButton).toBeDisabled();
});
