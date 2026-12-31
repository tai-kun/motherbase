import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import { Role } from "@motherbase/api";
import {
  APITokenSchema,
  SecretMetadataSchema,
  ListBucketsResponseSchema,
  ListObjectsResponseSchema,
  ListSecretsResponseSchema,
  ListAPITokensResponseSchema,
  ListArtifactsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { DataTable, tableFeatures, createColumnHelper } from "../src/components/data-table.js";
import { S3Page } from "../src/screens/s3-page.js";
import { SecretsPage } from "../src/screens/secrets-page.js";
import { TokensPage } from "../src/screens/tokens-page.js";
import { WorkloadsPage } from "../src/screens/workloads-page.js";
import { waitFor } from "./_dom.js";
import { fakeBucket, fakeObject, fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";
import { mount } from "./_render.js";

const testsDir = import.meta.dirname;
const srcDir = resolve(testsDir, "..", "src");
const screensDir = resolve(srcDir, "screens");

const TABLE_SCREENS = ["tokens", "workloads", "secrets", "s3", "sqlite"] as const;

function screenSource(name: string): string {
  return readFileSync(resolve(screensDir, `${name}-page.tsx`), "utf8");
}

function headerTexts(root: ParentNode): string[] {
  return [...root.querySelectorAll("thead th")].map((cell) => cell.textContent?.trim() ?? "");
}

/** 指定パッケージへの import 文を抽出する（型 import かどうかの判定に使う）。 */
function importStatementsOf(source: string, specifier: string): string[] {
  return [
    ...source.matchAll(
      new RegExp(`import\\s+(type\\s+)?\\{[^;]*?\\}\\s+from\\s+"${specifier}"`, "gu"),
    ),
  ].map((match) => match[0]);
}

void describe("Stage 5d: データテーブル表示の単一オーナー化（TanStack Table）", () => {
  test("_table.ts が公式 @tanstack/table-core を使用する共有オーナーである", () => {
    // Arrange
    const source = readFileSync(resolve(srcDir, "_table.ts"), "utf8");

    // Assert
    expect(/@tanstack\/table-core/u.test(source), "table-core（公式 core API）の使用").toBe(true);
    expect(/export\s+function\s+createTable\b/u.test(source), "createTable の export").toBe(true);
    expect(
      /export\s+function\s+(flexRender|renderCell|renderHeader)/u.test(source),
      "描画ヘルパーの export",
    ).toBe(true);

    // solid-* ラッパーは Solid 2 で import に失敗するため、型 import のみを許す
    const wrapperImports = importStatementsOf(source, "@tanstack/solid-table");
    for (const statement of wrapperImports) {
      expect(
        statement.startsWith("import type"),
        `solid-table への import は型のみであること: ${statement.slice(0, 60)}…`,
      ).toBe(true);
    }
    expect(
      /import\s+\{[^;]*?\}\s+from\s+"@tanstack\/solid-table"/u.test(source),
      "solid-table のランタイム import がないこと",
    ).toBe(false);
  });

  test("表形式画面は _table 経由で描画し、solid-table のランタイム import をしない", () => {
    // Act / Assert
    for (const name of TABLE_SCREENS) {
      const source = screenSource(name);
      expect(
        source.includes('from "../_table.js"'),
        `${name}: _table.js（共有オーナー）の import`,
      ).toBe(true);
      const wrapperImports = importStatementsOf(source, "@tanstack/solid-table");
      for (const statement of wrapperImports) {
        expect(
          statement.startsWith("import type"),
          `${name}: solid-table は型 import のみであること`,
        ).toBe(true);
      }
      expect(
        /import\s+\{[^;]*?\}\s+from\s+"@tanstack\/solid-table"/u.test(source),
        `${name}: solid-table のランタイム import の禁止`,
      ).toBe(false);
    }
  });

  test("tokens の一覧表は既存のヘッダーと行表示を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.listAPITokens = vi.fn(async () =>
      create(ListAPITokensResponseSchema, {
        tokens: [
          create(APITokenSchema, {
            id: "tok-1",
            name: "ci",
            role: Role.OPERATOR,
            prefix: "mb_tok1",
            createdAt: "2026-01-01T00:00:00Z",
            lastUsedAt: "2026-01-02T00:00:00Z",
          }),
        ],
      }),
    );
    const view = mountWithQueryClient(() => <TokensPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("ci");
    });
    expect(headerTexts(view.container)).toEqual([
      "名前",
      "ロール",
      "プレフィックス",
      "作成日時",
      "最終使用",
      "状態",
      "操作",
    ]);
    expect(view.container.textContent).toContain("mb_tok1");
  });

  test("workloads の一覧表は既存のヘッダーと行表示を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [fakeWorkload()] }),
    );
    clients.artifacts.listArtifacts = vi.fn(async () =>
      create(ListArtifactsResponseSchema, { artifacts: [] }),
    );
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("web");
    });
    expect(headerTexts(view.container)).toEqual([
      "名前",
      "ランタイム",
      "公開範囲",
      "状態",
      "有効ダイジェスト",
      "世代",
      "エンドポイント",
      "レプリカ",
      "メッセージ",
    ]);
    expect(view.container.textContent).toContain("running");
  });

  test("secrets の一覧表は既存のヘッダーと行表示を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.secrets.listSecrets = vi.fn(async () =>
      create(ListSecretsResponseSchema, {
        secrets: [
          create(SecretMetadataSchema, {
            name: "DB_PASSWORD",
            updatedAt: "2026-01-02T03:04:05Z",
            generation: 2,
            activeVersion: 2,
            previousVersion: 1,
          }),
        ],
      }),
    );
    const view = mountWithQueryClient(() => <SecretsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("DB_PASSWORD");
    });
    expect(headerTexts(view.container)).toEqual([
      "名前",
      "有効バージョン",
      "前バージョン",
      "世代",
      "更新時刻",
      "操作",
    ]);
    expect(view.container.textContent).toContain("#2");
  });

  test("s3 のオブジェクト一覧表は既存のヘッダーと行表示を維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets")] }),
    );
    clients.s3.listObjects = vi.fn(async () =>
      create(ListObjectsResponseSchema, { objects: [fakeObject("notes/hello.txt")] }),
    );
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("notes/hello.txt");
    });
    expect(headerTexts(view.container)).toEqual([
      "キー",
      "サイズ",
      "コンテンツタイプ",
      "更新時刻",
      "ETag",
      "操作",
    ]);
  });

  test("DataTable は getRowSelected 指定時のみ table に role='grid' を付与する", () => {
    // Arrange
    interface Row {
      readonly id: string;
      readonly name: string;
    }
    const features = tableFeatures({});
    const columnHelper = createColumnHelper<typeof features, Row>();
    const columns = columnHelper.columns([columnHelper.accessor("name", { header: "名前" })]);
    const rows: Row[] = [
      {
        id: "1",
        name: "alpha",
      },
      {
        id: "2",
        name: "beta",
      },
    ];

    // Act: getRowSelected あり
    const selectableView = mount(() => (
      <DataTable
        data={rows}
        caption="選択可能な一覧"
        columns={columns}
        getRowSelected={(row) => (row.id === "1" ? "true" : "false")}
      />
    ));

    // Assert
    expect(selectableView.container.querySelector("table")?.getAttribute("role")).toBe("grid");
    expect(
      selectableView.container.querySelectorAll("tbody tr")[0]?.getAttribute("aria-selected"),
    ).toBe("true");
    expect(
      selectableView.container.querySelectorAll("tbody tr")[1]?.getAttribute("aria-selected"),
    ).toBe("false");

    // Act: getRowSelected なし
    const plainView = mount(() => <DataTable data={rows} caption="通常の一覧" columns={columns} />);

    // Assert
    expect(plainView.container.querySelector("table")?.hasAttribute("role")).toBe(false);
  });
});
