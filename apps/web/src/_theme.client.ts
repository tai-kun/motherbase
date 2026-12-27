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

const themeCollection: Collection<ThemePreferenceRow, "preference"> = createCollection(
  localStorageCollectionOptions({
    getKey: (item: ThemePreferenceRow) => item.id,
    storageKey: THEME_STORAGE_KEY,
  }),
);

function normalizePreference(value: unknown): ThemePreference {
  return value === "light" || value === "dark" || value === "system" ? value : "system";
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
  if (themeCollection.get("preference") === undefined) {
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
  const subscription = themeState.subscribe((state) => {
    applyTheme(state);
  });
  detachTheme = () => {
    media.removeEventListener("change", mediaListener);
    subscription.unsubscribe();
  };
}
