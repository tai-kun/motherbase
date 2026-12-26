import type { Page, TestInfo } from "playwright/test";

import {
  gotoRoute,
  expectRoute,
  expectContrast,
  expectOpenModal,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
  expectModalFocusTrap,
  expectBackgroundInert,
} from "./_assert.ts";
import { loginViaUi, loginOidcViaUi, setupAdminViaUi } from "./_auth.ts";
import { seedFull, createAdminTokenViaCli } from "./_seed.ts";
import { test, expect } from "./_server.ts";

test.afterEach(async ({ page }, testInfo) => {
  if (testInfo.status === testInfo.expectedStatus) {
    await page.close();
  }
});

function isChromiumProject(testInfo: TestInfo, name: string): boolean {
  return testInfo.project.name === name;
}

function browserName(page: Page): string {
  return page.context().browser()?.browserType().name() ?? "";
}

test("tokens screen shows empty state and defaults new token role to viewer", async ({
  page,
  fresh: handle,
}) => {
  // Act
  await setupAdminViaUi(page, handle);
  await gotoRoute(page, "tokens");
  await expectRoute(page, "tokens");

  // Assert
  const listCard = page.locator('section[aria-labelledby="token-list-heading"]');
  await expect(listCard).toContainText("API トークンがまだありません");
  await expect(listCard).toContainText("0 件");
  await expect(listCard).not.toContainText("有効");
  const createCard = page.locator('section[aria-labelledby="token-create-heading"]');
  await expect(createCard).toContainText("既定で閲覧者（最小権限）");
  await expect(page.locator("#token-role option:checked")).toHaveText("閲覧者");
  await expect(page.locator("#token-name")).toHaveAttribute("placeholder", "例: ci-deploy");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);
});

test("admin token creation shows one-time secret, copies, closes, and stays absent after reload", async ({
  page,
  fresh: handle,
}, testInfo) => {
  // Arrange
  await setupAdminViaUi(page, handle);
  await gotoRoute(page, "tokens");
  await expectRoute(page, "tokens");
  const tokenName = "render-admin";
  await page.locator("#token-name").fill(tokenName);
  await page.locator("#token-role").selectOption({ label: "管理者" });
  await expect(page.locator("#token-role option:checked")).toHaveText("管理者");
  const createButton = page.getByRole("button", {
    name: "トークンを作成",
    exact: true,
  });
  await expectModuleClass(createButton, /buttonPrimary/u);
  await expectContrast(createButton, 4.5);

  // Act
  await createButton.click();

  // Assert
  const panel = page.locator('section[aria-labelledby="created-token-heading"]');
  await expect(panel).toBeVisible();
  await expect(panel).toHaveAttribute("role", "status");
  await expect(panel).toContainText("API トークンを作成しました");
  await expect(panel).toContainText("シークレットは一度だけ表示");
  await expect(panel).toContainText(
    "このシークレットはこの画面を離れると再表示できません。安全な場所に保存してください。",
  );
  const secret = handle.registerSecret(((await panel.locator("pre").textContent()) ?? "").trim());
  expect(secret).toMatch(/^mb_/u);
  expect(secret.length).toBeGreaterThanOrEqual(16);
  const preFont = await panel
    .locator("pre")
    .evaluate((element) => getComputedStyle(element).fontFamily);
  expect(preFont).toContain("Source Code Pro");
  const panelValues = panel.locator("dl dd");
  await expect(panelValues.nth(0)).toHaveText(tokenName);
  await expect(panelValues.nth(1)).toHaveText("管理者");
  const prefix = ((await panelValues.nth(2).textContent()) ?? "").trim();
  expect(prefix).not.toBe("");
  expect(prefix).not.toBe("—");

  const tokenRow = page.locator("table tbody tr", { hasText: tokenName });
  await expect(tokenRow).toContainText("管理者");
  await expect(tokenRow).toContainText("有効");
  await expect(tokenRow).toContainText(prefix);
  expect(await tokenRow.innerText()).not.toContain(secret);
  const revokeButton = tokenRow.getByRole("button", {
    name: "失効…",
    exact: true,
  });
  await expect(revokeButton).toBeVisible();
  await expectContrast(revokeButton, 4.5);
  await expectModuleClass(revokeButton, /buttonDanger/u);

  const copyButton = panel.getByRole("button", {
    name: "シークレットをコピー",
    exact: true,
  });
  await expect(copyButton).toBeVisible();
  if (isChromiumProject(testInfo, "chromium-desktop")) {
    await expectScreenshot(page, "tokens-secret-panel", {
      mask: [
        panel.locator("pre"),
        panelValues.nth(2),
        tokenRow.locator("td").nth(2),
        tokenRow.locator("td").nth(3),
        tokenRow.locator("td").nth(4),
      ],
    });
  }

  if (browserName(page) === "chromium") {
    await page.context().grantPermissions(["clipboard-read", "clipboard-write"], {
      origin: handle.baseUrl,
    });
    await copyButton.click();
    await expect(
      panel.getByRole("button", {
        name: "コピーしました",
        exact: true,
      }),
    ).toBeVisible();
    const clipboardText = await page.evaluate(() => navigator.clipboard.readText());
    expect(clipboardText).toBe(secret);
  }

  await panel
    .getByRole("button", {
      name: "閉じる",
      exact: true,
    })
    .click();
  await expect(panel).toHaveCount(0);
  expect(await page.locator("body").innerText()).not.toContain(secret);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "tokens");
  const reloadedRow = page.locator("table tbody tr", { hasText: tokenName });
  await expect(reloadedRow).toContainText("管理者");
  await expect(reloadedRow).toContainText("有効");
  await expect(reloadedRow).toContainText(prefix);
  expect(await page.locator("body").innerText()).not.toContain(secret);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  if (isChromiumProject(testInfo, "chromium-desktop")) {
    await expectScreenshot(page, "tokens-list", {
      mask: [
        reloadedRow.locator("td").nth(2),
        reloadedRow.locator("td").nth(3),
        reloadedRow.locator("td").nth(4),
      ],
    });
  }
});

test("revoke modal traps focus, closes on Escape, and persists revocation", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  createAdminTokenViaCli(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "tokens");
  await expectRoute(page, "tokens");
  const row = page.locator("table tbody tr", { hasText: "e2e-admin" });
  await expect(row).toContainText("管理者");
  await expect(row).toContainText("有効");
  const prefix = ((await row.locator("td").nth(2).textContent()) ?? "").trim();
  const revokeButton = row.getByRole("button", {
    name: "失効…",
    exact: true,
  });
  await expectContrast(revokeButton, 4.5);
  await expectModuleClass(revokeButton, /buttonDanger/u);

  // Act
  await revokeButton.click();

  // Assert
  const dialog = await expectOpenModal(page, "API トークンの失効");
  await expect(dialog).toContainText("e2e-admin");
  await expect(dialog).toContainText(prefix);
  await expect(dialog).toContainText("この操作は元に戻せません。");
  await expectModuleClass(dialog, /dialogDanger/u);
  await expectBackgroundInert(dialog);
  await expectModalFocusTrap(page, dialog);
  const box = await dialog.boundingBox();
  const viewport = page.viewportSize();
  expect(box).not.toBeNull();
  if (box !== null && viewport !== null) {
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(viewport.width + 1);
    expect(box.width).toBeLessThanOrEqual(Math.min(560, viewport.width - 32) + 1);
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height).toBeLessThanOrEqual(viewport.height + 1);
  }

  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(revokeButton).toBeFocused();

  await revokeButton.click();
  const confirmDialog = await expectOpenModal(page, "API トークンの失効");
  await confirmDialog
    .getByRole("button", {
      name: "失効する",
      exact: true,
    })
    .click();
  await expect(confirmDialog).toHaveCount(0);
  await expect(
    page.getByRole("status").filter({ hasText: "API トークン「e2e-admin」を失効しました。" }),
  ).toBeVisible();
  const revokedRow = page.locator("table tbody tr", { hasText: "e2e-admin" });
  await expect(revokedRow.locator("td").nth(5)).toHaveText("失効済み");
  await expect(revokedRow.locator("td").nth(6)).toHaveText("—");
  await expect(
    revokedRow.getByRole("button", {
      name: "失効…",
      exact: true,
    }),
  ).toHaveCount(0);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "tokens");
  const persistedRow = page.locator("table tbody tr", { hasText: "e2e-admin" });
  await expect(persistedRow.locator("td").nth(5)).toHaveText("失効済み");
  await expect(persistedRow.locator("td").nth(6)).toHaveText("—");
  await expect(
    persistedRow.getByRole("button", {
      name: "失効…",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});

test("viewer OIDC session sees permission error and no token controls", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(
    /Failed to load resource: the server responded with a status of 403 \(Forbidden\)/u,
  );
  diagnostics.allow(/Layout was forced before the page was fully loaded/u);

  // Arrange
  await seedFull(handle);
  handle.oidc.setClaims({
    sub: "oidc-viewer-sub",
    name: "OIDC Viewer",
    email: "oidc-viewer@example.com",
    preferred_username: "oidc-viewer",
  });
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();
  await loginOidcViaUi(page, handle, {
    expectedRoute: "overview",
    expectedUsername: "oidc-viewer",
  });

  // Act
  await gotoRoute(page, "tokens");
  await expectRoute(page, "tokens");

  // Assert
  const errorAlert = page.getByRole("alert");
  await expect(errorAlert).toContainText("API トークンの管理には管理者権限が必要です。");
  await expect(
    errorAlert.getByRole("button", {
      name: "再試行",
      exact: true,
    }),
  ).toBeVisible();
  await expect(page.locator("#token-name")).toHaveCount(0);
  await expect(page.locator("#token-role")).toHaveCount(0);
  await expect(page.locator('section[aria-labelledby="token-create-heading"]')).toHaveCount(0);
  await expect(page.locator('section[aria-labelledby="token-list-heading"]')).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "トークンを作成",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("API トークンがまだありません");
  await expectNoHOverflow(page);
});
