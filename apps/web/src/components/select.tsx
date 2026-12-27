import type { JSX } from "@solidjs/web";
import { Label } from "@ui-sdk/solid/label";
import { For, createUniqueId } from "solid-js";

import styles from "./select.module.css";

export interface SelectOption {
  readonly value: string;
  readonly label: string;
  readonly disabled?: boolean;
}

export interface SelectProps {
  readonly id?: string;
  readonly name?: string;
  readonly label?: JSX.Element | undefined;
  readonly options: readonly SelectOption[];
  readonly value?: string | null;
  readonly defaultValue?: string | null;
  readonly onValueChange?: ((value: string) => void) | undefined;
  readonly placeholder?: string;
  readonly disabled?: boolean;
  readonly required?: boolean;
  readonly class?: string | undefined;
  readonly fieldClass?: string | undefined;
  readonly "aria-label"?: string;
  readonly "aria-labelledby"?: string;
}

function joinClass(base: string, extra: string | undefined): string {
  return extra === undefined || extra === "" ? base : `${base} ${extra}`;
}

/** Spectrum 2 トークンでテーマ付けしたネイティブ select です。 */
export function Select(props: SelectProps): JSX.Element {
  const generatedId = createUniqueId();
  const selectId = (): string => props.id ?? generatedId;
  const fieldClass = (): string => joinClass(styles["field"] ?? "", props.fieldClass);
  const selectClass = (): string => joinClass(styles["select"] ?? "", props.class);

  return (
    <div class={fieldClass()}>
      {props.label !== undefined ? (
        <Label for={selectId()} class={styles["fieldLabel"] ?? ""}>
          {props.label}
        </Label>
      ) : null}
      <select
        id={selectId()}
        name={props.name}
        class={selectClass()}
        value={props.value ?? props.defaultValue ?? ""}
        disabled={props.disabled === true}
        required={props.required === true}
        onChange={(event) => {
          props.onValueChange?.(event.currentTarget.value);
        }}
        aria-label={props["aria-label"]}
        aria-labelledby={props["aria-labelledby"]}
      >
        <For each={props.options}>
          {(option) => (
            <option value={option.value} disabled={option.disabled === true}>
              {option.label}
            </option>
          )}
        </For>
      </select>
    </div>
  );
}

export type { SelectOption as Option };
