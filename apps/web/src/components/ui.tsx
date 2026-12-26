import type { JSX } from "@solidjs/web";
import { Portal } from "@solidjs/web";
import { Button as UiButton } from "@ui-sdk/solid/button";
import {
  Dialog,
  DialogClose,
  DialogTitle,
  DialogContent,
  DialogDescription,
} from "@ui-sdk/solid/dialog";
import { Show, onSettled, createSignal } from "solid-js";

import { ElementRef } from "../_element-ref.js";
import type { Tone } from "../_labels.js";

import styles from "./ui.module.css";

export { Button } from "./button.js";
export type { ButtonSize, ButtonProps, ButtonVariant } from "./button.js";
export { Input } from "./input.js";
export type { InputProps } from "./input.js";
export { Select } from "./select.js";
export type { SelectProps, SelectOption } from "./select.js";
export { Tabs } from "./tabs.js";
export type { TabItem, TabsProps } from "./tabs.js";

export type BannerTone = "info" | "success" | "warning" | "error";

export interface BadgeProps {
  readonly tone?: Tone | undefined;
  readonly children: JSX.Element;
}

/** 状態や分類を表す小さなラベルです。 */
export function Badge(props: BadgeProps): JSX.Element {
  return (
    <span class={[styles["badge"], styles[`badge-${props.tone ?? "neutral"}`]]}>
      {props.children}
    </span>
  );
}

export interface BannerProps {
  readonly tone: BannerTone;
  readonly children: JSX.Element;
  readonly onDismiss?: (() => void) | undefined;
}

/** 操作結果やエラーを伝えるインライン通知です。 */
export function Banner(props: BannerProps): JSX.Element {
  return (
    <div
      role={props.tone === "error" ? "alert" : "status"}
      class={[styles["banner"], styles[`banner-${props.tone}`]]}
    >
      <div class={styles["bannerContent"]}>{props.children}</div>
      <Show when={props.onDismiss}>
        <UiButton
          type="button"
          class={styles["bannerDismiss"]}
          onClick={() => props.onDismiss?.()}
          aria-label="通知を閉じる"
        >
          ×
        </UiButton>
      </Show>
    </div>
  );
}

export interface LoadingStateProps {
  readonly label?: string | undefined;
}

/** 読み込み中のスピナーとラベルを表示します。 */
export function LoadingState(props: LoadingStateProps): JSX.Element {
  return (
    <div role="status" class={styles["loading"]}>
      <span class={styles["spinner"]} aria-hidden="true" />
      <span>{props.label ?? "読み込み中…"}</span>
    </div>
  );
}

export interface EmptyStateProps {
  readonly title: string;
  readonly description: JSX.Element;
  readonly action?: JSX.Element | undefined;
}

/** データが存在しない場合の説明と次の操作を表示します。 */
export function EmptyState(props: EmptyStateProps): JSX.Element {
  return (
    <div class={styles["empty"]}>
      <div class={styles["emptyIcon"]} aria-hidden="true">
        ◇
      </div>
      <h3 class={styles["emptyTitle"]}>{props.title}</h3>
      <div class={styles["emptyDescription"]}>{props.description}</div>
      <Show when={props.action}>
        <div class={styles["emptyAction"]}>{props.action}</div>
      </Show>
    </div>
  );
}

export interface ErrorStateProps {
  readonly message: string;
  readonly onRetry?: (() => void) | undefined;
}

/** エラーメッセージと再試行ボタンを表示します。 */
export function ErrorState(props: ErrorStateProps): JSX.Element {
  return (
    <div role="alert" class={styles["errorState"]}>
      <p>{props.message}</p>
      <Show when={props.onRetry}>
        <UiButton type="button" class={styles["retryButton"]} onClick={() => props.onRetry?.()}>
          再試行
        </UiButton>
      </Show>
    </div>
  );
}

export interface ModalProps {
  readonly title: string;
  readonly onClose: () => void;
  readonly children: JSX.Element;
  readonly footer?: JSX.Element | undefined;
  readonly tone?: "default" | "danger" | undefined;
}

const FOCUSABLE_SELECTOR = [
  "button:not([disabled])",
  "[href]",
  "input:not([disabled])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  '[tabindex]:not([tabindex="-1"])',
].join(",");

function handleDialogKeydown(
  event: KeyboardEvent,
  dialog: HTMLDivElement | undefined,
  onClose: () => void,
): void {
  if (event.key === "Escape") {
    event.preventDefault();
    onClose();

    return;
  }
  if (event.key !== "Tab" || dialog === undefined) {
    return;
  }
  const items = [...dialog.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)];
  const first = items[0];
  const last = items.at(-1);
  if (first === undefined || last === undefined) {
    event.preventDefault();
    dialog.focus();

    return;
  }
  const active = document.activeElement;
  const outside = active === dialog || !dialog.contains(active);
  if (event.shiftKey) {
    if (active === first || outside) {
      event.preventDefault();
      last.focus();
    }
  } else if (active === last || outside) {
    event.preventDefault();
    first.focus();
  }
}

function isFocusableElement(element: Element | null): element is HTMLElement {
  return element !== null && "focus" in element && typeof element.focus === "function";
}

function modalClass(props: ModalProps): string {
  if (props.tone === "danger") {
    return `${styles["dialog"] ?? ""} ${styles["dialogDanger"] ?? ""}`;
  }

  return styles["dialog"] ?? "";
}

/** キーボード操作とフォーカス管理を備えたモーダルダイアログです。 */
export function Modal(props: ModalProps): JSX.Element {
  const dialog = new ElementRef<HTMLDivElement>();
  const backdrop = new ElementRef<HTMLDivElement>();
  const [closed, setClosed] = createSignal(false);

  const requestClose = (): void => {
    if (closed()) {
      return;
    }
    setClosed(true);
    props.onClose();
  };

  onSettled(() => {
    const previousFocus = document.activeElement;
    const backdropElement = backdrop.value;
    const inertElements: { element: Element; wasInert: boolean }[] = [];
    for (const child of Array.from(document.body.children)) {
      if (child !== backdropElement) {
        inertElements.push({
          element: child,
          wasInert: child.hasAttribute("inert"),
        });
        child.setAttribute("inert", "");
      }
    }
    const listener = (event: KeyboardEvent): void => {
      if (event.defaultPrevented) {
        return;
      }
      handleDialogKeydown(event, dialog.value, requestClose);
    };
    window.addEventListener("keydown", listener);
    dialog.value?.focus();
    return () => {
      window.removeEventListener("keydown", listener);
      for (const entry of inertElements) {
        if (!entry.wasInert) {
          entry.element.removeAttribute("inert");
        }
      }
      if (isFocusableElement(previousFocus)) {
        previousFocus.focus();
      }
    };
  });

  return (
    <Portal>
      <div
        ref={backdrop.assign}
        class={styles["backdrop"]}
        onClick={(event) => {
          if (event.target === event.currentTarget) {
            requestClose();
          }
        }}
      >
        <Dialog
          open={true}
          onOpenChange={(open) => {
            if (!open) {
              requestClose();
            }
          }}
        >
          <DialogContent
            ref={dialog.assign}
            class={modalClass(props)}
            inline
            initialFocus="content"
          >
            <header class={styles["dialogHeader"]}>
              <DialogTitle class={styles["dialogTitle"]}>{props.title}</DialogTitle>
              <DialogClose class={styles["dialogClose"]} aria-label="閉じる">
                ×
              </DialogClose>
            </header>
            <DialogDescription
              class={styles["dialogBody"]}
              render={(descriptionProps) => <div {...descriptionProps} />}
            >
              {props.children}
            </DialogDescription>
            <footer class={styles["dialogFooter"]}>{props.footer}</footer>
          </DialogContent>
        </Dialog>
      </div>
    </Portal>
  );
}
