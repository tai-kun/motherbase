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

import { S3Page } from "../src/screens/s3-page.js";
import { SecretsPage } from "../src/screens/secrets-page.js";
import { TokensPage } from "../src/screens/tokens-page.js";
import { WorkloadsPage } from "../src/screens/workloads-page.js";
import { waitFor } from "./_dom.js";
import { fakeBucket, fakeObject, fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const componentsDir = resolve(testsDir, "..", "src", "components");
const screensDir = resolve(testsDir, "..", "src", "screens");

const TABLE_SCREENS = ["tokens", "workloads", "secrets", "s3"] as const;

function screenSource(name: string): string {
  return readFileSync(resolve(screensDir, `${name}-page.tsx`), "utf8");
}

function headerTexts(root: ParentNode): string[] {
  return [...root.querySelectorAll("thead th")].map((cell) => cell.textContent?.trim() ?? "");
}

void describe("Stage 5d: データテーブル表示の単一オーナー化（solid-table）", () => {
  test("data-table.tsx が @tanstack/solid-table を利用する共有オーナーである", () => {
    // Arrange
    const source = readFileSync(resolve(componentsDir, "data-table.tsx"), "utf8");

    // Assert
    expect(source.includes("@tanstack/solid-table"), "solid-table の import").toBe(true);
    expect(/createTable|SolidTable|FlexRender/u.test(source), "solid-table API の使用").toBe(true);
    expect(/export\s+(function|const)\s+DataTable\b/u.test(source), "DataTable の export").toBe(
      true,
    );
  });

  test("表形式画面は data-table 経由で描画し、solid-table を直接 import しない", () => {
    // Act / Assert
    for (const name of TABLE_SCREENS) {
      const source = screenSource(name);
      expect(
        source.includes('from "../components/data-table.js"'),
        `${name}: data-table.js の import`,
      ).toBe(true);
      expect(
        source.includes("@tanstack/solid-table"),
        `${name}: solid-table 直接 import の禁止`,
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
});
