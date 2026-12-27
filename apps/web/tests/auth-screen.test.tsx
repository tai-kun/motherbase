import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  SetupAdminResponseSchema,
  OIDCLoginURLResponseSchema,
  GetAuthStatusResponseSchema,
  PasswordLoginResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { AuthScreen, AuthLoadingScreen } from "../src/screens/auth-screen.js";
import { click, waitFor, findButton, submitForm, setFieldValue, inputBySelector } from "./_dom.js";
import { fakeUser, createFakeClients } from "./_fake-clients.js";
import { mount } from "./_render.js";

interface AuthStatusOverrides {
  readonly mode?: string;
  readonly authenticated?: boolean;
  readonly setupRequired?: boolean;
  readonly passwordEnabled?: boolean;
  readonly passkeyEnabled?: boolean;
  readonly oidcEnabled?: boolean;
  readonly perimeterProvider?: string;
}

function authStatus(overrides: AuthStatusOverrides = {}) {
  return create(GetAuthStatusResponseSchema, {
    mode: overrides.mode ?? "builtin",
    oidcEnabled: overrides.oidcEnabled ?? false,
    authenticated: overrides.authenticated ?? false,
    setupRequired: overrides.setupRequired ?? false,
    passkeyEnabled: overrides.passkeyEnabled ?? false,
    passwordEnabled: overrides.passwordEnabled ?? true,
    perimeterProvider: overrides.perimeterProvider ?? "none",
  });
}

void describe("AuthScreen", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  test("セットアップフォームの検証・エラー・成功を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const setupAdmin = vi
      .fn()
      .mockRejectedValueOnce(new ConnectError("bad token", Code.InvalidArgument))
      .mockResolvedValueOnce(create(SetupAdminResponseSchema, {}));
    clients.auth.setupAdmin = setupAdmin;
    const onComplete = vi.fn();
    const onRefresh = vi.fn(async () => undefined);
    const view = mount(() => (
      <AuthScreen
        notice="前回の通知"
        status={authStatus({ setupRequired: true })}
        clients={clients}
        onRefresh={onRefresh}
        onSetupComplete={onComplete}
      />
    ));

    // Act / Assert
    expect(view.container.textContent).toContain("初期管理者の作成");
    expect(view.container.textContent).toContain("前回の通知");
    expect(view.container.textContent).toContain("セットアップ");
    expect(view.container.textContent).toContain("組み込み認証");
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form === null) {
      return;
    }
    submitForm(form);
    expect(view.container.textContent).toContain(
      "ブートストラップトークン、ユーザー名、パスワードをすべて入力してください。",
    );
    setFieldValue(inputBySelector(view.container, "#setup-token"), "token");
    setFieldValue(inputBySelector(view.container, "#setup-username"), " admin ");
    setFieldValue(inputBySelector(view.container, "#setup-password"), "secret");
    submitForm(form);
    await waitFor(() => {
      expect(view.container.textContent).toContain("入力内容が正しくありません。 (bad token)");
    });
    submitForm(form);
    await waitFor(() => {
      expect(onComplete).toHaveBeenCalledTimes(1);
    });
    expect(setupAdmin).toHaveBeenLastCalledWith({
      password: "secret",
      username: "admin",
      bootstrapToken: "token",
    });
    expect(view.container.querySelector<HTMLInputElement>("#setup-password")?.value).toBe("");
  });

  test("パスワードログインの検証・エラー・成功を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const passwordLogin = vi
      .fn()
      .mockRejectedValueOnce(new ConnectError("invalid credentials", Code.Unauthenticated))
      .mockResolvedValueOnce(create(PasswordLoginResponseSchema, { user: fakeUser() }));
    clients.auth.passwordLogin = passwordLogin;
    const onRefresh = vi.fn(async () => undefined);
    const view = mount(() => (
      <AuthScreen
        status={authStatus()}
        clients={clients}
        onRefresh={onRefresh}
        onSetupComplete={() => undefined}
      />
    ));

    // Act / Assert
    expect(view.container.textContent).toContain("サインイン");
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form === null) {
      return;
    }
    submitForm(form);
    expect(view.container.textContent).toContain("ユーザー名とパスワードを入力してください。");
    setFieldValue(inputBySelector(view.container, "#login-username"), " admin ");
    setFieldValue(inputBySelector(view.container, "#login-password"), "bad");
    submitForm(form);
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "認証が必要です。ログインしてください。 (invalid credentials)",
      );
    });
    submitForm(form);
    await waitFor(() => {
      expect(onRefresh).toHaveBeenCalledTimes(1);
    });
    expect(passwordLogin).toHaveBeenLastCalledWith({
      password: "bad",
      username: "admin",
    });
    expect(view.container.querySelector<HTMLInputElement>("#login-password")?.value).toBe("");
  });

  test("パスキーと OIDC のログインボタンを表示し、エラーと成功を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const onRefresh = vi.fn(async () => undefined);
    vi.stubGlobal("PublicKeyCredential", undefined);
    const view = mount(() => (
      <AuthScreen
        status={authStatus({
          oidcEnabled: true,
          passkeyEnabled: true,
        })}
        clients={clients}
        onRefresh={onRefresh}
        onSetupComplete={() => undefined}
      />
    ));

    // Act / Assert
    expect(view.container.textContent).toContain("パスキーでサインイン");
    expect(view.container.textContent).toContain("OIDC でサインイン");
    click(findButton(view.container, "パスキーでサインイン"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("このブラウザーはパスキーに対応していません。");
    });

    const assign = vi.fn();
    vi.stubGlobal("location", {
      hash: "#/overview",
      href: "http://localhost/console?tab=1#/overview",
      assign,
      search: "?tab=1",
      pathname: "/console",
    });
    clients.auth.oIDCLoginURL = vi
      .fn()
      .mockRejectedValueOnce(new ConnectError("oidc down", Code.Unavailable))
      .mockResolvedValueOnce(
        create(OIDCLoginURLResponseSchema, { url: "https://idp.example.com/start" }),
      );
    click(findButton(view.container, "OIDC でサインイン"));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "サーバーに接続できません。起動状態を確認してください。 (oidc down)",
      );
    });
    click(findButton(view.container, "OIDC でサインイン"));
    await waitFor(() => {
      expect(assign).toHaveBeenCalledWith("https://idp.example.com/start");
    });
    expect(clients.auth.oIDCLoginURL).toHaveBeenCalledWith({
      redirectTo: "/console?tab=1#/overview",
    });
  });

  test("OIDC ログイン URL が空ならエラーを表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.oIDCLoginURL = async () => create(OIDCLoginURLResponseSchema, { url: "" });
    const view = mount(() => (
      <AuthScreen
        status={authStatus({
          oidcEnabled: true,
          passwordEnabled: false,
        })}
        clients={clients}
        onRefresh={async () => undefined}
        onSetupComplete={() => undefined}
      />
    ));

    // Act
    click(findButton(view.container, "OIDC でサインイン"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("OIDC ログイン URL を取得できませんでした。");
    });

    // Assert
    expect(view.container.textContent).toContain(
      "パスワードログインはこのサーバーで無効になっています。",
    );
  });

  test("perimeter モードとプロバイダーを表示する", () => {
    // Arrange / Act
    const view = mount(() => (
      <AuthScreen
        notice={null}
        status={authStatus({
          mode: "perimeter",
          passwordEnabled: false,
          perimeterProvider: "tailscale",
        })}
        clients={createFakeClients()}
        onRefresh={async () => undefined}
        onSetupComplete={() => undefined}
      />
    ));

    // Assert
    expect(view.container.textContent).toContain("ペリメーター認証");
    expect(view.container.textContent).toContain("Tailscale");
    expect(view.container.textContent).toContain("認証は前段のプロキシーで行われます。");
  });

  test("AuthLoadingScreen は読み込み表示を出す", () => {
    // Arrange / Act
    const view = mount(() => <AuthLoadingScreen />);

    // Assert
    expect(view.container.textContent).toContain("MotherBase");
    expect(view.container.textContent).toContain("認証状態を確認しています…");
  });
});
