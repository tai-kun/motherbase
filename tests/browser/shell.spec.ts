import type { Page, Route, Locator, TestInfo } from "playwright/test";

import {
  gotoRoute,
  expectHash,
  expectRoute,
  expectTitle,
  ROUTE_LABELS,
  expectContrast,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import type { RouteId } from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull, connectJson } from "./_seed.ts";
import type { JsonValue, JsonObject } from "./_seed.ts";
import { test, expect } from "./_server.ts";

test.afterEach(async ({ page }, testInfo) => {
  if (testInfo.status === testInfo.expectedStatus) {
    await page.close();
  }
});

const ROUTE_ORDER: readonly RouteId[] = [
  "overview",
  "config",
  "workloads",
  "sqlite",
  "secrets",
  "logs",
  "kv",
  "s3",
  "tokens",
  "passkeys",
];

function isJsonObject(value: JsonValue | undefined): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function requireJsonObject(value: JsonValue | undefined, label: string): JsonObject {
  if (!isJsonObject(value)) {
    throw new Error(`${label} is not an object`);
  }

  return value;
}

async function expectSettledContrast(locator: Locator, min = 4.5): Promise<void> {
  await expect
    .poll(async () => locator.evaluate((element) => element.getAnimations().length))
    .toBe(0);
  await expectContrast(locator, min);
}

function overviewScreenshotMasks(page: Page): Locator[] {
  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  const configSection = page.locator('section[aria-labelledby="config-heading"]');
  const hostMeta = hostSection.locator("p").first();
  const hostGrid = hostSection.locator("xpath=./div[2]/div[1]");
  const configRows = configSection.locator("xpath=.//dl/div");

  return [hostMeta, hostGrid, configRows.nth(1), configRows.nth(3)];
}

async function waitForHostLoaded(page: Page): Promise<void> {
  await expect(
    page.locator('section[aria-labelledby="host-heading"]').getByText("3 秒ごとに更新"),
  ).toBeVisible();
}

async function openSeededShell(page: Page, handle: Parameters<typeof seedFull>[0]): Promise<void> {
  await seedFull(handle);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
}

async function holdOverviewRoutes(page: Page): Promise<() => void> {
  let release: (() => void) | undefined;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const handler = async (route: Route): Promise<void> => {
    await gate;
    await route.continue();
  };
  await page.route("**/motherbase.v1.HostService/GetHostMetrics", handler);
  await page.route("**/motherbase.v1.WorkloadService/ListWorkloads", handler);
  await page.route("**/motherbase.v1.ConfigService/GetConfig", handler);

  return () => {
    if (release === undefined) {
      throw new Error("release callback was not initialized");
    }
    release();
  };
}

function isChromiumProject(testInfo: TestInfo, name: string): boolean {
  return testInfo.project.name === name;
}

test("sidebar routes update heading, title, hash, aria-current, history, and layout", async ({
  page,
  fresh: handle,
}, testInfo) => {
  // Arrange
  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await openSeededShell(page, handle);
  await waitForHostLoaded(page);
  if (isChromiumProject(testInfo, "chromium-desktop")) {
    await expectScreenshot(page, "overview-light", { mask: overviewScreenshotMasks(page) });
  }

  const sidebar = page.locator("#app-sidebar");
  const links = sidebar.locator('a[href^="/#/"]');
  await expect(links).toHaveCount(ROUTE_ORDER.length);
  for (const [index, route] of ROUTE_ORDER.entries()) {
    const link = links.nth(index);
    await expect(link).toHaveAttribute("href", `/#/${route}`);
    await expect(link).toHaveAccessibleName(ROUTE_LABELS[route]);
  }

  const layout = await page.evaluate(() => {
    const sidebarElement = document.querySelector<HTMLElement>("#app-sidebar");
    const mainElement = document.querySelector<HTMLElement>("#main-content");
    if (sidebarElement === null || mainElement === null) {
      throw new Error("shell regions are missing");
    }
    const sidebarRect = sidebarElement.getBoundingClientRect();
    const mainRect = mainElement.getBoundingClientRect();

    return {
      mainLeft: mainRect.left,
      mainWidth: mainRect.width,
      sidebarRight: sidebarRect.right,
      sidebarWidth: sidebarRect.width,
    };
  });
  expect(layout.sidebarWidth).toBeGreaterThan(200);
  expect(layout.sidebarRight).toBeLessThanOrEqual(layout.mainLeft + 0.5);
  expect(layout.mainWidth).toBeGreaterThan(600);

  // Act / Assert
  for (const route of ROUTE_ORDER) {
    const link = page.locator(`#app-sidebar a[href="/#/${route}"]`);
    await link.click();
    await expectRoute(page, route);
    await expect(link).toHaveAttribute("aria-current", "page");
    await expect(page.locator("#app-sidebar a[aria-current]")).toHaveCount(1);
    await expectModuleClass(link, /navLinkActive/u);
    await expectNoHOverflow(page);
  }

  await page.evaluate(() => {
    window.history.back();
  });
  await expectRoute(page, "tokens");
  await expect(page.locator('#app-sidebar a[href="/#/tokens"]')).toHaveAttribute(
    "aria-current",
    "page",
  );

  await page.evaluate(() => {
    window.history.forward();
  });
  await expectRoute(page, "passkeys");
  await expect(page.locator('#app-sidebar a[href="/#/passkeys"]')).toHaveAttribute(
    "aria-current",
    "page",
  );
});

test("bare hashes normalize to overview while unknown hashes show 404 without rewriting", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await openSeededShell(page, handle);

  // Act / Assert: unknown hash renders the 404 screen and keeps the URL untouched.
  await page.evaluate(() => {
    window.location.hash = "#/does-not-exist";
  });
  await expect(
    page.getByRole("heading", {
      name: "ページが見つかりません",
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
  await expectTitle(page, "ページが見つかりません - MotherBase");
  await expectHash(page, "#/does-not-exist");
  await expect(
    page.getByText("指定されたページは存在しません（404）。URL を確認してください。"),
  ).toBeVisible();
  await expectNoHOverflow(page);
  await page
    .getByRole("link", {
      name: "概要へ戻る",
      exact: true,
    })
    .click();
  await expectRoute(page, "overview");

  // Act / Assert: bare and root hashes fall back to overview.
  await page.evaluate(() => {
    window.location.hash = "#";
  });
  await expectRoute(page, "overview");
  await expectHash(page, "#/overview");

  await page.evaluate(() => {
    window.location.hash = "#/";
  });
  await expectRoute(page, "overview");
  await expectHash(page, "#/overview");

  await page.goto(`${handle.baseUrl}/`, { waitUntil: "domcontentloaded" });
  await expectRoute(page, "overview");
  await expectTitle(page, "概要 - MotherBase");
  await expectHash(page, "#/overview");
  await expectNoHOverflow(page);
});

test("skip link focuses main content and user panel shows identity details", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await openSeededShell(page, handle);

  // Act / Assert
  const skipLink = page.getByRole("link", {
    name: "本文へスキップ",
    exact: true,
  });
  await expect(skipLink).toHaveAttribute("href", "#main-content");
  await page.keyboard.press("Tab");
  await expect(skipLink).toBeFocused();
  await expect
    .poll(async () => (await skipLink.boundingBox())?.y ?? -100)
    .toBeGreaterThanOrEqual(0);
  await page.keyboard.press("Enter");
  await expect(page.locator("#main-content")).toBeFocused();

  const summary = page.locator('summary[aria-label="ユーザーメニュー"]');
  await expect(summary).toContainText(handle.adminUsername);
  await expect(summary).toContainText("管理者");
  await summary.click();
  const details = summary.locator("..");
  await expect(
    details.getByRole("button", {
      name: "ログアウト",
      exact: true,
    }),
  ).toBeVisible();
  await expect(details).toContainText(handle.adminUsername);
  await expect(details).toContainText("管理者");
  await expect(details).toContainText("認証方式");
  await expect(details).toContainText("セッション");
  await expect(details).toContainText("認証モード");
  await expect(details).toContainText("組み込み認証");

  const sidebar = page.locator("#app-sidebar");
  await expect(sidebar).toContainText(handle.adminUsername);
  await expect(sidebar).toContainText("管理者");
  await expect(sidebar).toContainText("組み込み認証");
  await expect(sidebar).toContainText("MotherBase M1");
});

test("revision chip follows external config push and dark shell controls meet contrast", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await openSeededShell(page, handle);
  const chip = page.getByTitle("現在の設定リビジョン");
  await expect(chip).toHaveText("設定 Rev. #1");

  // Act
  const response = await connectJson(handle, "/motherbase.v1.ConfigService/GetConfig", {});
  const config = requireJsonObject(response["config"], "config");
  const yaml = String(config["yaml"] ?? "");
  const nextYaml = yaml.replace("  env: prod\n", "  env: staging\n");
  expect(nextYaml).not.toBe(yaml);
  const pushed = await connectJson(handle, "/motherbase.v1.ConfigService/PushConfig", {
    yaml: nextYaml,
    force: false,
    message: "external render push",
    baseRevision: Number(config["revision"] ?? 0),
  });
  expect(pushed["changed"]).toBe(true);
  const pushedConfig = requireJsonObject(pushed["config"], "pushed config");
  const nextRevision = Number(pushedConfig["revision"] ?? 0);
  expect(nextRevision).toBeGreaterThan(1);

  await page.locator('#app-sidebar a[href="/#/config"]').click();
  await expectRoute(page, "config");
  await expect(chip).toHaveText(`設定 Rev. #${nextRevision.toString()}`);
  await expect(page.locator("#main-content")).toContainText(
    `リビジョン #${nextRevision.toString()}`,
  );
  await expect(page.locator("#main-content")).toContainText("external render push");

  // Assert
  await page.emulateMedia({ colorScheme: "dark" });
  await expect(page.locator("html")).toHaveClass(/\bspectrum--dark\b/u);
  const darkBackground = await page.evaluate(() => {
    const probe = document.createElement("div");
    probe.style.backgroundColor = "var(--color-bg)";
    document.body.append(probe);
    const value = getComputedStyle(probe).backgroundColor;
    probe.remove();

    return value;
  });
  const channels = /^rgb\((\d+), (\d+), (\d+)\)$/u.exec(darkBackground);
  expect(
    channels,
    `dark theme --color-bg must resolve to an opaque rgb color, got ${JSON.stringify(darkBackground)}`,
  ).not.toBeNull();
  if (channels !== null) {
    const [, red = "255", green = "255", blue = "255"] = channels;
    const maxChannel = Math.max(Number(red), Number(green), Number(blue));
    expect(
      maxChannel,
      `dark theme --color-bg must be a dark token color, got ${darkBackground}`,
    ).toBeLessThan(100);
  }
  await expect(page.locator("body")).toHaveCSS("background-color", darkBackground);
  await gotoRoute(page, "overview");
  const activeLink = page.locator('#app-sidebar a[aria-current="page"]');
  await expect(activeLink).toBeVisible();
  await expectSettledContrast(activeLink, 4.5);
  await expectSettledContrast(chip, 4.5);
  const refresh = page.getByRole("button", {
    name: "すべて更新",
    exact: true,
  });
  await expectSettledContrast(refresh, 4.5);
  await expectModuleClass(refresh, /_primary_/u);

  const summary = page.locator('summary[aria-label="ユーザーメニュー"]');
  await summary.click();
  const logout = page.getByRole("button", {
    name: "ログアウト",
    exact: true,
  });
  await expect(logout).toBeVisible();
  await expectSettledContrast(logout, 4.5);
  await expectModuleClass(logout, /_danger_/u);
});

test("mobile sidebar stays inert until opened and closes via Escape, backdrop, navigation, and resize", async ({
  page,
  fresh: handle,
}, testInfo) => {
  // Arrange
  await page.setViewportSize({
    width: 390,
    height: 844,
  });
  await seedFull(handle);
  const releaseOverview = await holdOverviewRoutes(page);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
  await expect(
    page
      .locator('section[aria-labelledby="host-heading"]')
      .getByText("ホストメトリクスを取得しています…"),
  ).toBeVisible();
  await expectNoHOverflow(page);

  const sidebar = page.locator("#app-sidebar");
  const menuButton = page.locator('button[aria-controls="app-sidebar"]');
  await expect(menuButton).toBeVisible();
  await expect(menuButton).toHaveAccessibleName("ナビゲーションを開く");
  await expect(menuButton).toHaveAttribute("aria-expanded", "false");
  await expect(sidebar).toBeHidden();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(true);
  await expect(sidebar).toHaveAttribute("aria-hidden", "true");
  const closedRect = await sidebar.evaluate((element) => {
    const rect = element.getBoundingClientRect();

    return {
      left: rect.left,
      right: rect.right,
      width: rect.width,
    };
  });
  expect(closedRect.width).toBeGreaterThan(0);
  expect(closedRect.right).toBeLessThanOrEqual(0);

  if (isChromiumProject(testInfo, "chromium-mobile-dark")) {
    await expectScreenshot(page, "overview-dark-mobile-closed");
  }

  for (let index = 0; index < 15; index += 1) {
    await page.keyboard.press("Tab");
    const insideSidebar = await page.evaluate(() =>
      document.querySelector("#app-sidebar")?.contains(document.activeElement),
    );
    expect(insideSidebar).toBe(false);
  }
  const programmaticFocus = await sidebar.locator('a[href="/#/logs"]').evaluate((element) => {
    element.focus();

    return document.activeElement === element;
  });
  expect(programmaticFocus).toBe(false);

  // Act / Assert
  await page.locator("#main-content").focus();
  await page.evaluate(() => {
    window.scrollTo(0, 0);
  });
  await menuButton.click();
  await expect(menuButton).toHaveAccessibleName("ナビゲーションを閉じる");
  await expect(menuButton).toHaveAttribute("aria-expanded", "true");
  await expect(sidebar).toBeVisible();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(false);
  expect(await sidebar.getAttribute("aria-hidden")).toBeNull();
  await expectModuleClass(sidebar, /sidebarOpen/u);
  const openRect = await sidebar.evaluate((element) => {
    const rect = element.getBoundingClientRect();

    return {
      left: rect.left,
      right: rect.right,
    };
  });
  expect(openRect.left).toBeGreaterThanOrEqual(0);
  const backdrop = page.locator(
    'button[aria-label="ナビゲーションを閉じる"]:not([aria-controls="app-sidebar"])',
  );
  await expect(backdrop).toBeVisible();
  await expectModuleClass(backdrop, /navBackdrop/u);

  if (isChromiumProject(testInfo, "chromium-mobile-dark")) {
    await expectScreenshot(page, "overview-dark-mobile-open");
  }
  releaseOverview();
  await waitForHostLoaded(page);

  await page.keyboard.press("Escape");
  await expect(sidebar).toBeHidden();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(true);
  await expect(sidebar).toHaveAttribute("aria-hidden", "true");
  await expect(menuButton).toHaveAccessibleName("ナビゲーションを開く");
  await expect(menuButton).toHaveAttribute("aria-expanded", "false");
  await expect(backdrop).toHaveCount(0);

  await menuButton.click();
  await expect(sidebar).toBeVisible();
  await backdrop.click({
    position: {
      x: 320,
      y: 400,
    },
  });
  await expect(sidebar).toBeHidden();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(true);
  await expect(menuButton).toHaveAccessibleName("ナビゲーションを開く");

  await menuButton.click();
  await sidebar.locator('a[href="/#/logs"]').click();
  await expectRoute(page, "logs");
  await expect(sidebar).toBeHidden();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(true);
  await expect(sidebar).toHaveAttribute("aria-hidden", "true");
  await expect(menuButton).toHaveAccessibleName("ナビゲーションを開く");
  await expect(menuButton).toHaveAttribute("aria-expanded", "false");
  await expect(backdrop).toHaveCount(0);

  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await expect(sidebar).toBeVisible();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(false);
  expect(await sidebar.getAttribute("aria-hidden")).toBeNull();
  await expect(menuButton).toBeHidden();
  const desktopLayout = await page.evaluate(() => {
    const sidebarElement = document.querySelector<HTMLElement>("#app-sidebar");
    const mainElement = document.querySelector<HTMLElement>("#main-content");
    if (sidebarElement === null || mainElement === null) {
      throw new Error("shell regions are missing");
    }
    const sidebarRect = sidebarElement.getBoundingClientRect();
    const mainRect = mainElement.getBoundingClientRect();

    return {
      mainLeft: mainRect.left,
      sidebarRight: sidebarRect.right,
    };
  });
  expect(desktopLayout.sidebarRight).toBeLessThanOrEqual(desktopLayout.mainLeft + 0.5);
  await expectNoHOverflow(page);

  await page.setViewportSize({
    width: 390,
    height: 844,
  });
  await expect(sidebar).toBeHidden();
  expect(await sidebar.evaluate((element) => element.hasAttribute("inert"))).toBe(true);
  await expect(sidebar).toHaveAttribute("aria-hidden", "true");
});
