import { createRoot, createSignal } from "solid-js";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { createDebouncer, createDebouncedValue, createDebouncedSignal } from "../src/_pacer.js";
import { mount } from "./_render.js";

void describe("Stage 7 カバレッジ: _pacer（debounce の flush・キャンセル）", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("createDebouncer は wait 経過後に最後の呼び出しだけを実行する", async () => {
    // Arrange
    vi.useFakeTimers();
    const fn = vi.fn<(value: string) => void>();
    let dispose!: () => void;
    const debouncer = createRoot((disposeRoot) => {
      dispose = disposeRoot;

      return createDebouncer(fn, { wait: 100 });
    });

    try {
      // Act: 連続呼び出し
      debouncer.maybeExecute("a");
      await vi.advanceTimersByTimeAsync(50);
      debouncer.maybeExecute("b");
      await vi.advanceTimersByTimeAsync(50);

      // Assert: まだ flush されていない
      expect(fn).not.toHaveBeenCalled();

      // Act: wait 経過で flush
      await vi.advanceTimersByTimeAsync(60);

      // Assert: 最後の引数だけが実行される
      expect(fn).toHaveBeenCalledTimes(1);
      expect(fn).toHaveBeenCalledWith("b");
    } finally {
      dispose();
    }
  });

  test("cancel すると pending の実行が捨てられる", async () => {
    // Arrange
    vi.useFakeTimers();
    const fn = vi.fn<(value: string) => void>();
    let dispose!: () => void;
    const debouncer = createRoot((disposeRoot) => {
      dispose = disposeRoot;

      return createDebouncer(fn, { wait: 100 });
    });

    try {
      // Act
      debouncer.maybeExecute("a");
      debouncer.cancel();
      await vi.advanceTimersByTimeAsync(500);

      // Assert
      expect(fn).not.toHaveBeenCalled();
    } finally {
      dispose();
    }
  });

  test("createDebouncedSignal は debounce 後に signal へ反映する", async () => {
    // Arrange
    vi.useFakeTimers();
    let setValue: ((next: string) => void) | undefined;
    const view = mount(() => {
      const [value, write] = createDebouncedSignal("init", { wait: 100 });
      setValue = write;

      return <p data-value={value()} />;
    });
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("init");

    // Act: 連続書き込み
    setValue!("second");
    await vi.advanceTimersByTimeAsync(50);
    setValue!("third");
    await vi.advanceTimersByTimeAsync(50);

    // Assert: まだ反映されない
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("init");

    // Act: wait 経過で flush
    await vi.advanceTimersByTimeAsync(100);

    // Assert: 最後の値が反映される
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("third");
  });

  test("createDebouncedValue は source の変化を debounce して追従する", async () => {
    // Arrange
    vi.useFakeTimers();
    let setSource: ((next: string) => void) | undefined;
    const view = mount(() => {
      const [source, setSourceSignal] = createSignal("first");
      setSource = setSourceSignal;
      const [debounced] = createDebouncedValue(source, { wait: 100 });

      return <p data-value={debounced()} />;
    });
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("first");

    // Act: source を連続変更する
    setSource!("second");
    await vi.advanceTimersByTimeAsync(50);
    setSource!("third");
    await vi.advanceTimersByTimeAsync(50);

    // Assert: まだ反映されない
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("first");

    // Act: wait 経過で flush
    await vi.advanceTimersByTimeAsync(100);

    // Assert: 最後の値が反映される
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("third");
  });

  test("createDebouncedValue の debouncer を cancel すると反映が止まる", async () => {
    // Arrange
    vi.useFakeTimers();
    let setSource: ((next: string) => void) | undefined;
    let cancel: (() => void) | undefined;
    const view = mount(() => {
      const [source, setSourceSignal] = createSignal("first");
      setSource = setSourceSignal;
      const [debounced, debouncer] = createDebouncedValue(source, { wait: 100 });
      cancel = () => debouncer.cancel();

      return <p data-value={debounced()} />;
    });

    // Act
    setSource!("second");
    await Promise.resolve();
    await Promise.resolve();
    cancel!();
    await vi.advanceTimersByTimeAsync(500);

    // Assert: キャンセル済みなので反映されない
    expect(view.container.querySelector("p")!.getAttribute("data-value")).toBe("first");
  });

  test("createDebouncer はオーナー破棄時に cancel される", async () => {
    // Arrange
    vi.useFakeTimers();
    const fn = vi.fn<(value: string) => void>();
    let dispose: (() => void) | undefined;
    createRoot((disposeRoot) => {
      dispose = disposeRoot;
      const debouncer = createDebouncer(fn, { wait: 100 });
      debouncer.maybeExecute("a");
    });

    // Act
    dispose!();
    await vi.advanceTimersByTimeAsync(500);

    // Assert: cleanup の cancel により実行されない
    expect(fn).not.toHaveBeenCalled();
  });
});
