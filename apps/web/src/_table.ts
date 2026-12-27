import type { JSX } from "@solidjs/web";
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
import { tableFeatures, createColumnHelper } from "@tanstack/table-core";

import {
  flexRender as flexRenderAdapter,
  renderCell as renderCellAdapter,
  createTable as createTableAdapter,
  renderHeader as renderHeaderAdapter,
} from "./_table-core.js";

export { tableFeatures, createColumnHelper };
export { type DataTableProps, type DataTableColumn, DataTable } from "./components/data-table.js";
export type { Cell, Table, Header, RowData, CellData, ColumnDef, TableOptions, TableFeatures };

/** Create a Solid-reactive TanStack Table model backed by @tanstack/table-core. */
export function createTable<TFeatures extends TableFeatures, TData extends RowData>(
  tableOptions: TableOptions<TFeatures, TData>,
): Table<TFeatures, TData> {
  return createTableAdapter(tableOptions);
}

/** Render a table header, cell, or footer template. */
export function flexRender<TProps>(
  template: ((props: TProps) => JSX.Element) | JSX.Element | string | undefined,
  props: TProps,
): JSX.Element {
  return flexRenderAdapter(template, props);
}

/** Render a table model header. */
export function renderHeader<TFeatures extends TableFeatures, TData extends RowData>(
  header: Header<TFeatures, TData, unknown>,
): JSX.Element {
  return renderHeaderAdapter(header);
}

/** Render a table model cell. */
export function renderCell<TFeatures extends TableFeatures, TData extends RowData>(
  cell: Cell<TFeatures, TData, CellData>,
): JSX.Element {
  return renderCellAdapter(cell);
}
