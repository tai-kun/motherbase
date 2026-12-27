import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  SecretMetadataSchema,
  SetSecretResponseSchema,
  ListSecretsResponseSchema,
  DeleteSecretResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { SecretsPage } from "../src/screens/secrets-page.js";
import { click, waitFor, findButton, submitForm, setFieldValue, inputBySelector } from "./_dom.js";
import { createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

function secretMetadata(name: string, generation: number, previous: number) {
  return create(SecretMetadataSchema, {
    name,
    updatedAt: "2026-01-02T03:04:05Z",
    generation,
    activeVersion: generation,
    previousVersion: previous,
  });
}

void describe("SecretsPage", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("一覧・フォーム検証・保存・ローテーション・エラーを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listSecrets = vi.fn<typeof clients.secrets.listSecrets>(async () =>
      create(ListSecretsResponseSchema, {
        secrets: [secretMetadata("DB_PASSWORD", 2, 1), secretMetadata("API_KEY", 1, 0)],
      }),
    );
    clients.secrets.listSecrets = listSecrets;
    let resolveSave!: (value: ReturnType<typeof createSetSecretResponse>) => void;
    const setSecret = vi
      .fn<typeof clients.secrets.setSecret>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveSave = resolve;
          }),
      )
      .mockResolvedValueOnce(
        create(SetSecretResponseSchema, { secret: secretMetadata("DB_PASSWORD", 3, 2) }),
      )
      .mockResolvedValueOnce(create(SetSecretResponseSchema, {}))
      .mockRejectedValueOnce(new ConnectError("save failed", Code.InvalidArgument));
    clients.secrets.setSecret = setSecret;
    const view = mountWithQueryClient(() => <SecretsPage clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("シークレットを取得しています…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("DB_PASSWORD");
    });
    expect(view.container.textContent).toContain("v2");
    expect(view.container.textContent).toContain("v1");
    expect(view.container.textContent).toContain("#2");
    expect(view.container.textContent).toContain("—");
    expect(view.container.textContent).toContain("API_KEY");
    expect(view.container.textContent).toContain("現行と直前の 2 世代");
    const nameInput = inputBySelector(view.container, "#secret-name");
    expect(nameInput.placeholder).toContain("DATABASE_PASSWORD");
    expect(nameInput.getAttribute("pattern")).toBe("[A-Z_][A-Z0-9_]*");

    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form === null) {
      return;
    }
    submitForm(form);
    expect(view.container.textContent).toContain("シークレット名と値を入力してください。");
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("シークレット名と値を入力してください。");

    setFieldValue(nameInput, "db_password");
    setFieldValue(inputBySelector(view.container, "#secret-value"), "bad-name");
    submitForm(form);
    expect(view.container.textContent).toContain(
      "シークレット名は大文字英字・数字・アンダースコアで入力してください",
    );
    expect(setSecret).not.toHaveBeenCalled();

    setFieldValue(nameInput, " DB_PASSWORD ");
    setFieldValue(inputBySelector(view.container, "#secret-value"), "secret-value");
    submitForm(form);
    expect(findButton(view.container, "保存中…").disabled).toBe(true);
    expect(inputBySelector(view.container, "#secret-value").type).toBe("password");
    resolveSave(create(SetSecretResponseSchema, { secret: secretMetadata("DB_PASSWORD", 3, 2) }));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "シークレット「DB_PASSWORD」を保存しました（世代 3 / 有効バージョン v3）。値は表示されません。",
      );
    });
    expect(setSecret).toHaveBeenLastCalledWith({
      name: "DB_PASSWORD",
      value: "secret-value",
    });
    expect(inputBySelector(view.container, "#secret-value").value).toBe("");
    expect(view.container.textContent).not.toContain("secret-value");

    setFieldValue(inputBySelector(view.container, "#secret-value"), "another");
    submitForm(form);
    await waitFor(() => {
      expect(view.container.textContent).toContain("有効バージョン v3");
    });

    setFieldValue(nameInput, "NEW_SECRET");
    setFieldValue(inputBySelector(view.container, "#secret-value"), "value");
    submitForm(form);
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "シークレット「NEW_SECRET」を保存しました。値は表示されません。",
      );
    });

    setFieldValue(inputBySelector(view.container, "#secret-value"), "value");
    submitForm(form);
    await waitFor(() => {
      expect(view.container.textContent).toContain("入力内容が正しくありません。 (save failed)");
    });
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(listSecrets.mock.calls.length).toBeGreaterThanOrEqual(4);
    });
  });

  test("初回エラー・再試行・空状態を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listSecrets = vi
      .fn<typeof clients.secrets.listSecrets>()
      .mockRejectedValueOnce(new ConnectError("list failed", Code.Unavailable))
      .mockResolvedValueOnce(create(ListSecretsResponseSchema, { secrets: [] }));
    clients.secrets.listSecrets = listSecrets;
    const view = mountWithQueryClient(() => <SecretsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("(list failed)");
    });
    expect(view.container.textContent).toContain("再試行");
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("シークレットがまだありません");
    });
  });

  test("削除の確認・エラー・成功を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listSecrets = vi.fn<typeof clients.secrets.listSecrets>(async () =>
      create(ListSecretsResponseSchema, {
        secrets: [secretMetadata("DB_PASSWORD", 1, 0)],
      }),
    );
    clients.secrets.listSecrets = listSecrets;
    const deleteSecret = vi
      .fn<typeof clients.secrets.deleteSecret>()
      .mockRejectedValueOnce(new ConnectError("delete failed", Code.FailedPrecondition))
      .mockResolvedValueOnce(create(DeleteSecretResponseSchema, {}));
    clients.secrets.deleteSecret = deleteSecret;
    const view = mountWithQueryClient(() => <SecretsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("DB_PASSWORD");
    });

    // Act
    click(findButton(view.container, "削除…"));
    expect(document.body.textContent).toContain("シークレットの削除");
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    click(findButton(view.container, "削除…"));
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(document.body.textContent).toContain("(delete failed)");
    });
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("シークレット「DB_PASSWORD」を削除しました。");
    });

    // Assert
    expect(deleteSecret).toHaveBeenLastCalledWith({ name: "DB_PASSWORD" });
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    await waitFor(() => {
      expect(listSecrets).toHaveBeenCalledTimes(2);
    });
  });
});

function createSetSecretResponse() {
  return create(SetSecretResponseSchema, {
    secret: secretMetadata("DB_PASSWORD", 3, 2),
  });
}
