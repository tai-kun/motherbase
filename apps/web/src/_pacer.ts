// oxlint-disable typescript/no-unsafe-function-type, typescript/no-unsafe-type-assertion -- Thin compatibility adapter around @tanstack/pacer for Solid 2 signal bridging
import type { DebouncerOptions } from "@tanstack/solid-pacer/debouncer";
import { onCleanup, createEffect, createSignal } from "solid-js";

import { Debouncer } from "../../../node_modules/.pnpm/node_modules/@tanstack/pacer/dist/debouncer.js";
// @tanstack/solid-pacer 0.25.0 imports solid-store 0.11.x (solid-js/web) and uses Solid 1 lifecycle APIs.
import type { AnyFunction } from "../../../node_modules/.pnpm/node_modules/@tanstack/pacer/dist/types.js";

export type { DebouncerOptions };
export type DebouncedFunction<TFn extends AnyFunction> = (...args: Parameters<TFn>) => void;

/** Create a Solid-owned debouncer backed by @tanstack/pacer. */
export function createDebouncer<TFn extends AnyFunction>(
  fn: TFn,
  options: DebouncerOptions<TFn>,
): Debouncer<TFn> {
  const debouncer = new Debouncer(fn, options);
  onCleanup(() => {
    debouncer.cancel();
  });

  return debouncer;
}

/** Create a debounced signal backed by @tanstack/pacer. */
export function createDebouncedSignal<T>(
  initialValue: T,
  options: DebouncerOptions<(value: T) => void>,
): readonly [() => T, (value: T) => void, Debouncer<(value: T) => void>] {
  const [value, setValue] = createSignal<T>(initialValue as Exclude<T, Function>, {
    ownedWrite: true,
  });
  const debouncer = createDebouncer((next: T) => {
    setValue(() => next);
  }, options);

  return [value, debouncer.maybeExecute, debouncer];
}

/** Create a debounced value that tracks a reactive input. */
export function createDebouncedValue<T>(
  source: () => T,
  options: DebouncerOptions<(value: T) => void>,
): readonly [() => T, Debouncer<(value: T) => void>] {
  const [debounced, setDebounced, debouncer] = createDebouncedSignal(source(), options);
  createEffect(
    () => source(),
    (next) => {
      setDebounced(next);
    },
  );

  return [debounced, debouncer];
}
