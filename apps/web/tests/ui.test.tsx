import { createSignal } from "solid-js";
import { vi, test, expect, describe } from "vite-plus/test";

import { Modal, Banner, ErrorState } from "../src/components/ui.js";
import { click, findButton, dispatchKey } from "./_dom.js";
import { mount } from "./_render.js";

void describe("Banner / Error", () => {
  test("Banner はエラーで alert、それ以外は status を使い、閉じられる", () => {
    // Arrange
    const onDismiss = vi.fn();
    const view = mount(() => (
      <div>
        <Banner tone="error">失敗</Banner>
        <Banner tone="success" onDismiss={onDismiss}>
          成功しました
        </Banner>
      </div>
    ));

    // Act
    const banners = [...view.container.querySelectorAll("div[role]")];
    click(findButton(view.container, "通知を閉じる"));

    // Assert
    expect(banners[0]?.getAttribute("role")).toBe("alert");
    expect(banners[1]?.getAttribute("role")).toBe("status");
    expect(onDismiss).toHaveBeenCalledTimes(1);
    expect(view.container.textContent).toContain("失敗");
  });

  test("ErrorState は再試行ボタンを任意で表示する", () => {
    // Arrange
    const onRetry = vi.fn();
    const view = mount(() => (
      <div>
        <ErrorState message="失敗しました" />
        <ErrorState message="再試行可能" onRetry={onRetry} />
      </div>
    ));

    // Act
    click(findButton(view.container, "再試行"));

    // Assert
    expect(view.container.textContent).toContain("失敗しました");
    expect(onRetry).toHaveBeenCalledTimes(1);
  });
});

function openModalHarness(props: {
  tone?: "default" | "danger";
  withFooter?: boolean;
  buttonCount?: number;
}) {
  const [open, setOpen] = createSignal(false);
  const onClose = vi.fn(() => {
    setOpen(false);
  });
  const view = mount(() => (
    <div>
      <button
        ref={(element) => {
          if (props.buttonCount !== 0) {
            element.focus();
          }
        }}
        type="button"
        onClick={() => setOpen(true)}
      >
        開く
      </button>
      {open() ? (
        <Modal
          tone={props.tone}
          title="確認ダイアログ"
          footer={
            props.withFooter === false ? undefined : (
              <>
                <button type="button">キャンセル</button>
                <button type="button">実行</button>
              </>
            )
          }
          onClose={onClose}
        >
          {props.buttonCount === 0 ? (
            <p>フォーカス可能な要素なし</p>
          ) : (
            <>
              <input aria-label="名前" />
              <button type="button">子ボタン</button>
            </>
          )}
        </Modal>
      ) : undefined}
    </div>
  ));

  return {
    view,
    onClose,
    openDialog: () => {
      click(findButton(view.container, "開く"));
    },
  };
}

void describe("Modal", () => {
  test("開閉とバックドロップクリック、ダイアログ内クリックを処理する", () => {
    // Arrange
    const harness = openModalHarness({ tone: "danger" });

    // Act
    harness.openDialog();
    const dialog = document.body.querySelector<HTMLDivElement>('[role="dialog"]');
    expect(dialog?.getAttribute("aria-modal")).toBe("true");
    expect(dialog?.className).toContain("dialogDanger");
    dialog?.click();
    expect(harness.onClose).not.toHaveBeenCalled();
    const backdrop = dialog?.parentElement;
    click(backdrop ?? document.body);

    // Assert
    expect(harness.onClose).toHaveBeenCalledTimes(1);
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });

  test("閉じるボタンと Escape キーで閉じる", () => {
    // Arrange
    const harness = openModalHarness({});
    harness.openDialog();

    // Act
    click(findButton(document.body, "閉じる"));
    expect(harness.onClose).toHaveBeenCalledTimes(1);
    harness.openDialog();
    const event = dispatchKey(window, { key: "Escape" });

    // Assert
    expect(harness.onClose).toHaveBeenCalledTimes(2);
    expect(event.defaultPrevented).toBe(true);
  });

  test("Tab と Shift+Tab でフォーカスを循環させ、他のキーは無視する", () => {
    // Arrange
    const harness = openModalHarness({});
    harness.openDialog();
    const dialog = document.body.querySelector<HTMLDivElement>('[role="dialog"]');
    const buttons = [...(dialog?.querySelectorAll<HTMLButtonElement>("button") ?? [])];
    const first = buttons[0];
    const last = buttons.at(-1);
    expect(first).toBeDefined();
    expect(last).toBeDefined();

    // Act
    first?.focus();
    const shiftTab = dispatchKey(window, {
      key: "Tab",
      shiftKey: true,
    });
    const afterShiftTab = document.activeElement;
    last?.focus();
    const tab = dispatchKey(window, { key: "Tab" });
    const afterTab = document.activeElement;
    dispatchKey(window, { key: "Enter" });

    // Assert
    expect(afterShiftTab).toBe(last);
    expect(afterTab).toBe(first);
    expect(shiftTab.defaultPrevented).toBe(true);
    expect(tab.defaultPrevented).toBe(true);
  });

  test("フォーカス可能な要素がないときはダイアログ自体へフォーカスする", () => {
    // Arrange
    const harness = openModalHarness({
      withFooter: false,
      buttonCount: 0,
    });
    harness.openDialog();
    const dialog = document.body.querySelector<HTMLDivElement>('[role="dialog"]');
    dialog?.querySelector("button")?.remove();
    const tab = dispatchKey(window, { key: "Tab" });

    // Act / Assert
    expect(tab.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(dialog);
  });

  test("閉じた後に元のフォーカス先へ戻す", () => {
    // Arrange
    const harness = openModalHarness({});
    const opener = findButton(harness.view.container, "開く");
    opener.focus();
    harness.openDialog();

    // Act
    dispatchKey(window, { key: "Escape" });

    // Assert
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(harness.onClose).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(opener);
  });

  test("ダイアログ本体から Shift+Tab しても背景へ抜けず、背景を不活性化する", () => {
    // Arrange
    const harness = openModalHarness({ withFooter: true });
    harness.openDialog();
    const dialog = document.body.querySelector<HTMLDivElement>('[role="dialog"]');
    expect(dialog).not.toBeNull();
    const describedBy = dialog?.getAttribute("aria-describedby") ?? "";
    const description = document.getElementById(describedBy);
    expect(description?.textContent).toContain("子ボタン");

    // Act
    const shiftTab = dispatchKey(window, {
      key: "Tab",
      shiftKey: true,
    });
    const afterShiftTab = document.activeElement;
    const containerInert = harness.view.container.hasAttribute("inert");
    dispatchKey(window, { key: "Escape" });

    // Assert
    expect(shiftTab.defaultPrevented).toBe(true);
    expect(afterShiftTab?.textContent).toBe("実行");
    expect(containerInert).toBe(true);
    expect(harness.view.container.hasAttribute("inert")).toBe(false);
  });
});
