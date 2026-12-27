import { createHash } from "node:crypto";

import { expect } from "playwright/test";
import type { Page, Locator } from "playwright/test";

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
import { loginViaUi, setupAdminViaUi } from "./_auth.ts";
import {
  seedFull,
  connectJson,
  GATEWAY_MARKER,
  fetchGatewayMarker,
  renderWorkloadScript,
  waitForGatewayMarker,
} from "./_seed.ts";
import type { JsonObject } from "./_seed.ts";
import { test } from "./_server.ts";
import type { BackendHandle } from "./_server.ts";

const MARKER_V2 = "render-e2e-v2-ok\n";

function isJsonObject(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function shortDigest(digest: string): string {
  return digest.length <= 12 ? digest : `${digest.slice(0, 12)}…`;
}

function tableSection(page: Page): Locator {
  return page.locator('section[aria-labelledby="workload-table-heading"]');
}

function detailSection(page: Page): Locator {
  return page.locator('section[aria-labelledby="workload-detail-heading"]');
}

function artifactsSection(page: Page): Locator {
  return page.locator('section[aria-labelledby="artifacts-heading"]');
}

function uploadSection(page: Page): Locator {
  return page.locator('section[aria-labelledby="artifact-upload-heading"]');
}

function workloadRow(page: Page, name: string): Locator {
  return tableSection(page)
    .locator("tbody tr")
    .filter({
      has: page.getByRole("button", {
        name,
        exact: true,
      }),
    });
}

async function definitionValue(container: Locator, term: string): Promise<string> {
  const dt = container.locator("dt").filter({ hasText: term });
  await expect(dt).toHaveCount(1);
  return ((await dt.locator("xpath=following-sibling::dd").innerText()) ?? "").trim();
}

async function getConfig(handle: BackendHandle): Promise<{
  readonly yaml: string;
  readonly revision: number;
}> {
  const response = await connectJson(handle, "/motherbase.v1.ConfigService/GetConfig", {});
  const config = response["config"];
  if (!isJsonObject(config)) {
    throw new Error("GetConfig response did not include config");
  }
  return {
    yaml: typeof config["yaml"] === "string" ? config["yaml"] : "",
    revision: Number(config["revision"] ?? 0),
  };
}

function dynamicWorkloadLocators(page: Page): readonly Locator[] {
  const detail = detailSection(page);
  const artifacts = artifactsSection(page);
  return [
    tableSection(page).locator("tbody tr td:nth-child(5)"),
    detail.locator("dt").filter({ hasText: "更新時刻" }).locator("xpath=following-sibling::dd"),
    detail
      .locator("dt")
      .filter({ hasText: "有効ダイジェスト" })
      .locator("xpath=following-sibling::dd"),
    artifacts.locator("tbody tr td:nth-child(4)"),
    artifacts.locator("tbody tr td:nth-child(6)"),
  ];
}

async function masksOutsideDialog(
  dialog: Locator,
  candidates: readonly Locator[],
): Promise<Locator[]> {
  const dialogBox = await dialog.boundingBox();
  if (dialogBox === null) {
    return [];
  }
  const masks: Locator[] = [];
  for (const candidate of candidates) {
    const count = await candidate.count();
    for (let index = 0; index < count; index += 1) {
      const entry = candidate.nth(index);
      const box = await entry.boundingBox();
      if (box === null) {
        continue;
      }
      const overlaps =
        box.x < dialogBox.x + dialogBox.width &&
        box.x + box.width > dialogBox.x &&
        box.y < dialogBox.y + dialogBox.height &&
        box.y + box.height > dialogBox.y;
      if (!overlaps) {
        masks.push(entry);
      }
    }
  }
  return masks;
}

async function loginWorkloads(page: Page, handle: BackendHandle): Promise<void> {
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await loginViaUi(page, handle);
  await gotoRoute(page, "workloads");
  await expectRoute(page, "workloads");
}

test("renders workload table, detail, artifacts, missing artifact, and upload validation", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  const seeded = await seedFull(handle);
  await loginWorkloads(page, handle);
  await expectNoHOverflow(page);

  const detail = detailSection(page);
  const artifacts = artifactsSection(page);

  // Assert: table row
  const uiRow = workloadRow(page, "ui-demo");
  await expect(uiRow).toBeVisible();
  await expect(uiRow).toContainText("js-isolate");
  await expect(uiRow).toContainText("公開");
  const statusBadge = uiRow.getByText("稼働中", { exact: true });
  await expect(statusBadge).toBeVisible();
  await expectModuleClass(statusBadge, /badge-success/u);
  await expectContrast(statusBadge, 4.5);
  const rowDigestCell = uiRow.locator("td").nth(4);
  await expect(rowDigestCell).toHaveAttribute("title", seeded.digest1);
  await expect(rowDigestCell).toHaveText(shortDigest(seeded.digest1));
  await expect(uiRow).toContainText("#1");
  await expect(uiRow).toContainText("/ui-demo");
  await expect(uiRow.locator("td").nth(7)).toHaveText("—");

  // Assert: selected detail
  await expect(
    detail.getByRole("heading", {
      name: "ui-demo",
      exact: true,
    }),
  ).toBeVisible();
  await expect(detail.getByText("稼働中", { exact: true })).toBeVisible();
  expect(await definitionValue(detail, "ランタイム")).toBe("js-isolate");
  expect(await definitionValue(detail, "公開範囲")).toBe("公開");
  expect(await definitionValue(detail, "有効世代")).toBe("#1");
  expect(await definitionValue(detail, "レプリカ (Ready / Desired)")).toBe("—");
  expect(await definitionValue(detail, "有効ダイジェスト")).toBe(seeded.digest1);
  expect(await definitionValue(detail, "エンドポイント")).toBe("/ui-demo");
  expect(await definitionValue(detail, "成果物パス")).toBe("ui-demo.js");
  expect(await definitionValue(detail, "更新時刻")).toMatch(
    /^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u,
  );

  // Assert: seeded artifacts
  const artifactRows = artifacts.locator("tbody tr");
  await expect(artifactRows).toHaveCount(1);
  const artifactRow = artifactRows.first();
  await expect(artifactRow.getByText("有効", { exact: true })).toBeVisible();
  await expect(artifactRow).toContainText("#1");
  await expect(artifactRow).toContainText("ui-demo.js");
  const artifactDigestCell = artifactRow.locator("td").nth(3);
  await expect(artifactDigestCell).toHaveAttribute("title", seeded.digest1);
  await expect(artifactDigestCell).toHaveText(shortDigest(seeded.digest1));
  const seededBytes = Buffer.byteLength(renderWorkloadScript(), "utf8");
  await expect(artifactRow).toContainText(`${seededBytes} B`);
  await expect(artifactRow).toContainText("text/javascript");

  // Act: add a workload with no artifact through the API
  const current = await getConfig(handle);
  const baseYaml = current.yaml.endsWith("\n") ? current.yaml : `${current.yaml}\n`;
  const ghostYaml = `${baseYaml}  ghost:
    runtime: js-isolate
    artifact: ghost.js
    visibility: public
    triggers:
      - type: http
        route: /ghost
        methods: [GET]
`;
  const pushResponse = await connectJson(handle, "/motherbase.v1.ConfigService/PushConfig", {
    yaml: ghostYaml,
    force: false,
    message: "add missing artifact workload",
    baseRevision: current.revision,
    artifactDigests: {},
  });
  expect(pushResponse["changed"]).toBe(true);
  await page
    .getByRole("button", {
      name: "更新",
      exact: true,
    })
    .click();

  // Assert: missing-artifact workload row and detail
  const ghostRow = workloadRow(page, "ghost");
  await expect(ghostRow).toBeVisible();
  const missingBadge = ghostRow.getByText("成果物なし", { exact: true });
  await expect(missingBadge).toBeVisible();
  await expectModuleClass(missingBadge, /badge-warning/u);
  await expectContrast(missingBadge, 4.5);
  await expect(ghostRow).toContainText("#0");
  await expect(ghostRow).toContainText(
    "no active artifact; upload an artifact and push configuration with artifact_digests",
  );

  // Assert: data-table row click selects the row and updates aria-selected.
  await expect(uiRow).toHaveAttribute("aria-selected", "true");
  await expect(ghostRow).toHaveAttribute("aria-selected", "false");
  await ghostRow.click();
  await expect(ghostRow).toHaveAttribute("aria-selected", "true");
  await expect(uiRow).toHaveAttribute("aria-selected", "false");
  await expect(
    detail.getByRole("heading", {
      name: "ghost",
      exact: true,
    }),
  ).toBeVisible();
  await uiRow.click();
  await expect(uiRow).toHaveAttribute("aria-selected", "true");
  await expect(ghostRow).toHaveAttribute("aria-selected", "false");
  await page
    .getByRole("button", {
      name: "ghost",
      exact: true,
    })
    .click();
  await expect(
    detail.getByRole("heading", {
      name: "ghost",
      exact: true,
    }),
  ).toBeVisible();
  await expect(detail.getByText("成果物なし", { exact: true })).toBeVisible();
  expect(await definitionValue(detail, "有効世代")).toBe("#0");
  expect(await definitionValue(detail, "有効ダイジェスト")).toBe("—");
  const rollbackButton = detail.getByRole("button", {
    name: "ロールバック…",
    exact: true,
  });
  await expect(rollbackButton).toBeDisabled();
  await expectModuleClass(rollbackButton, /_danger_/u);
  await expect(
    artifacts.getByRole("heading", {
      name: "成果物がまだありません",
      exact: true,
    }),
  ).toBeVisible();
  await expect(artifacts).toContainText("mb push");

  // Act / Assert: upload validation errors never create rows or requests
  await page
    .getByRole("button", {
      name: "ui-demo",
      exact: true,
    })
    .click();
  await expect(
    detail.getByRole("heading", {
      name: "ui-demo",
      exact: true,
    }),
  ).toBeVisible();
  await expect(artifactRows).toHaveCount(1);
  const upload = uploadSection(page);
  let uploadRequests = 0;
  page.on("request", (request) => {
    if (request.url().includes("/motherbase.v1.ArtifactService/UploadArtifact")) {
      uploadRequests += 1;
    }
  });
  const uploadButton = upload.getByRole("button", {
    name: "成果物をアップロード",
    exact: true,
  });
  await uploadButton.click();
  await expect(upload.getByRole("alert")).toContainText(
    "アップロードするファイルを選択してください。",
  );
  await expect(artifactRows).toHaveCount(1);

  const fileInput = page.locator("#artifact-upload-file");
  await fileInput.setInputFiles({
    name: "empty.js",
    buffer: Buffer.alloc(0),
    mimeType: "text/javascript",
  });
  await expect(upload).toContainText("選択中: empty.js（0 B）");
  await uploadButton.click();
  await expect(upload.getByRole("alert")).toContainText("空のファイルはアップロードできません。");
  await expect(artifactRows).toHaveCount(1);

  await fileInput.setInputFiles({
    name: "ui-demo-v2.wasm",
    buffer: Buffer.from("wasm"),
    mimeType: "application/wasm",
  });
  await uploadButton.click();
  await expect(upload.getByRole("alert")).toContainText(
    "JavaScript ワークロードには .js または .mjs ファイルを選択してください。",
  );
  await expect(artifactRows).toHaveCount(1);
  expect(uploadRequests).toBe(0);
  await expectNoHOverflow(page);
});

test("uploads pending artifact, activates it, and rolls back via modal", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  const seeded = await seedFull(handle);
  await loginWorkloads(page, handle);
  await expectNoHOverflow(page);

  const detail = detailSection(page);
  const artifacts = artifactsSection(page);
  const artifactRows = artifacts.locator("tbody tr");
  await expect(
    detail.getByRole("heading", {
      name: "ui-demo",
      exact: true,
    }),
  ).toBeVisible();
  await expect(artifactRows).toHaveCount(1);
  await expectScreenshot(page, "workloads-detail", {
    mask: dynamicWorkloadLocators(page),
    fullPage: true,
  });

  const uiRow = workloadRow(page, "ui-demo");
  const upload = uploadSection(page);
  const v2Script = renderWorkloadScript(MARKER_V2);
  const digest2 = createHash("sha256").update(Buffer.from(v2Script, "utf8")).digest("hex");
  const v2Bytes = Buffer.byteLength(v2Script, "utf8");

  // Act: upload a new artifact; it remains pending
  await fetchGatewayMarker(handle, GATEWAY_MARKER);
  await page.locator("#artifact-upload-file").setInputFiles({
    name: "ui-demo-v2.js",
    buffer: Buffer.from(v2Script, "utf8"),
    mimeType: "text/javascript",
  });
  await expect(upload).toContainText(`選択中: ui-demo-v2.js（${v2Bytes} B）`);
  await upload
    .getByRole("button", {
      name: "成果物をアップロード",
      exact: true,
    })
    .click();
  const uploadNotice =
    "成果物「ui-demo-v2.js」をアップロードしました（世代 #2）。下の「有効化」から設定へ反映できます。";
  await expect(page.getByRole("status").filter({ hasText: uploadNotice })).toBeVisible();
  await expect(upload).not.toContainText("選択中:");
  const pendingBanner = upload.getByRole("status").filter({ hasText: "まだ有効ではありません" });
  await expect(pendingBanner).toBeVisible();
  await expect(pendingBanner).toContainText(
    `アップロードした成果物「ui-demo-v2.js」（世代 #2・${shortDigest(digest2)}）はまだ有効ではありません`,
  );
  const activateButton = upload.getByRole("button", {
    name: "有効化",
    exact: true,
  });
  await expect(activateButton).toBeVisible();
  await expectModuleClass(activateButton, /_primary_/u);
  await expectContrast(activateButton, 4.5);

  await expect(artifactRows).toHaveCount(2);
  const gen2Row = artifactRows.filter({ hasText: "ui-demo-v2.js" });
  await expect(gen2Row).toContainText("#2");
  await expect(gen2Row.getByText("有効", { exact: true })).toHaveCount(0);
  await expect(gen2Row.locator("td").nth(3)).toHaveAttribute("title", digest2);
  await expect(gen2Row.locator("td").nth(3)).toHaveText(shortDigest(digest2));
  await expect(gen2Row).toContainText("text/javascript");
  const gen1Row = artifactRows.filter({ hasText: "ui-demo.js" });
  await expect(gen1Row.getByText("有効", { exact: true })).toBeVisible();
  await fetchGatewayMarker(handle, GATEWAY_MARKER);

  // Act / Assert: activate the pending generation
  await activateButton.click();
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "成果物「ui-demo-v2.js」を有効化しました（リビジョン #2）。" }),
  ).toBeVisible();
  await expect(pendingBanner).toHaveCount(0);
  await expect(artifactRows).toHaveCount(2);
  await expect(
    artifactRows.filter({ hasText: "ui-demo-v2.js" }).getByText("有効", { exact: true }),
  ).toBeVisible();
  await expect(
    artifactRows.filter({ hasText: "ui-demo.js" }).getByText("有効", { exact: true }),
  ).toHaveCount(0);
  await expect(uiRow).toContainText("#2");
  await expect(uiRow.locator("td").nth(4)).toHaveAttribute("title", digest2);
  expect(await definitionValue(detail, "有効世代")).toBe("#2");
  expect(await definitionValue(detail, "有効ダイジェスト")).toBe(digest2);
  await expect(page.getByText("設定 Rev. #2", { exact: true })).toBeVisible();
  await waitForGatewayMarker(handle, MARKER_V2);
  await fetchGatewayMarker(handle, MARKER_V2);

  // Act / Assert: rollback modal options, cancel with Escape, confirm rollback to #1
  const rollbackButton = detail.getByRole("button", {
    name: "ロールバック…",
    exact: true,
  });
  await expectModuleClass(rollbackButton, /_danger_/u);
  await rollbackButton.click();
  let dialog = await expectOpenModal(page, "ロールバックの確認");
  await expectBackgroundInert(dialog);
  await expectModalFocusTrap(page, dialog);
  await expect(dialog).toContainText("ui-demo をロールバックします。現在の有効世代は #2 です。");
  const select = page.locator("#rollback-generation");
  const options = select.locator("option");
  await expect(options).toHaveCount(2);
  await expect(options.nth(0)).toHaveAttribute("value", "0");
  await expect(options.nth(0)).toHaveText("直前の世代（自動選択）");
  await expect(options.nth(1)).toHaveAttribute("value", "1");
  await expect(options.nth(1)).toContainText("世代 1（ui-demo.js・");
  await expect(options.nth(1)).toContainText(shortDigest(seeded.digest1));

  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await fetchGatewayMarker(handle, MARKER_V2);
  await expect(uiRow).toContainText("#2");

  await rollbackButton.click();
  dialog = await expectOpenModal(page, "ロールバックの確認");
  await select.selectOption("1");
  await expect(select).toHaveValue("1");
  await page.evaluate(() => window.scrollTo(0, 120));
  const modalMasks = await masksOutsideDialog(dialog, [
    detail.locator("dt").filter({ hasText: "更新時刻" }).locator("xpath=following-sibling::dd"),
    artifacts.locator("tbody tr td:nth-child(6)"),
  ]);
  await expectScreenshot(page, "rollback-modal", {
    mask: modalMasks,
  });
  const confirmRollback = dialog.getByRole("button", {
    name: "ロールバックを実行",
    exact: true,
  });
  await expectModuleClass(confirmRollback, /_danger_/u);
  await expectContrast(confirmRollback, 4.5);
  await confirmRollback.click();
  await expect(dialog).toHaveCount(0);
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "ui-demo を世代 #1へロールバックしました（現在の有効世代: #1）。" }),
  ).toBeVisible();
  await expect(
    artifactRows.filter({ hasText: "ui-demo.js" }).getByText("有効", { exact: true }),
  ).toBeVisible();
  await expect(
    artifactRows.filter({ hasText: "ui-demo-v2.js" }).getByText("有効", { exact: true }),
  ).toHaveCount(0);
  await expect(uiRow).toContainText("#1");
  await expect(uiRow.locator("td").nth(4)).toHaveAttribute("title", seeded.digest1);
  expect(await definitionValue(detail, "有効世代")).toBe("#1");
  expect(await definitionValue(detail, "有効ダイジェスト")).toBe(seeded.digest1);
  await waitForGatewayMarker(handle, GATEWAY_MARKER);
  await fetchGatewayMarker(handle, GATEWAY_MARKER);
  await expectNoHOverflow(page);
});

test("shows empty workload state with push command on a fresh backend", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await setupAdminViaUi(page, handle);
  await gotoRoute(page, "workloads");
  await expectRoute(page, "workloads");

  // Assert
  await expectNoHOverflow(page);
  await expect(page.getByText("ワークロードがまだありません", { exact: true })).toBeVisible();
  await expect(page.locator("code", { hasText: "mb push" }).first()).toBeVisible();
  const command = page.locator("pre").filter({ hasText: "mb push -f motherbase.yaml" });
  await expect(command).toBeVisible();
  await expect(command).toContainText("# 1. 設定にワークロードを追加");
  await expect(command).toContainText("mb push -f motherbase.yaml");
  await expect(tableSection(page)).toHaveCount(0);
  await expect(uploadSection(page)).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveCount(0);
});
