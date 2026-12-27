// oxlint-disable quality/no-chained-type-assertions, quality/no-reflect-get, quality/no-unsafe-dictionary-type, quality/no-unknown-returns, typescript/no-unsafe-type-assertion -- Thin compatibility adapter around @tanstack/table-core dynamic table options for Solid 2
import type { JSX } from "@solidjs/web";
import type { Atom, ReadonlyAtom } from "@tanstack/solid-store";
import type {
  Cell,
  Table,
  Header,
  RowData,
  CellData,
  ColumnDef,
  TableOptions,
  TableFeatures,
} from "@tanstack/table-core";
import { tableFeatures, constructTable, createColumnHelper } from "@tanstack/table-core";
// @tanstack/solid-table 9.3.8 imports the removed solid-js/web subpath; Solid 2 exposes these helpers from @solidjs/web instead.
import type { TableAtomOptions, TableReactivityBindings } from "@tanstack/table-core/reactivity";
import { deep, untrack, createMemo } from "solid-js";

export { tableFeatures, createColumnHelper };
export type { Cell, Table, Header, RowData, CellData, ColumnDef, TableOptions, TableFeatures };

type ObserverLike<T> = ((value: T) => void) | { next?: ((value: T) => void) | undefined };

function resolveObserver<T>(observer: ObserverLike<T>): (value: T) => void {
  return typeof observer === "function" ? observer : (value) => observer.next?.(value);
}

function createPlainWritableAtom<T>(
  initialValue: T,
  options: TableAtomOptions<T> | undefined,
): Atom<T> {
  const compare = options?.compare ?? Object.is;
  const listeners = new Set<(value: T) => void>();
  let current = initialValue;
  const atom = {
    get: () => current,
    set: (valueOrUpdater: T | ((previous: T) => T)): void => {
      const next =
        typeof valueOrUpdater === "function"
          ? (valueOrUpdater as (previous: T) => T)(current)
          : valueOrUpdater;
      if (compare(current, next)) {
        return;
      }
      current = next;
      for (const listener of Array.from(listeners)) {
        listener(next);
      }
    },
    subscribe: (observer: ObserverLike<T>) => {
      const listener = resolveObserver(observer);
      listeners.add(listener);

      return {
        unsubscribe: () => {
          listeners.delete(listener);
        },
      };
    },
  };

  return atom;
}

function createPlainReadonlyAtom<T>(
  fn: () => T,
  options: TableAtomOptions<T> | undefined,
): ReadonlyAtom<T> {
  const compare = options?.compare ?? Object.is;
  let current: T;
  let hasCurrent = false;
  const listeners = new Set<(value: T) => void>();
  const read = (): T => {
    const next = fn();
    if (!hasCurrent || !compare(current, next)) {
      current = next;
      hasCurrent = true;
    }

    return current;
  };

  return {
    get: read,
    subscribe: (observer: ObserverLike<T>) => {
      const listener = resolveObserver(observer);
      listeners.add(listener);

      return {
        unsubscribe: () => {
          listeners.delete(listener);
        },
      };
    },
  };
}

function createPlainReactivity(): TableReactivityBindings {
  return {
    batch: (fn) => {
      fn();
    },
    unmount: () => undefined,
    untrack: (fn) => untrack(fn),
    schedule: (fn) => {
      queueMicrotask(fn);
    },
    addSubscription: () => undefined,
    wrapExternalAtoms: false,
    createOptionsStore: true,
    createReadonlyAtom: <T>(fn: () => T, options?: TableAtomOptions<T>): ReadonlyAtom<T> =>
      createPlainReadonlyAtom(fn, options),
    createWritableAtom: <T>(initialValue: T, options?: TableAtomOptions<T>): Atom<T> =>
      createPlainWritableAtom(initialValue, options),
  };
}

interface TableInstance<TFeatures extends TableFeatures, TData extends RowData> {
  readonly dispose: () => void;
  readonly table: Table<TFeatures, TData>;
}

function buildTableInstance<TFeatures extends TableFeatures, TData extends RowData>(
  snapshot: Record<string, unknown>,
): TableInstance<TFeatures, TData> {
  const features = {
    coreReactivityFeature: createPlainReactivity(),
    ...(snapshot["features"] as Record<string, unknown> | undefined),
  };
  const table = constructTable({
    ...snapshot,
    features,
  } as never) as unknown as Table<TFeatures, TData>;

  return {
    table,
    dispose: () => undefined,
  };
}

/** Create a Solid-reactive TanStack Table model backed by @tanstack/table-core. */
export function createTable<TFeatures extends TableFeatures, TData extends RowData>(
  tableOptions: TableOptions<TFeatures, TData>,
): Table<TFeatures, TData> {
  const optionKeys = Object.keys(tableOptions);
  let current: TableInstance<TFeatures, TData> | undefined;
  const trackedValues = createMemo(
    () => {
      // Solid store proxies keep a stable identity across in-place reconciliation,
      // so deep() both subscribes to record changes and hands the table a snapshot.
      const values = optionKeys.map((key) =>
        deep((tableOptions as unknown as Record<string, unknown>)[key]),
      );
      const snapshot: Record<string, unknown> = {};
      for (const [index, key] of optionKeys.entries()) {
        snapshot[key] = values[index];
      }
      const next = buildTableInstance<TFeatures, TData>(snapshot);
      current?.dispose();
      current = next;

      return values;
    },
    { equals: false },
  );

  return new Proxy({} as Table<TFeatures, TData>, {
    get(_target, property) {
      trackedValues();
      const instance = current;
      if (instance === undefined) {
        throw new Error("Table instance is not initialized.");
      }
      const value = Reflect.get(instance.table, property, instance.table);
      if (typeof value === "function") {
        return (value as (...args: unknown[]) => unknown).bind(instance.table);
      }

      return value;
    },
  });
}

/** Render a table header, cell, or footer template. */
export function flexRender<TProps>(
  template: ((props: TProps) => JSX.Element) | JSX.Element | string | undefined,
  props: TProps,
): JSX.Element {
  if (template === undefined || template === null) {
    return null;
  }
  if (typeof template === "function") {
    return template(props);
  }

  return template;
}

/** Render a table model header. */
export function renderHeader<TFeatures extends TableFeatures, TData extends RowData>(
  header: Header<TFeatures, TData, unknown>,
): JSX.Element {
  return flexRender(header.column.columnDef.header, header.getContext());
}

/** Render a table model cell. */
export function renderCell<TFeatures extends TableFeatures, TData extends RowData>(
  cell: Cell<TFeatures, TData, CellData>,
): JSX.Element {
  return flexRender(cell.column.columnDef.cell, cell.getContext());
}
