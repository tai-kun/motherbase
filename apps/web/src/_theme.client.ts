import type { Collection } from "@tanstack/solid-db";
import { createAtom, useSelector } from "@tanstack/solid-store";

import { createCollection, localStorageCollectionOptions } from "./_db.js";

const SPECTRUM_BASE_CLASSES = ["spectrum", "spectrum--medium"] as const;
const THEME_STORAGE_KEY = "motherbase.theme";

export type ThemePreference = "system" | "light" | "dark";

interface ThemePreferenceRow {
  readonly id: "preference";
  readonly preference: ThemePreference;
}

interface ThemeState {
  readonly preference: ThemePreference;
  readonly systemDark: boolean;
}

const themeState = createAtom<ThemeState>({
  preference: "system",
  systemDark: false,
});

function normalizePreference(value: unknown): ThemePreference {
  return value === "light" || value === "dark" || value === "system" ? value : "system";
}

function isThemePreferenceValue(value: unknown): value is ThemePreference {
  return value === "light" || value === "dark" || value === "system";
}

function isPersistedThemePayload(value: unknown): boolean {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return false;
  }
  return Object.values(value).every((entry) => {
    if (!isStoredThemeEntry(entry) || typeof entry.versionKey !== "string") {
      return false;
    }
    if (!isThemeRowData(entry.data)) {
      return false;
    }

    return entry.data.id === "preference" && isThemePreferenceValue(entry.data.preference);
  });
}

function isStoredThemeEntry(
  entry: unknown,
): entry is { readonly data: unknown; readonly versionKey: unknown } {
  return typeof entry === "object" && entry !== null && "versionKey" in entry && "data" in entry;
}

function isThemeRowData(
  data: unknown,
): data is { readonly id: unknown; readonly preference: unknown } {
  return typeof data === "object" && data !== null && "id" in data && "preference" in data;
}

function isPersistedThemeJson(raw: string): boolean {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return false;
  }

  return isPersistedThemePayload(parsed);
}

function safeGetStorageItem(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

function safeRemoveStorageItem(key: string): void {
  try {
    window.localStorage.removeItem(key);
  } catch {
    // 制限付き環境での SecurityError 等による起動クラッシュを防ぐ。
  }
}

function discardPersistedTheme(reason: string): void {
  safeRemoveStorageItem(THEME_STORAGE_KEY);
  // 破損したテーマ設定を黙認せず、復旧したことを開発者へ可視化するための警告ログです。
  // oxlint-disable-next-line eslint/no-console
  console.warn(
    `[theme] localStorage の "${THEME_STORAGE_KEY}" が不正なため削除しました（${reason}）。テーマ設定を "system" にリセットします`,
  );
  setPreferenceState("system");
}

function recoverPersistedThemeStorage(): void {
  if (typeof window === "undefined") {
    return;
  }
  const raw = safeGetStorageItem(THEME_STORAGE_KEY);
  if (raw === null || isPersistedThemeJson(raw)) {
    return;
  }
  discardPersistedTheme("起動時に破損を検出");
}

recoverPersistedThemeStorage();

const themeCollection: Collection<ThemePreferenceRow, "preference"> = createCollection(
  localStorageCollectionOptions({
    getKey: (item: ThemePreferenceRow) => item.id,
    storageKey: THEME_STORAGE_KEY,
  }),
);

function storedPreference(raw: string | null): ThemePreference | null {
  if (raw === null) {
    return null;
  }
  const match = /"preference"\s*:\s*"(system|light|dark)"/u.exec(raw);
  const value = match?.[1];
  if (value === "light" || value === "dark" || value === "system") {
    return value;
  }

  return null;
}

if (typeof window !== "undefined") {
  window.addEventListener("storage", (event) => {
    if (event.key === null) {
      setPreferenceState("system");
      return;
    }
    if (event.key !== THEME_STORAGE_KEY) {
      return;
    }
    if (event.newValue === null) {
      setPreferenceState("system");
      return;
    }
    if (!isPersistedThemeJson(event.newValue)) {
      discardPersistedTheme("storage イベントで破損を検出");
      return;
    }
    const preference = storedPreference(event.newValue);
    if (preference === null) {
      return;
    }
    setPreferenceState(preference);
  });
}

function setPreferenceState(preference: ThemePreference): void {
  themeState.set((previous) =>
    previous.preference === preference
      ? previous
      : {
          ...previous,
          preference,
        },
  );
}

function applyColorScheme(root: HTMLElement, dark: boolean): void {
  root.classList.remove("spectrum--light", "spectrum--dark");
  root.classList.add(dark ? "spectrum--dark" : "spectrum--light");
}

function applyTheme(state: ThemeState): void {
  if (typeof document === "undefined") {
    return;
  }
  const dark = state.preference === "dark" || (state.preference === "system" && state.systemDark);
  applyColorScheme(document.documentElement, dark);
}

themeState.subscribe((state) => {
  applyTheme(state);
});

themeCollection.subscribeChanges(
  (changes) => {
    for (const change of changes) {
      if (change.type === "delete") {
        setPreferenceState("system");
      } else {
        setPreferenceState(normalizePreference((change.value as ThemePreferenceRow).preference));
      }
    }
  },
  { includeInitialState: true },
);

/** テーマ設定を更新し、localStorage と全タブへ同期します。 */
export function setThemePreference(preference: ThemePreference): void {
  const nextPreference = normalizePreference(preference);
  const existing = themeCollection.get("preference");
  const persisted = safeGetStorageItem(THEME_STORAGE_KEY);
  if (existing === undefined) {
    themeCollection.insert({
      id: "preference",
      preference: nextPreference,
    });
  } else if (persisted === null) {
    themeCollection.delete("preference");
    themeCollection.insert({
      id: "preference",
      preference: nextPreference,
    });
  } else {
    themeCollection.update("preference", (draft) => {
      draft.preference = nextPreference;
    });
  }
  setPreferenceState(nextPreference);
}

/** 現在のテーマ設定を返します。 */
export function getThemePreference(): ThemePreference {
  return themeState.get().preference;
}

/** テーマ設定を Solid のリアクティブ値として購読します。 */
export function useThemePreference() {
  return useSelector(themeState, (state) => state.preference);
}

let detachTheme: (() => void) | undefined;

/** OS のカラースキーム設定とテーマ設定を Spectrum 2 のテーマクラスへ反映します。 */
export function initSpectrumTheme(): void {
  detachTheme?.();
  const root = document.documentElement;
  const media = window.matchMedia("(prefers-color-scheme: dark)");
  for (const className of SPECTRUM_BASE_CLASSES) {
    root.classList.add(className);
  }
  recoverPersistedThemeStorage();
  if (safeGetStorageItem(THEME_STORAGE_KEY) === null) {
    setPreferenceState("system");
  }
  const updateFromMedia = (): void => {
    themeState.set((previous) =>
      previous.systemDark === media.matches
        ? previous
        : {
            ...previous,
            systemDark: media.matches,
          },
    );
  };
  const mediaListener = (): void => {
    updateFromMedia();
  };
  updateFromMedia();
  applyTheme(themeState.get());
  media.addEventListener("change", mediaListener);
  detachTheme = () => {
    media.removeEventListener("change", mediaListener);
  };
}
