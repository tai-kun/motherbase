import type { Page, Route, Locator, TestInfo } from "playwright/test";

import { expectRoute, expectScreenshot, expectModuleClass, expectNoHOverflow } from "./_assert.ts";
import { loginViaUi, setupAdminViaUi } from "./_auth.ts";
import { seedFull } from "./_seed.ts";
import { test, expect } from "./_server.ts";

test.afterEach(async ({ page }, testInfo) => {
  if (testInfo.status === testInfo.expectedStatus) {
    await page.close();
  }
});

function overviewScreenshotMasks(page: Page): Locator[] {
  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  const configSection = page.locator('section[aria-labelledby="config-heading"]');
  const hostMeta = hostSection.locator("p").first();
  const hostGrid = hostSection.locator("xpath=./div[2]/div[1]");
  const configRows = configSection.locator("xpath=.//dl/div");

  return [hostMeta, hostGrid, configRows.nth(1), configRows.nth(3)];
}

function sampleCount(text: string | null): number {
  const match = /直近 (\d+) サンプル/u.exec(text ?? "");

  return Number(match?.[1] ?? "0");
}

function isChromiumProject(testInfo: TestInfo, name: string): boolean {
  return testInfo.project.name === name;
}

async function holdRpcRoutes(page: Page): Promise<() => void> {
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

test("overview transitions from loading to host metrics, workloads, and config", async ({
  page,
  fresh: handle,
}, testInfo) => {
  // Arrange
  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await seedFull(handle);
  const release = await holdRpcRoutes(page);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");

  // Act / Assert
  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  const workloadsCard = page.locator('section[aria-labelledby="workloads-heading"]');
  const configCard = page.locator('section[aria-labelledby="config-heading"]');
  await expect(hostSection.getByText("ホストメトリクスを取得しています…")).toBeVisible();
  await expect(workloadsCard.getByText("ワークロードを取得しています…")).toBeVisible();
  await expect(configCard.getByText("設定を取得しています…")).toBeVisible();
  await expect(page.getByTitle("現在の設定リビジョン")).toHaveText("設定 Rev. …");

  release();

  await expect(hostSection.getByText("3 秒ごとに更新")).toBeVisible();
  await expect(hostSection).toContainText(handle.hostname);
  await expect(hostSection.getByText("メトリクスを取得しています")).toHaveCount(0);
  await expect(hostSection).toContainText("CPU 使用率");
  await expect(hostSection).toContainText("メモリ");
  await expect(hostSection).toContainText("ディスク");
  await expect(hostSection).toContainText("ロードアベレージ");
  await expect(hostSection).toContainText("1 分");
  await expect(hostSection).toContainText("5 分");
  await expect(hostSection).toContainText("15 分");
  await expect(hostSection).toContainText("稼働時間");
  await expect(hostSection).toContainText("更新");

  const loads = await hostSection.getByText(/^\d+\.\d{2}$/u).allTextContents();
  expect(loads).toHaveLength(3);
  for (const load of loads) {
    expect(load).toMatch(/^\d+\.\d{2}$/u);
  }

  const progressbars = hostSection.getByRole("progressbar");
  await expect(progressbars).toHaveCount(3);
  for (const name of ["CPU 使用率", "メモリ使用率", "ディスク使用率"]) {
    await expect(
      hostSection.getByRole("progressbar", {
        name,
        exact: true,
      }),
    ).toBeVisible();
  }
  for (let index = 0; index < 3; index += 1) {
    const bar = progressbars.nth(index);
    await expect(bar).toHaveAttribute("aria-valuemin", "0");
    await expect(bar).toHaveAttribute("aria-valuemax", "100");
    const value = Number(await bar.getAttribute("aria-valuenow"));
    expect(Number.isFinite(value)).toBe(true);
    expect(value).toBeGreaterThanOrEqual(0);
    expect(value).toBeLessThanOrEqual(100);
    const box = await bar.boundingBox();
    expect(box?.width ?? 0).toBeGreaterThan(50);
    expect(box?.height ?? 0).toBeGreaterThanOrEqual(6);
  }

  const sparkline = hostSection.getByRole("img", {
    name: "CPU 使用率の推移",
    exact: true,
  });
  await expect(sparkline).toBeVisible();
  const sparkBox = await sparkline.boundingBox();
  expect(sparkBox?.width ?? 0).toBeGreaterThan(100);
  expect(sparkBox?.height ?? 0).toBeGreaterThan(30);
  const sparkCanvas = sparkline.locator("canvas").first();
  await expect(sparkCanvas).toBeVisible();
  const chart = await page.evaluate(() => {
    const canvas = document.querySelector<HTMLCanvasElement>(
      'section[aria-labelledby="host-heading"] [role="img"][aria-label="CPU 使用率の推移"] canvas',
    );
    if (canvas === null) {
      throw new Error("CPU history chart did not render a canvas element");
    }
    const context = canvas.getContext("2d");
    if (context === null) {
      throw new Error("canvas 2d context unavailable");
    }
    const { width, height } = canvas;
    const { data } = context.getImageData(0, 0, width, height);
    let opaque = 0;
    for (let index = 3; index < data.length; index += 4) {
      if (data[index] !== 0) {
        opaque += 1;
      }
    }

    return {
      width,
      height,
      opaque,
    };
  });
  expect(chart.width).toBeGreaterThan(100);
  expect(chart.height).toBeGreaterThan(30);
  expect(chart.opaque, "CPU history canvas must paint plotted samples").toBeGreaterThan(0);
  await expect(hostSection.getByText(/^直近 \d+ サンプル$/u)).toBeVisible();

  await expect(workloadsCard).toContainText("状態別の件数と配備状況");
  const workloadRow = workloadsCard.locator("li", { hasText: "ui-demo" });
  await expect(workloadRow).toContainText("ui-demo");
  await expect(workloadRow).toContainText("js-isolate・公開");
  await expect(workloadRow).toContainText("稼働中");
  await expect(workloadsCard.getByText("ワークロードを取得しています…")).toHaveCount(0);

  await expect(configCard).toContainText("現在配信されている設定");
  const configValues = configCard.locator("dl dd");
  await expect(configValues.nth(0)).toHaveText("#1");
  await expect(configValues.nth(1)).toHaveText(/^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u);
  await expect(configValues.nth(2)).toHaveText("render seed");
  await expect(configValues.nth(3)).toHaveText(/^[0-9a-f]{12}…$/u);
  const etagFont = await configValues
    .nth(3)
    .evaluate((element) => getComputedStyle(element).fontFamily);
  expect(etagFont).toContain("Source Code Pro");
  await expect(configCard.getByText("設定を取得しています…")).toHaveCount(0);

  const refresh = page.getByRole("button", {
    name: "すべて更新",
    exact: true,
  });
  await expectModuleClass(refresh, /_primary_/u);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  if (isChromiumProject(testInfo, "chromium-desktop")) {
    await expectScreenshot(page, "overview-host-masked", { mask: overviewScreenshotMasks(page) });
  }
});

test("overview polls metric samples and manual refresh shows a disabled loading state", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await page.setViewportSize({
    width: 1440,
    height: 900,
  });
  await seedFull(handle);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  await expect(hostSection.getByText("3 秒ごとに更新")).toBeVisible();
  const caption = hostSection.getByText(/^直近 \d+ サンプル$/u);
  await expect(caption).toBeVisible();

  // Act / Assert
  const initialSamples = sampleCount(await caption.textContent());
  expect(initialSamples).toBeGreaterThanOrEqual(1);
  await expect
    .poll(async () => sampleCount(await caption.textContent()), { timeout: 10_000 })
    .toBeGreaterThan(initialSamples);

  const release = await holdRpcRoutes(page);
  const beforeRefresh = sampleCount(await caption.textContent());
  const refresh = page.getByRole("button", {
    name: /^(すべて更新|更新中…)$/u,
  });
  await refresh.click();
  await expect(refresh).toBeDisabled();
  await expect(refresh).toHaveText("更新中…");
  release();
  await expect(refresh).toBeEnabled();
  await expect(refresh).toHaveText("すべて更新");
  await expect
    .poll(async () => sampleCount(await caption.textContent()))
    .toBeGreaterThan(beforeRefresh);
  await expect(
    page.locator('section[aria-labelledby="workloads-heading"]').locator("li", {
      hasText: "ui-demo",
    }),
  ).toBeVisible();
  await expect(
    page.locator('section[aria-labelledby="config-heading"]').locator("dl dd").nth(0),
  ).toHaveText("#1");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
});

test("overview shows empty workloads and default config revision zero on fresh backend", async ({
  page,
  fresh: handle,
}) => {
  // Act
  await setupAdminViaUi(page, handle);
  await expectRoute(page, "overview");

  // Assert
  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  await expect(hostSection.getByText("3 秒ごとに更新")).toBeVisible();
  await expect(hostSection).toContainText(handle.hostname);

  const workloadsCard = page.locator('section[aria-labelledby="workloads-heading"]');
  await expect(workloadsCard).toContainText("ワークロードはまだありません");
  await expect(workloadsCard).toContainText("mb push");
  const configCard = page.locator('section[aria-labelledby="config-heading"]');
  const configValues = configCard.locator("dl dd");
  await expect(configValues.nth(0)).toHaveText("#0");
  await expect(configValues.nth(1)).toHaveText("—");
  await expect(configValues.nth(2)).toHaveText("—");
  await expect(configValues.nth(3)).toHaveText(/^[0-9a-f]{12}…$/u);
  await expect(page.getByTitle("現在の設定リビジョン")).toHaveText("設定 Rev. #0");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);
});
