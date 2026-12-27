import type { Virtualizer as VirtualizerType } from "@tanstack/solid-virtual";
import { onSettled, createEffect, createSignal } from "solid-js";

// @tanstack/solid-virtual 3.14.4 imports solid-js/store and createComputed, which are Solid 1 APIs.
import type {
  Key,
  Rect,
  VirtualItem,
  VirtualizerOptions,
} from "../../../node_modules/.pnpm/node_modules/@tanstack/virtual-core/dist/esm/index.js";
import {
  Virtualizer,
  elementScroll,
  measureElement,
  observeElementRect,
  observeElementOffset,
} from "../../../node_modules/.pnpm/node_modules/@tanstack/virtual-core/dist/esm/index.js";

export { measureElement, observeElementRect };
export type { Key, Rect, VirtualItem };

export interface CreateVirtualizerOptions<
  TScrollElement extends Element,
  TItemElement extends Element,
  TKey extends Key = Key,
> {
  readonly count: number;
  readonly getScrollElement: () => TScrollElement | null;
  readonly estimateSize: (index: number) => number;
  readonly overscan?: number;
  readonly getItemKey?: (index: number) => TKey;
  readonly observeElementRect?: VirtualizerOptions<
    TScrollElement,
    TItemElement,
    TKey
  >["observeElementRect"];
  readonly observeElementOffset?: VirtualizerOptions<
    TScrollElement,
    TItemElement,
    TKey
  >["observeElementOffset"];
  readonly scrollToFn?: VirtualizerOptions<TScrollElement, TItemElement, TKey>["scrollToFn"];
  readonly measureElement?: VirtualizerOptions<
    TScrollElement,
    TItemElement,
    TKey
  >["measureElement"];
  readonly initialRect?: Rect;
  readonly initialOffset?: number;
  readonly gap?: number;
  readonly paddingStart?: number;
  readonly paddingEnd?: number;
  readonly enabled?: boolean;
  readonly onChange?: (
    instance: Virtualizer<TScrollElement, TItemElement, TKey>,
    sync: boolean,
  ) => void;
}

export interface SolidVirtualizer<
  TScrollElement extends Element,
  TItemElement extends Element,
  TKey extends Key = Key,
> {
  readonly getVirtualItems: () => VirtualItem<TKey>[];
  readonly getTotalSize: () => number;
  readonly measureElement: (node: TItemElement | null) => void;
  readonly virtualizer: VirtualizerType<TScrollElement, TItemElement, TKey>;
}

/** Create a Solid-reactive virtualizer backed by @tanstack/virtual-core. */
export function createVirtualizer<
  TScrollElement extends Element,
  TItemElement extends Element,
  TKey extends Key = Key,
>(
  options: CreateVirtualizerOptions<TScrollElement, TItemElement, TKey>,
): SolidVirtualizer<TScrollElement, TItemElement, TKey> {
  const resolveOptions = (
    onChange: (instance: Virtualizer<TScrollElement, TItemElement, TKey>, sync: boolean) => void,
  ): VirtualizerOptions<TScrollElement, TItemElement, TKey> => {
    const resolved: VirtualizerOptions<TScrollElement, TItemElement, TKey> = {
      count: options.count,
      estimateSize: options.estimateSize,
      getScrollElement: options.getScrollElement,
      observeElementOffset: options.observeElementOffset ?? observeElementOffset,
      observeElementRect: options.observeElementRect ?? observeElementRect,
      scrollToFn: options.scrollToFn ?? elementScroll,
      measureElement: options.measureElement ?? measureElement,
      onChange: (instance, sync) => {
        onChange(instance, sync);
        options.onChange?.(instance, sync);
      },
      ...(options.overscan === undefined ? null : { overscan: options.overscan }),
      ...(options.getItemKey === undefined ? null : { getItemKey: options.getItemKey }),
      ...(options.initialRect === undefined ? null : { initialRect: options.initialRect }),
      ...(options.initialOffset === undefined ? null : { initialOffset: options.initialOffset }),
      ...(options.gap === undefined ? null : { gap: options.gap }),
      ...(options.paddingStart === undefined ? null : { paddingStart: options.paddingStart }),
      ...(options.paddingEnd === undefined ? null : { paddingEnd: options.paddingEnd }),
      ...(options.enabled === undefined ? null : { enabled: options.enabled }),
    };

    return resolved;
  };

  const [items, setItems] = createSignal<VirtualItem<TKey>[]>([], {
    equals: false,
    ownedWrite: true,
  });
  const [totalSize, setTotalSize] = createSignal(0, { ownedWrite: true });
  const updateSignals = (instance: Virtualizer<TScrollElement, TItemElement, TKey>): void => {
    setItems(instance.getVirtualItems());
    setTotalSize(instance.getTotalSize());
  };
  const initialOptions = resolveOptions(() => undefined);
  const instance = new Virtualizer(initialOptions);
  const sync = (): void => {
    updateSignals(instance);
  };
  updateSignals(instance);

  onSettled(() => {
    const cleanup = instance._didMount();
    instance._willUpdate();
    sync();

    return () => {
      cleanup();
    };
  });

  createEffect(
    () =>
      resolveOptions((current, syncFlag) => {
        updateSignals(current);
        options.onChange?.(current, syncFlag);
      }),
    (next) => {
      instance.setOptions(next);
      instance._willUpdate();
      sync();
    },
  );

  return {
    virtualizer: instance,
    getTotalSize: () => totalSize(),
    measureElement: (node) => {
      instance.measureElement(node);
    },
    getVirtualItems: () => items(),
  };
}
