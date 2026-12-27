import { expect } from "playwright/test";
import type { Page } from "playwright/test";

import { expectRoute } from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull } from "./_seed.ts";
import { test } from "./_server.ts";

const THEME_STORAGE_KEY = "motherbase.theme";

function rootColorSchemeClass(page: Page): Promise<string | null> {
  return page.evaluate(() => {
    const root = document.documentElement;
    if (root.classList.contains("spectrum--dark")) {
      return "spectrum--dark";
    }
    if (root.classList.contains("spectrum--light")) {
      return "spectrum--light";
    }

    return null;
  });
}

function storedTheme(page: Page): Promise<string | null> {
  return page.evaluate((key) => window.localStorage.getItem(key), THEME_STORAGE_KEY);
}

function expectStoredPreference(
  page: Page,
  preference: "system" | "light" | "dark",
): Promise<void> {
  return expect
    .poll(() => storedTheme(page))
    .toMatch(new RegExp(`"preference"\\s*:\\s*"${preference}"`, "u"));
}

async function bodyBackground(page: Page): Promise<string> {
  return page.evaluate(() => getComputedStyle(document.body).backgroundColor);
}

async function openUserMenu(page: Page): Promise<void> {
  const summary = page.locator('summary[aria-label="ユーザーメニュー"]');
  if (!(await page.locator("#theme-preference").isVisible())) {
    await summary.click();
  }
  await expect(page.locator("#theme-preference")).toBeVisible();
}

test("theme preference applies spectrum classes, persists across reloads, and toggles background", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
  await openUserMenu(page);
  const themeSelect = page.locator("#theme-preference");
  await expect(page.locator('label[for="theme-preference"]')).toHaveText("テーマ");
  await expect(themeSelect.locator("option:checked")).toHaveText("システム");
  expect(await storedTheme(page)).toBeNull();
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--light");
  const lightBackground = await bodyBackground(page);

  // Act / Assert: dark preference updates the root class, persists, and repaints.
  await themeSelect.selectOption({ label: "ダーク" });
  await expect(themeSelect.locator("option:checked")).toHaveText("ダーク");
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--dark");
  await expectStoredPreference(page, "dark");
  await expect.poll(() => bodyBackground(page), { timeout: 5000 }).not.toBe(lightBackground);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "overview");
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--dark");
  await expectStoredPreference(page, "dark");
  await openUserMenu(page);
  await expect(page.locator("#theme-preference")).toHaveValue("dark");

  // Act / Assert: light preference restores the light appearance.
  await page.locator("#theme-preference").selectOption({ label: "ライト" });
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--light");
  await expectStoredPreference(page, "light");
  await expect.poll(() => bodyBackground(page), { timeout: 5000 }).toBe(lightBackground);

  // Act / Assert: system preference follows the OS color scheme again.
  await page.locator("#theme-preference").selectOption({ label: "システム" });
  await expectStoredPreference(page, "system");
  await page.emulateMedia({ colorScheme: "dark" });
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--dark");
  await page.emulateMedia({ colorScheme: "light" });
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--light");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});

test("system preference follows OS scheme and theme choice syncs across tabs", async ({
  page,
  fresh: handle,
  context,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
  await openUserMenu(page);
  const themeSelect = page.locator("#theme-preference");
  await themeSelect.selectOption({ label: "システム" });
  await expect(themeSelect.locator("option:checked")).toHaveText("システム");

  // Act / Assert: system preference tracks the emulated OS color scheme.
  await page.emulateMedia({ colorScheme: "dark" });
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--dark");
  await page.emulateMedia({ colorScheme: "light" });
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--light");

  // Act / Assert: a second tab's dark choice propagates through localStorage sync.
  const secondPage = await context.newPage();
  await secondPage.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expectRoute(secondPage, "overview");
  await openUserMenu(secondPage);
  await secondPage.locator("#theme-preference").selectOption({ label: "ダーク" });
  await expect.poll(() => rootColorSchemeClass(secondPage)).toBe("spectrum--dark");
  await expect.poll(() => rootColorSchemeClass(page)).toBe("spectrum--dark");
  await secondPage.close();
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});
