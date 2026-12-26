import type { JSX } from "@solidjs/web";
import {
  Tabs as UiTabs,
  TabsTab as UiTabsTab,
  TabsList as UiTabsList,
  TabsPanel as UiTabsPanel,
  TabsTabIcon as UiTabsTabIcon,
  TabsIndicator as UiTabsIndicator,
} from "@ui-sdk/solid/tabs";
import type { TabsOrientation } from "@ui-sdk/solid/tabs";
import { For, omit } from "solid-js";

import styles from "./tabs.module.css";

export interface TabItem {
  readonly id: string;
  readonly label: JSX.Element;
  readonly content: JSX.Element;
  readonly disabled?: boolean;
}

export interface TabsProps {
  readonly ariaLabel?: string;
  readonly tabs: readonly TabItem[];
  readonly defaultValue?: string | null;
  readonly value?: string | null;
  readonly onValueChange?: ((value: string | null) => void) | undefined;
  readonly orientation?: TabsOrientation;
  readonly activation?: "automatic" | "manual";
  readonly loop?: boolean;
  readonly hiddenUntilFound?: boolean;
  readonly class?: string | undefined;
}

export type TabsListProps = Omit<Parameters<typeof UiTabsList>[0], "class"> & {
  readonly class?: string | undefined;
};
export type TabsTabProps = Omit<Parameters<typeof UiTabsTab>[0], "class"> & {
  readonly class?: string | undefined;
};
export type TabsPanelProps = Omit<Parameters<typeof UiTabsPanel>[0], "class"> & {
  readonly class?: string | undefined;
};
export type TabsIndicatorProps = Omit<Parameters<typeof UiTabsIndicator>[0], "class"> & {
  readonly class?: string | undefined;
};
export type TabsTabIconProps = Omit<Parameters<typeof UiTabsTabIcon>[0], "class"> & {
  readonly class?: string | undefined;
};

function joinClass(base: string, extra: string | undefined): string {
  return extra === undefined || extra === "" ? base : `${base} ${extra}`;
}

/** Spectrum 2 トークンでテーマ付けした ui-sdk Tabs です。 */
export function Tabs(props: TabsProps): JSX.Element {
  const selectedDefault = (): string | null => props.defaultValue ?? props.tabs[0]?.id ?? null;
  const options = () => ({
    ...(props.value !== undefined ? { value: props.value } : null),
    defaultValue: selectedDefault(),
    ...(props.onValueChange !== undefined
      ? { onValueChange: (value: string | null) => props.onValueChange?.(value) }
      : null),
    ...(props.orientation !== undefined ? { orientation: props.orientation } : null),
    ...(props.activation !== undefined ? { activation: props.activation } : null),
    ...(props.loop !== undefined ? { loop: props.loop } : null),
    ...(props.hiddenUntilFound !== undefined ? { hiddenUntilFound: props.hiddenUntilFound } : null),
    class: joinClass(styles["tabs"] ?? "", props.class),
  });

  return (
    <UiTabs {...options()}>
      <UiTabsList class={styles["list"] ?? ""} aria-label={props.ariaLabel}>
        <For each={props.tabs}>
          {(tab) => (
            <UiTabsTab class={styles["tab"] ?? ""} value={tab.id} disabled={tab.disabled === true}>
              {tab.label}
            </UiTabsTab>
          )}
        </For>
      </UiTabsList>
      <For each={props.tabs}>
        {(tab) => (
          <UiTabsPanel class={styles["panel"] ?? ""} value={tab.id}>
            {tab.content}
          </UiTabsPanel>
        )}
      </For>
    </UiTabs>
  );
}

export function TabsList(props: TabsListProps): JSX.Element {
  const rest = omit(props, "class");

  return <UiTabsList {...rest} class={joinClass(styles["list"] ?? "", props.class)} />;
}

export function TabsTab(props: TabsTabProps): JSX.Element {
  const rest = omit(props, "class");

  return <UiTabsTab {...rest} class={joinClass(styles["tab"] ?? "", props.class)} />;
}

export function TabsPanel(props: TabsPanelProps): JSX.Element {
  const rest = omit(props, "class");

  return <UiTabsPanel {...rest} class={joinClass(styles["panel"] ?? "", props.class)} />;
}

export function TabsIndicator(props: TabsIndicatorProps): JSX.Element {
  const rest = omit(props, "class");

  return <UiTabsIndicator {...rest} class={joinClass(styles["indicator"] ?? "", props.class)} />;
}

export function TabsTabIcon(props: TabsTabIconProps): JSX.Element {
  const rest = omit(props, "class");

  return <UiTabsTabIcon {...rest} class={props.class ?? ""} />;
}

export { createTabsController } from "@ui-sdk/solid/tabs";
export type { TabsController, TabsOrientation, TabsValueChangeReason } from "@ui-sdk/solid/tabs";
