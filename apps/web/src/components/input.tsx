import type { JSX } from "@solidjs/web";
import { Input as UiInput } from "@ui-sdk/solid/input";
import { omit, Show, createUniqueId } from "solid-js";

import styles from "./input.module.css";

type UiInputProps = Parameters<typeof UiInput>[0];

export type InputProps = Omit<UiInputProps, "class" | "id" | "onValueChange"> & {
  readonly id?: string | undefined;
  readonly class?: string | undefined;
  readonly label?: JSX.Element | undefined;
  readonly fieldClass?: string | undefined;
  readonly onValueChange?: ((value: string) => void) | undefined;
};

/** Spectrum 2 トークンでテーマ付けした ui-sdk Input です。 */
export function Input(props: InputProps): JSX.Element {
  const generatedId = createUniqueId();
  const inputId = (): string => props.id ?? generatedId;
  const rest = omit(props, "id", "label", "class", "fieldClass", "onValueChange");
  const fieldClass = (): string =>
    props.fieldClass === undefined
      ? (styles["field"] ?? "")
      : `${styles["field"] ?? ""} ${props.fieldClass}`;
  const inputClass = (): string =>
    props.class === undefined ? (styles["input"] ?? "") : `${styles["input"] ?? ""} ${props.class}`;

  return (
    <div class={fieldClass()}>
      <Show when={props.label !== undefined}>
        <label for={inputId()} class={styles["fieldLabel"]}>
          {props.label}
        </label>
      </Show>
      <UiInput
        {...rest}
        id={inputId()}
        class={inputClass()}
        onValueChange={(value) => props.onValueChange?.(value)}
      />
    </div>
  );
}
