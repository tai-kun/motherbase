import { expect } from "playwright/test";

import {
  gotoRoute,
  expectRoute,
  expectContrast,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import { loginViaUi, logoutViaUi, setupAdminViaUi } from "./_auth.ts";
import {
  seedFull,
  connectJson,
  waitWorkload,
  GATEWAY_MARKER,
  fetchGatewayMarker,
} from "./_seed.ts";
import { test } from "./_server.ts";

test("setup admin via UI, create token, CLI push workload, gateway marker", async ({
  page,
  fresh: handle,
}) => {
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expect(page.locator('label[for="setup-token"]')).toBeVisible();
  await expect(page.locator("#setup-token")).toHaveAttribute("type", "password");
  await expect(
    page.getByRole("heading", {
      name: "MotherBase",
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
  await expect(page.getByText("セットアップ", { exact: true })).toBeVisible();
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  await setupAdminViaUi(page, handle);
  const sidebar = page.locator("#app-sidebar");
  await expect(sidebar.locator('a[href^="/#/"]')).toHaveCount(10);
  const sidebarText = (await sidebar.textContent()) ?? "";
  expect(sidebarText).toContain("admin");
  expect(sidebarText).toContain("管理者");
  expect(sidebarText).toContain("MotherBase M1");
  await expect(page.locator('summary[aria-label="ユーザーメニュー"]')).toContainText("admin");

  const hostSection = page.locator('section[aria-labelledby="host-heading"]');
  await expect(hostSection).toContainText("CPU 使用率");
  await expect(hostSection).toContainText(handle.hostname);
  await expect(hostSection).toContainText("メモリ");
  await expect(hostSection).toContainText("ディスク");
  await expect(hostSection).toContainText("ロードアベレージ");
  await expect(hostSection).toContainText("3 秒ごとに更新");
  await expect(hostSection).not.toContainText("取得しています");
  await expect(hostSection.getByRole("progressbar")).toHaveCount(3);
  await expect(hostSection.getByRole("img", { name: "CPU 使用率の推移" })).toBeVisible();
  await expect(page.locator('section[aria-labelledby="workloads-heading"]')).toContainText(
    "ワークロードはまだありません",
  );
  const initialConfigCard = page.locator('section[aria-labelledby="config-heading"]');
  await expect(initialConfigCard).toContainText("#0");
  await expect(initialConfigCard).toContainText("—");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  const refreshButton = page.getByRole("button", {
    name: "すべて更新",
    exact: true,
  });
  await expectModuleClass(refreshButton, /_primary_/u);
  await expectContrast(refreshButton, 4.5);
  await expectContrast(page.locator('section[aria-labelledby="host-heading"] h2'), 4.5);

  await gotoRoute(page, "tokens");
  await expectRoute(page, "tokens");
  await expect(page.locator('section[aria-labelledby="token-list-heading"]')).toContainText(
    "API トークンがまだありません",
  );
  const tokenName = `smoke-admin-${handle.runSuffix}`;
  await page.locator("#token-name").fill(tokenName);
  await page.locator("#token-role").selectOption({ label: "管理者" });
  await expect(page.locator("#token-role option:checked")).toHaveText("管理者");
  await page
    .getByRole("button", {
      name: "トークンを作成",
      exact: true,
    })
    .click();

  const createdPanel = page.locator('section[aria-labelledby="created-token-heading"]');
  await expect(createdPanel).toBeVisible();
  const secret = handle.registerSecret(
    ((await createdPanel.locator("pre").textContent()) ?? "").trim(),
  );
  expect(secret).toMatch(/^mb_/u);
  expect(secret.length).toBeGreaterThanOrEqual(16);
  await expect(createdPanel).toContainText(tokenName);
  await expect(createdPanel).toContainText("管理者");
  await expect(createdPanel).toContainText("シークレットは一度だけ表示");
  const prefix = ((await createdPanel.locator("dl dd").nth(2).textContent()) ?? "").trim();
  expect(prefix).not.toBe("");
  expect(prefix).not.toBe("—");

  const tokenRow = page.locator("table tbody tr", { hasText: tokenName });
  await expect(tokenRow).toContainText("管理者");
  await expect(tokenRow).toContainText("有効");
  await expect(tokenRow).toContainText(prefix);
  expect(await tokenRow.innerText()).not.toContain(secret);
  await createdPanel
    .getByRole("button", {
      name: "閉じる",
      exact: true,
    })
    .click();
  await expect(createdPanel).toHaveCount(0);
  expect(await page.locator("body").innerText()).not.toContain(secret);
  await expectNoHOverflow(page);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "tokens");
  const reloadedRow = page.locator("table tbody tr", { hasText: tokenName });
  await expect(reloadedRow).toContainText("管理者");
  await expect(reloadedRow).toContainText("有効");
  await expect(reloadedRow).toContainText(prefix);
  expect(await page.locator("body").innerText()).not.toContain(secret);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);

  await logoutViaUi(page);
  await loginViaUi(page, handle);
  await expectRoute(page, "tokens");

  const seeded = await seedFull(handle, { apiToken: secret });
  expect(seeded.configRevision).toBe(1);
  const gateway = await fetchGatewayMarker(handle, GATEWAY_MARKER);
  expect(gateway.status).toBe(200);
  expect(gateway.body).toBe(GATEWAY_MARKER);
  expect(gateway.contentType).toContain("text/plain");

  await gotoRoute(page, "overview");
  await expectRoute(page, "overview");
  const workloadsCard = page.locator('section[aria-labelledby="workloads-heading"]');
  const configCard = page.locator('section[aria-labelledby="config-heading"]');
  // Act / Assert: CLI seed happened while the shell was open; the manual refresh pulls it in.
  const refreshAll = page.getByRole("button", {
    name: /^(すべて更新|更新中…)$/u,
  });
  await refreshAll.click();
  await expect(workloadsCard).toContainText("ui-demo");
  await expect(workloadsCard).toContainText("稼働中");
  await expect(workloadsCard).toContainText("js-isolate・公開");
  await expect(configCard).toContainText("#1");
  await expect(configCard).toContainText("render seed");
  await expect(hostSection).toContainText("CPU 使用率");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  await gotoRoute(page, "workloads");
  await expectRoute(page, "workloads");
  const workloadRow = page.locator("table tbody tr", { hasText: "ui-demo" }).first();
  await expect(workloadRow).toContainText("js-isolate");
  await expect(workloadRow).toContainText("公開");
  await expect(workloadRow).toContainText("稼働中");
  await expect(workloadRow).toContainText("#1");
  await expect(workloadRow).toContainText("/ui-demo");
  await expect(page.locator('section[aria-labelledby="artifacts-heading"]')).toContainText(
    "ui-demo.js",
  );
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  await gotoRoute(page, "logs");
  await expectRoute(page, "logs");
  await expect(page.locator("ol li", { hasText: "configuration pushed" }).first()).toBeVisible();
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);
});

test("full seed helper provisions config, workload, and data plane via CLI", async ({
  backend,
}) => {
  expect(backend.seeded).not.toBeNull();
  expect(backend.seeded?.configRevision).toBe(1);
  expect(backend.apiToken).toMatch(/^mb_/u);

  const workload = await waitWorkload(backend, "ui-demo", "deployed", 1);
  expect(workload.endpoint).toBe("/ui-demo");
  const gateway = await fetchGatewayMarker(backend, GATEWAY_MARKER);
  expect(gateway.body).toBe(GATEWAY_MARKER);

  const sqlite = await connectJson(backend, "/motherbase.v1.SQLiteService/Query", {
    sql: "SELECT id, title, note FROM render_items ORDER BY id",
    maxRows: 10,
    database: "main",
  });
  const sqliteJson = JSON.stringify(sqlite["result"]);
  expect(sqliteJson).toContain("hello-render");
  expect(sqliteJson).toContain("second-render");
  expect(sqliteJson).toContain("null");

  const kvText = await connectJson(backend, "/motherbase.v1.KVService/Get", {
    key: "render-key",
    namespace: "cache",
  });
  expect(kvText["found"]).toBe(true);
  const kvValue = kvText["value"];
  expect(typeof kvValue === "string" ? Buffer.from(kvValue, "base64").toString("utf8") : null).toBe(
    "render-value",
  );
  const kvBinary = await connectJson(backend, "/motherbase.v1.KVService/Get", {
    key: "render-bin",
    namespace: "cache",
  });
  const binaryValue = kvBinary["value"];
  expect(
    typeof binaryValue === "string" ? Buffer.from(binaryValue, "base64").toString("hex") : null,
  ).toBe("ff0041");

  const object = await connectJson(backend, "/motherbase.v1.S3Service/GetObject", {
    key: "render/hello.txt",
    bucket: "assets",
  });
  const objectContent = object["content"];
  expect(
    typeof objectContent === "string"
      ? Buffer.from(objectContent, "base64").toString("utf8")
      : null,
  ).toBe("hello render s3\n");

  const secrets = await connectJson(backend, "/motherbase.v1.SecretService/ListSecrets", {});
  const secretsJson = JSON.stringify(secrets);
  expect(secretsJson).toContain("OIDC_CLIENT_SECRET");
  expect(secretsJson).toContain("RENDER_SEED_SECRET");
});
