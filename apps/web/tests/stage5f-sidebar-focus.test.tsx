import { create } from "@bufbuild/protobuf";
import {
  HostMetricsSchema,
  WhoAmIResponseSchema,
  GetConfigResponseSchema,
  GetAuthStatusResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach, beforeEach } from "vite-plus/test";

import { Shell } from "../src/screens/shell.js";
import { click, waitFor, findButton, flushAsync, dispatchKey } from "./_dom.js";
import { fakeUser, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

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

function stubOverviewData(clients: ReturnType<typeof createFakeClients>): void {
  clients.host.getHostMetrics = vi.fn(async () =>
    create(GetHostMetricsResponseSchema, { metrics: create(HostMetricsSchema, {}) }),
  );
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, { workloads: [] }),
  );
}

function mountMobileShell() {
  const matchingMedia = window.matchMedia("(min-width: 0px)");
  vi.spyOn(window, "matchMedia").mockReturnValue(matchingMedia);
  const clients = createFakeClients();
  clients.auth.whoAmI = vi.fn(async () =>
    create(WhoAmIResponseSchema, {
      user: fakeUser(),
      authKind: "session",
      authenticated: true,
    }),
  );
  clients.config.getConfig = vi.fn(async () =>
    create(GetConfigResponseSchema, { config: fakeConfigRevision({ revision: 1n }) }),
  );
  stubOverviewData(clients);
  return mount(() => (
    <Shell status={authenticatedStatus()} clients={clients} onRefreshAuth={async () => undefined} />
  ));
}

function menuToggle(view: ReturnType<typeof mount>): HTMLButtonElement {
  return findButton(view.container, "ナビゲーションを開く");
}

void describe("Stage 5f: モバイルサイドバー開閉時のフォーカス管理", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  test("メニューボタンで開くとサイドバー内の最初のフォーカス可能要素へ移動する", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    const firstLink = aside?.querySelector<HTMLElement>("a[href]");
    expect(firstLink).toBeTruthy();

    // Act
    click(menuToggle(view));

    // Assert
    await waitFor(() => {
      expect(aside?.hasAttribute("inert")).toBe(false);
      expect(document.activeElement).toBe(firstLink);
    });
    view.unmount();
  });

  test("フォーカスがサイドバー内にある状態で Escape で閉じるとトグルボタンへ復帰する", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    click(menuToggle(view));
    await waitFor(() => {
      expect(aside?.hasAttribute("inert")).toBe(false);
    });
    const linkInsideSidebar = aside?.querySelector<HTMLElement>("a[href]");
    linkInsideSidebar?.focus();
    expect(document.activeElement).toBe(linkInsideSidebar);

    // Act
    dispatchKey(window, { key: "Escape" });

    // Assert
    await waitFor(() => {
      expect(document.activeElement?.id).toBe("app-sidebar-toggle");
    });
    expect(aside?.hasAttribute("inert")).toBe(true);
    view.unmount();
  });

  test("バックドロップで閉じた場合もトグルボタンへフォーカスが戻る", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    click(menuToggle(view));
    await waitFor(() => {
      expect(aside?.hasAttribute("inert")).toBe(false);
    });
    const linkInsideSidebar = aside?.querySelector<HTMLElement>("a[href]");
    linkInsideSidebar?.focus();

    // Act
    click(findButton(view.container, "ナビゲーションを閉じる"));
    await flushAsync();

    // Assert
    expect(document.activeElement?.id).toBe("app-sidebar-toggle");
    expect(aside?.hasAttribute("inert")).toBe(true);
    view.unmount();
  });

  test("サイドバー内のリンクで遷移した場合もフォーカスがトグルボタンへ復帰する", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("概要");
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    click(menuToggle(view));
    await waitFor(() => {
      expect(aside?.hasAttribute("inert")).toBe(false);
    });
    const logsLink = [...(aside?.querySelectorAll<HTMLAnchorElement>("a[href]") ?? [])].find(
      (link) => link.textContent?.includes("ログ") === true,
    );
    expect(logsLink).toBeTruthy();

    // Act
    click(logsLink!);
    await flushAsync();

    // Assert
    await waitFor(() => {
      expect(view.container.querySelector("h1")?.textContent).toBe("ログ");
    });
    expect(document.activeElement?.id).toBe("app-sidebar-toggle");
    view.unmount();
  });
});
