import { render } from "@solidjs/web";
import type { JSX } from "@solidjs/web";

const cleanups: (() => void)[] = [];

export interface MountedView {
  readonly container: HTMLDivElement;
  readonly unmount: () => void;
}

/** テスト用にコンポーネントを document.body にマウントします。 */
export function mount(ui: () => JSX.Element): MountedView {
  const container = document.createElement("div");
  document.body.append(container);
  const dispose = render(ui, container);
  const unmount = (): void => {
    dispose();
    container.remove();
  };
  cleanups.push(unmount);

  return {
    unmount,
    container,
  };
}

/** マウントしたビューをすべて破棄します。 */
export function cleanupViews(): void {
  while (cleanups.length > 0) {
    cleanups.pop()?.();
  }
  document.body.innerHTML = "";
}
