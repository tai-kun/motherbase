import type { JSX } from "@solidjs/web";
import { Button as UiButton } from "@ui-sdk/solid/button";
import { omit } from "solid-js";

import styles from "./button.module.css";

export type ButtonVariant = "secondary" | "primary" | "danger" | "ghost" | "plain";
export type ButtonSize = "medium" | "small";

type UiButtonProps = Parameters<typeof UiButton>[0];

export type ButtonProps = Omit<UiButtonProps, "class" | "children"> & {
  readonly size?: ButtonSize | undefined;
  readonly class?: string | undefined;
  readonly variant?: ButtonVariant | undefined;
  readonly children?: JSX.Element;
};

function buttonClass(props: ButtonProps): string {
  if (props.variant === "plain") {
    return props.class ?? "";
  }
  const classes = [styles["button"]];
  if (props.variant !== undefined && props.variant !== "secondary") {
    classes.push(styles[props.variant]);
  }
  if (props.size === "small") {
    classes.push(styles["small"]);
  }
  if (props.class !== undefined) {
    classes.push(props.class);
  }

  return classes.filter((entry) => entry !== "").join(" ");
}

/** Spectrum 2 トークンでテーマ付けした ui-sdk Button です。 */
export function Button(props: ButtonProps): JSX.Element {
  const rest = omit(props, "variant", "size", "class", "children");

  return (
    <UiButton {...rest} class={buttonClass(props)}>
      {props.children}
    </UiButton>
  );
}
