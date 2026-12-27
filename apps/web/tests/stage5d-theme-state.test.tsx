import { readFileSync } from "node:fs";
import { resolve } from "node:path";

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
import { waitFor, setFieldValue, selectBySelector } from "./_dom.js";
import { fakeUser, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mount } from "./_render.js";

const testsDir = import.meta.dirname;
const themeSource = readFileSync(resolve(testsDir, "..", "src", "_theme.client.ts"), "utf8");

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

// 実装ブランチが _theme.client.ts にこれらの export を追加するまでの間、
// 契約する API 形を実行時に検証して読み込む（未実装の場合は明確なエラーで赤になる）。
async function loadThemeClient(): Promise<ThemeClientModule> {
  const module = await import("../src/_theme.client.js");
  if (!hasThemeClientShape(module)) {
    throw new Error(
      "_theme.client.ts が Stage 5d のテーマ契約（initSpectrumTheme / getThemePreference / setThemePreference）を export していません",
    );
  }

  return module;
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

function mountShell(): ReturnType<typeof mount> {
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
  clients.host.getHostMetrics = vi.fn(async () =>
    create(GetHostMetricsResponseSchema, { metrics: create(HostMetricsSchema, {}) }),
  );
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, { workloads: [] }),
  );

  return mount(() => (
    <Shell status={authenticatedStatus()} clients={clients} onRefreshAuth={async () => undefined} />
  ));
}

function rootClasses(): string {
  return document.documentElement.className;
}

function persistedThemeValue(): string | null {
  for (const key of Object.keys(window.localStorage)) {
    const value = window.localStorage.getItem(key) ?? "";
    if (value.includes('"dark"') || value.includes('"light"') || value.includes('"system"')) {
      return value;
    }
  }

  return null;
}

void describe("Stage 5d: テーマ設定の UI 状態単一オーナー化（solid-store）", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.className = "";
  });

  afterEach(() => {
    window.localStorage.clear();
    document.documentElement.className = "";
    vi.restoreAllMocks();
  });

  test("_theme.client.ts が solid-store / solid-db を利用する", () => {
    // Assert
    expect(themeSource.includes("@tanstack/solid-store"), "solid-store の import").toBe(true);
    expect(themeSource.includes("@tanstack/solid-db"), "solid-db の import").toBe(true);
  });

  test("既定は system で、OS のカラースキーム設定に従う", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference } = await loadThemeClient();
    initSpectrumTheme();

    // Act / Assert
    expect(getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
  });

  test("light / dark を設定すると Spectrum のテーマクラスが直ちに切り替わる", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();

    // Act / Assert
    setThemePreference("dark");
    expect(getThemePreference()).toBe("dark");
    expect(rootClasses()).toContain("spectrum--dark");
    expect(rootClasses()).not.toContain("spectrum--light");

    setThemePreference("light");
    expect(getThemePreference()).toBe("light");
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");

    setThemePreference("system");
    expect(getThemePreference()).toBe("system");
    expect(rootClasses()).toContain("spectrum--light");
  });

  test("テーマ設定は localStorage へ永続化され、再初期化で復元される", async () => {
    // Arrange
    const { initSpectrumTheme, getThemePreference, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();
    setThemePreference("dark");
    expect(persistedThemeValue()).not.toBeNull();

    // Act
    document.documentElement.className = "";
    initSpectrumTheme();

    // Assert
    expect(getThemePreference()).toBe("dark");
    expect(rootClasses()).toContain("spectrum--dark");
  });

  test("storage イベントによりタブ間でテーマ設定が同期される", async () => {
    // Arrange
    const { initSpectrumTheme, setThemePreference } = await loadThemeClient();
    initSpectrumTheme();
    setThemePreference("dark");
    expect(rootClasses()).toContain("spectrum--dark");
    const current = persistedThemeValue();
    expect(current).not.toBeNull();
    const synced = current!.replaceAll('"dark"', '"light"');

    // Act: 別タブでの変更を storage イベントとして再現する
    const key = Object.keys(window.localStorage).find(
      (candidate) => window.localStorage.getItem(candidate) === current,
    );
    expect(key).toBeTruthy();
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: key!,
        newValue: synced,
      }),
    );

    // Assert
    expect(rootClasses()).toContain("spectrum--light");
    expect(rootClasses()).not.toContain("spectrum--dark");
  });
});

void describe("Stage 5d: Shell のテーマ設定コントロール", () => {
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

  test("テーマ設定 Select（#theme-preference）でシステム / ライト / ダークを切り替えられる", async () => {
    // Arrange
    const { getThemePreference } = await loadThemeClient();
    const view = mountShell();
    await waitFor(() => {
      expect(view.container.textContent).toContain("MotherBase");
    });

    // Act / Assert
    const select = selectBySelector(view.container, "#theme-preference");
    expect(
      [...select.options].map((option) => ({
        label: option.text,
        value: option.value,
      })),
    ).toEqual([
      {
        label: "システム",
        value: "system",
      },
      {
        label: "ライト",
        value: "light",
      },
      {
        label: "ダーク",
        value: "dark",
      },
    ]);

    setFieldValue(select, "dark");
    expect(rootClasses()).toContain("spectrum--dark");
    expect(getThemePreference()).toBe("dark");

    setFieldValue(select, "light");
    expect(rootClasses()).toContain("spectrum--light");

    setFieldValue(select, "system");
    expect(getThemePreference()).toBe("system");
    view.unmount();
  });
});
