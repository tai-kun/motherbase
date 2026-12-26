import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { initSpectrumTheme } from "../src/_theme.client.js";

class FakeMediaQueryList extends EventTarget implements MediaQueryList {
  media = "(prefers-color-scheme: dark)";

  matches: boolean;

  onchange: ((this: MediaQueryList, event: MediaQueryListEvent) => void) | null = null;

  private readonly changeListeners: {
    invoke: () => void;
    listener: EventListenerOrEventListenerObject;
  }[] = [];

  constructor(matches: boolean) {
    super();
    this.matches = matches;
  }

  addListener(listener: EventListener): void {
    this.addEventListener("change", listener);
  }

  triggerChange(matches: boolean): void {
    this.matches = matches;
    for (const entry of this.changeListeners) {
      entry.invoke();
    }
  }

  removeListener(listener: EventListener): void {
    this.removeEventListener("change", listener);
  }

  override addEventListener(
    type: string,
    listener: EventListenerOrEventListenerObject | null,
    _options?: boolean | AddEventListenerOptions,
  ): void {
    if (type !== "change" || listener === null) {
      return;
    }
    const event = new Event("change");
    const invoke = (): void => {
      if (typeof listener === "function") {
        listener(event);
      } else {
        listener.handleEvent(event);
      }
    };
    this.changeListeners.push({
      invoke,
      listener,
    });
  }

  override removeEventListener(
    type: string,
    listener: EventListenerOrEventListenerObject | null,
  ): void {
    if (type !== "change") {
      return;
    }
    const index = this.changeListeners.findIndex((entry) => entry.listener === listener);
    if (index >= 0) {
      this.changeListeners.splice(index, 1);
    }
  }
}

function stubMatchMedia(initialMatches: boolean): FakeMediaQueryList {
  const media = new FakeMediaQueryList(initialMatches);

  vi.spyOn(window, "matchMedia").mockReturnValue(media);

  return media;
}

void describe("Spectrum 2 テーマ切替", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    document.documentElement.className = "";
  });

  test("OS が dark のとき spectrum 基底クラスと spectrum--dark が付与される", () => {
    // Arrange
    stubMatchMedia(true);

    // Act
    initSpectrumTheme();

    // Assert
    const root = document.documentElement;
    expect(root.classList.contains("spectrum")).toBe(true);
    expect(root.classList.contains("spectrum--medium")).toBe(true);
    expect(root.classList.contains("spectrum--dark")).toBe(true);
    expect(root.classList.contains("spectrum--light")).toBe(false);
  });

  test("OS が light のとき spectrum--light が付与される", () => {
    // Arrange
    stubMatchMedia(false);

    // Act
    initSpectrumTheme();

    // Assert
    const root = document.documentElement;
    expect(root.classList.contains("spectrum--light")).toBe(true);
    expect(root.classList.contains("spectrum--dark")).toBe(false);
  });

  test("OS のカラースキーム変更で light/dark クラスが切り替わる", () => {
    // Arrange
    const media = stubMatchMedia(true);
    initSpectrumTheme();
    expect(document.documentElement.classList.contains("spectrum--dark")).toBe(true);

    // Act
    media.triggerChange(false);

    // Assert
    expect(document.documentElement.classList.contains("spectrum--light")).toBe(true);
    expect(document.documentElement.classList.contains("spectrum--dark")).toBe(false);
  });
});
