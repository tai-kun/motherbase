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
import { seedFull } from "./_seed.ts";
import { test } from "./_server.ts";

function listSection(page: Page): Locator {
  return page.locator('section[aria-labelledby="secrets-heading"]');
}

function secretRow(page: Page, name: string): Locator {
  return listSection(page).locator("tbody tr").filter({ hasText: name });
}

async function expectSecretAbsent(page: Page, value: string): Promise<void> {
  const snapshot = await page.evaluate(() => {
    const inputValues = [
      ...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input, textarea"),
    ].map((element) => element.value);
    const storageValues = [globalThis.localStorage, globalThis.sessionStorage].flatMap(
      (storage) => {
        const entries: string[] = [];
        for (let index = 0; index < storage.length; index += 1) {
          const key = storage.key(index);
          if (key !== null) {
            entries.push(key, storage.getItem(key) ?? "");
          }
        }
        return entries;
      },
    );
    return {
      bodyHtml: document.body.innerHTML,
      bodyText: document.body.innerText,
      inputValues,
      storageValues,
    };
  });
  expect(snapshot.bodyText.includes(value), "secret value leaked into rendered text").toBe(false);
  expect(snapshot.bodyHtml.includes(value), "secret value leaked into DOM markup").toBe(false);
  expect(
    snapshot.inputValues.some((entry) => entry.includes(value)),
    "secret value leaked into an input",
  ).toBe(false);
  expect(
    snapshot.storageValues.some((entry) => entry.includes(value)),
    "secret value leaked into web storage",
  ).toBe(false);
}

function dynamicTimeCells(page: Page): Locator {
  return listSection(page).locator("tbody tr td:nth-child(5)");
}

test("shows empty secrets state and secure form hints", async ({ page, fresh: handle }) => {
  // Arrange
  await setupAdminViaUi(page, handle);
  await gotoRoute(page, "secrets");
  await expectRoute(page, "secrets");

  // Assert
  await expectNoHOverflow(page);
  const list = listSection(page);
  await expect(list.getByText("シークレットがまだありません", { exact: true })).toBeVisible();
  await expect(list).toContainText("0 件");
  const nameInput = page.locator("#secret-name");
  await expect(nameInput).toHaveAttribute("pattern", "[A-Z_][A-Z0-9_]*");
  await expect(
    page.getByText("大文字英字・数字・アンダースコア（先頭は英字または _）", { exact: true }),
  ).toBeVisible();
  await expect(page.locator("#secret-value")).toHaveAttribute("type", "password");
  const saveButton = page.getByRole("button", {
    name: "保存する",
    exact: true,
  });
  await expect(saveButton).toBeVisible();
  await expectModuleClass(saveButton, /buttonPrimary/u);
  await expectContrast(saveButton, 4.5);
  await expect(page.getByRole("alert")).toHaveCount(0);
});

test("creates, hides, reloads, rotates, rejects lowercase names, and deletes secrets", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  const secretName = "RENDER_UI_SECRET";
  const valueV1 = "render-ui-secret-value-v1";
  const valueV2 = "render-ui-secret-value-v2";
  const lowerName = "render_ui_secret_lower";
  const lowerValue = "render-ui-secret-lower-value";
  handle.registerSecret(valueV1);
  handle.registerSecret(valueV2);
  handle.registerSecret(lowerValue);
  await seedFull(handle);
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await loginViaUi(page, handle);
  await gotoRoute(page, "secrets");
  await expectRoute(page, "secrets");
  await expectNoHOverflow(page);

  const list = listSection(page);
  await expect(secretRow(page, "OIDC_CLIENT_SECRET")).toBeVisible();
  await expect(secretRow(page, "RENDER_SEED_SECRET")).toBeVisible();
  await expect(list).toContainText("2 件");

  let setSecretRequests = 0;
  page.on("request", (request) => {
    if (request.url().includes("/motherbase.v1.SecretService/SetSecret")) {
      setSecretRequests += 1;
    }
  });

  const nameInput = page.locator("#secret-name");
  const valueInput = page.locator("#secret-value");
  await expect(nameInput).toHaveAttribute("pattern", "[A-Z_][A-Z0-9_]*");
  await expect(valueInput).toHaveAttribute("type", "password");
  await expect(
    page.getByText("大文字英字・数字・アンダースコア（先頭は英字または _）", { exact: true }),
  ).toBeVisible();

  // Act / Assert: create first version
  await nameInput.fill(secretName);
  await valueInput.fill(valueV1);
  await page
    .getByRole("button", {
      name: "保存する",
      exact: true,
    })
    .click();
  await expect(
    page.getByRole("status").filter({
      hasText: `シークレット「${secretName}」を保存しました（世代 1 / 有効バージョン v1）。値は表示されません。`,
    }),
  ).toBeVisible();
  await expect(valueInput).toHaveValue("");
  await expect(list).toContainText("3 件");
  let row = secretRow(page, secretName);
  await expect(row).toBeVisible();
  const activeV1 = row.getByText("v1", { exact: true });
  await expect(activeV1).toBeVisible();
  await expectModuleClass(activeV1, /badge-success/u);
  await expect(row).toContainText("—");
  await expect(row).toContainText("#1");
  await expect(row).toContainText(/\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}/u);
  await expectModuleClass(
    row.getByRole("button", {
      name: "削除…",
      exact: true,
    }),
    /buttonDanger/u,
  );
  await expectSecretAbsent(page, valueV1);
  expect(setSecretRequests).toBe(1);

  // Act / Assert: reload persists metadata without the value
  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "secrets");
  row = secretRow(page, secretName);
  await expect(row).toBeVisible();
  await expect(row.getByText("v1", { exact: true })).toBeVisible();
  await expect(row).toContainText("—");
  await expect(row).toContainText("#1");
  await expectSecretAbsent(page, valueV1);

  // Act / Assert: rotate to v2
  await page.locator("#secret-name").fill(secretName);
  await page.locator("#secret-value").fill(valueV2);
  await page
    .getByRole("button", {
      name: "保存する",
      exact: true,
    })
    .click();
  await expect(
    page.getByRole("status").filter({
      hasText: `シークレット「${secretName}」を保存しました（世代 2 / 有効バージョン v2）。値は表示されません。`,
    }),
  ).toBeVisible();
  await expect(page.locator("#secret-value")).toHaveValue("");
  row = secretRow(page, secretName);
  await expect(row.getByText("v2", { exact: true })).toBeVisible();
  await expect(row.getByText("v1", { exact: true })).toBeVisible();
  await expect(row).toContainText("#2");
  await expect(row.getByText("—", { exact: true })).toHaveCount(0);
  await expectSecretAbsent(page, valueV1);
  await expectSecretAbsent(page, valueV2);
  expect(setSecretRequests).toBe(2);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "secrets");
  row = secretRow(page, secretName);
  await expect(row.getByText("v2", { exact: true })).toBeVisible();
  await expect(row.getByText("v1", { exact: true })).toBeVisible();
  await expect(row).toContainText("#2");
  await expectSecretAbsent(page, valueV1);
  await expectSecretAbsent(page, valueV2);

  await expectScreenshot(page, "secrets-list", {
    mask: [dynamicTimeCells(page)],
    fullPage: true,
  });
  await expectNoHOverflow(page);

  // Act / Assert: lowercase name is blocked by the HTML pattern without a request
  const lowerNameInput = page.locator("#secret-name");
  const lowerValueInput = page.locator("#secret-value");
  await lowerNameInput.fill(lowerName);
  await lowerValueInput.fill(lowerValue);
  const invalid = await lowerNameInput.evaluate((element) => ({
    invalid: element.matches(":invalid"),
    message:
      "validationMessage" in element && typeof element.validationMessage === "string"
        ? element.validationMessage
        : "",
  }));
  expect(invalid.invalid).toBe(true);
  expect(invalid.message.trim().length).toBeGreaterThan(0);
  await page
    .getByRole("button", {
      name: "保存する",
      exact: true,
    })
    .click();
  await expect(lowerNameInput).toBeVisible();
  expect(setSecretRequests).toBe(2);
  await expect(secretRow(page, secretName)).toBeVisible();
  await expect(list).toContainText("3 件");
  await expect(page.getByRole("alert")).toHaveCount(0);

  // Act / Assert: delete modal cancel and confirm
  row = secretRow(page, secretName);
  await row
    .getByRole("button", {
      name: "削除…",
      exact: true,
    })
    .click();
  let dialog = await expectOpenModal(page, "シークレットの削除");
  await expectBackgroundInert(dialog);
  await expectModalFocusTrap(page, dialog);
  await expect(dialog).toContainText(`シークレット「${secretName}」をすべての世代ごと削除します。`);
  await expect(dialog).toContainText("この操作は元に戻せません。");
  await dialog
    .getByRole("button", {
      name: "キャンセル",
      exact: true,
    })
    .click();
  await expect(dialog).toHaveCount(0);
  await expect(secretRow(page, secretName)).toBeVisible();
  await expect(list).toContainText("3 件");

  await secretRow(page, secretName)
    .getByRole("button", {
      name: "削除…",
      exact: true,
    })
    .click();
  dialog = await expectOpenModal(page, "シークレットの削除");
  const confirmDelete = dialog.getByRole("button", {
    name: "削除する",
    exact: true,
  });
  await expectModuleClass(confirmDelete, /buttonDanger/u);
  await expectContrast(confirmDelete, 4.5);
  await confirmDelete.click();
  await expect(dialog).toHaveCount(0);
  await expect(
    page.getByRole("status").filter({ hasText: `シークレット「${secretName}」を削除しました。` }),
  ).toBeVisible();
  await expect(secretRow(page, secretName)).toHaveCount(0);
  await expect(list).toContainText("2 件");
  await expect(secretRow(page, "OIDC_CLIENT_SECRET")).toBeVisible();
  await expect(secretRow(page, "RENDER_SEED_SECRET")).toBeVisible();
  await expectSecretAbsent(page, valueV2);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "secrets");
  await expect(secretRow(page, secretName)).toHaveCount(0);
  await expect(secretRow(page, "OIDC_CLIENT_SECRET")).toBeVisible();
  await expect(secretRow(page, "RENDER_SEED_SECRET")).toBeVisible();
  await expectSecretAbsent(page, valueV1);
  await expectSecretAbsent(page, valueV2);
  await expectSecretAbsent(page, lowerValue);
  await expectNoHOverflow(page);
});
