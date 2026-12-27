import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  APITokenSchema,
  ListAPITokensResponseSchema,
  CreateAPITokenResponseSchema,
  RevokeAPITokenResponseSchema,
} from "@motherbase/api";
import { Role } from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { TokensPage } from "../src/screens/tokens-page.js";
import {
  click,
  waitFor,
  findButton,
  submitForm,
  setFieldValue,
  inputBySelector,
  selectBySelector,
} from "./_dom.js";
import { createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

interface FakeTokenOptions {
  readonly id?: string;
  readonly name?: string;
  readonly role?: Role;
  readonly prefix?: string;
  readonly lastUsedAt?: string;
  readonly revoked?: boolean;
}

function fakeToken(options: FakeTokenOptions = {}) {
  return create(APITokenSchema, {
    id: options.id ?? "tok-1",
    name: options.name ?? "ci",
    role: options.role ?? Role.VIEWER,
    prefix: options.prefix ?? "mb_tok1",
    createdAt: "2026-01-01T00:00:00Z",
    revokedAt: options.revoked === true ? "2026-01-02T00:00:00Z" : "",
    lastUsedAt: options.lastUsedAt ?? "",
  });
}

void describe("TokensPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  test("一覧・作成・シークレットの一度きり表示・閉じるを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const existing = fakeToken({
      id: "tok-1",
      name: "existing",
      role: Role.VIEWER,
      lastUsedAt: "2026-01-02T00:00:00Z",
    });
    const revoked = fakeToken({
      id: "tok-old",
      name: "old",
      revoked: true,
    });
    const createdToken = fakeToken({
      id: "tok-2",
      name: "ci-deploy",
      role: Role.OPERATOR,
      prefix: "mb_new",
    });
    const listAPITokens = vi
      .fn<typeof clients.auth.listAPITokens>()
      .mockResolvedValueOnce(create(ListAPITokensResponseSchema, { tokens: [existing, revoked] }))
      .mockResolvedValueOnce(
        create(ListAPITokensResponseSchema, { tokens: [createdToken, existing, revoked] }),
      );
    clients.auth.listAPITokens = listAPITokens;
    const createAPIToken = vi.fn<typeof clients.auth.createAPIToken>(async () =>
      create(CreateAPITokenResponseSchema, {
        token: createdToken,
        secret: "mb_new_supersecret",
      }),
    );
    clients.auth.createAPIToken = createAPIToken;
    const writeText = vi.fn(async () => undefined);
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const view = mountWithQueryClient(() => <TokensPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("existing");
      expect(view.container.textContent).toContain("old");
    });
    expect(view.container.textContent).toContain("有効");
    expect(view.container.textContent).toContain("失効済み");
    const nameInput = inputBySelector(view.container, "#token-name");
    const roleSelect = selectBySelector(view.container, "#token-role");
    expect(roleSelect.value).toBe(Role.VIEWER.toString());
    expect(roleSelect.textContent).toContain("閲覧者");
    expect(roleSelect.textContent).toContain("オペレーター");
    expect(roleSelect.textContent).toContain("管理者");

    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form === null) {
      return;
    }
    submitForm(form);
    expect(view.container.textContent).toContain("トークン名を入力してください。");
    expect(createAPIToken).not.toHaveBeenCalled();

    setFieldValue(nameInput, " ci-deploy ");
    setFieldValue(roleSelect, Role.OPERATOR.toString());
    submitForm(form);
    await waitFor(() => {
      expect(view.container.textContent).toContain("mb_new_supersecret");
    });
    expect(createAPIToken).toHaveBeenCalledWith({
      name: "ci-deploy",
      role: Role.OPERATOR,
    });
    expect(view.container.textContent).toContain("シークレットは一度だけ表示");
    expect(view.container.textContent).toContain("再表示できません");
    expect(view.container.textContent).toContain("オペレーター");
    expect(view.container.textContent).toContain("ci-deploy");

    click(findButton(view.container, "シークレットをコピー"));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith("mb_new_supersecret");
    });
    expect(view.container.textContent).toContain("コピーしました");

    writeText.mockRejectedValueOnce(new Error("denied"));
    click(findButton(view.container, "コピーしました"));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "クリップボードにコピーできませんでした。手動で選択してコピーしてください。",
      );
    });

    click(findButton(view.container, "閉じる"));
    expect(view.container.textContent).not.toContain("mb_new_supersecret");
    expect(view.container.textContent).toContain("existing");
    expect(listAPITokens).toHaveBeenCalledTimes(2);
  });

  test("ロールを未指定にせず既定の閲覧者を明示して作成する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.listAPITokens = vi.fn(async () =>
      create(ListAPITokensResponseSchema, { tokens: [] }),
    );
    const createAPIToken = vi.fn<typeof clients.auth.createAPIToken>(async () =>
      create(CreateAPITokenResponseSchema, {
        token: fakeToken({
          id: "tok-default",
          name: "default-token",
          role: Role.VIEWER,
        }),
        secret: "mb_default_secret",
      }),
    );
    clients.auth.createAPIToken = createAPIToken;
    const view = mountWithQueryClient(() => <TokensPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("API トークンがまだありません");
    });
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form === null) {
      return;
    }

    // Act
    setFieldValue(inputBySelector(view.container, "#token-name"), "default-token");
    submitForm(form);

    // Assert
    await waitFor(() => {
      expect(createAPIToken).toHaveBeenCalledWith({
        name: "default-token",
        role: Role.VIEWER,
      });
    });
    expect(createAPIToken.mock.calls[0]?.[0].role).not.toBe(Role.UNSPECIFIED);
  });

  test("管理者権限がない場合と読み込みエラーを表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listAPITokens = vi
      .fn<typeof clients.auth.listAPITokens>()
      .mockRejectedValueOnce(new ConnectError("admin role required", Code.PermissionDenied))
      .mockResolvedValueOnce(
        create(ListAPITokensResponseSchema, { tokens: [fakeToken({ name: "recovered" })] }),
      );
    clients.auth.listAPITokens = listAPITokens;
    const view = mountWithQueryClient(() => <TokensPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("API トークンの管理には管理者権限が必要です。");
    });
    expect(view.container.querySelector("#token-name")).toBeNull();

    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("recovered");
    });
    expect(view.container.querySelector("#token-name")).not.toBeNull();

    const errorClients = createFakeClients();
    errorClients.auth.listAPITokens = vi
      .fn<typeof errorClients.auth.listAPITokens>()
      .mockRejectedValueOnce(new ConnectError("list failed", Code.Unavailable))
      .mockResolvedValueOnce(
        create(ListAPITokensResponseSchema, { tokens: [fakeToken({ name: "after-retry" })] }),
      );
    const errorView = mountWithQueryClient(() => <TokensPage clients={errorClients} />);
    await waitFor(() => {
      expect(errorView.container.textContent).toContain("(list failed)");
    });
    click(findButton(errorView.container, "再試行"));
    await waitFor(() => {
      expect(errorView.container.textContent).toContain("after-retry");
    });
  });

  test("トークン失効の確認・エラー・成功・再読込を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const activeToken = fakeToken({
      id: "tok-1",
      name: "ci",
    });
    const listAPITokens = vi
      .fn<typeof clients.auth.listAPITokens>()
      .mockResolvedValueOnce(create(ListAPITokensResponseSchema, { tokens: [activeToken] }))
      .mockResolvedValueOnce(
        create(ListAPITokensResponseSchema, {
          tokens: [
            fakeToken({
              id: "tok-1",
              name: "ci",
              revoked: true,
            }),
          ],
        }),
      );
    clients.auth.listAPITokens = listAPITokens;
    const revokeAPIToken = vi
      .fn<typeof clients.auth.revokeAPIToken>()
      .mockRejectedValueOnce(new ConnectError("revoke failed", Code.FailedPrecondition))
      .mockResolvedValueOnce(create(RevokeAPITokenResponseSchema, {}));
    clients.auth.revokeAPIToken = revokeAPIToken;
    const view = mountWithQueryClient(() => <TokensPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ci");
    });

    // Act
    click(findButton(view.container, "失効…"));
    expect(document.body.textContent).toContain("API トークンの失効");
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(revokeAPIToken).not.toHaveBeenCalled();

    click(findButton(view.container, "失効…"));
    click(findButton(document.body, "失効する"));
    await waitFor(() => {
      expect(document.body.textContent).toContain("(revoke failed)");
    });
    click(findButton(document.body, "失効する"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("API トークン「ci」を失効しました。");
    });

    // Assert
    expect(revokeAPIToken).toHaveBeenLastCalledWith({ id: "tok-1" });
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    await waitFor(() => {
      expect(view.container.textContent).toContain("失効済み");
    });
    expect(listAPITokens).toHaveBeenCalledTimes(2);
  });
});
