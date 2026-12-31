import type { JSX } from "@solidjs/web";
import { rowSortingFeature, createSortedRowModel } from "@tanstack/table-core";
import { For, Show, createRoot, createSignal } from "solid-js";
import { test, expect, describe } from "vite-plus/test";

import {
  flexRender,
  renderCell,
  createTable,
  renderHeader,
  tableFeatures,
  createColumnHelper,
} from "../src/_table-core.js";
import { flushAsync } from "./_dom.js";
import { mount } from "./_render.js";

interface Person {
  readonly name: string;
  readonly age: number;
}

const features = tableFeatures({
  sortedRowModel: createSortedRowModel(),
  rowSortingFeature,
});

const helper = createColumnHelper<typeof features, Person>();

function boldTemplate(props: { label: string }): JSX.Element {
  return <b>{props.label}</b>;
}

function textOf(rendered: JSX.Element): string {
  if (typeof rendered === "string") {
    return rendered;
  }
  if (rendered !== null && typeof rendered === "object" && "textContent" in rendered) {
    return String(rendered.textContent);
  }

  return "";
}

function createTestTable(): ReturnType<typeof createTable<typeof features, Person>> {
  return createTable({
    data: [
      {
        age: 30,
        name: "alice",
      },
      {
        age: 20,
        name: "bob",
      },
      {
        age: 40,
        name: "carol",
      },
    ],
    columns: helper.columns([helper.accessor("age", { header: "年齢" })]),
    features,
  });
}

void describe("Stage 7 カバレッジ: _table-core（flexRender / 仮想 atom / 再構築）", () => {
  test("flexRender は関数・文字列・要素・null をそれぞれ描画する", () => {
    createRoot((dispose) => {
      try {
        // Assert: 関数は props を渡して呼ぶ
        expect(textOf(flexRender(boldTemplate, { label: "x" }))).toBe("x");
        // 文字列・要素はそのまま返す
        expect(flexRender("text", {})).toBe("text");
        const element = <i>el</i>;
        expect(flexRender(element, {})).toBe(element);
        // undefined / null は null
        expect(flexRender(undefined, {})).toBeNull();
        expect(flexRender(null, {})).toBeNull();
      } finally {
        dispose();
      }
    });
  });

  test("renderHeader / renderCell は columnDef の header / cell テンプレートを描画する", () => {
    // Arrange
    const view = mount(() => {
      const table = createTable({
        data: [
          {
            age: 30,
            name: "alice",
          },
          {
            age: 20,
            name: "bob",
          },
        ],
        columns: helper.columns([
          helper.accessor("name", {
            cell: (info) => info.getValue(),
            header: "名前",
          }),
          helper.accessor("age", { cell: (info) => <span>{info.getValue()}</span> }),
        ]),
        features,
      });

      return (
        <table>
          <thead>
            <For each={table.getHeaderGroups()}>
              {(group) => (
                <tr>
                  <For each={group.headers}>{(header) => <th>{renderHeader(header)}</th>}</For>
                </tr>
              )}
            </For>
          </thead>
          <tbody>
            <For each={table.getRowModel().rows}>
              {(row) => (
                <tr>
                  <For each={row.getAllCells()}>{(cell) => <td>{renderCell(cell)}</td>}</For>
                </tr>
              )}
            </For>
          </tbody>
        </table>
      );
    });

    // Assert: header 文字列と省略時（列 id へのフォールバック）の両方が描画される
    const headers = [...view.container.querySelectorAll("th")].map(
      (element) => element.textContent ?? "",
    );
    expect(headers).toEqual(["名前", "age"]);
    const firstRow = view.container.querySelectorAll("tbody tr")[0]!;
    expect(firstRow.textContent).toContain("alice");
    expect(firstRow.querySelector("span")?.textContent).toBe("30");
  });

  test("data 変更でテーブルが再構築され、行とセルが更新される", async () => {
    // Arrange
    const [people, setPeople] = createSignal<Person[]>([
      {
        age: 30,
        name: "alice",
      },
      {
        age: 20,
        name: "bob",
      },
    ]);
    const view = mount(() => {
      const table = createTable({
        features,
        get data() {
          return people();
        },
        columns: helper.columns([helper.accessor("name", { header: "名前" })]),
      });

      return (
        <ul>
          <For each={table.getRowModel().rows}>{(row) => <li>{row.original.name}</li>}</For>
        </ul>
      );
    });

    // Assert: 初期データ
    expect([...view.container.querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "alice",
      "bob",
    ]);

    // Act: data を差し替える → snapshot 更新とテーブル再構築
    setPeople([
      {
        age: 40,
        name: "carol",
      },
    ]);
    await flushAsync();

    // Assert
    expect([...view.container.querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "carol",
    ]);
  });

  test("sort state の変更で行ソート経路が働く", async () => {
    // Arrange
    let table!: ReturnType<typeof createTestTable>;
    const view = mount(() => {
      table = createTestTable();

      return (
        <ul>
          <For each={table.getSortedRowModel().rows}>{(row) => <li>{row.original.name}</li>}</For>
        </ul>
      );
    });

    // Assert: 初期は元の順序
    expect([...view.container.querySelectorAll("li")].map((li) => li.textContent)).toEqual([
      "alice",
      "bob",
      "carol",
    ]);

    // Act: 降順ソートを適用する
    table.setSorting([
      {
        id: "age",
        desc: true,
      },
    ]);
    await flushAsync();

    // Assert: ソート状態が行モデルに反映される（オプション不変でも状態経路が働く）
    expect(table.getSortedRowModel().rows.map((row) => row.original.name)).toEqual([
      "carol",
      "alice",
      "bob",
    ]);
  });

  test("Proxy 経由で function は呼び出し可能で、非関数プロパティーも読める", async () => {
    // Arrange
    const view = mount(() => {
      const table = createTable({
        data: [
          {
            age: 30,
            name: "alice",
          },
        ],
        columns: helper.columns([helper.accessor("name", { header: "名前" })]),
        features,
      });
      const rows = table.getRowModel().rows;

      return (
        <Show
          when={
            typeof table.getRowModel === "function" &&
            table.getAllColumns().length === 1 &&
            table.options.data.length === 1 &&
            rows.length === 1
          }
        >
          <p>ready</p>
        </Show>
      );
    });
    await flushAsync();

    // Assert: function プロパティーは bind 済みで呼べる / 非 function もそのまま読める
    expect(view.container.textContent).toContain("ready");
  });
});
