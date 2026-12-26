const SPECTRUM_BASE_CLASSES = ["spectrum", "spectrum--medium"] as const;

function applyColorScheme(root: HTMLElement, dark: boolean): void {
  root.classList.remove("spectrum--light", "spectrum--dark");
  root.classList.add(dark ? "spectrum--dark" : "spectrum--light");
}

/** OS のカラースキーム設定を Spectrum 2 のテーマクラスへ反映します。 */
export function initSpectrumTheme(): void {
  const root = document.documentElement;
  const media = window.matchMedia("(prefers-color-scheme: dark)");
  for (const className of SPECTRUM_BASE_CLASSES) {
    root.classList.add(className);
  }
  const update = (): void => {
    applyColorScheme(root, media.matches);
  };
  update();
  media.addEventListener("change", update);
}
