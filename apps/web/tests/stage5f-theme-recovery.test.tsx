import { vi, test, expect, describe, afterEach, beforeEach } from "vite-plus/test";

type ThemePreference = "system" | "light" | "dark";

type ThemeClientModule = {
  initSpectrumTheme: () => void;
  getThemePreference: () => ThemePreference;
  setThemePreference: (mode: ThemePreference) => void;
};

const THEME_STORAGE_KEY = "motherbase.theme";

function persistedWrapper(preference: string): string {
  return JSON.stringify({
    preference: {
      data: {
        id: "preference",
        preference,
      },
      versionKey: "test-version",
    },
  });
}

async function loadFreshThemeClient(): Promise<ThemeClientModule> {
  vi.resetModules();
  const module = await import("../src/_theme.client.js");
  return module;
}

function dispatchStorageEvent(key: string | null, newValue: string | null): void {
  window.dispatchEvent(
    new StorageEvent("storage", {
      key,
      newValue,
    }),
  );
}

void describe("Stage 5f: テーマ storage の異常系からの復旧", () => {
  beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.className = "";
  });

  afterEach(() => {
    window.localStorage.clear();
    document.documentElement.className = "";
    vi.restoreAllMocks();
  });

  test("破損した JSON が localStorage にあっても起動がクラッシュせず system に復旧する", async () => {
    // Arrange
    window.localStorage.setItem(THEME_STORAGE_KEY, '{"preference":');
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(document.documentElement.className).toContain("spectrum--light");
    expect(warn).toHaveBeenCalled();
  });

  test("テーマ行の構造が不正な値も削除して system に復旧する", async () => {
    // Arrange
    window.localStorage.setItem(THEME_STORAGE_KEY, '{"preference":"dark"}');
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(warn).toHaveBeenCalled();
  });

  test("preference の値が不正な行も削除して system に復旧する", async () => {
    // Arrange
    window.localStorage.setItem(THEME_STORAGE_KEY, persistedWrapper("blue"));
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(warn).toHaveBeenCalled();
  });

  test("storage イベントで key が null（クリア）の場合は system へリセットされる", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    expect(theme.getThemePreference()).toBe("dark");

    // Act
    dispatchStorageEvent(null, null);

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(document.documentElement.className).not.toContain("spectrum--dark");
  });

  test("storage イベントでテーマキーの削除（newValue === null）は system へリセットされる", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    expect(theme.getThemePreference()).toBe("dark");

    // Act
    dispatchStorageEvent(THEME_STORAGE_KEY, null);

    // Assert
    expect(theme.getThemePreference()).toBe("system");
  });

  test("storage イベントで破損した値を受信した場合はキーを除去して system に復旧する", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    dispatchStorageEvent(THEME_STORAGE_KEY, "not-json");

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(warn).toHaveBeenCalled();
  });

  test("再初期化でも破損した JSON を検出して system に復旧する", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    window.localStorage.setItem(THEME_STORAGE_KEY, '{"preference":');
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    theme.initSpectrumTheme();

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(document.documentElement.className).toContain("spectrum--light");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(warn.mock.calls.some((call) => call.join(" ").includes(THEME_STORAGE_KEY))).toBe(true);
  });

  test("再初期化でも JSON として妥当な不正テーマ値を検出して system に復旧する", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    window.localStorage.setItem(THEME_STORAGE_KEY, persistedWrapper("blue"));
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    theme.initSpectrumTheme();

    // Assert
    expect(theme.getThemePreference()).toBe("system");
    expect(document.documentElement.className).not.toContain("spectrum--dark");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
    expect(warn.mock.calls.some((call) => call.join(" ").includes(THEME_STORAGE_KEY))).toBe(true);
  });

  test("storage イベントで正常な値を受信した場合は従来どおり同期される", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    expect(theme.getThemePreference()).toBe("dark");

    // Act
    dispatchStorageEvent(THEME_STORAGE_KEY, persistedWrapper("light"));

    // Assert
    expect(theme.getThemePreference()).toBe("light");
    expect(document.documentElement.className).toContain("spectrum--light");
  });

  test("localStorage.getItem が SecurityError を送出しても例外を投げずデフォルトテーマへフォールバックする", async () => {
    // Arrange
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("Storage access denied", "SecurityError");
    });

    // Act
    const theme = await loadFreshThemeClient();

    // Assert
    expect(() => {
      theme.initSpectrumTheme();
    }).not.toThrow();
    expect(theme.getThemePreference()).toBe("system");
    expect(document.documentElement.className).toContain("spectrum--light");
    expect(() => {
      theme.setThemePreference("dark");
    }).not.toThrow();
    expect(theme.getThemePreference()).toBe("dark");
  });

  test("localStorage.removeItem が SecurityError を送出しても破損復旧で例外を投げず system に戻る", async () => {
    // Arrange
    window.localStorage.setItem(THEME_STORAGE_KEY, '{"preference":');
    vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new DOMException("Storage access denied", "SecurityError");
    });
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act
    const theme = await loadFreshThemeClient();

    // Assert
    expect(() => {
      theme.initSpectrumTheme();
    }).not.toThrow();
    expect(theme.getThemePreference()).toBe("system");
    expect(document.documentElement.className).toContain("spectrum--light");
    expect(warn).toHaveBeenCalled();
  });

  test("storage イベントで破損値受信時に removeItem が SecurityError でも例外を投げない", async () => {
    // Arrange
    const theme = await loadFreshThemeClient();
    theme.initSpectrumTheme();
    theme.setThemePreference("dark");
    vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new DOMException("Storage access denied", "SecurityError");
    });
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

    // Act / Assert
    expect(() => {
      dispatchStorageEvent(THEME_STORAGE_KEY, "not-json");
    }).not.toThrow();
    expect(theme.getThemePreference()).toBe("system");
    expect(warn).toHaveBeenCalled();
  });
});
