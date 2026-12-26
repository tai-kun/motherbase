import { readFileSync, writeFileSync } from "node:fs";

import type { Page, Locator } from "playwright/test";

import {
  gotoRoute,
  expectRoute,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import { loginViaUi } from "./_auth.ts";
import { seedFull, connectJson, pushConfigCli } from "./_seed.ts";
import { test, expect } from "./_server.ts";

function databaseButton(page: Page, name: string): Locator {
  const list = page.locator('section[aria-labelledby="databases-heading"]');

  return list.locator("button").filter({ has: page.getByText(name, { exact: true }) });
}

function metaValue(scope: Locator, term: string): Locator {
  return scope.locator("dl > div").filter({ hasText: term }).locator("dd");
}

function sqlEditor(page: Page): Locator {
  return page.locator('.cm-content[aria-label="SQL エディター"]');
}

async function setSql(page: Page, sql: string): Promise<void> {
  const editor = sqlEditor(page);
  await editor.click();
  await page.keyboard.press("Control+A");
  await page.keyboard.type(sql);
  await expect(editor).toHaveText(sql);
}

async function clickAction(page: Page, name: string): Promise<void> {
  await page
    .getByRole("button", {
      name,
      exact: true,
    })
    .click();
}

async function expectRowCount(page: Page, count: number): Promise<void> {
  await setSql(page, "SELECT count(*) AS total FROM render_items");
  await clickAction(page, "Query 実行");
  const sqlSection = page.locator('section[aria-labelledby="sql-heading"]');
  await expect(
    sqlSection.getByRole("heading", {
      name: "実行結果",
      exact: true,
    }),
  ).toBeVisible();
  await expect(sqlSection.getByText("1 行", { exact: true })).toBeVisible();
  await expect(sqlSection.locator("table tbody tr td").first()).toHaveText(String(count));
}

function openDialog(page: Page): Locator {
  return page.getByRole("dialog", {
    name: "破壊的な書き込みの確認",
    exact: true,
  });
}

test("SQLite list, detail, query NULL, exec, errors, and destructive confirmation", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  // Arrange
  diagnostics.allow(
    /\[console\].*Failed to load resource: the server responded with a status of 400 \(Bad Request\)/u,
  );
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "sqlite");
  await expectRoute(page, "sqlite");
  await expectNoHOverflow(page);

  const dbList = page.locator('section[aria-labelledby="databases-heading"]');
  await expect(dbList).toContainText("3 件");
  const mainButton = databaseButton(page, "main");
  const auxButton = databaseButton(page, "aux");
  const emptyButton = databaseButton(page, "empty");

  await expect(dbList.locator('button[aria-pressed="true"]')).toHaveCount(1);
  await expect(auxButton).toHaveAttribute("aria-pressed", "true");
  await expect(mainButton).toContainText("削除保護");
  await expect(mainButton).not.toContainText("削除保護なし");
  await expect(auxButton).toContainText("削除保護なし");
  await expect(emptyButton).toContainText("削除保護なし");
  for (const button of [mainButton, auxButton, emptyButton]) {
    const pitrBadge = button.getByText("PITR 未対応（M2）", { exact: true });
    await expect(pitrBadge).toBeVisible();
    await expectModuleClass(pitrBadge, /badge-neutral/u);
  }
  await expectModuleClass(mainButton.getByText("削除保護", { exact: true }), /badge-warning/u);
  await expectModuleClass(auxButton.getByText("削除保護なし", { exact: true }), /badge-neutral/u);
  await expectModuleClass(emptyButton.getByText("削除保護なし", { exact: true }), /badge-neutral/u);

  await mainButton.click();
  await expect(mainButton).toHaveAttribute("aria-pressed", "true");
  await expect(auxButton).toHaveAttribute("aria-pressed", "false");
  await expect(emptyButton).toHaveAttribute("aria-pressed", "false");

  const tablesCard = page.locator('section[aria-labelledby="tables-heading"]');
  const tableChip = tablesCard.getByRole("button", { name: /render_items/u });
  await expect(tableChip).toBeVisible();
  await expect(tableChip).toContainText("table");

  const detail = page.locator('section[aria-labelledby="database-detail-heading"]');
  await expect(
    detail.getByRole("heading", {
      name: "main",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  await expect(detail).toContainText("データベースの詳細");
  const pathValue = metaValue(detail, "パス");
  const updatedValue = metaValue(detail, "更新時刻");
  await expect(pathValue).toHaveText(/main\.db$/u);
  await expect(metaValue(detail, "PITR")).toHaveText("未対応（M2 で対応予定）");
  await expect(metaValue(detail, "削除保護")).toHaveText("有効");
  await expect(metaValue(detail, "拡張機能")).toHaveText(
    "fts5, sqlite-vec（常時有効・読み取り専用）",
  );
  await expect(updatedValue).toHaveText(/^\d{4}\/\d{2}\/\d{2} \d{2}:\d{2}:\d{2}$/u);
  await expect(detail).toContainText(
    "削除保護が有効なため、このデータベースは削除できません。保護を解除するには設定を変更して反映してください。",
  );
  await expect(
    page.getByRole("button", { name: /PITR(?! 未対応)|復元|リストア|restore/iu }),
  ).toHaveCount(0);

  // Act: table preview loads the table SELECT statement.
  await tableChip.click();
  // Assert
  await expect(sqlEditor(page)).toHaveText('SELECT * FROM "render_items" LIMIT 200');

  // Act: Query returns rows including a literal NULL cell.
  await clickAction(page, "Query 実行");
  const sqlSection = page.locator('section[aria-labelledby="sql-heading"]');
  // Assert
  await expect(
    sqlSection.getByRole("heading", {
      name: "実行結果",
      exact: true,
    }),
  ).toBeVisible();
  await expect(sqlSection).toContainText("2 行");
  const resultTable = sqlSection.locator("table");
  await expect(resultTable.locator("thead")).toContainText("id");
  await expect(resultTable.locator("thead")).toContainText("title");
  await expect(resultTable.locator("thead")).toContainText("note");
  const resultRows = resultTable.locator("tbody tr");
  await expect(resultRows).toHaveCount(2);
  const firstRow = resultRows.filter({ hasText: "hello-render" });
  const secondRow = resultRows.filter({ hasText: "second-render" });
  await expect(firstRow).toContainText("first note");
  await expect(secondRow.locator("td").nth(2)).toHaveText("NULL");
  await expectNoHOverflow(page);
  const listPaths = dbList.locator("button > span").filter({ hasText: /^\//u });
  await expect(listPaths).toHaveCount(3);
  await resultTable.scrollIntoViewIfNeeded();
  await expectScreenshot(page, "sqlite-result", {
    mask: [pathValue, updatedValue, listPaths],
  });

  // Act: non-destructive Exec inserts a row.
  await setSql(
    page,
    "INSERT INTO render_items (id, title, note) VALUES (3, 'exec-render', 'added')",
  );
  await clickAction(page, "Exec 実行");
  // Assert
  const execBanner = page.locator('[role="status"]').filter({ hasText: "Exec が完了しました。" });
  await expect(execBanner).toBeVisible();
  await expect(execBanner).toContainText("影響を受けた行: 1");
  await expect(execBanner).toContainText("最終挿入 ID: 3");
  await tableChip.click();
  await clickAction(page, "Query 実行");
  await expect(sqlSection.getByText("3 行", { exact: true })).toBeVisible();
  await expect(resultTable.locator("tbody tr").filter({ hasText: "exec-render" })).toBeVisible();

  // Act: invalid SQL surfaces an alert and clears the previous result.
  await setSql(page, "SELECT * FROM missing_render_table");
  await clickAction(page, "Query 実行");
  // Assert
  await expect(page.getByRole("alert")).toContainText("入力内容が正しくありません。");
  await expect(
    sqlSection.getByRole("heading", {
      name: "実行結果",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(sqlSection.locator("table")).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText("exec-render");
  await page
    .getByRole("button", {
      name: "通知を閉じる",
      exact: true,
    })
    .click();

  const destructiveCases = [
    "DELETE FROM render_items WHERE id = 1",
    "WITH target AS (SELECT id FROM render_items WHERE id = 1) DELETE FROM render_items WHERE id IN (SELECT id FROM target)",
    "INSERT OR REPLACE INTO render_items (id, title, note) VALUES (1, 'replace-render', NULL)",
  ];
  for (const statement of destructiveCases) {
    // Act
    await setSql(page, statement);
    await clickAction(page, "Exec 実行");
    const dialog = openDialog(page);
    // Assert
    await expect(dialog).toBeVisible();
    await expect(dialog).toHaveAttribute("aria-modal", "true");
    await expect(dialog).toContainText("データベース「main」に対して実行します。");
    await expect(dialog.locator("pre")).toHaveText(statement);
    await dialog
      .getByRole("button", {
        name: "キャンセル",
        exact: true,
      })
      .click();
    await expect(dialog).toHaveCount(0);
    await expectRowCount(page, 3);
  }

  // Act: plain SELECT never opens the destructive confirmation.
  await setSql(page, "SELECT title FROM render_items ORDER BY id");
  await clickAction(page, "Query 実行");
  // Assert
  await expect(openDialog(page)).toHaveCount(0);
  await expect(sqlSection.getByText("3 行", { exact: true })).toBeVisible();
});

test("SQLite switch race, protected delete, aux delete fallback persistence, and empty database", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "sqlite");
  await expectRoute(page, "sqlite");

  const dbList = page.locator('section[aria-labelledby="databases-heading"]');
  const mainButton = databaseButton(page, "main");
  const auxButton = databaseButton(page, "aux");
  const emptyButton = databaseButton(page, "empty");
  const tablesCard = page.locator('section[aria-labelledby="tables-heading"]');
  await mainButton.click();
  await expect(tablesCard.getByRole("button", { name: /render_items/u })).toBeVisible();

  // Act: delay the main query and switch databases before it resolves.
  let delayArmed = true;
  const queryPattern = /\/motherbase\.v1\.SQLiteService\/Query$/u;
  await page.route(queryPattern, async (route) => {
    if (delayArmed) {
      delayArmed = false;
      await new Promise<void>((resolve) => {
        setTimeout(resolve, 1500);
      });
    }
    await route.continue();
  });
  const delayedResponse = page.waitForResponse(
    (response) =>
      queryPattern.test(response.url()) &&
      (response.request().postData() ?? "").includes("SELECT title"),
  );
  await setSql(page, "SELECT title FROM render_items WHERE id = 1");
  await clickAction(page, "Query 実行");
  await expect(
    page.getByRole("button", {
      name: "実行中…",
      exact: true,
    }),
  ).toBeDisabled();
  await auxButton.click();
  await expect(tablesCard.getByRole("button", { name: /aux_items/u })).toBeVisible();
  const response = await delayedResponse;
  await response.finished();
  await page.unroute(queryPattern);
  await page.waitForTimeout(250);

  // Assert: the delayed main result did not leak into aux.
  const sqlSection = page.locator('section[aria-labelledby="sql-heading"]');
  await expect(
    page.getByRole("button", {
      name: "Query 実行",
      exact: true,
    }),
  ).toBeEnabled();
  await expect(
    page.getByText("Query または Exec を実行すると、ここに結果が表示されます。", { exact: true }),
  ).toBeVisible();
  await expect(
    sqlSection.getByRole("heading", {
      name: "実行結果",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(page.getByText("hello-render", { exact: true })).toHaveCount(0);
  await expect(page.getByText("SQL を実行しています…", { exact: true })).toHaveCount(0);
  await expect(sqlEditor(page)).toHaveText("");

  // Act: select protected main.
  await mainButton.click();
  await expect(tablesCard.getByRole("button", { name: /render_items/u })).toBeVisible();
  const detail = page.locator('section[aria-labelledby="database-detail-heading"]');
  const deleteButton = page.getByRole("button", {
    name: "データベースを削除…",
    exact: true,
  });
  // Assert
  await expect(deleteButton).toBeDisabled();
  await expect(deleteButton).toHaveAttribute("title", "削除保護が有効なため削除できません");
  await expect(detail).toContainText("削除保護が有効なため、このデータベースは削除できません。");
  await expect(metaValue(detail, "削除保護")).toHaveText("有効");
  await expect(page.getByRole("dialog")).toHaveCount(0);

  // Act: select empty database.
  await emptyButton.click();
  await expect(emptyButton).toHaveAttribute("aria-pressed", "true");
  // Assert: empty state without a simultaneous error state.
  await expect(tablesCard).toContainText("テーブルがありません");
  await expect(tablesCard).toContainText("このデータベースにはテーブルがありません。");
  await expect(tablesCard.getByRole("alert")).toHaveCount(0);
  await expect(
    tablesCard.getByRole("button", {
      name: "再試行",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(tablesCard.getByText("テーブルを取得しています…", { exact: true })).toHaveCount(0);
  await expect(
    detail.getByRole("heading", {
      name: "empty",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  await expect(metaValue(detail, "削除保護")).toHaveText("無効");
  await expect(deleteButton).toBeEnabled();
  await expect(deleteButton).toHaveAttribute("title", "データベースを削除");

  // Act: select aux and confirm deletion.
  await auxButton.click();
  await expect(auxButton).toHaveAttribute("aria-pressed", "true");
  await expect(tablesCard.getByRole("button", { name: /aux_items/u })).toBeVisible();
  await expect(
    detail.getByRole("heading", {
      name: "aux",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  await expect(deleteButton).toBeEnabled();
  await deleteButton.click();
  const dialog = page.getByRole("dialog", {
    name: "データベースの削除",
    exact: true,
  });
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText("データベース「aux」を削除します。この操作は元に戻せません。");
  await expect(dialog).toContainText(/aux\.db/u);
  await dialog
    .getByRole("button", {
      name: "削除する",
      exact: true,
    })
    .click();
  await expect(dialog).toHaveCount(0);

  // Assert: the declared database remains listed but its data file was removed.
  await expect(
    page.locator('[role="status"]').filter({ hasText: "データベース「aux」を削除しました。" }),
  ).toBeVisible();
  await expect(tablesCard).toContainText("テーブルがありません");
  await expect(tablesCard.getByRole("button", { name: /aux_items/u })).toHaveCount(0);
  const auxTables = await connectJson(handle, "/motherbase.v1.SQLiteService/ListTables", {
    database: "aux",
  });
  const rawAuxTables = auxTables["tables"];
  expect(rawAuxTables === undefined || Array.isArray(rawAuxTables)).toBe(true);
  expect(Array.isArray(rawAuxTables) ? rawAuxTables.length : 0).toBe(0);

  // Act: remove the aux declaration via config push and refresh the list.
  const seeded = handle.seeded;
  if (seeded === null) {
    throw new Error("seedFull() must run before updating the config");
  }
  const configText = readFileSync(seeded.configPath, "utf8");
  const withoutAux = configText.replace("  aux:\n    type: sqlite\n", "");
  expect(withoutAux).not.toBe(configText);
  writeFileSync(seeded.configPath, withoutAux);
  pushConfigCli(handle, seeded.configPath, "remove aux");
  await page
    .getByRole("button", {
      name: "更新",
      exact: true,
    })
    .click();

  // Assert: selection falls back to the first remaining database.
  await expect(auxButton).toHaveCount(0);
  await expect(dbList).toContainText("2 件");
  await expect(emptyButton).toHaveAttribute("aria-pressed", "true");
  await expect(mainButton).toHaveAttribute("aria-pressed", "false");
  await expect(
    detail.getByRole("heading", {
      name: "empty",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();
  await expect(tablesCard).toContainText("テーブルがありません");
  const databases = await connectJson(handle, "/motherbase.v1.SQLiteService/ListDatabases", {});
  const rawDatabases = databases["databases"];
  expect(Array.isArray(rawDatabases)).toBe(true);
  const names = Array.isArray(rawDatabases)
    ? rawDatabases.map((entry) =>
        typeof entry === "object" && entry !== null && "name" in entry ? String(entry.name) : "",
      )
    : [];
  expect(names).not.toContain("aux");
  expect(names).toContain("main");
  expect(names).toContain("empty");

  // Act: reload and verify the deletion and removal persist.
  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "sqlite");
  // Assert
  await expect(databaseButton(page, "aux")).toHaveCount(0);
  await expect(databaseButton(page, "main")).toBeVisible();
  await expect(databaseButton(page, "empty")).toHaveAttribute("aria-pressed", "true");
  await expect(tablesCard).toContainText("テーブルがありません");
});
