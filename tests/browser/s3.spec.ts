import type { Page, Locator } from "playwright/test";

import {
  gotoRoute,
  expectRoute,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull, connectJson } from "./_seed.ts";
import type { JsonValue, JsonObject } from "./_seed.ts";
import { test, expect } from "./_server.ts";

function bucketButton(page: Page, name: string): Locator {
  const list = page.locator('section[aria-labelledby="buckets-heading"]');

  return list.locator("button").filter({ has: page.getByText(name, { exact: true }) });
}

function objectRow(page: Page, key: string): Locator {
  return page.locator("table tbody tr").filter({ has: page.getByText(key, { exact: true }) });
}

function statusBanner(page: Page, text: string): Locator {
  return page.locator('[role="status"]').filter({ hasText: text });
}

function decodeConnectBytes(value: JsonValue | undefined): Buffer {
  if (typeof value !== "string") {
    throw new Error("expected base64 string in Connect response");
  }

  return Buffer.from(value, "base64");
}

function objectContent(response: JsonObject): Buffer {
  return decodeConnectBytes(response["content"]);
}

async function expectEtagCell(row: Locator): Promise<void> {
  const cell = row.locator("td").nth(4);
  const full = await cell.getAttribute("title");
  expect(full).toMatch(/^"[0-9a-f]{32}"$/u);
  if (full === null) {
    throw new Error("missing ETag title");
  }
  await expect(cell).toHaveText(`${full.slice(0, 12)}…`);
}

test("S3 buckets, prefix filter, text upload, and signed URL verification", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "s3");
  await expectRoute(page, "s3");

  const bucketsCard = page.locator('section[aria-labelledby="buckets-heading"]');
  await expect(bucketsCard).toContainText("2 件");
  const assetsButton = bucketButton(page, "assets");
  const photosButton = bucketButton(page, "photos");
  await expect(assetsButton).toContainText(/1 オブジェクト・16 B/u);
  await expect(photosButton).toContainText(/1 オブジェクト・12 B/u);
  await expect(assetsButton).toHaveAttribute("aria-pressed", "true");
  await expect(photosButton).toHaveAttribute("aria-pressed", "false");

  const objectsCard = page.locator('section[aria-labelledby="objects-heading"]');
  await expect(
    objectsCard.getByRole("heading", {
      name: "assets",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  await expect(objectsCard.getByText("S3", { exact: true })).toBeVisible();
  const helloRow = objectRow(page, "render/hello.txt");
  await expect(helloRow).toBeVisible();
  await expect(helloRow.locator("td").nth(1)).toHaveText("16 B");
  await expect(helloRow.locator("td").nth(2)).toHaveText("text/plain");
  await expect(helloRow.locator("td").nth(3)).toHaveText(
    /^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u,
  );
  await expectEtagCell(helloRow);

  // Act: select photos bucket.
  await photosButton.click();
  // Assert
  await expect(photosButton).toHaveAttribute("aria-pressed", "true");
  await expect(assetsButton).toHaveAttribute("aria-pressed", "false");
  await expect(
    objectsCard.getByRole("heading", {
      name: "photos",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  const catRow = objectRow(page, "cat-note.txt");
  await expect(catRow).toBeVisible();
  await expect(catRow.locator("td").nth(1)).toHaveText("12 B");

  // Act / Assert: prefix filtering and no-match state.
  await assetsButton.click();
  await expect(helloRow).toBeVisible();
  const prefixInput = page.locator("#s3-prefix");
  await prefixInput.fill("render/");
  await page
    .getByRole("button", {
      name: "一覧を更新",
      exact: true,
    })
    .click();
  await expect(page.locator("table tbody tr")).toHaveCount(1);
  await expect(helloRow).toBeVisible();
  await prefixInput.fill("missing-prefix/");
  await page
    .getByRole("button", {
      name: "一覧を更新",
      exact: true,
    })
    .click();
  await expect(page.getByText("オブジェクトがありません", { exact: true })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "再試行",
      exact: true,
    }),
  ).toHaveCount(0);
  await prefixInput.fill("");
  await page
    .getByRole("button", {
      name: "一覧を更新",
      exact: true,
    })
    .click();
  await expect(helloRow).toBeVisible();

  // Act: upload a new text object.
  const uploadCard = page.locator('section[aria-labelledby="upload-heading"]');
  await page.locator("#s3-upload-key").fill("render/upload.txt");
  await page.locator("#s3-upload-type").fill("text/plain");
  await page.locator("#s3-upload-text").fill("uploaded-render-text");
  await uploadCard
    .getByRole("button", {
      name: "アップロード",
      exact: true,
    })
    .click();
  // Assert
  await expect(
    statusBanner(page, "オブジェクト「render/upload.txt」をアップロードしました。"),
  ).toBeVisible();
  await expect(page.locator("#s3-upload-key")).toHaveValue("");
  await expect(page.locator("#s3-upload-type")).toHaveValue("");
  await expect(page.locator("#s3-upload-text")).toHaveValue("");
  const uploadRow = objectRow(page, "render/upload.txt");
  await expect(uploadRow).toBeVisible();
  await expect(uploadRow.locator("td").nth(1)).toHaveText("20 B");
  await expect(uploadRow.locator("td").nth(2)).toHaveText("text/plain");
  await expectEtagCell(uploadRow);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "s3");
  await expect(objectRow(page, "render/upload.txt")).toBeVisible();
  const stored = await connectJson(handle, "/motherbase.v1.S3Service/GetObject", {
    key: "render/upload.txt",
    bucket: "assets",
  });
  expect(objectContent(stored).toString("utf8")).toBe("uploaded-render-text");
  const storedInfo = stored["object"];
  expect(
    typeof storedInfo === "object" &&
      storedInfo !== null &&
      "contentType" in storedInfo &&
      storedInfo["contentType"],
  ).toBe("text/plain");

  const reloadedHelloRow = objectRow(page, "render/hello.txt");
  const signedResponse = page.waitForResponse((response) =>
    response.url().endsWith("/motherbase.v1.S3Service/CreateSignedURL"),
  );
  await reloadedHelloRow
    .getByRole("button", {
      name: "署名 URL",
      exact: true,
    })
    .click();
  await signedResponse;
  const signedLink = page.locator('a[target="_blank"]');
  await expect(signedLink).toBeVisible();
  await expect(signedLink).toHaveAttribute("target", "_blank");
  const rel = (await signedLink.getAttribute("rel")) ?? "";
  expect(rel).toContain("noopener");
  expect(rel).toContain("noreferrer");
  const href = await signedLink.getAttribute("href");
  if (href === null) {
    throw new Error("signed URL link is missing href");
  }
  const parsed = new URL(href);
  expect(parsed.origin).toBe(handle.baseUrl);
  expect(parsed.pathname).toBe("/s3/assets/render/hello.txt");
  expect(parsed.searchParams.get("X-Amz-Signature")).toBeTruthy();
  expect(parsed.searchParams.get("X-Amz-Expires")).toBe("300");

  const signedPanel = signedLink.locator("..");
  await expect(signedPanel).toContainText("署名 URL");
  await expect(signedPanel).toContainText(
    /assets \/ render\/hello\.txt・有効期限 \d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}/u,
  );
  const presigned = await page.context().request.get(href);
  expect(presigned.status()).toBe(200);
  expect(await presigned.text()).toBe("hello render s3\n");
  await expectNoHOverflow(page);

  const expiryText = signedPanel.getByText(/有効期限/u);
  const updatedCells = page.locator("table tbody tr td:nth-child(4)");
  await expectScreenshot(page, "s3-objects", {
    mask: [signedLink, expiryText, updatedCells],
  });

  await signedPanel
    .getByRole("button", {
      name: "閉じる",
      exact: true,
    })
    .click();
  await expect(page.locator('a[target="_blank"]')).toHaveCount(0);
});

test("S3 file upload clear and delete confirmation with API check", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "s3");
  await expectRoute(page, "s3");
  await expect(objectRow(page, "render/hello.txt")).toBeVisible();

  const uploadCard = page.locator('section[aria-labelledby="upload-heading"]');
  const fileInput = page.locator("#s3-upload-file");
  const sampleBuffer = Buffer.from("file-upload-content");
  await fileInput.setInputFiles({
    name: "sample.txt",
    buffer: sampleBuffer,
    mimeType: "text/plain",
  });
  // Assert: file selection renders and can be cleared.
  await expect(uploadCard).toContainText("選択中: sample.txt（19 B）");
  await uploadCard
    .getByRole("button", {
      name: "ファイル選択解除",
      exact: true,
    })
    .click();
  await expect(uploadCard).not.toContainText("選択中:");
  const clearedValue = await fileInput.inputValue();
  expect(clearedValue).toBe("");

  // Act: select file again and upload it.
  await fileInput.setInputFiles({
    name: "sample.txt",
    buffer: sampleBuffer,
    mimeType: "text/plain",
  });
  await page.locator("#s3-upload-key").fill("sample.txt");
  await uploadCard
    .getByRole("button", {
      name: "アップロード",
      exact: true,
    })
    .click();
  // Assert
  await expect(
    statusBanner(page, "オブジェクト「sample.txt」をアップロードしました。"),
  ).toBeVisible();
  await expect(uploadCard).not.toContainText("選択中:");
  const sampleRow = objectRow(page, "sample.txt");
  await expect(sampleRow).toBeVisible();
  await expect(sampleRow.locator("td").nth(1)).toHaveText("19 B");
  await expect(sampleRow.locator("td").nth(2)).toHaveText("text/plain");
  const uploaded = await connectJson(handle, "/motherbase.v1.S3Service/GetObject", {
    key: "sample.txt",
    bucket: "assets",
  });
  expect(objectContent(uploaded).equals(sampleBuffer)).toBe(true);
  const uploadedInfo = uploaded["object"];
  expect(
    typeof uploadedInfo === "object" &&
      uploadedInfo !== null &&
      "contentType" in uploadedInfo &&
      uploadedInfo["contentType"],
  ).toBe("text/plain");

  // Act: open delete modal, cancel, then confirm.
  await sampleRow
    .getByRole("button", {
      name: "削除…",
      exact: true,
    })
    .click();
  const dialog = page.getByRole("dialog", {
    name: "オブジェクトの削除",
    exact: true,
  });
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText(
    "バケット「assets」のオブジェクト「sample.txt」を削除します。この操作は元に戻せません。",
  );
  await dialog
    .getByRole("button", {
      name: "キャンセル",
      exact: true,
    })
    .click();
  await expect(dialog).toHaveCount(0);
  await expect(sampleRow).toBeVisible();
  await sampleRow
    .getByRole("button", {
      name: "削除…",
      exact: true,
    })
    .click();
  const confirmDialog = page.getByRole("dialog", {
    name: "オブジェクトの削除",
    exact: true,
  });
  await expect(confirmDialog).toBeVisible();
  await confirmDialog
    .getByRole("button", {
      name: "削除する",
      exact: true,
    })
    .click();

  // Assert
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(statusBanner(page, "オブジェクト「sample.txt」を削除しました。")).toBeVisible();
  await expect(objectRow(page, "sample.txt")).toHaveCount(0);
  let missing = false;
  try {
    await connectJson(handle, "/motherbase.v1.S3Service/GetObject", {
      key: "sample.txt",
      bucket: "assets",
    });
  } catch (error) {
    missing = true;
    expect(error instanceof Error ? error.message : String(error)).toMatch(
      /HTTP 404|not_found|見つかりません/u,
    );
  }
  expect(missing).toBe(true);
});

test("S3 upload-switch race keeps the new bucket usable and persists the object", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "s3");
  await expectRoute(page, "s3");
  const helloRow = objectRow(page, "render/hello.txt");
  await expect(helloRow).toBeVisible();
  await helloRow
    .getByRole("button", {
      name: "署名 URL",
      exact: true,
    })
    .click();
  const signedLink = page.locator('a[target="_blank"]');
  await expect(signedLink).toBeVisible();

  const putPattern = /\/motherbase\.v1\.S3Service\/PutObject$/u;
  await page.route(putPattern, async (route) => {
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 1500);
    });
    await route.continue();
  });
  const putResponse = page.waitForResponse((response) => putPattern.test(response.url()));
  await page.locator("#s3-upload-key").fill("render/race.txt");
  await page.locator("#s3-upload-text").fill("race-uploaded");

  // Act: start upload in assets, then switch to photos before PutObject resolves.
  await page
    .getByRole("button", {
      name: "アップロード",
      exact: true,
    })
    .click();
  await expect(
    page.getByRole("button", {
      name: "アップロード中…",
      exact: true,
    }),
  ).toBeDisabled();
  const photosButton = bucketButton(page, "photos");
  await photosButton.click();

  // Assert: photos loads without stale signed panel or stuck spinner.
  const objectsCard = page.locator('section[aria-labelledby="objects-heading"]');
  await expect(
    objectsCard.getByRole("heading", {
      name: "photos",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  await expect(objectRow(page, "cat-note.txt")).toBeVisible({ timeout: 6000 });
  await expect(page.getByText("オブジェクトを取得しています…", { exact: true })).toHaveCount(0);
  await expect(signedLink).toHaveCount(0);
  await expect(
    objectsCard.getByRole("button", {
      name: "一覧を更新",
      exact: true,
    }),
  ).toBeEnabled();
  const response = await putResponse;
  await response.finished();
  await page.unroute(putPattern);
  await expect(
    page.getByRole("button", {
      name: "アップロード",
      exact: true,
    }),
  ).toBeEnabled({
    timeout: 6000,
  });
  await expect(
    page.getByRole("button", {
      name: "アップロード中…",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(photosButton).toHaveAttribute("aria-pressed", "true");
  await expect(objectRow(page, "cat-note.txt")).toBeVisible();
  await expect(objectRow(page, "render/race.txt")).toHaveCount(0);

  const persisted = await connectJson(handle, "/motherbase.v1.S3Service/GetObject", {
    key: "render/race.txt",
    bucket: "assets",
  });
  expect(objectContent(persisted).toString("utf8")).toBe("race-uploaded");
  await expectModuleClass(
    page.getByRole("button", {
      name: "アップロード",
      exact: true,
    }),
    /buttonPrimary/u,
  );
});
