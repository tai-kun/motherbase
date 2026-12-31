import type { JSX } from "@solidjs/web";
import { Tabs as UiTabs } from "@ui-sdk/solid/tabs";
import { createSignal } from "solid-js";
import { vi, test, expect, describe } from "vite-plus/test";

import {
  Tabs,
  TabsTab,
  TabsList,
  TabsPanel,
  TabsTabIcon,
  TabsIndicator,
} from "../src/components/tabs.js";
import { click, waitFor, dispatchKey } from "./_dom.js";
import { mount } from "./_render.js";

interface Item {
  readonly id: string;
  readonly label: string;
  readonly content: JSX.Element;
  readonly disabled?: boolean;
}

function items(): Item[] {
  return [
    {
      id: "general",
      label: "一般",
      content: <p>一般の内容</p>,
    },
    {
      id: "network",
      label: "ネットワーク",
      content: <p>ネットワークの内容</p>,
      disabled: true,
    },
    {
      id: "advanced",
      label: "詳細",
      content: <p>詳細の内容</p>,
    },
  ];
}

function selectedTab(root: ParentNode): HTMLElement {
  const tab = root.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]');
  if (tab === null) {
    throw new Error("選択中の tab が見つかりません");
  }

  return tab;
}

function tabByLabel(root: ParentNode, label: string): HTMLElement {
  const tab = [...root.querySelectorAll<HTMLElement>('[role="tab"]')].find(
    (element) => element.textContent?.includes(label) === true,
  );
  if (tab === undefined) {
    throw new Error(`tab が見つかりません: ${label}`);
  }

  return tab;
}

async function expectSelection(root: ParentNode, label: string): Promise<void> {
  await waitFor(() => {
    expect(selectedTab(root).textContent).toContain(label);
  });
}

async function expectFocus(label: string): Promise<void> {
  await waitFor(() => {
    expect(document.activeElement?.textContent).toContain(label);
  });
}

void describe("Stage 7 カバレッジ: Tabs（keyboard・activation・loop）", () => {
  test("uncontrolled + 全オプション指定で automatic 活性化・loop・縦方向が働く", async () => {
    // Arrange
    const onValueChange = vi.fn<(value: string | null) => void>();
    const view = mount(() => (
      <Tabs
        loop
        tabs={items()}
        class="custom-tabs"
        ariaLabel="設定"
        activation="automatic"
        orientation="vertical"
        defaultValue="general"
        hiddenUntilFound
        onValueChange={onValueChange}
      />
    ));
    const tablist = view.container.querySelector('[role="tablist"]');
    expect(tablist?.getAttribute("aria-orientation")).toBe("vertical");
    expect(view.container.querySelector(".custom-tabs")).not.toBeNull();
    await expectSelection(view.container, "一般");

    // Act: 縦方向の ArrowDown。disabled の「ネットワーク」にフォーカスは動くが選択は変わらない
    const first = tabByLabel(view.container, "一般");
    first.focus();
    dispatchKey(first, { key: "ArrowDown" });
    await expectFocus("ネットワーク");
    expect(selectedTab(view.container).textContent).toContain("一般");
    expect(onValueChange).not.toHaveBeenCalled();

    // Act: さらに ArrowDown → automatic 活性化で即選択される
    dispatchKey(document.activeElement!, { key: "ArrowDown" });
    await expectSelection(view.container, "詳細");
    expect(onValueChange).toHaveBeenCalledWith("advanced");

    // Act: ArrowUp で disabled に当たる → 選択は据え置き
    dispatchKey(selectedTab(view.container), { key: "ArrowUp" });
    await expectFocus("ネットワーク");
    expect(selectedTab(view.container).textContent).toContain("詳細");

    // Act: さらに ArrowUp → loop で先頭へ折り返して選択
    dispatchKey(document.activeElement!, { key: "ArrowUp" });
    await expectSelection(view.container, "一般");
    expect(onValueChange).toHaveBeenCalledWith("general");

    // Act: End / Home
    dispatchKey(selectedTab(view.container), { key: "End" });
    await expectSelection(view.container, "詳細");
    dispatchKey(selectedTab(view.container), { key: "Home" });
    await expectSelection(view.container, "一般");
  });

  test("controlled + manual 活性化では矢印は選択を変えず Enter で選ぶ、loop=false では端で止まる", async () => {
    // Arrange
    const onValueChange = vi.fn<(value: string | null) => void>();
    const [value, setValue] = createSignal<string | null>("general");
    const view = mount(() => (
      <Tabs
        loop={false}
        tabs={items()}
        value={value()}
        ariaLabel="設定"
        activation="manual"
        onValueChange={(next) => {
          onValueChange(next);
          setValue(next);
        }}
      />
    ));
    await expectSelection(view.container, "一般");

    // Act: ArrowRight → フォーカスは動くが選択は変わらない（manual）
    const first = tabByLabel(view.container, "一般");
    first.focus();
    dispatchKey(first, { key: "ArrowRight" });

    // Assert: disabled の次へフォーカスするが選択は「一般」のまま
    await expectFocus("ネットワーク");
    expect(selectedTab(view.container).textContent).toContain("一般");
    expect(onValueChange).not.toHaveBeenCalled();

    // Act: さらに ArrowRight → 選択可能な tab へフォーカスしても manual では選択しない
    dispatchKey(document.activeElement!, { key: "ArrowRight" });
    await expectFocus("詳細");
    expect(selectedTab(view.container).textContent).toContain("一般");
    expect(onValueChange).not.toHaveBeenCalled();

    // Act: クリックで選択（controlled なので onValueChange 経由で値が確定する）
    click(tabByLabel(view.container, "詳細"));

    // Assert
    await expectSelection(view.container, "詳細");
    expect(onValueChange).toHaveBeenCalledWith("advanced");
    expect(value()).toBe("advanced");

    // Act: 末尾 tab で ArrowRight（loop=false）→ 折り返さない
    dispatchKey(selectedTab(view.container), { key: "ArrowRight" });
    await expectFocus("詳細");
    expect(onValueChange).toHaveBeenCalledTimes(1);
  });

  test("disabled tab はクリックでも選択されず、aria-disabled を持つ", async () => {
    // Arrange
    const onValueChange = vi.fn<(value: string | null) => void>();
    const view = mount(() => (
      <Tabs tabs={items()} ariaLabel="設定" defaultValue="general" onValueChange={onValueChange} />
    ));
    await expectSelection(view.container, "一般");

    // Assert
    const disabled = tabByLabel(view.container, "ネットワーク");
    expect(disabled.getAttribute("aria-disabled")).toBe("true");

    // Act: disabled をクリックする
    click(disabled);

    // Assert: 選択は変わらず、コールバックも呼ばれない
    await waitFor(() => {
      expect(selectedTab(view.container).textContent).toContain("一般");
    });
    expect(onValueChange).not.toHaveBeenCalled();
  });

  test("tabs が空でも null 既定で壊れない", () => {
    // Arrange / Act
    const view = mount(() => <Tabs tabs={[]} ariaLabel="空" />);

    // Assert
    expect(view.container.querySelector('[role="tablist"]')).not.toBeNull();
    expect(view.container.querySelector('[role="tab"]')).toBeNull();
  });

  test("サブコンポーネント（TabsList / TabsTab / TabsPanel / TabsIndicator / TabsTabIcon）で構成できる", async () => {
    // Arrange / Act
    const view = mount(() => (
      <UiTabs class="root" defaultValue="a">
        <TabsList class="list-extra" aria-label="構成">
          <TabsTab class="tab-extra" value="a">
            独自A<TabsTabIcon class="icon-extra">★</TabsTabIcon>
          </TabsTab>
          <TabsTab class="" value="b">
            独自B
          </TabsTab>
          <TabsIndicator class="indicator-extra" />
        </TabsList>
        <TabsPanel class="panel-extra" value="a">
          <p>パネルA</p>
        </TabsPanel>
        <TabsPanel class="" value="b">
          <p>パネルB</p>
        </TabsPanel>
      </UiTabs>
    ));

    // Assert
    await expectSelection(view.container, "独自A");
    expect(view.container.querySelector(".list-extra")).not.toBeNull();
    expect(view.container.querySelector(".tab-extra")).not.toBeNull();
    expect(view.container.querySelector(".icon-extra")?.textContent).toBe("★");
    expect(view.container.querySelector(".panel-extra")?.textContent).toContain("パネルA");
    expect(view.container.querySelector(".indicator-extra")).not.toBeNull();

    // Act: クリックで切り替え
    click(tabByLabel(view.container, "独自B"));

    // Assert
    await expectSelection(view.container, "独自B");
    expect(view.container.textContent).toContain("パネルB");
  });

  test("Tabs の value / class をリアクティブに更新すると DOM と選択タブに反映される", async () => {
    // Arrange
    const [value, setValue] = createSignal<string | null>("general");
    const [extraClass, setExtraClass] = createSignal<string>("tabs-initial");
    const view = mount(() => (
      <Tabs tabs={items()} class={extraClass()} value={value()} ariaLabel="設定" />
    ));
    await expectSelection(view.container, "一般");
    expect(view.container.querySelector(".tabs-initial")).not.toBeNull();
    expect(view.container.textContent).toContain("一般の内容");

    // Act: 外部シグナルから value と class を更新する
    setValue("advanced");
    setExtraClass("tabs-updated");

    // Assert: 選択タブ・パネル・クラスが DOM に反映される
    await expectSelection(view.container, "詳細");
    await waitFor(() => {
      expect(view.container.querySelector(".tabs-updated")).not.toBeNull();
      expect(view.container.querySelector(".tabs-initial")).toBeNull();
    });
    expect(view.container.textContent).toContain("詳細の内容");
  });
});
