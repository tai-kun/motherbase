import { expect } from "playwright/test";
import type { Page, Route } from "playwright/test";

import { ROUTE_LABELS, expectNoHOverflow } from "./_assert.ts";
import type { RouteId } from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull } from "./_seed.ts";
import { test } from "./_server.ts";

interface HeldRpc {
  readonly seen: Promise<void>;
  dispose(): Promise<void>;
  release(): void;
}

interface DelayedRpcExpectation {
  readonly loadingLabel: string;
  readonly rpcPath: string;
}

function rpcPattern(rpcPath: string): RegExp {
  return new RegExp(`${rpcPath.replaceAll(".", String.raw`\.`)}$`, "u");
}

async function abortRoute(route: Route): Promise<void> {
  await route.abort();
}

async function gotoRoute(page: Page, route: RouteId): Promise<void> {
  const link = page.locator(`#app-sidebar a[href="/#/${route}"]`);
  const menuButton = page.locator('button[aria-controls="app-sidebar"]');
  if (
    (await menuButton.isVisible()) &&
    (await menuButton.getAttribute("aria-expanded")) !== "true"
  ) {
    await menuButton.click();
    await expect(menuButton).toHaveAttribute("aria-expanded", "true");
    await expect(link).toBeVisible();
  }
  await link.click();
  await expect(
    page.getByRole("heading", {
      name: ROUTE_LABELS[route],
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
}

async function holdNextRpc(page: Page, rpcPath: string): Promise<HeldRpc> {
  let markSeen!: () => void;
  const seen = new Promise<void>((resolve) => {
    markSeen = resolve;
  });
  let releaseGate!: () => void;
  const gate = new Promise<void>((resolve) => {
    releaseGate = resolve;
  });
  const disposable = await page.route(
    rpcPattern(rpcPath),
    async (route) => {
      markSeen();
      await gate;
      await route.continue().catch((error: unknown) => {
        const message = error instanceof Error ? error.message : String(error);
        if (!/already handled/u.test(message)) {
          throw error;
        }
      });
    },
    { times: 1 },
  );

  return {
    seen,
    dispose: () => disposable.dispose(),
    release: () => {
      releaseGate();
    },
  };
}

async function assertDelayedLoad(
  page: Page,
  expectations: readonly DelayedRpcExpectation[],
  navigate: () => Promise<void>,
  assertLoaded: () => Promise<void>,
  cachedWhileRevalidating?: () => Promise<void>,
): Promise<void> {
  const held = await Promise.all(
    expectations.map((expectation) => holdNextRpc(page, expectation.rpcPath)),
  );
  const releaseAll = (): void => {
    for (const item of held) {
      item.release();
    }
  };
  try {
    await navigate();
    await Promise.all(held.map((item) => item.seen));
    if (cachedWhileRevalidating === undefined) {
      for (const expectation of expectations) {
        await expect(page.getByText(expectation.loadingLabel, { exact: true })).toBeVisible();
      }
    } else {
      await cachedWhileRevalidating();
    }
    releaseAll();
    if (cachedWhileRevalidating === undefined) {
      for (const expectation of expectations) {
        await expect(page.getByText(expectation.loadingLabel, { exact: true })).toHaveCount(0);
      }
    }
    await assertLoaded();
  } finally {
    releaseAll();
    await Promise.allSettled(held.map((item) => item.dispose()));
  }
}

test("delayed RPCs render loading labels before loaded content on every screen", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  const initialHostSection = page.locator('section[aria-labelledby="host-heading"]');
  await expect(initialHostSection).toContainText(handle.hostname);
  await expect(page.locator('section[aria-labelledby="workloads-heading"]')).toContainText(
    "ui-demo",
  );
  await expect(page.locator('section[aria-labelledby="config-heading"]')).toContainText("#1");

  // Act / Assert: Config
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.ConfigService/GetConfig",
        loadingLabel: "設定を読み込んでいます…",
      },
    ],
    () => gotoRoute(page, "config"),
    async () => {
      const editor = page.locator('.cm-content[aria-label="設定 YAML エディター"]');
      await expect(editor).toBeVisible();
      await expect(editor).toContainText("motherbase-e2e");
      await expect(page.getByText("リビジョン #1", { exact: false }).first()).toBeVisible();
      await expect(page.getByText("メッセージ: render seed", { exact: true })).toBeVisible();
    },
  );

  // Act / Assert: Workloads — visited via the overview card already, so the cached
  // rows must render immediately while the revalidation RPC is held.
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.WorkloadService/ListWorkloads",
        loadingLabel: "ワークロードを取得しています…",
      },
    ],
    () => gotoRoute(page, "workloads"),
    async () => {
      await expect(
        page.getByRole("button", {
          name: "ui-demo",
          exact: true,
        }),
      ).toBeVisible();
      await expect(page.locator('section[aria-labelledby="artifacts-heading"]')).toContainText(
        "ui-demo.js",
      );
    },
    async () => {
      await expect(
        page.getByRole("button", {
          name: "ui-demo",
          exact: true,
        }),
      ).toBeVisible();
    },
  );

  // Act / Assert: Logs
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.LogService/ListLogs",
        loadingLabel: "ログを取得しています…",
      },
    ],
    () => gotoRoute(page, "logs"),
    async () => {
      await expect(
        page.locator("ol li", { hasText: "configuration pushed" }).first(),
      ).toBeVisible();
    },
  );

  // Act / Assert: S3 buckets
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.S3Service/ListBuckets",
        loadingLabel: "バケットを取得しています…",
      },
    ],
    () => gotoRoute(page, "s3"),
    async () => {
      await expect(page.getByRole("button", { name: /assets/u }).first()).toBeVisible();
      await expect(page.getByRole("button", { name: /photos/u }).first()).toBeVisible();
      await expect(page.getByText("render/hello.txt", { exact: true })).toBeVisible();
    },
  );

  // Act / Assert: SQLite databases
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.SQLiteService/ListDatabases",
        loadingLabel: "データベースを取得しています…",
      },
    ],
    () => gotoRoute(page, "sqlite"),
    async () => {
      await expect(page.locator('button[aria-pressed="true"]')).toContainText("aux");
      await expect(
        page.locator("button[aria-pressed]").filter({ hasText: "main" }).first(),
      ).toBeVisible();
      await expect(page.getByText("aux_items", { exact: true })).toBeVisible();
    },
  );

  // Act / Assert: Secrets
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.SecretService/ListSecrets",
        loadingLabel: "シークレットを取得しています…",
      },
    ],
    () => gotoRoute(page, "secrets"),
    async () => {
      await expect(page.getByText("RENDER_SEED_SECRET", { exact: true })).toBeVisible();
      await expect(page.getByText("OIDC_CLIENT_SECRET", { exact: true })).toBeVisible();
    },
  );

  // Act / Assert: API tokens
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.AuthService/ListAPITokens",
        loadingLabel: "API トークンを取得しています…",
      },
    ],
    () => gotoRoute(page, "tokens"),
    async () => {
      const tokenRow = page.locator("table tbody tr", { hasText: "e2e-admin" });
      await expect(tokenRow).toBeVisible();
      await expect(tokenRow).toContainText("管理者");
      await expect(tokenRow).toContainText("有効");
    },
  );

  // Act / Assert: Overview — revisiting after a fresh load, so every card renders its
  // cached content immediately while the stale queries revalidate in the background.
  await assertDelayedLoad(
    page,
    [
      {
        rpcPath: "/motherbase.v1.HostService/GetHostMetrics",
        loadingLabel: "ホストメトリクスを取得しています…",
      },
      {
        rpcPath: "/motherbase.v1.WorkloadService/ListWorkloads",
        loadingLabel: "ワークロードを取得しています…",
      },
    ],
    () => gotoRoute(page, "overview"),
    async () => {
      await expect(page.locator('section[aria-labelledby="host-heading"]')).toContainText(
        handle.hostname,
      );
      await expect(page.locator('section[aria-labelledby="workloads-heading"]')).toContainText(
        "ui-demo",
      );
      const configCard = page.locator('section[aria-labelledby="config-heading"]');
      await expect(configCard).toContainText("#1");
      await expect(configCard).toContainText("render seed");
      await expect(page.locator('[role="alert"]')).toHaveCount(0);
      await expectNoHOverflow(page);
    },
    async () => {
      await expect(page.locator('section[aria-labelledby="host-heading"]')).toContainText(
        handle.hostname,
      );
      await expect(page.locator('section[aria-labelledby="workloads-heading"]')).toContainText(
        "ui-demo",
      );
      const configCard = page.locator('section[aria-labelledby="config-heading"]');
      await expect(configCard).toContainText("#1");
      await expect(configCard).toContainText("render seed");
    },
  );
  await gotoRoute(page, "passkeys");
});

test("aborted ListBuckets shows ErrorState and retry loads real buckets", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(
    /^\[requestfailed\] \[page-\d+\] POST http:\/\/(127\.0\.0\.1|localhost):\d+\/motherbase\.v1\.S3Service\/ListBuckets: /u,
  );
  diagnostics.allow(/^\[console\] \[page-\d+\] error: .*Failed to load resource/u);

  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  const pattern = rpcPattern("/motherbase.v1.S3Service/ListBuckets");
  await page.route(pattern, abortRoute);

  // Act: first load fails
  await gotoRoute(page, "s3");
  const errorState = page.locator('[role="alert"]').filter({ hasText: "再試行" });
  await expect(errorState).toBeVisible();
  expect(((await errorState.locator("p").textContent()) ?? "").trim()).not.toBe("");
  const retryButton = errorState.getByRole("button", {
    name: "再試行",
    exact: true,
  });
  await expect(retryButton).toBeVisible();

  // Act: retry after removing abort route
  await page.unroute(pattern, abortRoute);
  await retryButton.click();

  // Assert: real buckets load and stale error disappears
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expect(retryButton).toHaveCount(0);
  await expect(page.getByRole("button", { name: /assets/u }).first()).toBeVisible();
  await expect(page.getByText("render/hello.txt", { exact: true })).toBeVisible();
  await expectNoHOverflow(page);
});

test("aborted GetHostMetrics shows ErrorState and retry loads real metrics", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(
    /^\[requestfailed\] \[page-\d+\] POST http:\/\/(127\.0\.0\.1|localhost):\d+\/motherbase\.v1\.HostService\/GetHostMetrics: /u,
  );
  diagnostics.allow(/^\[console\] \[page-\d+\] error: .*Failed to load resource/u);

  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  await expect(hostSection).toContainText(handle.hostname);
  await gotoRoute(page, "workloads");
  await expect(
    page.getByRole("button", {
      name: "ui-demo",
      exact: true,
    }),
  ).toBeVisible();
  const pattern = rpcPattern("/motherbase.v1.HostService/GetHostMetrics");
  await page.route(pattern, abortRoute);

  // Act: overview host metrics load fails transiently; the last good metrics stay
  // visible and a warning banner reports the failure.
  await gotoRoute(page, "overview");
  const transientBanner = page
    .locator('[role="status"]')
    .filter({ hasText: /エラーが発生しました/u })
    .first();
  await expect(transientBanner).toBeVisible();
  await expect(hostSection).toContainText(handle.hostname);

  // Act: once the abort route is removed, the next poll recovers and clears the banner.
  await page.unroute(pattern, abortRoute);
  await expect(transientBanner).toBeHidden({ timeout: 15_000 });
  await expect(hostSection).toContainText(handle.hostname);
  await expect(hostSection.getByRole("progressbar")).toHaveCount(3);
  await expect(hostSection.getByText("3 秒ごとに更新", { exact: false })).toBeVisible();
  await expectNoHOverflow(page);
  await gotoRoute(page, "passkeys");
});
