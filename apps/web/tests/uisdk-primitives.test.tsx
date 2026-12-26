import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import type { JSX } from "@solidjs/web";
import { vi, test, expect, describe, beforeAll } from "vite-plus/test";

import {
  Badge,
  Modal,
  Banner,
  EmptyState,
  ErrorState,
  LoadingState,
} from "../src/components/ui.js";
import { click, waitFor, findButton, dispatchKey, setFieldValue } from "./_dom.js";
import { mount } from "./_render.js";

const testsDir = import.meta.dirname;
const uiSource = readFileSync(resolve(testsDir, "..", "src", "components", "ui.tsx"), "utf8");

let uiExports: Record<string, Component<never>>;

beforeAll(async () => {
  const uiModule = await import("../src/components/ui.js");
  uiExports = { ...uiModule };
});

interface SharedButtonProps {
  readonly children?: JSX.Element;
  readonly onClick?: (event: MouseEvent) => void;
  readonly type?: "button" | "submit";
  readonly disabled?: boolean;
}

interface SharedInputProps {
  readonly id?: string;
  readonly label: string;
  readonly type?: string;
  readonly value: string;
  readonly onValueChange: (value: string) => void;
  readonly placeholder?: string;
  readonly disabled?: boolean;
}

interface SharedSelectOption {
  readonly label: string;
  readonly value: string;
}

interface SharedSelectProps {
  readonly id?: string;
  readonly label: string;
  readonly value: string;
  readonly options: readonly SharedSelectOption[];
  readonly onValueChange: (value: string) => void;
  readonly disabled?: boolean;
}

interface SharedTabItem {
  readonly id: string;
  readonly label: string;
  readonly content: JSX.Element;
}

interface SharedTabsProps {
  readonly ariaLabel?: string;
  readonly tabs: readonly SharedTabItem[];
}

type Component<P> = (props: P) => JSX.Element;

function isComponent<P>(value: unknown): value is Component<P> {
  return typeof value === "function";
}

function requireShared<P>(name: string): Component<P> {
  const value = uiExports[name];
  if (!isComponent<P>(value)) {
    throw new Error(`共有プリミティブ ${name} が未実装か関数ではありません`);
  }

  return value;
}

const publicPrimitives = {
  Badge,
  Modal,
  Banner,
  EmptyState,
  ErrorState,
  LoadingState,
} as const;

function hasAccessibleName(root: ParentNode, element: HTMLElement, name: string): boolean {
  if (element.getAttribute("aria-label") === name) {
    return true;
  }
  const wrappingLabel = element.closest("label");
  if (wrappingLabel?.textContent?.includes(name) === true) {
    return true;
  }
  const labelledBy = element.getAttribute("aria-labelledby");
  if (labelledBy !== null) {
    return labelledBy
      .split(/\s+/u)
      .some((id) => document.getElementById(id)?.textContent?.includes(name) === true);
  }
  const id = element.getAttribute("id");
  if (id !== null) {
    const label = root.querySelector(`label[for="${id}"]`);
    return label?.textContent?.includes(name) === true;
  }

  return false;
}

function visiblePanelText(root: ParentNode): string {
  let text = "";
  for (const panel of root.querySelectorAll('[role="tabpanel"]')) {
    if (panel.getAttribute("hidden") === null) {
      text += `${panel.textContent ?? ""}\n`;
    }
  }

  return text;
}

function panelContentHiddenOrAbsent(root: ParentNode, text: string): boolean {
  const panels = [...root.querySelectorAll('[role="tabpanel"]')];
  if (panels.length === 0) {
    return false;
  }
  for (const panel of panels) {
    if (panel.getAttribute("hidden") === null && panel.textContent?.includes(text) === true) {
      return false;
    }
  }

  return true;
}

void describe("ui.tsx の構造契約", () => {
  test("ui.tsx は @ui-sdk/solid を import している", () => {
    expect(uiSource).toMatch(/@ui-sdk\/solid/);
  });

  test("既存 6 プリミティブの公開 API は維持されている", () => {
    for (const name of [
      "Badge",
      "Banner",
      "LoadingState",
      "EmptyState",
      "ErrorState",
      "Modal",
    ] as const) {
      expect(typeof publicPrimitives[name], name).toBe("function");
    }
  });

  test("共有 Button / Input / Select / Tabs が同じ共有モジュールから公開されている", () => {
    for (const name of ["Button", "Input", "Select", "Tabs"] as const) {
      expect(typeof uiExports[name], name).toBe("function");
    }
  });
});

void describe("共有 Button", () => {
  test("ネイティブ button を描画し、クリックで onClick を発火する", () => {
    // Arrange
    const Button = requireShared<SharedButtonProps>("Button");
    const onClick = vi.fn();
    const view = mount(() => <Button onClick={onClick}>保存する</Button>);

    // Act
    const button = findButton(view.container, "保存する");

    // Assert
    expect(button.tagName).toBe("BUTTON");
    expect(button.type).toBe("button");
    click(button);
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  test("disabled のときは押しても onClick を発火しない", () => {
    // Arrange
    const Button = requireShared<SharedButtonProps>("Button");
    const onClick = vi.fn();
    const view = mount(() => (
      <Button disabled onClick={onClick}>
        作成中…
      </Button>
    ));

    // Act
    const button = findButton(view.container, "作成中…");

    // Assert
    expect(button.disabled).toBe(true);
    click(button);
    expect(onClick).not.toHaveBeenCalled();
  });

  test("type=submit の Button はフォームを送信できる", () => {
    // Arrange
    const Button = requireShared<SharedButtonProps>("Button");
    const onSubmit = vi.fn();
    const view = mount(() => (
      <form
        onSubmit={(event) => {
          event.preventDefault();
          onSubmit();
        }}
      >
        <Button type="submit">送信</Button>
      </form>
    ));

    // Act
    click(findButton(view.container, "送信"));

    // Assert
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });
});

void describe("共有 Input", () => {
  test("label とネイティブ input を関連付け、入力で onValueChange を発火する", async () => {
    // Arrange
    const Input = requireShared<SharedInputProps>("Input");
    const onValueChange = vi.fn();
    const view = mount(() => <Input label="トークン名" value="" onValueChange={onValueChange} />);
    const input = view.container.querySelector("input");
    expect(input).not.toBeNull();
    if (input === null) {
      return;
    }

    // Assert
    expect(hasAccessibleName(view.container, input, "トークン名")).toBe(true);

    // Act
    setFieldValue(input, "ci-deploy");

    // Assert
    await waitFor(() => {
      expect(onValueChange).toHaveBeenCalledWith("ci-deploy");
    });
  });
});

void describe("共有 Select", () => {
  test("label とネイティブ select を関連付け、選択で onValueChange を発火する", async () => {
    // Arrange
    const Select = requireShared<SharedSelectProps>("Select");
    const onValueChange = vi.fn();
    const options = [
      {
        label: "閲覧者",
        value: "viewer",
      },
      {
        label: "オペレーター",
        value: "operator",
      },
    ];
    const view = mount(() => (
      <Select label="ロール" value="viewer" options={options} onValueChange={onValueChange} />
    ));
    const select = view.container.querySelector("select");
    expect(select).not.toBeNull();
    if (select === null) {
      return;
    }

    // Assert
    expect(hasAccessibleName(view.container, select, "ロール")).toBe(true);
    expect(select.textContent).toContain("閲覧者");
    expect(select.textContent).toContain("オペレーター");

    // Act
    setFieldValue(select, "operator");

    // Assert
    await waitFor(() => {
      expect(onValueChange).toHaveBeenCalledWith("operator");
    });
  });
});

void describe("共有 Tabs", () => {
  test("tablist / tab / tabpanel を描画し、クリックとキーボードで切り替えられる", async () => {
    // Arrange
    const Tabs = requireShared<SharedTabsProps>("Tabs");
    const view = mount(() => (
      <Tabs
        tabs={[
          {
            id: "general",
            label: "一般",
            content: <p>一般の内容</p>,
          },
          {
            id: "advanced",
            label: "詳細",
            content: <p>詳細の内容</p>,
          },
        ]}
        ariaLabel="設定"
      />
    ));
    const tablist = view.container.querySelector('[role="tablist"]');
    expect(tablist).not.toBeNull();
    expect(tablist?.getAttribute("aria-label")).toBe("設定");
    const tabs = [...view.container.querySelectorAll<HTMLElement>('[role="tab"]')];
    expect(tabs).toHaveLength(2);

    // Act / Assert（初期状態）
    await waitFor(() => {
      expect(tabs[0]?.getAttribute("aria-selected")).toBe("true");
    });
    expect(visiblePanelText(view.container)).toContain("一般の内容");

    // Act（クリック）
    click(tabs[1]!);

    // Assert
    await waitFor(() => {
      expect(tabs[1]?.getAttribute("aria-selected")).toBe("true");
    });
    expect(tabs[0]?.getAttribute("aria-selected")).toBe("false");
    expect(visiblePanelText(view.container)).toContain("詳細の内容");
    expect(panelContentHiddenOrAbsent(view.container, "一般の内容")).toBe(true);

    // Act（キーボード: 矢印でフォーカス移動、Enter で活性化）
    tabs[0]?.focus();
    dispatchKey(tabs[0]!, { key: "ArrowRight" });
    await waitFor(() => {
      expect(document.activeElement).toBe(tabs[1]);
    });
    dispatchKey(tabs[1]!, { key: "Enter" });

    // Assert
    await waitFor(() => {
      const selected = view.container.querySelector('[role="tab"][aria-selected="true"]');
      expect(selected?.textContent).toContain("詳細");
    });
  });
});

void describe("Modal の公開契約（ui-sdk 移行後も維持）", () => {
  test("dialog ロール・aria-modal・タイトルの aria-labelledby を維持する", () => {
    // Arrange / Act
    mount(() => (
      <Modal title="確認ダイアログ" onClose={() => undefined}>
        <p>本文</p>
      </Modal>
    ));

    // Assert
    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog?.getAttribute("aria-modal")).toBe("true");
    const labelledBy = dialog?.getAttribute("aria-labelledby") ?? "";
    expect(document.getElementById(labelledBy)?.textContent).toContain("確認ダイアログ");
  });
});
