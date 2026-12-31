import type { JSX } from "@solidjs/web";
import type { RowData, ColumnDef } from "@tanstack/table-core";
import { For } from "solid-js";

import {
  renderCell,
  createTable,
  renderHeader,
  tableFeatures,
  createColumnHelper,
} from "../_table.js";

import shared from "./page.module.css";

export { tableFeatures, createColumnHelper };
export type { ColumnDef };

const dataTableFeatures = tableFeatures({});

export type DataTableColumn<TData extends RowData> = ColumnDef<
  typeof dataTableFeatures,
  TData,
  unknown
>;

export interface DataTableProps<TData extends RowData> {
  readonly caption: string;
  readonly columns: readonly DataTableColumn<TData>[];
  readonly data: readonly TData[];
  readonly tableClass?: string | undefined;
  readonly getRowClass?: ((row: TData) => string | undefined) | undefined;
  readonly getRowSelected?: ((row: TData) => "true" | "false" | undefined) | undefined;
  readonly onRowClick?: ((row: TData) => void) | undefined;
  readonly getCellClass?: ((columnId: string, row: TData) => string | undefined) | undefined;
  readonly getCellTitle?: ((columnId: string, row: TData) => string | undefined) | undefined;
}

/** Shared table owner that renders TanStack Table data with existing markup and classes. */
export function DataTable<TData extends RowData>(props: DataTableProps<TData>): JSX.Element {
  const table = createTable({
    features: dataTableFeatures,
    get columns() {
      return props.columns;
    },
    get data() {
      return props.data;
    },
  });

  return (
    <div class={shared["tableWrap"]}>
      <table
        role={props.getRowSelected !== undefined ? "grid" : undefined}
        class={props.tableClass ?? shared["table"]}
      >
        <caption class={shared["srOnly"]}>{props.caption}</caption>
        <thead>
          <For each={table.getHeaderGroups()}>
            {(headerGroup) => (
              <tr>
                <For each={headerGroup.headers}>
                  {(header) => <th scope="col">{renderHeader(header)}</th>}
                </For>
              </tr>
            )}
          </For>
        </thead>
        <tbody>
          <For each={table.getRowModel().rows}>
            {(row) => (
              <tr
                class={props.getRowClass?.(row.original)}
                onClick={
                  props.onRowClick === undefined
                    ? undefined
                    : () => {
                        props.onRowClick?.(row.original);
                      }
                }
                aria-selected={props.getRowSelected?.(row.original)}
              >
                <For each={row.getAllCells()}>
                  {(cell) => (
                    <td
                      class={props.getCellClass?.(cell.column.id, cell.row.original)}
                      title={props.getCellTitle?.(cell.column.id, cell.row.original)}
                    >
                      {renderCell(cell)}
                    </td>
                  )}
                </For>
              </tr>
            )}
          </For>
        </tbody>
      </table>
    </div>
  );
}
