import { observeElementRect } from "@tanstack/virtual-core";
import { For } from "solid-js";
import { test, expect, describe } from "vite-plus/test";

import type { SolidVirtualizer } from "../src/_virtual.js";
import { createVirtualizer } from "../src/_virtual.js";
import { waitFor } from "./_dom.js";
import { mount } from "./_render.js";

const VIEWPORT_HEIGHT = 400;
const ROW_SIZE = 20;

function scrollElement(): HTMLDivElement | null {
  return document.querySelector<HTMLDivElement>("#scroll-root");
}

function mountVirtualizer(withOptions: boolean): {
  view: ReturnType<typeof mount>;
  virtualizer: SolidVirtualizer<HTMLDivElement, HTMLDivElement, string>;
} {
  let virtualizer!: SolidVirtualizer<HTMLDivElement, HTMLDivElement, string>;
  const view = mount(() => {
    virtualizer = createVirtualizer<HTMLDivElement, HTMLDivElement, string>({
      count: 100,
      getScrollElement: scrollElement,
      estimateSize: () => ROW_SIZE,
      ...(withOptions
        ? {
            gap: 2,
            onChange: (instance: { getVirtualItems: () => unknown[] }): void => {
              instance.getVirtualItems();
            },
            overscan: 3,
            getItemKey: (index: number) => `key-${index}`,
            paddingEnd: 5,
            paddingStart: 10,
            initialOffset: 500,
            // happy-dom はレイアウトを持たないため、rect 高さ 0 のときだけ既定値へ寄せる
            observeElementRect: (instance, callback) =>
              observeElementRect(instance, (rect) =>
                callback(
                  rect.height > 0
                    ? rect
                    : {
                        ...rect,
                        height: VIEWPORT_HEIGHT,
                      },
                ),
              ),
          }
        : null),
    });

    return (
      <div
        id="scroll-root"
        style={{
          height: "400px",
          overflow: "auto",
        }}
      >
        <div style={{ height: `${virtualizer.getTotalSize()}px` }}>
          <For each={virtualizer.getVirtualItems()}>
            {(item) => (
              <div data-key={item.key} data-index={item.index}>
                {item.index}
              </div>
            )}
          </For>
        </div>
      </div>
    );
  });

  return {
    view,
    virtualizer,
  };
}

function visibleIndexes(root: ParentNode): number[] {
  return [...root.querySelectorAll("[data-key]")].map((element) => Number(element.textContent));
}

void describe("Stage 7 カバレッジ: _virtual（オプション解決とスクロール）", () => {
  test("observe 系オプション省略時は core 既定のフォールバックで壊れない", () => {
    // Arrange / Act: observeElementOffset / observeElementRect / scrollToFn / measureElement を省略
    const { view, virtualizer } = mountVirtualizer(false);

    // Assert: happy-dom は rect 高さ 0 のためアイテムは空だが、totalSize と count は正しい
    expect(virtualizer.virtualizer.options.count).toBe(100);
    expect(visibleIndexes(view.container)).toEqual([]);
    // Act / Assert: measureElement が壊れない
    expect(() => {
      virtualizer.measureElement(null);
    }).not.toThrow();
  });

  test("全オプション指定（initialOffset / overscan / gap / padding / key / onChange）で初期ウィンドウが決まる", () => {
    // Arrange / Act: 初期オフセット 500・行 20px で index 25 前後を表示する
    const { view } = mountVirtualizer(true);

    // Assert
    expect(visibleIndexes(view.container).length).toBeGreaterThan(0);
    expect(view.container.querySelector('[data-key^="key-"]')).not.toBeNull();
  });

  test("スクロールすると表示ウィンドウが移動し、measureElement で要素を計測できる", async () => {
    // Arrange
    const { view, virtualizer } = mountVirtualizer(true);
    const before = visibleIndexes(view.container);

    // Act: スクロールして scroll イベントを発火する
    const scrollRoot = view.container.querySelector<HTMLDivElement>("#scroll-root")!;
    scrollRoot.scrollTop = 2000;
    scrollRoot.dispatchEvent(new Event("scroll"));

    // Assert: 先頭 index が進む
    await waitFor(() => {
      const after = visibleIndexes(view.container);
      expect(after.length).toBeGreaterThan(0);
      expect(after[0]!).toBeGreaterThan(before[0]!);
    });

    // Act: measureElement 経由で要素を計測する
    const item = view.container.querySelector<HTMLDivElement>("[data-key]")!;
    expect(() => {
      virtualizer.measureElement(item);
    }).not.toThrow();
  });
});
