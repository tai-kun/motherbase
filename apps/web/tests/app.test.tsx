import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  HostMetricsSchema,
  LogoutResponseSchema,
  WhoAmIResponseSchema,
  GetConfigResponseSchema,
  SetupAdminResponseSchema,
  GetAuthStatusResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { App } from "../src/app.js";
import { click, waitFor, findButton, submitForm, setFieldValue, inputBySelector } from "./_dom.js";
import { fakeUser, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

function unauthenticatedStatus(setupRequired = false) {
  return create(GetAuthStatusResponseSchema, {
    mode: "builtin",
    oidcEnabled: false,
    authenticated: false,
    setupRequired,
    passkeyEnabled: false,
    passwordEnabled: true,
    perimeterProvider: "none",
  });
}

function authenticatedStatus() {
  return create(GetAuthStatusResponseSchema, {
    mode: "builtin",
    user: fakeUser(),
    oidcEnabled: false,
    authenticated: true,
    setupRequired: false,
    passkeyEnabled: false,
    passwordEnabled: true,
    perimeterProvider: "none",
  });
}

void describe("App", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("認証状態の読み込み中はスピナーを表示し、未認証ならログイン画面を出す", async () => {
    // Arrange
    const clients = createFakeClients();
    let resolveStatus!: (value: ReturnType<typeof unauthenticatedStatus>) => void;
    const pending = new Promise<ReturnType<typeof unauthenticatedStatus>>((resolve) => {
      resolveStatus = resolve;
    });
    clients.auth.getAuthStatus = vi.fn(() => pending);
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("認証状態を確認しています…");
    resolveStatus(unauthenticatedStatus());
    await waitFor(() => {
      expect(view.container.textContent).toContain("サインイン");
    });
    expect(view.container.textContent).toContain("MotherBase");
  });

  test("認証状態の取得に失敗したらエラーと再試行を表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockRejectedValueOnce(new ConnectError("offline", Code.Unavailable))
      .mockResolvedValueOnce(unauthenticatedStatus());
    clients.auth.getAuthStatus = getAuthStatus;
    const view = mount(() => <App clients={clients} />);

    // Act
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "サーバーに接続できません。起動状態を確認してください。 (offline)",
      );
    });
    expect(view.container.textContent).toContain("再試行");
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("サインイン");
    });

    // Assert
    expect(getAuthStatus).toHaveBeenCalledTimes(2);
  });

  test("管理者セットアップ後は発行されたセッションでそのままシェルへ遷移する", async () => {
    // Arrange
    const clients = createFakeClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockResolvedValueOnce(unauthenticatedStatus(true))
      .mockResolvedValueOnce(authenticatedStatus());
    clients.auth.getAuthStatus = getAuthStatus;
    const setupAdmin = vi.fn(async () => create(SetupAdminResponseSchema, {}));
    clients.auth.setupAdmin = setupAdmin;
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () =>
      create(GetConfigResponseSchema, { config: fakeConfigRevision() });
    stubOverviewData(clients);
    const view = mount(() => <App clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("初期管理者の作成");
    });

    // Act
    setFieldValue(inputBySelector(view.container, "#setup-token"), "token");
    setFieldValue(inputBySelector(view.container, "#setup-username"), "admin");
    setFieldValue(inputBySelector(view.container, "#setup-password"), "secret");
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form !== null) {
      submitForm(form);
    }
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });

    // Assert
    expect(setupAdmin).toHaveBeenCalledWith({
      password: "secret",
      username: "admin",
      bootstrapToken: "token",
    });
    expect(view.container.textContent).toContain("設定 Rev.");
    expect(view.container.textContent).not.toContain("初期管理者の作成");
    expect(view.container.textContent).not.toContain("サインイン");
    expect(view.container.textContent).not.toContain("管理者を作成しました");
    expect(getAuthStatus).toHaveBeenCalledTimes(2);
  });

  test("セッションが発行されなかった場合のみサインイン画面で通知する", async () => {
    // Arrange
    const clients = createFakeClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockResolvedValueOnce(unauthenticatedStatus(true))
      .mockResolvedValueOnce(unauthenticatedStatus(false));
    clients.auth.getAuthStatus = getAuthStatus;
    clients.auth.setupAdmin = async () => create(SetupAdminResponseSchema, {});
    const view = mount(() => <App clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("初期管理者の作成");
    });

    // Act
    setFieldValue(inputBySelector(view.container, "#setup-token"), "token");
    setFieldValue(inputBySelector(view.container, "#setup-username"), "admin");
    setFieldValue(inputBySelector(view.container, "#setup-password"), "secret");
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form !== null) {
      submitForm(form);
    }
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "管理者を作成しました。管理者アカウントでサインインしてください。",
      );
    });

    // Assert
    expect(view.container.textContent).toContain("サインイン");
    expect(getAuthStatus).toHaveBeenCalledTimes(2);
  });

  test("セットアップ完了後の再取得失敗はブートエラーを表示し再試行できる", async () => {
    // Arrange
    const clients = createFakeClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockResolvedValueOnce(unauthenticatedStatus(true))
      .mockRejectedValueOnce(new Error("refresh failed"))
      .mockResolvedValueOnce(authenticatedStatus());
    clients.auth.getAuthStatus = getAuthStatus;
    clients.auth.setupAdmin = async () => create(SetupAdminResponseSchema, {});
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () =>
      create(GetConfigResponseSchema, { config: fakeConfigRevision() });
    stubOverviewData(clients);
    const view = mount(() => <App clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("初期管理者の作成");
    });

    // Act
    setFieldValue(inputBySelector(view.container, "#setup-token"), "token");
    setFieldValue(inputBySelector(view.container, "#setup-username"), "admin");
    setFieldValue(inputBySelector(view.container, "#setup-password"), "secret");
    const form = view.container.querySelector("form");
    expect(form).not.toBeNull();
    if (form !== null) {
      submitForm(form);
    }
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "予期しないエラーが発生しました: refresh failed",
      );
    });

    // Assert
    expect(view.container.textContent).toContain("サーバーとの通信に失敗しました。");
    expect(view.container.textContent).toContain("再試行");
    expect(view.container.textContent).not.toContain("初期管理者の作成");
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    expect(getAuthStatus).toHaveBeenCalledTimes(3);
  });

  test("API が Unauthenticated を返したらセッション失効としてログイン画面へ戻る", async () => {
    // Arrange
    const clients = createFakeClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockResolvedValueOnce(authenticatedStatus())
      .mockResolvedValueOnce(unauthenticatedStatus());
    clients.auth.getAuthStatus = getAuthStatus;
    clients.auth.whoAmI = vi
      .fn<typeof clients.auth.whoAmI>()
      .mockRejectedValue(new ConnectError("session expired", Code.Unauthenticated));
    clients.config.getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockRejectedValue(new ConnectError("session expired", Code.Unauthenticated));
    stubOverviewData(clients);
    window.history.replaceState(null, "", "/#/overview");
    const view = mount(() => <App clients={clients} />);

    // Act
    await waitFor(() => {
      expect(view.container.textContent).toContain("セッションの有効期限が切れました");
    });

    // Assert
    expect(view.container.textContent).toContain("サインイン");
    expect(view.container.textContent).not.toContain("設定 Rev.");
    expect(view.container.querySelector("#app-sidebar")).toBeNull();
    await waitFor(() => {
      expect(getAuthStatus).toHaveBeenCalledTimes(2);
    });
  });

  test("認証済みならシェルを表示し、ログアウトでログイン画面へ戻る", async () => {
    // Arrange
    const clients = createFakeClients();
    const getAuthStatus = vi
      .fn<typeof clients.auth.getAuthStatus>()
      .mockResolvedValueOnce(authenticatedStatus())
      .mockResolvedValueOnce(unauthenticatedStatus());
    clients.auth.getAuthStatus = getAuthStatus;
    clients.auth.whoAmI = async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      });
    clients.config.getConfig = async () =>
      create(GetConfigResponseSchema, { config: fakeConfigRevision({ revision: 7n }) });
    clients.auth.logout = vi.fn(async () => create(LogoutResponseSchema, {}));
    stubOverviewData(clients);
    window.history.replaceState(null, "", "/#/overview");
    const view = mount(() => <App clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定 Rev. #7");
    });
    expect(view.container.textContent).toContain("概要");
    const details = view.container.querySelector("details");
    expect(details).not.toBeNull();
    if (details !== null) {
      details.open = true;
    }
    click(findButton(view.container, "ログアウト"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("サインイン");
    });
    expect(clients.auth.logout).toHaveBeenCalledTimes(1);
    expect(getAuthStatus).toHaveBeenCalledTimes(2);
  });
});

function stubOverviewData(clients: ReturnType<typeof createFakeClients>): void {
  clients.host.getHostMetrics = vi.fn(async () =>
    create(GetHostMetricsResponseSchema, { metrics: create(HostMetricsSchema, {}) }),
  );
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, { workloads: [] }),
  );
}
