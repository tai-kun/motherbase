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
import { click, waitFor, findButton, dispatchKey } from "./_dom.js";
import { fakeUser, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

type ThemePreference = "system" | "light" | "dark";

type ThemeClientModule = {
  initSpectrumTheme: () => void;
  getThemePreference: () => ThemePreference;
  setThemePreference: (mode: ThemePreference) => void;
};

function hasThemeClientShape(value: object): value is ThemeClientModule {
  return (
    "initSpectrumTheme" in value && "getThemePreference" in value && "setThemePreference" in value
  );
}

async function loadThemeClient(): Promise<ThemeClientModule> {
  const module = await import("../src/_theme.client.js");
  if (!hasThemeClientShape(module)) {
    throw new Error(
      "_theme.client.ts がテーマ契約（initSpectrumTheme / getThemePreference / setThemePreference）を export していません",
    );
  }

  return module;
}

function rootClasses(): string {
  return document.documentElement.className;
}

function persistedThemeKey(): string | null {
  for (const key of Object.keys(window.localStorage)) {
    const value = window.localStorage.getItem(key) ?? "";
    if (value.includes('"dark"') || value.includes('"light"') || value.includes('"system"')) {
      return key;
    }
  }

  return null;
}

function warnedWithThemeKey(warnings: readonly string[], storageKey: string): boolean {
  return warnings.some((message) => message.includes(storageKey));
}

function capturedWarnings(): string[] {
  const warnings: string[] = [];
  vi.spyOn(console, "warn").mockImplementation((...args: unknown[]) => {
    warnings.push(args.map((argument) => `${argument}`).join(" "));
  });

  return warnings;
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

function stubOverviewData(clients: ReturnType<typeof createFakeClients>): void {
  clients.host.getHostMetrics = vi.fn(async () =>
    create(GetHostMetricsResponseSchema, { metrics: create(HostMetricsSchema, {}) }),
  );
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, { workloads: [] }),
  );
}

function stubShellClients(): ReturnType<typeof createFakeClients> {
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

  return clients;
}

function firstFocusableIn(aside: HTMLElement): HTMLElement {
  const focusable = aside.querySelector<HTMLElement>(
    "a, button, [href], [tabindex]:not([tabindex='-1'])",
  );
  if (focusable === null) {
    throw new Error("サイドバー内に focusable 要素が見つかりません");
  }

  return focusable;
}

function isWithinSidebar(active: Element | null, aside: HTMLElement | null): boolean {
  return (active !== null && active === aside) || aside?.contains(active) === true;
}

void describe("Stage 5e: テーマの堅牢性（storage 異常からの復旧）", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.className = "";
  });

  afterEach(() => {
    window.localStorage.clear();
    document.documentElement.className = "";
    vi.restoreAllMocks();
  });

  test("他タブで localStorage がクリアされたら（storage key=null）本タブも system へリセットする", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();
    setThemePreference("dark");
    expect(rootClasses()).toContain("spectrum--dark");

    // Act: 他タブでの localStorage.clear() を再現する（本タブのストレージも空になり、key=null の storage イベントが発生する）
    window.localStorage.clear();
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: null,
        newValue: null,
      }),
    );

    // Assert
    expect(getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
  });

  test("storage イベントでテーマキーが削除されたら（newValue=null）system へリセットする", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();
    setThemePreference("dark");
    const key = persistedThemeKey();
    expect(key).not.toBeNull();

    // Act: 他タブでのキー削除（removeItem）を再現する
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: key!,
        newValue: null,
      }),
    );

    // Assert
    expect(getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
  });

  test("破損 JSON が localStorage にあっても再初期化でクラッシュせず system で復旧し、警告を出して不正値を除去する", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();
    setThemePreference("dark");
    const key = persistedThemeKey();
    expect(key).not.toBeNull();
    const raw = window.localStorage.getItem(key!) ?? "";
    const corrupt = raw.slice(0, Math.max(1, Math.floor(raw.length / 2)));
    window.localStorage.clear();
    window.localStorage.setItem(key!, corrupt);
    const warnings = capturedWarnings();

    // Act
    expect(() => initSpectrumTheme()).not.toThrow();

    // Assert
    expect(getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
    expect(warnings.length, "破損を検知した警告ログが出力されていること").toBeGreaterThan(0);
    expect(
      warnedWithThemeKey(warnings, key!),
      "警告ログがテーマのストレージキーを特定できること",
    ).toBe(true);
    expect(
      window.localStorage.getItem(key!),
      "localStorage から不正値が除去されていること",
    ).toBeNull();
  });

  test("JSON としては妥当だが不正なテーマ値でも system で復旧し、警告を出して不正値を除去する", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();
    setThemePreference("dark");
    const key = persistedThemeKey();
    expect(key).not.toBeNull();
    const raw = window.localStorage.getItem(key!) ?? "";
    const invalidValue = raw.replaceAll('"dark"', '"blue"');
    expect(() => {
      JSON.parse(invalidValue);
    }).not.toThrow();
    window.localStorage.clear();
    window.localStorage.setItem(key!, invalidValue);
    const warnings = capturedWarnings();

    // Act
    expect(() => initSpectrumTheme()).not.toThrow();

    // Assert
    expect(getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
    expect(warnings.length).toBeGreaterThan(0);
    expect(warnedWithThemeKey(warnings, key!)).toBe(true);
    expect(window.localStorage.getItem(key!)).toBeNull();
  });

  test("破損 JSON がある状態での起動（モジュール初期化込み）がクラッシュせず system 既定で復旧する", async () => {
    // Arrange: 一旦正常に起動してストレージ上の値を観察し、破損させた状態で「起動」を再現する
    const boot = await loadThemeClient();
    boot.initSpectrumTheme();
    boot.setThemePreference("dark");
    const key = persistedThemeKey();
    expect(key).not.toBeNull();
    const raw = window.localStorage.getItem(key!) ?? "";
    window.localStorage.clear();
    window.localStorage.setItem(key!, raw.slice(0, Math.max(1, Math.floor(raw.length / 2))));
    const warnings = capturedWarnings();
    vi.resetModules();

    // Act: 起動 = モジュール初期化 + initSpectrumTheme
    let fresh: ThemeClientModule;
    try {
      const module = await import("../src/_theme.client.js");
      if (!hasThemeClientShape(module)) {
        throw new Error("テーマ契約の export がありません");
      }
      fresh = module;
      fresh.initSpectrumTheme();
    } catch (error) {
      throw new Error(
        `破損した localStorage がある状態で起動がクラッシュしました: ${String(error)}`,
        { cause: error },
      );
    }

    // Assert
    expect(fresh.getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
    expect(warnings.length).toBeGreaterThan(0);
    expect(warnedWithThemeKey(warnings, key!)).toBe(true);
    expect(window.localStorage.getItem(key!)).toBeNull();
  });
});

function mountMobileShell(): ReturnType<typeof mount> {
  const matchingMedia = window.matchMedia("(min-width: 0px)");
  expect(matchingMedia.matches).toBe(true);
  vi.spyOn(window, "matchMedia").mockReturnValue(matchingMedia);

  return mount(() => (
    <Shell
      status={authenticatedStatus()}
      clients={stubShellClients()}
      onRefreshAuth={async () => undefined}
    />
  ));
}

void describe("Stage 5e: モバイルサイドバーのフォーカス管理", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
    window.localStorage.clear();
    document.documentElement.className = "";
  });

  afterEach(() => {
    window.history.replaceState(null, "", "/");
    window.localStorage.clear();
    document.documentElement.className = "";
    vi.restoreAllMocks();
  });

  test("メニューボタンで開いたらフォーカスがサイドバー内（最初の focusable 要素またはサイドバー自体）へ移動する", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    expect(aside).not.toBeNull();
    const menuButton = findButton(view.container, "ナビゲーションを開く");
    menuButton.focus();

    // Act
    click(menuButton);

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(false);
    const active = document.activeElement;
    expect(
      isWithinSidebar(active, aside),
      "開いた直後の document.activeElement がサイドバー内にあること",
    ).toBe(true);
    expect(active === document.body, "フォーカスが body に落ちていないこと").toBe(false);
  });

  test("Escape で閉じたらフォーカスがトグルボタンへ復帰する", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    click(findButton(view.container, "ナビゲーションを開く"));
    const focusable = firstFocusableIn(aside!);
    focusable.focus();
    expect(aside?.contains(document.activeElement)).toBe(true);

    // Act
    dispatchKey(window, { key: "Escape" });

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(true);
    expect(document.activeElement).toBe(findButton(view.container, "ナビゲーションを開く"));
  });

  test("閉じ操作（トグルボタン）でもフォーカスが復帰し、開閉を通じてフォーカスが失われない", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    const menuButton = findButton(view.container, "ナビゲーションを開く");
    click(menuButton);
    firstFocusableIn(aside!).focus();
    expect(aside?.contains(document.activeElement)).toBe(true);

    // Act
    click(findButton(view.container, "ナビゲーションを閉じる"));

    // Assert
    expect(aside?.hasAttribute("inert")).toBe(true);
    expect(document.activeElement, "閉じた直後のフォーカスが body に落ちていないこと").not.toBe(
      document.body,
    );
    expect(document.activeElement).toBe(findButton(view.container, "ナビゲーションを開く"));
    click(findButton(view.container, "ナビゲーションを開く"));
    const reopened = document.activeElement;
    expect(
      isWithinSidebar(reopened, aside),
      "再オープン後もフォーカスがサイドバー内にあること",
    ).toBe(true);
  });

  test("メニューボタンの aria-expanded が開閉状態と整合する", async () => {
    // Arrange
    const view = mountMobileShell();
    await waitFor(() => {
      expect(view.container.querySelector("#app-sidebar")).not.toBeNull();
    });
    const aside = view.container.querySelector<HTMLElement>("#app-sidebar");
    const menuButton = findButton(view.container, "ナビゲーションを開く");
    expect(menuButton.getAttribute("aria-expanded")).toBe("false");
    expect(menuButton.getAttribute("aria-controls")).toBe("app-sidebar");

    // Act / Assert
    click(menuButton);
    expect(aside?.className).toContain("sidebarOpen");
    expect(findButton(view.container, "ナビゲーションを閉じる").getAttribute("aria-expanded")).toBe(
      "true",
    );
    click(findButton(view.container, "ナビゲーションを閉じる"));
    expect(aside?.className).not.toContain("sidebarOpen");
    expect(findButton(view.container, "ナビゲーションを開く").getAttribute("aria-expanded")).toBe(
      "false",
    );
  });
});
