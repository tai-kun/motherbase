import { create } from "@bufbuild/protobuf";
import { EditorView } from "@codemirror/view";
import {
  HostMetricsSchema,
  DatabaseInfoSchema,
  SecretMetadataSchema,
  GetConfigResponseSchema,
  SetSecretResponseSchema,
  ListTablesResponseSchema,
  ListBucketsResponseSchema,
  ListObjectsResponseSchema,
  ListSecretsResponseSchema,
  ListDatabasesResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import type { SecretMetadata } from "@motherbase/api";
import { flush, createStore, createSignal } from "solid-js";
import { vi, test, expect, describe } from "vite-plus/test";

import { DataTable, tableFeatures, createColumnHelper } from "../src/components/data-table.js";
import { OverviewPage } from "../src/screens/overview-page.js";
import { S3Page } from "../src/screens/s3-page.js";
import { SecretsPage } from "../src/screens/secrets-page.js";
import { SqlitePage } from "../src/screens/sqlite-page.js";
import { click, waitFor, findButton, submitForm, setFieldValue, inputBySelector } from "./_dom.js";
import {
  fakeTable,
  fakeBucket,
  fakeObject,
  fakeDatabase,
  createFakeClients,
} from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";
import { mount } from "./_render.js";

interface Row {
  readonly name: string;
}

const features = tableFeatures({});
const columnHelper = createColumnHelper<typeof features, Row>();

function tableRows(root: ParentNode): string[] {
  return [...root.querySelectorAll("tbody tr")].map((row) => row.textContent?.trim() ?? "");
}

function secretMetadata(name: string, generation: number, previous = 0): SecretMetadata {
  return create(SecretMetadataSchema, {
    name,
    updatedAt: "2026-01-02T03:04:05Z",
    generation,
    activeVersion: generation,
    previousVersion: previous,
  });
}

function sqliteDatabase(name: string) {
  return create(DatabaseInfoSchema, {
    name,
    path: `/data/${name}.db`,
    sizeBytes: 2048n,
    updatedAt: "2026-01-02T03:04:05Z",
  });
}

function metricsResponse() {
  return create(GetHostMetricsResponseSchema, {
    metrics: create(HostMetricsSchema, {
      load1: 0.5,
      load5: 0.4,
      load15: 0.3,
      cpuCount: 8,
      hostname: "node-1",
      cpuPercent: 42.5,
      collectedAt: "2026-01-02T03:04:05Z",
      diskUsedBytes: 85n,
      uptimeSeconds: 90_061n,
      diskTotalBytes: 100n,
      memoryUsedBytes: 100n,
      memoryTotalBytes: 100n,
    }),
  });
}

void describe("Stage 5e: reactivity regression (bugs 3-5)", () => {
  const columns = columnHelper.columns([
    columnHelper.accessor("name", {
      cell: (info) => info.getValue(),
      header: "名前",
    }),
  ]);

  test("DataTable rows update when the data signal changes", () => {
    // Arrange
    const [rows, setRows] = createSignal<Row[]>([{ name: "first" }]);
    const view = mount(() => <DataTable data={rows()} caption="一覧" columns={columns} />);
    expect(tableRows(view.container)).toEqual(["first"]);

    // Act
    setRows([{ name: "first" }, { name: "second" }]);
    flush();

    // Assert
    expect(tableRows(view.container)).toEqual(["first", "second"]);
  });

  test("DataTable rows update when store-backed data mutates in place", () => {
    // Arrange
    const [rows, setRows] = createStore<Row[]>([{ name: "first" }]);
    const view = mount(() => <DataTable data={rows} caption="一覧" columns={columns} />);
    expect(tableRows(view.container)).toEqual(["first"]);

    // Act
    setRows((current) => {
      current.push({ name: "second" });
    });
    flush();

    // Assert
    expect(tableRows(view.container)).toEqual(["first", "second"]);
  });

  test("bug 3: secrets table adds the newly created row after saving", async () => {
    // Arrange
    const clients = createFakeClients();
    const secrets = [secretMetadata("DB_PASSWORD", 2, 1), secretMetadata("API_KEY", 1)];
    clients.secrets.listSecrets = vi.fn(async () =>
      create(ListSecretsResponseSchema, { secrets: [...secrets] }),
    );
    clients.secrets.setSecret = vi.fn(async (request) => {
      const metadata = secretMetadata(request.name, 1);
      secrets.push(metadata);

      return create(SetSecretResponseSchema, { secret: metadata });
    });
    const view = mountWithQueryClient(() => <SecretsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("DB_PASSWORD");
    });

    // Act
    setFieldValue(inputBySelector(view.container, "#secret-name"), "NEW_SECRET");
    setFieldValue(inputBySelector(view.container, "#secret-value"), "secret-value");
    submitForm(view.container.querySelector("form")!);
    await waitFor(() => {
      expect(view.container.textContent).toContain("3 件");
    });

    // Assert
    expect(tableRows(view.container)).toHaveLength(3);
    expect(view.container.querySelector("tbody")?.textContent).toContain("NEW_SECRET");
  });

  test("bug 4a: S3 object rows follow the selected bucket", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.s3.listBuckets = vi.fn(async () =>
      create(ListBucketsResponseSchema, { buckets: [fakeBucket("assets"), fakeBucket("photos")] }),
    );
    clients.s3.listObjects = vi.fn(async (request) =>
      create(ListObjectsResponseSchema, {
        objects: [fakeObject(request.bucket === "assets" ? "render/hello.txt" : "cat-note.txt")],
      }),
    );
    const view = mountWithQueryClient(() => <S3Page clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("render/hello.txt");
    });

    // Act
    click(findButton(view.container, "photos"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("cat-note.txt");
    });

    // Assert
    expect(view.container.querySelector("tbody")?.textContent).not.toContain("render/hello.txt");
    expect(view.container.querySelector("tbody")?.textContent).toContain("cat-note.txt");

    // Act / Assert: switching back returns the assets rows without mixing
    click(findButton(view.container, "assets"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("render/hello.txt");
    });
    expect(view.container.querySelector("tbody")?.textContent).not.toContain("cat-note.txt");
  });

  test("bug 4b: SQLite table list follows the selected database", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, {
        databases: [fakeDatabase({ name: "main" }), fakeDatabase({ name: "aux" })],
      }),
    );
    clients.sqlite.listTables = vi.fn(async (request) =>
      create(ListTablesResponseSchema, {
        tables: [fakeTable(request.database === "main" ? "render_items" : "aux_items")],
      }),
    );
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("render_items");
    });

    // Act
    click(findButton(view.container, "aux"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("aux_items");
    });

    // Assert
    const tablesSection = view.container.querySelector('section[aria-labelledby="tables-heading"]');
    expect(tablesSection?.textContent).toContain("aux_items");
    expect(tablesSection?.textContent).not.toContain("render_items");
  });

  test("bug 4b race: SQLite table list follows the selected database while a query is in flight", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, {
        databases: [sqliteDatabase("aux"), sqliteDatabase("main")],
      }),
    );
    clients.sqlite.listTables = vi.fn(async (request) =>
      create(ListTablesResponseSchema, {
        tables: [fakeTable(request.database === "main" ? "render_items" : "aux_items")],
      }),
    );
    clients.sqlite.query = vi.fn<typeof clients.sqlite.query>(
      () =>
        new Promise<never>(() => {
          // Intentionally left pending to mirror the delayed RPC in the browser test.
        }),
    );
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("aux_items");
    });
    click(findButton(view.container, "main"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("render_items");
    });
    const editorElement = view.container.querySelector<HTMLElement>(".cm-editor");
    const editor = editorElement === null ? null : EditorView.findFromDOM(editorElement);
    expect(editor).not.toBeNull();
    editor!.dispatch({
      changes: {
        to: editor!.state.doc.length,
        from: 0,
        insert: "SELECT title FROM render_items",
      },
    });
    flush();
    click(findButton(view.container, "Query 実行"));
    expect(findButton(view.container, "実行中…").disabled).toBe(true);

    // Act
    click(findButton(view.container, "aux"));

    // Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("aux_items");
    });
    const tablesSection = view.container.querySelector('section[aria-labelledby="tables-heading"]');
    expect(tablesSection?.textContent).toContain("aux_items");
    expect(tablesSection?.textContent).not.toContain("render_items");
  });

  test("bug 5: overview refresh shows disabled 更新中 state while refetches are pending", async () => {
    // Arrange
    const clients = createFakeClients();
    const pending: (() => void)[] = [];
    const deferred = <T,>(value: T): Promise<T> =>
      new Promise<T>((resolve) => {
        pending.push(() => resolve(value));
      });
    clients.host.getHostMetrics = vi
      .fn<typeof clients.host.getHostMetrics>()
      .mockResolvedValueOnce(metricsResponse())
      .mockImplementationOnce(() => deferred(metricsResponse()));
    clients.workloads.listWorkloads = vi
      .fn<typeof clients.workloads.listWorkloads>()
      .mockResolvedValueOnce(create(ListWorkloadsResponseSchema, { workloads: [] }))
      .mockImplementationOnce(() =>
        deferred(create(ListWorkloadsResponseSchema, { workloads: [] })),
      );
    clients.config.getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockResolvedValueOnce(create(GetConfigResponseSchema, {}))
      .mockImplementationOnce(() => deferred(create(GetConfigResponseSchema, {})));
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("node-1");
    });

    // Act
    click(findButton(view.container, "すべて更新"));

    // Assert
    await waitFor(() => {
      expect(findButton(view.container, "更新中…").disabled).toBe(true);
    });
    for (const release of pending) {
      release();
    }
    await waitFor(() => {
      expect(findButton(view.container, "すべて更新").disabled).toBe(false);
    });
  });
});
