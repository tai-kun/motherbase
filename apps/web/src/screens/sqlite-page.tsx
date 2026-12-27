import type {
  TableInfo,
  QueryResult,
  DatabaseInfo,
  ExecResponse,
  MotherbaseClients,
} from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { useQuery } from "@tanstack/solid-query";
import type { ColumnDef } from "@tanstack/solid-table";
import { For, Show, createMemo, createEffect, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import { formatBytes, formatTimestamp } from "../_format.js";
import {
  queryDataOrNull,
  createQueryError,
  tablesQueryOptions,
  databasesQueryOptions,
} from "../_queries.js";
import {
  classifySql,
  parseQueryRows,
  formatExecSummary,
  buildTablePreviewSql,
} from "../_sqlite.js";
import { renderCell, createTable, renderHeader, tableFeatures } from "../_table.js";
import { CodeEditor } from "../components/code-editor.js";
import {
  Badge,
  Modal,
  Banner,
  Button,
  EmptyState,
  ErrorState,
  LoadingState,
} from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./sqlite-page.module.css";

export interface SqlitePageProps {
  readonly clients: MotherbaseClients;
}

interface ConfirmExec {
  readonly database: string;
  readonly sql: string;
  readonly keyword: string;
}

interface PageNotice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

const QUERY_MAX_ROWS = 500;
const SQLITE_EXTENSIONS = "fts5, sqlite-vec（常時有効・読み取り専用）";
const sqliteTableFeatures = tableFeatures({});

function databaseItemClass(selected: boolean): string {
  return selected
    ? `${styles["dbItem"] ?? ""} ${styles["dbItemSelected"] ?? ""}`.trim()
    : (styles["dbItem"] ?? "");
}

/** SQLite データベースの参照・クエリ・Exec・削除を行う画面です。 */
export function SqlitePage(props: SqlitePageProps): JSX.Element {
  const [notice, setNotice] = createSignal<PageNotice | null>(null);
  const [selectedName, setSelectedName] = createSignal<string | null>(null);

  const databasesQuery = useQuery(() => databasesQueryOptions(props.clients));
  const databasesErrorBanner = createQueryError(databasesQuery);
  const tablesQuery = useQuery(() => {
    const database = selectedName();

    return {
      ...tablesQueryOptions(props.clients, database ?? ""),
      enabled: database !== null,
    };
  });

  const databases = () => queryDataOrNull(databasesQuery);
  const loading = () => databasesQuery.isFetching;
  const error = () => (databasesQuery.isError ? describeError(databasesQuery.error) : null);
  const tables = () => queryDataOrNull(tablesQuery);
  const tablesLoading = () => selectedName() !== null && tablesQuery.isPending;
  const tablesError = () => (tablesQuery.isError ? describeError(tablesQuery.error) : null);

  const [sql, setSql] = createSignal("");
  const [busy, setBusy] = createSignal<"query" | "exec" | null>(null);
  const [queryResult, setQueryResult] = createSignal<QueryResult | null>(null);
  const [execResult, setExecResult] = createSignal<ExecResponse | null>(null);
  const [resultKind, setResultKind] = createSignal<"query" | "exec" | null>(null);
  const [resultError, setResultError] = createSignal<string | null>(null);

  const [confirmExec, setConfirmExec] = createSignal<ConfirmExec | null>(null);
  const [deleteTarget, setDeleteTarget] = createSignal<DatabaseInfo | null>(null);
  const [deleteBusy, setDeleteBusy] = createSignal(false);
  const [deleteError, setDeleteError] = createSignal<string | null>(null);

  const [resultRequestSeq, setResultRequestSeq] = createSignal(0);

  createEffect(
    () => {
      if (!databasesQuery.isSuccess) {
        return null;
      }
      const list = databasesQuery.data;
      const current = selectedName();
      const stillExists = current !== null && list.some((item) => item.name === current);

      return {
        current,
        nextName: stillExists ? current : (list[0]?.name ?? null),
      };
    },
    (selection) => {
      if (selection === null || selection.nextName === selection.current) {
        return;
      }
      setResultRequestSeq((previous) => previous + 1);
      setBusy(null);
      setConfirmExec(null);
      setQueryResult(null);
      setExecResult(null);
      setResultKind(null);
      setResultError(null);
      setSql("");
      setNotice(null);
      setSelectedName(selection.nextName);
    },
  );

  const selectedDatabase = createMemo(() => {
    const name = selectedName();

    return name === null ? null : (databases()?.find((item) => item.name === name) ?? null);
  });

  const parsedRows = createMemo(() => {
    const result = queryResult();

    return result === null ? [] : parseQueryRows(result.rowsJson);
  });

  const refreshDatabases = async (): Promise<void> => {
    const previous = selectedName();
    const result = await databasesQuery.refetch();
    if (!result.isSuccess) {
      return;
    }
    const current = selectedName();
    if (
      previous !== null &&
      current === previous &&
      result.data.some((item) => item.name === current)
    ) {
      await tablesQuery.refetch();
    }
  };

  const handleSelectDatabase = (database: DatabaseInfo): void => {
    if (selectedName() === database.name) {
      return;
    }
    setResultRequestSeq((previous) => previous + 1);
    setSelectedName(database.name);
    setBusy(null);
    setConfirmExec(null);
    setNotice(null);
    setResultError(null);
    setQueryResult(null);
    setExecResult(null);
    setResultKind(null);
    setSql("");
  };

  const runQuery = async (): Promise<void> => {
    const database = selectedName();
    const statement = sql().trim();
    if (database === null) {
      setResultError("データベースを選択してください。");

      return;
    }
    if (statement === "") {
      setResultError("実行する SQL を入力してください。");

      return;
    }
    const requestId = resultRequestSeq() + 1;
    setResultRequestSeq(requestId);
    const isCurrent = (): boolean =>
      requestId === resultRequestSeq() && selectedName() === database;
    setBusy("query");
    setResultError(null);
    setNotice(null);
    try {
      const response = await props.clients.sqlite.query({
        sql: statement,
        maxRows: QUERY_MAX_ROWS,
        database,
        paramsJson: "[]",
      });
      if (!isCurrent()) {
        return;
      }
      setQueryResult(response.result ?? null);
      setExecResult(null);
      setResultKind("query");
    } catch (error_) {
      if (isCurrent()) {
        setResultError(describeError(error_));
        setQueryResult(null);
        setExecResult(null);
        setResultKind(null);
      }
    } finally {
      if (requestId === resultRequestSeq() && isCurrent()) {
        setBusy(null);
      }
    }
  };

  const executeWrite = async (database: string, statement: string): Promise<void> => {
    const requestId = resultRequestSeq() + 1;
    setResultRequestSeq(requestId);
    const isCurrent = (): boolean =>
      requestId === resultRequestSeq() && selectedName() === database;
    setBusy("exec");
    setResultError(null);
    setNotice(null);
    try {
      const response = await props.clients.sqlite.exec({
        sql: statement,
        database,
        paramsJson: "[]",
      });
      if (!isCurrent()) {
        return;
      }
      setExecResult(response);
      setQueryResult(null);
      setResultKind("exec");
    } catch (error_) {
      if (isCurrent()) {
        setResultError(describeError(error_));
        setQueryResult(null);
        setExecResult(null);
        setResultKind(null);
      }
    } finally {
      if (requestId === resultRequestSeq()) {
        setBusy(null);
        setConfirmExec(null);
      }
    }
  };

  const handleExec = (): void => {
    const database = selectedName();
    const statement = sql().trim();
    if (database === null) {
      setResultError("データベースを選択してください。");

      return;
    }
    if (statement === "") {
      setResultError("実行する SQL を入力してください。");

      return;
    }
    const info = classifySql(statement);
    if (info.destructive) {
      setConfirmExec({
        sql: statement,
        keyword: info.keyword,
        database,
      });
    } else {
      void executeWrite(database, statement);
    }
  };

  const openDelete = (database: DatabaseInfo): void => {
    setDeleteError(null);
    setDeleteTarget(database);
  };

  const handleDeleteDatabase = async (): Promise<void> => {
    const target = deleteTarget();
    if (target === null) {
      return;
    }
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await props.clients.sqlite.deleteDatabase({
        name: target.name,
        force: false,
      });
      setDeleteTarget(null);
      setNotice({
        text: `データベース「${target.name}」を削除しました。`,
        tone: "success",
      });
      await refreshDatabases();
    } catch (error_) {
      setDeleteError(describeError(error_));
    } finally {
      setDeleteBusy(false);
    }
  };

  const handleTableSelect = (table: TableInfo): void => {
    setSql(buildTablePreviewSql(table.name));
    setResultError(null);
  };

  const queryTable = createTable({
    features: sqliteTableFeatures,
    get columns() {
      const result = queryResult();

      return (
        result?.columns.map(
          (column, columnIndex): ColumnDef<typeof sqliteTableFeatures, string[], unknown> => ({
            id: `column-${columnIndex.toString()}`,
            cell: (info) => info.row.original[columnIndex] ?? "NULL",
            header: column,
          }),
        ) ?? []
      );
    },
    get data() {
      return parsedRows();
    },
  });

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>SQLite</h1>
          <p class={shared["pageDescription"]}>
            データベースとテーブルを確認し、読み取りクエリや書き込みを実行します。
          </p>
        </div>
        <div class={shared["pageActions"]}>
          <Button disabled={loading()} onClick={() => void refreshDatabases()}>
            {loading() ? "更新中…" : "更新"}
          </Button>
        </div>
      </header>

      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>
      <Show when={databasesErrorBanner.message() !== null && databases() !== null}>
        <Banner tone="error" onDismiss={databasesErrorBanner.dismiss}>
          {databasesErrorBanner.message()}
        </Banner>
      </Show>

      <Show
        when={databases() !== null || (!loading() && error() === null)}
        fallback={
          <Show
            when={error() !== null && databases() === null}
            fallback={<LoadingState label="データベースを取得しています…" />}
          >
            <ErrorState message={error() ?? ""} onRetry={() => void refreshDatabases()} />
          </Show>
        }
      >
        <Show
          when={(databases()?.length ?? 0) > 0}
          fallback={
            <div class={shared["card"]}>
              <div class={shared["cardBody"]}>
                <Show
                  when={databases() !== null}
                  fallback={<LoadingState label="データベースを取得しています…" />}
                >
                  <EmptyState
                    title="データベースがまだありません"
                    description={
                      <p>
                        設定に SQLite データベースを定義し、
                        <code class={shared["inlineCode"]}>mb push</code>{" "}
                        で配信するとここに表示されます。
                      </p>
                    }
                  />
                </Show>
              </div>
            </div>
          }
        >
          <div class={shared["gridSidebar"]}>
            <section class={shared["card"]} aria-labelledby="databases-heading">
              <div class={shared["cardHeader"]}>
                <div>
                  <h2 id="databases-heading" class={shared["cardTitle"]}>
                    データベース
                  </h2>
                  <p class={shared["cardSubtitle"]}>{databases()?.length ?? 0} 件</p>
                </div>
              </div>
              <div class={shared["cardBody"]}>
                <ul class={styles["dbList"]}>
                  <For each={databases() ?? []}>
                    {(database) => (
                      <li>
                        <Button
                          class={databaseItemClass(selectedName() === database.name)}
                          variant="plain"
                          onClick={() => handleSelectDatabase(database)}
                          aria-pressed={selectedName() === database.name ? "true" : "false"}
                        >
                          <span class={styles["dbName"]}>{database.name}</span>
                          <span class={styles["dbPath"]}>{database.path || "—"}</span>
                          <span class={styles["dbMeta"]}>
                            {formatBytes(database.sizeBytes)}
                            {`・拡張機能: ${SQLITE_EXTENSIONS}`}
                          </span>
                          <span class={styles["dbBadges"]}>
                            <Badge tone="neutral">PITR 未対応（M2）</Badge>
                            <Badge tone={database.deletionProtection ? "warning" : "neutral"}>
                              {database.deletionProtection ? "削除保護" : "削除保護なし"}
                            </Badge>
                          </span>
                        </Button>
                      </li>
                    )}
                  </For>
                </ul>
              </div>
            </section>

            <div class={shared["stack"]}>
              <Show when={selectedDatabase()}>
                {(database) => (
                  <section class={shared["card"]} aria-labelledby="database-detail-heading">
                    <div class={shared["cardHeader"]}>
                      <div>
                        <h2 id="database-detail-heading" class={shared["cardTitle"]}>
                          {database().name}
                        </h2>
                        <p class={shared["cardSubtitle"]}>データベースの詳細</p>
                      </div>
                      <Button
                        title={
                          database().deletionProtection
                            ? "削除保護が有効なため削除できません"
                            : "データベースを削除"
                        }
                        variant="danger"
                        disabled={database().deletionProtection}
                        onClick={() => openDelete(database())}
                      >
                        データベースを削除…
                      </Button>
                    </div>
                    <div class={shared["cardBody"]}>
                      <Show when={database().deletionProtection}>
                        <Banner tone="warning">
                          削除保護が有効なため、このデータベースは削除できません。保護を解除するには設定を変更して反映してください。
                        </Banner>
                      </Show>
                      <dl class={shared["metaGrid"]}>
                        <div class={shared["metaItem"]}>
                          <dt class={shared["metaTerm"]}>パス</dt>
                          <dd class={[shared["metaValue"], shared["mono"], shared["breakAll"]]}>
                            {database().path || "—"}
                          </dd>
                        </div>
                        <div class={shared["metaItem"]}>
                          <dt class={shared["metaTerm"]}>サイズ</dt>
                          <dd class={shared["metaValue"]}>{formatBytes(database().sizeBytes)}</dd>
                        </div>
                        <div class={shared["metaItem"]}>
                          <dt class={shared["metaTerm"]}>PITR</dt>
                          <dd class={shared["metaValue"]}>未対応（M2 で対応予定）</dd>
                        </div>
                        <div class={shared["metaItem"]}>
                          <dt class={shared["metaTerm"]}>削除保護</dt>
                          <dd class={shared["metaValue"]}>
                            {database().deletionProtection ? "有効" : "無効"}
                          </dd>
                        </div>
                        <div class={shared["metaItem"]}>
                          <dt class={shared["metaTerm"]}>拡張機能</dt>
                          <dd class={shared["metaValue"]}>{SQLITE_EXTENSIONS}</dd>
                        </div>
                        <div class={shared["metaItem"]}>
                          <dt class={shared["metaTerm"]}>更新時刻</dt>
                          <dd class={shared["metaValue"]}>
                            {formatTimestamp(database().updatedAt)}
                          </dd>
                        </div>
                      </dl>
                    </div>
                  </section>
                )}
              </Show>

              <section class={shared["card"]} aria-labelledby="tables-heading">
                <div class={shared["cardHeader"]}>
                  <div>
                    <h2 id="tables-heading" class={shared["cardTitle"]}>
                      テーブル
                    </h2>
                    <p class={shared["cardSubtitle"]}>
                      クリックすると SELECT 文をエディターに読み込みます
                    </p>
                  </div>
                  <Show when={selectedName()}>
                    <Button
                      size="small"
                      disabled={tablesLoading()}
                      onClick={() => void tablesQuery.refetch()}
                    >
                      再読み込み
                    </Button>
                  </Show>
                </div>
                <div class={shared["cardBody"]}>
                  <Show when={tablesError()}>
                    <ErrorState
                      message={tablesError() ?? ""}
                      onRetry={() => {
                        if (selectedName() !== null) {
                          void tablesQuery.refetch();
                        }
                      }}
                    />
                  </Show>
                  <Show
                    when={!tablesLoading() || tables() !== null}
                    fallback={<LoadingState label="テーブルを取得しています…" />}
                  >
                    <Show when={tablesError() === null}>
                      <Show
                        when={(tables()?.length ?? 0) > 0}
                        fallback={
                          <EmptyState
                            title="テーブルがありません"
                            description={<p>このデータベースにはテーブルがありません。</p>}
                          />
                        }
                      >
                        <div class={styles["tableChips"]}>
                          <For each={tables() ?? []}>
                            {(table) => (
                              <Button
                                class={styles["tableChip"]}
                                variant="plain"
                                onClick={() => handleTableSelect(table)}
                              >
                                <span class={styles["tableChipName"]}>{table.name}</span>
                                <span class={styles["tableChipType"]}>{table.type || "table"}</span>
                              </Button>
                            )}
                          </For>
                        </div>
                      </Show>
                    </Show>
                  </Show>
                </div>
              </section>

              <section class={shared["card"]} aria-labelledby="sql-heading">
                <div class={shared["cardHeader"]}>
                  <div>
                    <h2 id="sql-heading" class={shared["cardTitle"]}>
                      SQL エディター
                    </h2>
                    <p class={shared["cardSubtitle"]}>
                      Query は読み取り専用（最大 {QUERY_MAX_ROWS} 行）、Exec は書き込みを実行します
                    </p>
                  </div>
                  <Show when={selectedName()}>{(name) => <Badge tone="info">{name()}</Badge>}</Show>
                </div>
                <div class={shared["cardBody"]}>
                  <CodeEditor
                    value={sql()}
                    compact
                    language="sql"
                    ariaLabel="SQL エディター"
                    onChange={(value) => setSql(value)}
                  />
                  <div class={styles["editorActions"]}>
                    <Button
                      variant="primary"
                      disabled={busy() !== null || selectedName() === null}
                      onClick={() => void runQuery()}
                    >
                      {busy() === "query" ? "実行中…" : "Query 実行"}
                    </Button>
                    <Button
                      variant="danger"
                      disabled={busy() !== null || selectedName() === null}
                      onClick={() => handleExec()}
                    >
                      {busy() === "exec" ? "実行中…" : "Exec 実行"}
                    </Button>
                    <span class={shared["muted"]}>
                      破壊的な Exec は確認ダイアログを表示します。
                    </span>
                  </div>

                  <Show when={resultError()}>
                    <Banner tone="error" onDismiss={() => setResultError(null)}>
                      {resultError()}
                    </Banner>
                  </Show>
                  <Show when={busy() !== null}>
                    <LoadingState label="SQL を実行しています…" />
                  </Show>

                  <Show when={resultKind() === "exec" && execResult()}>
                    {(response) => (
                      <Banner tone="success">
                        Exec が完了しました。{" "}
                        {formatExecSummary(response().rowsAffected, response().lastInsertId)}
                      </Banner>
                    )}
                  </Show>

                  <Show when={resultKind() === "query" && queryResult()}>
                    {(result) => (
                      <div class={styles["resultBlock"]}>
                        <div class={styles["resultHeader"]}>
                          <h3 class={styles["resultTitle"]}>実行結果</h3>
                          <div class={shared["row"]}>
                            <Badge tone="info">{result().rowCount} 行</Badge>
                            <Show when={result().truncated}>
                              <Badge tone="warning">最大 {QUERY_MAX_ROWS} 行で切り詰め</Badge>
                            </Show>
                          </div>
                        </div>
                        <Show when={result().truncated}>
                          <Banner tone="warning">
                            結果が上限（{QUERY_MAX_ROWS}{" "}
                            行）に達したため、すべての行を表示していません。条件を絞って再実行してください。
                          </Banner>
                        </Show>
                        <Show
                          when={parsedRows().length > 0}
                          fallback={<p class={shared["muted"]}>該当する行はありません。</p>}
                        >
                          <div class={shared["tableWrap"]}>
                            <table class={shared["table"]}>
                              <caption class={shared["srOnly"]}>クエリ結果</caption>
                              <thead>
                                <For each={queryTable.getHeaderGroups()}>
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
                                <For each={queryTable.getRowModel().rows}>
                                  {(row) => (
                                    <tr>
                                      <For each={row.getAllCells()}>
                                        {(cell) => (
                                          <td class={styles["resultCell"]}>{renderCell(cell)}</td>
                                        )}
                                      </For>
                                    </tr>
                                  )}
                                </For>
                              </tbody>
                            </table>
                          </div>
                        </Show>
                      </div>
                    )}
                  </Show>
                  <Show when={resultKind() === null && resultError() === null && busy() === null}>
                    <p class={shared["muted"]}>
                      Query または Exec を実行すると、ここに結果が表示されます。
                    </p>
                  </Show>
                </div>
              </section>
            </div>
          </div>
        </Show>
      </Show>

      <Show when={confirmExec()}>
        {(confirm) => (
          <Modal
            tone="danger"
            title="破壊的な書き込みの確認"
            footer={
              <>
                <Button disabled={busy() !== null} onClick={() => setConfirmExec(null)}>
                  キャンセル
                </Button>
                <Button
                  variant="danger"
                  disabled={busy() !== null}
                  onClick={() => void executeWrite(confirm().database, confirm().sql)}
                >
                  {busy() === "exec" ? "実行中…" : "Exec を実行"}
                </Button>
              </>
            }
            onClose={() => {
              if (busy() === null) {
                setConfirmExec(null);
              }
            }}
          >
            <p>
              <strong>{confirm().keyword}</strong> を含む書き込み文をデータベース「
              {confirm().database}」に対して実行します。この操作は取り消せない場合があります。
            </p>
            <pre class={[shared["codeBlock"], shared["codeBlockWrap"]]}>{confirm().sql}</pre>
          </Modal>
        )}
      </Show>

      <Show when={deleteTarget()}>
        {(target) => (
          <Modal
            tone="danger"
            title="データベースの削除"
            footer={
              <>
                <Button disabled={deleteBusy()} onClick={() => setDeleteTarget(null)}>
                  キャンセル
                </Button>
                <Button
                  variant="danger"
                  disabled={deleteBusy() || target().deletionProtection}
                  onClick={() => void handleDeleteDatabase()}
                >
                  {deleteBusy() ? "削除中…" : "削除する"}
                </Button>
              </>
            }
            onClose={() => {
              if (!deleteBusy()) {
                setDeleteTarget(null);
              }
            }}
          >
            <Show when={deleteError()}>
              <Banner tone="error">{deleteError()}</Banner>
            </Show>
            <p>
              データベース「<strong>{target().name}</strong>
              」を削除します。この操作は元に戻せません。
            </p>
            <p class={shared["mono"]}>{target().path || "—"}</p>
          </Modal>
        )}
      </Show>
    </div>
  );
}
