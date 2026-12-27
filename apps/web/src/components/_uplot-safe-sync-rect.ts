import type uPlot from "uplot";

// uPlot 1.6.32 は cursor.show 有効時のみ self.syncRect を代入するが、
// @dschz/solid-uplot 1.4.1 は ResizeObserver 内で無条件に instance.syncRect(true) を呼ぶため、
// cursor を無効化したチャートがマウント直後に TypeError で落ちる。
export const safeSyncRectPlugin: uPlot.Plugin = {
  hooks: {
    ready(u): void {
      if (typeof u.syncRect !== "function") {
        u.syncRect = (): void => {};
      }
    },
  },
};
