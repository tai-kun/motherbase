import { readFileSync } from "node:fs";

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
import { loginViaUi } from "./_auth.ts";
import { seedFull, connectJson } from "./_seed.ts";
import type { JsonObject } from "./_seed.ts";
import { test } from "./_server.ts";
import type { BackendHandle } from "./_server.ts";

interface ConfigSnapshot {
  readonly etag: string;
  readonly message: string;
  readonly revision: number;
  readonly updatedAt: string;
  readonly yaml: string;
}

function isJsonObject(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function configFromResponse(response: JsonObject): ConfigSnapshot {
  const config = response["config"];
  if (!isJsonObject(config)) {
    throw new Error("GetConfig response did not include config");
  }

  return {
    etag: typeof config["etag"] === "string" ? config["etag"] : "",
    yaml: typeof config["yaml"] === "string" ? config["yaml"] : "",
    message: typeof config["message"] === "string" ? config["message"] : "",
    revision: Number(config["revision"] ?? 0),
    updatedAt: typeof config["updatedAt"] === "string" ? config["updatedAt"] : "",
  };
}

async function fetchConfig(handle: BackendHandle): Promise<ConfigSnapshot> {
  return configFromResponse(
    await connectJson(handle, "/motherbase.v1.ConfigService/GetConfig", {}),
  );
}

function withProjectName(yaml: string, name: string): string {
  const lines = yaml.split("\n");
  const projectLine = lines.findIndex((line) => line.trimEnd() === "project:");
  if (projectLine < 0) {
    throw new Error("configuration is missing a project section");
  }
  for (let index = projectLine + 1; index < lines.length; index += 1) {
    const line = lines[index];
    if (line === undefined || !/^\s+/u.test(line)) {
      break;
    }
    const match = /^(\s+)name:\s*/u.exec(line);
    if (match?.[1] !== undefined) {
      lines[index] = `${match[1]}name: ${name}`;
      return lines.join("\n");
    }
  }
  throw new Error("configuration is missing project.name");
}

function isSchemaDocument(value: unknown): boolean {
  if (typeof value !== "object" || value === null) {
    return false;
  }
  if (!("type" in value) || value.type !== "object") {
    return false;
  }
  if (
    !("properties" in value) ||
    typeof value.properties !== "object" ||
    value.properties === null
  ) {
    return false;
  }
  const properties = value.properties;
  return "project" in properties && "workloads" in properties;
}

function editorLocator(page: Page): Locator {
  return page.locator('.cm-content[aria-label="設定 YAML エディター"]');
}

function metaLine(page: Page): Locator {
  return page.locator("p").filter({ hasText: "ETag" });
}
function dynamicEndpointLines(page: Page): Locator {
  return page.locator(".cm-content .cm-line").filter({
    hasText: /(?:https?:\/\/\S+:\d+|(?:127\.0\.0\.1|localhost|\[::1\]):\d+)/u,
  });
}

async function definitionValue(container: Locator, term: string): Promise<string> {
  const dt = container.locator("dt").filter({ hasText: term });
  await expect(dt).toHaveCount(1);
  return ((await dt.locator("xpath=following-sibling::dd").innerText()) ?? "").trim();
}

async function editorTopLines(editor: Locator): Promise<readonly string[]> {
  return (await editor.innerText())
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
}

async function expectEditorProjectName(page: Page, name: string): Promise<void> {
  const editor = editorLocator(page);
  await editor.click();
  await page.keyboard.press("Control+Home");
  await expect.poll(async () => editorTopLines(editor)).toContain(`name: ${name}`);
}

async function replaceEditorYaml(page: Page, yaml: string): Promise<void> {
  const editor = editorLocator(page);
  await editor.click();
  await page.keyboard.press("Control+A");
  const lines = yaml.split("\n");
  for (let index = 0; index < lines.length; index += 1) {
    const line = lines[index] ?? "";
    if (line !== "") {
      await page.keyboard.type(line);
    }
    if (index < lines.length - 1) {
      await page.keyboard.insertText("\n");
    }
  }
  await page.keyboard.press("Control+Home");
}

async function expectSyntaxHighlighting(page: Page): Promise<void> {
  const colors = await page.evaluate(() => {
    const content = document.querySelector<HTMLElement>(
      '.cm-content[aria-label="設定 YAML エディター"]',
    );
    if (content === null) {
      throw new Error("config editor content is missing");
    }
    const bodyColor = getComputedStyle(document.body).color;
    const spanColors: string[] = [];
    for (const span of content.querySelectorAll("span")) {
      const color = getComputedStyle(span).color;
      if (color !== bodyColor) {
        spanColors.push(color);
      }
    }
    return {
      bodyColor,
      spanColors,
    };
  });
  expect(
    colors.spanColors.length,
    "config editor must render syntax-highlighted spans distinct from body text",
  ).toBeGreaterThan(0);
}

function matchesPushRoute(url: URL): boolean {
  return url.pathname === "/motherbase.v1.ConfigService/PushConfig";
}

async function loginConfig(page: Page, handle: BackendHandle): Promise<void> {
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await loginViaUi(page, handle);
  await gotoRoute(page, "config");
  await expectRoute(page, "config");
}

test("renders editor, handles dirty reload, validates, pushes read-only, persists, and downloads schema", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  // Arrange
  // Firefox warns about CodeMirror's scroll-linked gutter positioning while typing.
  diagnostics.allow(
    /JavaScript Warning: "This site appears to use a scroll-linked positioning effect/u,
  );
  const seeded = await seedFull(handle);
  const initial = await fetchConfig(handle);
  expect(initial.revision).toBe(seeded.configRevision);
  await loginConfig(page, handle);

  const editor = editorLocator(page);
  const meta = metaLine(page);

  // Assert: editor rendering, gutter, syntax highlight, metadata
  await expect(editor).toBeVisible();
  await expect(editor).toHaveAttribute("contenteditable", "true");
  await expect(editor).toContainText("project:");
  await expect(page.locator(".cm-gutters")).toBeVisible();
  const gutterBox = await page.locator(".cm-gutters").boundingBox();
  expect(gutterBox?.width ?? 0).toBeGreaterThan(0);
  const editorBox = await page.locator(".cm-editor").boundingBox();
  expect(editorBox?.height ?? 0).toBeGreaterThan(300);
  await expectSyntaxHighlighting(page);

  await expect(meta).toContainText(`リビジョン #${initial.revision}`);
  await expect(meta).toContainText(/更新 \d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}/u);
  await expect(meta).toContainText(`ETag ${initial.etag.slice(0, 12)}…`);
  await expect(
    page.getByText(`ベースリビジョン #${initial.revision}`, { exact: true }),
  ).toBeVisible();
  await expect(page.getByText(`メッセージ: ${initial.message}`, { exact: true })).toBeVisible();
  await expectContrast(
    page.getByRole("heading", {
      name: "設定",
      level: 1,
    }),
    4.5,
  );
  await expectNoHOverflow(page);

  await expectScreenshot(page, "config-editor", {
    mask: [meta, dynamicEndpointLines(page)],
  });

  const detailsSummary = page.getByText("現在のリビジョンの詳細", { exact: true });
  await detailsSummary.click();
  const details = page.locator("details").filter({ hasText: "現在のリビジョンの詳細" });
  expect(await definitionValue(details, "ベースリビジョン")).toBe(`#${initial.revision}`);
  expect(await definitionValue(details, "更新時刻")).toMatch(
    /^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u,
  );
  expect(await definitionValue(details, "メッセージ")).toBe(initial.message);
  expect(await definitionValue(details, "ETag")).toBe(initial.etag);
  await detailsSummary.click();

  // Act / Assert: dirty reload modal cancel and confirm
  const dirtyName = "motherbase-e2e-dirty";
  await replaceEditorYaml(page, withProjectName(initial.yaml, dirtyName));
  await expectEditorProjectName(page, dirtyName);

  const reloadButton = page.getByRole("button", {
    name: "再読込",
    exact: true,
  });
  await reloadButton.click();
  let dialog = await expectOpenModal(page, "未保存の編集を破棄しますか？");
  await expectBackgroundInert(dialog);
  await expectModalFocusTrap(page, dialog);
  await expect(dialog).toContainText("エディターに未反映の編集があります。");
  await dialog
    .getByRole("button", {
      name: "キャンセル",
      exact: true,
    })
    .click();
  await expect(dialog).toHaveCount(0);
  await expectEditorProjectName(page, dirtyName);

  await reloadButton.click();
  dialog = await expectOpenModal(page, "未保存の編集を破棄しますか？");
  const confirmReload = dialog.getByRole("button", {
    name: "破棄して再読込",
    exact: true,
  });
  await expectModuleClass(confirmReload, /buttonDanger/u);
  await expectContrast(confirmReload, 4.5);
  await confirmReload.click();
  await expect(dialog).toHaveCount(0);
  await expectEditorProjectName(page, "motherbase-e2e");
  await expect(meta).toContainText(`リビジョン #${initial.revision}`);
  await expect(meta).toContainText(`ETag ${initial.etag.slice(0, 12)}…`);

  // Act / Assert: valid diff
  const pushedName = "motherbase-e2e-pushed";
  await replaceEditorYaml(page, withProjectName(initial.yaml, pushedName));
  await expectEditorProjectName(page, pushedName);
  const diffButton = page.getByRole("button", {
    name: "検証・差分",
    exact: true,
  });
  await diffButton.click();
  const resultCard = page.locator("section").filter({
    has: page.getByRole("heading", {
      name: "検証結果と差分",
      exact: true,
    }),
  });
  await expect(resultCard).toBeVisible();
  const validBadge = resultCard.getByText("有効", { exact: true });
  await expect(validBadge).toBeVisible();
  await expectModuleClass(validBadge, /badge-success/u);
  await expect(
    page.getByText("設定を検証しました。構文とスキーマに問題はありません。", { exact: true }),
  ).toBeVisible();
  const change = resultCard.locator("li").filter({ hasText: "project.name" });
  await expect(change).toBeVisible();
  const changeBadge = change.getByText("変更", { exact: true });
  await expect(changeBadge).toBeVisible();
  await expectModuleClass(changeBadge, /badge-warning/u);
  await expect(change).toContainText("変更前");
  await expect(change).toContainText("変更後");
  await expect(change.locator("pre")).toHaveCount(2);
  await expect(change.locator("pre").nth(0)).toHaveText("motherbase-e2e");
  await expect(change.locator("pre").nth(1)).toHaveText(pushedName);
  await expect(resultCard.locator("pre").filter({ hasText: "project.name:" })).toContainText(
    `project.name: motherbase-e2e -> ${pushedName}`,
  );

  // Act / Assert: push is read-only while delayed, then persists and updates chip
  const message = "render config edit";
  await page.locator("#config-message").fill(message);
  const pushButton = page.getByRole("button", {
    name: "反映",
    exact: true,
  });
  await expectModuleClass(pushButton, /buttonPrimary/u);
  await expectContrast(pushButton, 4.5);

  let interceptedPush = false;
  let releasePush: (() => void) | undefined;
  const pushGate = new Promise<void>((resolve) => {
    releasePush = resolve;
  });
  await page.route(matchesPushRoute, async (route) => {
    interceptedPush = true;
    await Promise.race([
      pushGate,
      new Promise<void>((resolve) => {
        setTimeout(resolve, 5000);
      }),
    ]);
    await route.continue();
  });

  try {
    await pushButton.click();
    await expect(
      page.getByRole("button", {
        name: "反映中…",
        exact: true,
      }),
    ).toBeDisabled();
    await expect(editor).toHaveAttribute("contenteditable", "false");
    await expect(page.locator("#config-message")).toBeDisabled();
    await expect(
      page.getByRole("button", {
        name: "検証・差分",
        exact: true,
      }),
    ).toBeDisabled();
    await expect(
      page.getByRole("button", {
        name: "再読込",
        exact: true,
      }),
    ).toBeDisabled();
    await expect(
      page.getByRole("button", {
        name: "スキーマをダウンロード",
        exact: true,
      }),
    ).toBeDisabled();
    expect(interceptedPush).toBe(true);
    releasePush?.();
    await expect(
      page.getByRole("status").filter({ hasText: "設定をリビジョン #2 として反映しました。" }),
    ).toBeVisible();
    await expect(editor).toHaveAttribute("contenteditable", "true");
    await expect(page.locator("#config-message")).toBeEnabled();
    await expect(page.locator("#config-message")).toHaveValue("");
    await expect(
      page.getByRole("button", {
        name: "反映",
        exact: true,
      }),
    ).toBeEnabled();
    await expect(
      page.getByRole("button", {
        name: "再読込",
        exact: true,
      }),
    ).toBeEnabled();
    await expect(
      page.getByRole("button", {
        name: "スキーマをダウンロード",
        exact: true,
      }),
    ).toBeEnabled();
  } finally {
    releasePush?.();
    await page.unroute(matchesPushRoute);
  }

  const expectedRevision = initial.revision + 1;
  await expect(page.getByText(`設定 Rev. #${expectedRevision}`, { exact: true })).toBeVisible();
  const afterPush = await fetchConfig(handle);
  expect(afterPush.revision).toBe(expectedRevision);
  expect(afterPush.message).toBe(message);
  expect(afterPush.yaml).toContain(`name: ${pushedName}`);

  // Act / Assert: reload persists the pushed revision
  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "config");
  await expect(meta).toContainText(`リビジョン #${expectedRevision}`);
  await expect(meta).toContainText(`ETag ${afterPush.etag.slice(0, 12)}…`);
  await expectEditorProjectName(page, pushedName);
  await expect(page.getByText(`設定 Rev. #${expectedRevision}`, { exact: true })).toBeVisible();
  await page.getByText("現在のリビジョンの詳細", { exact: true }).click();
  const persistedDetails = page.locator("details").filter({ hasText: "現在のリビジョンの詳細" });
  expect(await definitionValue(persistedDetails, "ベースリビジョン")).toBe(`#${expectedRevision}`);
  expect(await definitionValue(persistedDetails, "メッセージ")).toBe(message);
  expect(await definitionValue(persistedDetails, "ETag")).toBe(afterPush.etag);
  await expect(page.getByRole("alert")).toHaveCount(0);

  // Act / Assert: schema download event and JSON shape
  const downloadPromise = page.waitForEvent("download");
  await page
    .getByRole("button", {
      name: "スキーマをダウンロード",
      exact: true,
    })
    .click();
  const download = await downloadPromise;
  expect(download.suggestedFilename()).toBe(`motherbase-schema-r${expectedRevision}.json`);
  expect(await download.failure()).toBeNull();
  const schemaPath = await download.path();
  const schema: unknown = JSON.parse(readFileSync(schemaPath, "utf8"));
  expect(isSchemaDocument(schema)).toBe(true);
  await expect(
    page.getByRole("status").filter({ hasText: "設定スキーマをダウンロードしました。" }),
  ).toBeVisible();
  await expectNoHOverflow(page);
});

test("rejects invalid YAML in diff and push without changing the revision", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  // Arrange
  diagnostics.allow(/Failed to load resource.*400/u);
  const seeded = await seedFull(handle);
  const before = await fetchConfig(handle);
  await loginConfig(page, handle);

  // Act / Assert: invalid diff
  const editor = editorLocator(page);
  await replaceEditorYaml(page, "project: [broken\n");
  await expect(editor).toContainText("project: [broken");
  await page
    .getByRole("button", {
      name: "検証・差分",
      exact: true,
    })
    .click();
  await expect(
    page
      .getByRole("alert")
      .filter({ hasText: "設定の検証に失敗しました。エラー内容を確認してください。" }),
  ).toBeVisible();
  const resultCard = page.locator("section").filter({
    has: page.getByRole("heading", {
      name: "検証結果",
      exact: true,
    }),
  });
  await expect(resultCard).toBeVisible();
  const invalidBadge = resultCard.getByText("要修正", { exact: true });
  await expect(invalidBadge).toBeVisible();
  await expectModuleClass(invalidBadge, /badge-danger/u);
  await expect(
    resultCard.getByRole("heading", {
      name: "検証エラー",
      exact: true,
    }),
  ).toBeVisible();
  const errors = resultCard.locator("ul li");
  await expect(errors).not.toHaveCount(0);
  expect(((await errors.first().innerText()) ?? "").trim().length).toBeGreaterThan(0);

  // Act / Assert: invalid push rejected and revision unchanged
  await page.locator("#config-message").fill("invalid config push");
  await page
    .getByRole("button", {
      name: "反映",
      exact: true,
    })
    .click();
  await expect(
    page.getByRole("alert").filter({ hasText: "入力内容が正しくありません。" }),
  ).toBeVisible();
  const after = await fetchConfig(handle);
  expect(after.revision).toBe(seeded.configRevision);
  expect(after.yaml).toBe(before.yaml);
  expect(after.etag).toBe(before.etag);
  const meta = metaLine(page);
  await expect(meta).toContainText(`リビジョン #${before.revision}`);
  await expect(meta).toContainText(`ETag ${before.etag.slice(0, 12)}…`);
  await expect(page.getByText(`設定 Rev. #${before.revision}`, { exact: true })).toBeVisible();
  await expectNoHOverflow(page);
});

test("detects external config conflict, preserves local edits, and reloads after confirmation", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  // Arrange
  diagnostics.allow(/Failed to load resource.*409/u);
  // Firefox warns about CodeMirror's scroll-linked gutter positioning while typing.
  diagnostics.allow(
    /JavaScript Warning: "This site appears to use a scroll-linked positioning effect/u,
  );
  await seedFull(handle);
  const initial = await fetchConfig(handle);
  await loginConfig(page, handle);

  // Act: edit locally, then push externally
  const localName = "motherbase-e2e-local";
  const externalName = "motherbase-e2e-external";
  await replaceEditorYaml(page, withProjectName(initial.yaml, localName));
  await expectEditorProjectName(page, localName);

  const externalPush = await connectJson(handle, "/motherbase.v1.ConfigService/PushConfig", {
    yaml: withProjectName(initial.yaml, externalName),
    force: false,
    message: "external api push",
    baseRevision: initial.revision,
    artifactDigests: {},
  });
  const externalConfig = configFromResponse(externalPush);
  expect(externalConfig.revision).toBe(initial.revision + 1);
  expect(externalConfig.yaml).toContain(`name: ${externalName}`);

  // Act: UI push conflicts and keeps the local edits
  await page.locator("#config-message").fill("local edit push");
  await page
    .getByRole("button", {
      name: "反映",
      exact: true,
    })
    .click();
  const conflictAlert = page.getByRole("alert").filter({ hasText: "設定が競合しました" });
  await expect(conflictAlert).toBeVisible();
  await expect(conflictAlert).toContainText("CLI など別の操作でリビジョンが更新されています");
  const conflictReload = conflictAlert.getByRole("button", {
    name: "最新の設定を再読込",
    exact: true,
  });
  await expect(conflictReload).toBeVisible();
  await expectEditorProjectName(page, localName);
  const meta = metaLine(page);
  await expect(meta).toContainText(`リビジョン #${initial.revision}`);

  // Act / Assert: conflict reload asks before discarding local edits
  await conflictReload.click();
  let dialog = await expectOpenModal(page, "未保存の編集を破棄しますか？");
  await expectBackgroundInert(dialog);
  await dialog
    .getByRole("button", {
      name: "キャンセル",
      exact: true,
    })
    .click();
  await expect(dialog).toHaveCount(0);
  await expectEditorProjectName(page, localName);

  await conflictReload.click();
  dialog = await expectOpenModal(page, "未保存の編集を破棄しますか？");
  await dialog
    .getByRole("button", {
      name: "破棄して再読込",
      exact: true,
    })
    .click();
  await expect(dialog).toHaveCount(0);
  await expect(meta).toContainText(`リビジョン #${externalConfig.revision}`);
  await expectEditorProjectName(page, externalName);
  await expect(
    page.getByText(`設定 Rev. #${externalConfig.revision}`, { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);

  const afterReload = await fetchConfig(handle);
  expect(afterReload.revision).toBe(initial.revision + 1);
  expect(afterReload.yaml).toContain(`name: ${externalName}`);
  await expectNoHOverflow(page);
});
