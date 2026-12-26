import { flush } from "solid-js";
import { vi, expect } from "vite-plus/test";

/** クリックして Solid の更新を反映します。 */
export function click(element: HTMLElement): void {
  element.click();
  flush();
}

/** ボタンをテキストまたは aria-label から検索します。 */
export function findButton(root: ParentNode, text: string): HTMLButtonElement {
  const buttons = [...root.querySelectorAll<HTMLButtonElement>("button")];
  const found = buttons.find(
    (button) =>
      button.textContent?.includes(text) === true || button.getAttribute("aria-label") === text,
  );
  if (found === undefined) {
    throw new Error(`ボタンが見つかりません: ${text}`);
  }

  return found;
}

/** テキストを含むリンクを検索します。 */
export function findLink(root: ParentNode, text: string): HTMLAnchorElement {
  const links = [...root.querySelectorAll<HTMLAnchorElement>("a")];
  const found = links.find((link) => link.textContent?.includes(text) === true);
  if (found === undefined) {
    throw new Error(`リンクが見つかりません: ${text}`);
  }

  return found;
}

/** テキストを含む要素を検索します。 */
export function findText<T extends Element = HTMLElement>(
  root: ParentNode,
  selector: string,
  text: string,
): T {
  const elements = [...root.querySelectorAll<T>(selector)];
  const found = elements.find((element) => element.textContent?.includes(text) === true);
  if (found === undefined) {
    throw new Error(`要素が見つかりません: ${selector} "${text}"`);
  }

  return found;
}

/** input/select/textarea の値を変更してイベントを発火します。 */
export function setFieldValue(
  element: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement,
  value: string,
): void {
  element.value = value;
  element.dispatchEvent(new Event("input", { bubbles: true }));
  element.dispatchEvent(new Event("change", { bubbles: true }));
  flush();
}

/** フォームを submit します。 */
export function submitForm(form: HTMLFormElement): void {
  form.dispatchEvent(
    new Event("submit", {
      bubbles: true,
      cancelable: true,
    }),
  );
  flush();
}

/** keydown イベントを発火して Solid の更新を反映します。 */
export function dispatchKey(target: EventTarget, init: KeyboardEventInit): KeyboardEvent {
  const event = new KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    ...init,
  });
  target.dispatchEvent(event);
  flush();

  return event;
}

/** 条件が満たされるのを待ちます。 */
export async function waitFor(assertion: () => void): Promise<void> {
  await vi.waitFor(assertion, { timeout: 2000 });
}

/** 非同期処理の完了を待ちます。 */
export async function flushAsync(): Promise<void> {
  await Promise.resolve();
  await Promise.resolve();
  await new Promise((resolve) => {
    setTimeout(resolve, 0);
  });
}

/** テスト用に input 要素を取得します。 */
export function inputBySelector(root: ParentNode, selector: string): HTMLInputElement {
  const element = root.querySelector<HTMLInputElement>(selector);
  if (element === null) {
    throw new Error(`input が見つかりません: ${selector}`);
  }

  return element;
}

/** テスト用に select 要素を取得します。 */
export function selectBySelector(root: ParentNode, selector: string): HTMLSelectElement {
  const element = root.querySelector<HTMLSelectElement>(selector);
  if (element === null) {
    throw new Error(`select が見つかりません: ${selector}`);
  }

  return element;
}

export function expectText(root: ParentNode, text: string): void {
  expect(root.textContent).toContain(text);
}
