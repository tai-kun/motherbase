import { create } from "@bufbuild/protobuf";
import { EditorView } from "@codemirror/view";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  QueryResultSchema,
  DatabaseInfoSchema,
  ExecResponseSchema,
  QueryResponseSchema,
  ListTablesResponseSchema,
  ListDatabasesResponseSchema,
  DeleteDatabaseResponseSchema,
} from "@motherbase/api";
import { flush } from "solid-js";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { SqlitePage } from "../src/screens/sqlite-page.js";
import { click, waitFor, findButton } from "./_dom.js";
import { fakeTable, fakeDatabase, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

function editorOf(container: HTMLElement): EditorView {
  const editorElement = container.querySelector<HTMLElement>(".cm-editor");
  const view = editorElement === null ? null : EditorView.findFromDOM(editorElement);
  if (view === null) {
    throw new Error("エディターが見つかりません");
  }

  return view;
}

function setSql(container: HTMLElement, sql: string): void {
  const editor = editorOf(container);
  editor.dispatch({
    changes: {
      to: editor.state.doc.length,
      from: 0,
      insert: sql,
    },
  });
  flush();
}

void describe("SqlitePage", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("データベース・テーブル・Query・破壊的 Exec 確認を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listDatabases = vi.fn<typeof clients.sqlite.listDatabases>(async () =>
      create(ListDatabasesResponseSchema, {
        databases: [
          fakeDatabase({ name: "main" }),
          create(DatabaseInfoSchema, {
            name: "archive",
            path: "",
            pitr: false,
            sizeBytes: 0n,
            updatedAt: "",
            extensions: [],
            deletionProtection: true,
          }),
        ],
      }),
    );
    clients.sqlite.listDatabases = listDatabases;
    const listTables = vi.fn<typeof clients.sqlite.listTables>(async (request) =>
      create(ListTablesResponseSchema, {
        tables: request.database === "main" ? [fakeTable("users"), fakeTable("logs")] : [],
      }),
    );
    clients.sqlite.listTables = listTables;
    const query = vi
      .fn<typeof clients.sqlite.query>()
      .mockResolvedValueOnce(
        create(QueryResponseSchema, {
          result: create(QueryResultSchema, {
            columns: ["id", "name", "extra"],
            rowCount: 2,
            rowsJson: ['[1,"alice",null]', '["not-json"'],
            truncated: true,
          }),
        }),
      )
      .mockResolvedValueOnce(
        create(QueryResponseSchema, {
          result: create(QueryResultSchema, {
            columns: ["id"],
            rowCount: 0,
            rowsJson: [],
            truncated: false,
          }),
        }),
      );
    clients.sqlite.query = query;
    let resolveExec!: (value: ReturnType<typeof createExecResponse>) => void;
    const exec = vi
      .fn<typeof clients.sqlite.exec>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveExec = resolve;
          }),
      )
      .mockResolvedValueOnce(
        create(ExecResponseSchema, {
          lastInsertId: 7n,
          rowsAffected: 1n,
        }),
      );
    clients.sqlite.exec = exec;
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("データベースを取得しています…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });
    expect(view.container.textContent).toContain("/data/main.db");
    expect(view.container.textContent).toContain("2.0 KiB");
    expect(view.container.textContent).toContain(
      "拡張機能: fts5, sqlite-vec（常時有効・読み取り専用）",
    );
    expect(view.container.textContent).toContain("PITR 未対応（M2）");
    expect(view.container.textContent).toContain("削除保護なし");
    expect(view.container.textContent).toContain("削除保護");
    expect(view.container.textContent).not.toContain("PITR 有効");
    expect(view.container.textContent).not.toContain("json1");
    expect(view.container.textContent).not.toContain("拡張機能なし");
    expect(view.container.textContent).toContain("Query または Exec を実行すると");

    click(findButton(view.container, "main"));
    expect(listTables).toHaveBeenCalledTimes(1);
    click(findButton(view.container, "users"));
    expect(editorOf(view.container).state.doc.toString()).toBe('SELECT * FROM "users" LIMIT 200');

    click(findButton(view.container, "Query 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("alice");
    });
    expect(query).toHaveBeenCalledWith({
      sql: 'SELECT * FROM "users" LIMIT 200',
      maxRows: 500,
      database: "main",
      paramsJson: "[]",
    });
    expect(view.container.textContent).toContain("2 行");
    expect(view.container.textContent).toContain("最大 500 行で切り詰め");
    expect(view.container.textContent).toContain("not-json");
    expect(view.container.textContent).toContain("NULL");

    setSql(view.container, "SELECT id FROM users");
    click(findButton(view.container, "Query 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("該当する行はありません。");
    });
    expect(view.container.textContent).not.toContain("切り詰め");

    setSql(view.container, "DELETE FROM users");
    click(findButton(view.container, "Exec 実行"));
    expect(document.body.textContent).toContain("破壊的な書き込みの確認");
    expect(document.body.textContent).toContain("DELETE");
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(exec).not.toHaveBeenCalled();

    click(findButton(view.container, "Exec 実行"));
    click(findButton(document.body, "Exec を実行"));
    expect(findButton(document.body, "実行中…").disabled).toBe(true);
    resolveExec(
      create(ExecResponseSchema, {
        lastInsertId: 0n,
        rowsAffected: 2n,
      }),
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain("影響を受けた行: 2");
    });
    expect(exec).toHaveBeenLastCalledWith({
      sql: "DELETE FROM users",
      database: "main",
      paramsJson: "[]",
    });

    setSql(view.container, "INSERT INTO users VALUES (1)");
    click(findButton(view.container, "Exec 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("影響を受けた行: 1 / 最終挿入 ID: 7");
    });
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    click(findButton(view.container, "archive"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("テーブルがありません");
    });
    expect(view.container.textContent).toContain("削除保護が有効なため");
    expect(findButton(view.container, "データベースを削除…").disabled).toBe(true);
    expect(view.container.textContent).toContain("有効");
    expect(view.container.textContent).toContain("未対応（M2 で対応予定）");
  });

  test("空の SQL の検証・Query/Exec エラー・閉じる通知を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, { databases: [fakeDatabase()] }),
    );
    clients.sqlite.listTables = vi.fn(async () =>
      create(ListTablesResponseSchema, { tables: [fakeTable()] }),
    );
    clients.sqlite.query = vi
      .fn<typeof clients.sqlite.query>()
      .mockRejectedValueOnce(new ConnectError("query failed", Code.InvalidArgument));
    clients.sqlite.exec = vi
      .fn<typeof clients.sqlite.exec>()
      .mockRejectedValueOnce(new ConnectError("exec failed", Code.InvalidArgument));
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });

    // Act / Assert
    click(findButton(view.container, "Query 実行"));
    expect(view.container.textContent).toContain("実行する SQL を入力してください。");
    click(findButton(view.container, "Exec 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("実行する SQL を入力してください。");
    });
    setSql(view.container, "SELECT * FROM users");
    click(findButton(view.container, "Query 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("入力内容が正しくありません。 (query failed)");
    });
    setSql(view.container, "INSERT INTO users VALUES (1)");
    click(findButton(view.container, "Exec 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("入力内容が正しくありません。 (exec failed)");
    });
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("(exec failed)");
  });

  test("空状態・一覧取得エラー・テーブル取得エラーを処理する", async () => {
    // Arrange
    const emptyClients = createFakeClients();
    emptyClients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, { databases: [] }),
    );
    const emptyView = mountWithQueryClient(() => <SqlitePage clients={emptyClients} />);
    await waitFor(() => {
      expect(emptyView.container.textContent).toContain("データベースがまだありません");
    });
    expect(emptyView.container.textContent).toContain("mb push");
    emptyView.unmount();

    const clients = createFakeClients();
    const listDatabases = vi
      .fn<typeof clients.sqlite.listDatabases>()
      .mockRejectedValueOnce(new ConnectError("db down", Code.Unavailable))
      .mockResolvedValueOnce(create(ListDatabasesResponseSchema, { databases: [fakeDatabase()] }));
    clients.sqlite.listDatabases = listDatabases;
    const listTables = vi
      .fn<typeof clients.sqlite.listTables>()
      .mockRejectedValueOnce(new ConnectError("tables down", Code.Unavailable))
      .mockResolvedValueOnce(create(ListTablesResponseSchema, { tables: [fakeTable()] }));
    clients.sqlite.listTables = listTables;
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("(db down)");
    });
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(tables down)");
    });
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(listDatabases).toHaveBeenCalledTimes(3);
    });
  });

  test("クエリ実行中にデータベースを切り替えても古い結果を表示しない", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, {
        databases: [fakeDatabase({ name: "main" }), fakeDatabase({ name: "archive" })],
      }),
    );
    clients.sqlite.listTables = vi.fn(async (request) =>
      create(ListTablesResponseSchema, {
        tables: request.database === "main" ? [fakeTable("users")] : [fakeTable("old_rows")],
      }),
    );
    let resolveMainQuery!: (value: ReturnType<typeof createQueryResponse>) => void;
    const query = vi
      .fn<typeof clients.sqlite.query>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveMainQuery = resolve;
          }),
      )
      .mockResolvedValueOnce(
        create(QueryResponseSchema, {
          result: create(QueryResultSchema, {
            columns: ["source"],
            rowCount: 1,
            rowsJson: ['["archive-result"]'],
            truncated: false,
          }),
        }),
      );
    clients.sqlite.query = query;
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });
    setSql(view.container, "SELECT * FROM main_table");
    click(findButton(view.container, "Query 実行"));
    expect(findButton(view.container, "実行中…").disabled).toBe(true);

    // Act
    click(findButton(view.container, "archive"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("old_rows");
    });
    expect(findButton(view.container, "Query 実行").disabled).toBe(false);
    setSql(view.container, "SELECT * FROM archive_table");
    click(findButton(view.container, "Query 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("archive-result");
    });
    resolveMainQuery(
      create(QueryResponseSchema, {
        result: create(QueryResultSchema, {
          columns: ["source"],
          rowCount: 1,
          rowsJson: ['["main-stale-result"]'],
          truncated: false,
        }),
      }),
    );
    await Promise.resolve();
    flush();

    // Assert
    expect(view.container.textContent).toContain("archive-result");
    expect(view.container.textContent).not.toContain("main-stale-result");
    expect(findButton(view.container, "Query 実行").disabled).toBe(false);
  });

  test("Exec 実行中にデータベースを切り替えても古い完了通知を表示しない", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.sqlite.listDatabases = vi.fn(async () =>
      create(ListDatabasesResponseSchema, {
        databases: [fakeDatabase({ name: "main" }), fakeDatabase({ name: "archive" })],
      }),
    );
    clients.sqlite.listTables = vi.fn(async () =>
      create(ListTablesResponseSchema, { tables: [fakeTable("users")] }),
    );
    let resolveExec!: (value: ReturnType<typeof createExecResponse>) => void;
    clients.sqlite.exec = vi.fn<typeof clients.sqlite.exec>(
      () =>
        new Promise((resolve) => {
          resolveExec = resolve;
        }),
    );
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });
    setSql(view.container, "INSERT INTO users VALUES (1)");
    click(findButton(view.container, "Exec 実行"));

    // Act
    click(findButton(view.container, "archive"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("archive");
    });
    resolveExec(
      create(ExecResponseSchema, {
        lastInsertId: 0n,
        rowsAffected: 1n,
      }),
    );
    await Promise.resolve();
    flush();

    // Assert
    expect(view.container.textContent).not.toContain("Exec が完了しました");
    expect(findButton(view.container, "Exec 実行").disabled).toBe(false);
  });

  test("更新で選択中のデータベースが消えたら結果と SQL をクリアする", async () => {
    // Arrange
    const clients = createFakeClients();
    const listDatabases = vi
      .fn<typeof clients.sqlite.listDatabases>()
      .mockResolvedValueOnce(
        create(ListDatabasesResponseSchema, {
          databases: [fakeDatabase({ name: "main" }), fakeDatabase({ name: "archive" })],
        }),
      )
      .mockResolvedValue(
        create(ListDatabasesResponseSchema, {
          databases: [fakeDatabase({ name: "archive" })],
        }),
      );
    clients.sqlite.listDatabases = listDatabases;
    clients.sqlite.listTables = vi.fn(async (request) =>
      create(ListTablesResponseSchema, {
        tables: request.database === "main" ? [fakeTable("users")] : [fakeTable("archive_table")],
      }),
    );
    clients.sqlite.query = vi.fn(async () =>
      create(QueryResponseSchema, {
        result: create(QueryResultSchema, {
          columns: ["name"],
          rowCount: 1,
          rowsJson: ['["old-main-row"]'],
          truncated: false,
        }),
      }),
    );
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });
    setSql(view.container, "SELECT * FROM users");
    click(findButton(view.container, "Query 実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("old-main-row");
    });
    expect(editorOf(view.container).state.doc.toString()).toBe("SELECT * FROM users");

    // Act
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("archive_table");
    });

    // Assert
    expect(view.container.textContent).not.toContain("old-main-row");
    expect(view.container.textContent).not.toContain("実行結果");
    expect(view.container.textContent).toContain("Query または Exec を実行すると");
    await waitFor(() => {
      expect(editorOf(view.container).state.doc.toString()).toBe("");
    });
  });

  test("データベース削除の確認・エラー・成功・保護を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const listDatabases = vi.fn<typeof clients.sqlite.listDatabases>(async () =>
      create(ListDatabasesResponseSchema, { databases: [fakeDatabase({ name: "main" })] }),
    );
    clients.sqlite.listDatabases = listDatabases;
    clients.sqlite.listTables = vi.fn(async () =>
      create(ListTablesResponseSchema, { tables: [fakeTable()] }),
    );
    const deleteDatabase = vi
      .fn<typeof clients.sqlite.deleteDatabase>()
      .mockRejectedValueOnce(new ConnectError("delete failed", Code.FailedPrecondition))
      .mockResolvedValueOnce(create(DeleteDatabaseResponseSchema, {}));
    clients.sqlite.deleteDatabase = deleteDatabase;
    const view = mountWithQueryClient(() => <SqlitePage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("users");
    });

    // Act
    click(findButton(view.container, "データベースを削除…"));
    expect(document.body.textContent).toContain("データベースの削除");
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    click(findButton(view.container, "データベースを削除…"));
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(document.body.textContent).toContain("(delete failed)");
    });
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("データベース「main」を削除しました。");
    });

    // Assert
    expect(deleteDatabase).toHaveBeenLastCalledWith({
      name: "main",
      force: false,
    });
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    await waitFor(() => {
      expect(listDatabases).toHaveBeenCalledTimes(2);
    });
  });
});

function createExecResponse() {
  return create(ExecResponseSchema, {
    lastInsertId: 0n,
    rowsAffected: 2n,
  });
}

function createQueryResponse() {
  return create(QueryResponseSchema, {
    result: create(QueryResultSchema, {
      columns: [],
      rowCount: 0,
      rowsJson: [],
      truncated: false,
    }),
  });
}
