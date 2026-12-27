import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import {
  SecretMetadataSchema,
  ListSecretsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import type { SecretMetadata } from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { LogsPage } from "../src/screens/logs-page.js";
import { SecretsPage } from "../src/screens/secrets-page.js";
import {
  click,
  waitFor,
  findButton,
  submitForm,
  setFieldValue,
  inputBySelector,
  selectBySelector,
} from "./_dom.js";
import { fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const secretsSource = readFileSync(
  resolve(testsDir, "..", "src", "screens", "secrets-page.tsx"),
  "utf8",
);

function secretMetadata(name: string, generation: number, previous: number): SecretMetadata {
  return create(SecretMetadataSchema, {
    name,
    updatedAt: "2026-01-02T03:04:05Z",
    generation,
    activeVersion: generation,
    previousVersion: previous,
  });
}

function mountSecretsPage(): ReturnType<typeof mountWithQueryClient> {
  const clients = createFakeClients();
  clients.secrets.listSecrets = vi.fn(async () =>
    create(ListSecretsResponseSchema, {
      secrets: [secretMetadata("DB_PASSWORD", 2, 1), secretMetadata("API_KEY", 1, 0)],
    }),
  );

  return mountWithQueryClient(() => <SecretsPage clients={clients} />);
}

function headerTexts(root: ParentNode): string[] {
  return [...root.querySelectorAll("thead th")].map((cell) => cell.textContent?.trim() ?? "");
}

function selectOptions(root: ParentNode, selector: string): { label: string; value: string }[] {
  return [...selectBySelector(root, selector).options].map((option) => ({
    label: option.text,
    value: option.value,
  }));
}

void describe("Stage 5d: secrets 画面の共有プリミティブ移行（P3 解消）", () => {
  test("secrets 画面は共有 Button / Input を使い、素の shared クラスと input JSX を廃止している", () => {
    // Assert
    expect(secretsSource.includes('from "../components/ui.js"'), "ui.js からの import").toBe(true);
    expect(
      /import\s*\{[^}]*\bButton\b[^}]*\}\s*from\s*"\.\.\/components\/ui\.js"/u.test(secretsSource),
      "Button",
    ).toBe(true);
    expect(
      /import\s*\{[^}]*\bInput\b[^}]*\}\s*from\s*"\.\.\/components\/ui\.js"/u.test(secretsSource),
      "Input",
    ).toBe(true);
    expect(secretsSource.includes('shared["button'), 'shared["button…"]').toBe(false);
    expect(secretsSource.includes('shared["input'), 'shared["input…"]').toBe(false);
    expect(secretsSource.includes('shared["field'), 'shared["field…"]').toBe(false);
    expect(/<input\b/u.test(secretsSource), "素の <input>").toBe(false);
  });

  test("共有プリミティブ経路でも #secret-name / #secret-value とラベルを維持する", () => {
    // Arrange
    const view = mountSecretsPage();

    // Act / Assert
    const nameInput = inputBySelector(view.container, "#secret-name");
    const valueInput = inputBySelector(view.container, "#secret-value");
    expect(nameInput.tagName).toBe("INPUT");
    expect(valueInput.tagName).toBe("INPUT");
    expect(valueInput.type).toBe("password");
    expect(view.container.querySelector('label[for="secret-name"]')?.textContent).toContain(
      "シークレット名",
    );
    expect(view.container.querySelector('label[for="secret-value"]')?.textContent).toContain("値");
  });

  test("既存のフォーム検証メッセージを維持する", () => {
    // Arrange
    const view = mountSecretsPage();
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();

    // Act / Assert
    submitForm(form!);
    expect(view.container.textContent).toContain("シークレット名と値を入力してください。");

    setFieldValue(inputBySelector(view.container, "#secret-name"), "db-password");
    setFieldValue(inputBySelector(view.container, "#secret-value"), "secret-value");
    submitForm(form!);
    expect(view.container.textContent).toContain(
      "シークレット名は大文字英字・数字・アンダースコアで入力してください（例: DATABASE_PASSWORD）。",
    );
  });

  test("登録済みシークレットの表ヘッダーと行表示を維持する", async () => {
    // Arrange
    const view = mountSecretsPage();

    // Act / Assert
    click(findButton(view.container, "更新"));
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
    expect(view.container.textContent).toContain("v2");
    expect(view.container.textContent).toContain("#2");
    expect(findButton(view.container, "削除…")).toBeTruthy();
    expect(view.container.textContent).toContain("2 件");
  });
});

void describe("Stage 5d: ログフィルター Select の文言・順序ピン留め", () => {
  test("#log-level の option 文言と順序をピン留めする", () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act / Assert
    expect(selectOptions(view.container, "#log-level")).toEqual([
      {
        label: "すべて",
        value: "",
      },
      {
        label: "DEBUG",
        value: "debug",
      },
      {
        label: "INFO",
        value: "info",
      },
      {
        label: "WARN",
        value: "warn",
      },
      {
        label: "ERROR",
        value: "error",
      },
      {
        label: "FATAL",
        value: "fatal",
      },
    ]);
  });

  test("#log-workload は先頭に「すべて」、以降にワークロード名を受信順に並べる", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.logs.listLogs = vi.fn(async () => {
      throw new Error("listLogs はこのテストでは呼ばれない");
    });
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [fakeWorkload({ name: "web" }), fakeWorkload({ name: "api" })],
      }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(selectOptions(view.container, "#log-workload")).toEqual([
        {
          label: "すべて",
          value: "",
        },
        {
          label: "web",
          value: "web",
        },
        {
          label: "api",
          value: "api",
        },
      ]);
    });
  });
});
