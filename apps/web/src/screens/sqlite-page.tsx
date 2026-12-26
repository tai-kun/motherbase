import type {
  TableInfo,
  QueryResult,
  DatabaseInfo,
  ExecResponse,
  MotherbaseClients,
} from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { For, Show, onSettled, createMemo, createSignal } from "solid-js";

import { describeError } from "../_errors.js";
import { formatBytes, formatTimestamp } from "../_format.js";
import {
  classifySql,
  parseQueryRows,
  formatExecSummary,
  buildTablePreviewSql,
} from "../_sqlite.js";
import { CodeEditor } from "../components/code-editor.js";
import { Badge, Modal, Banner, EmptyState, ErrorState, LoadingState } from "../components/ui.js";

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

/** SQLite データベースの参照・クエリ・Exec・削除を行う画面です。 */
export function SqlitePage(props: SqlitePageProps): JSX.Element {
  const [databases, setDatabases] = createSignal<DatabaseInfo[] | null>(null);
  const [loading, setLoading] = createSignal(true);
  const [error, setError] = createSignal<string | null>(null);
  const [notice, setNotice] = createSignal<PageNotice | null>(null);

  const [selectedName, setSelectedName] = createSignal<string | null>(null);
  const [tables, setTables] = createSignal<TableInfo[] | null>(null);
  const [tablesLoading, setTablesLoading] = createSignal(false);
  const [tablesError, setTablesError] = createSignal<string | null>(null);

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

  const [tablesRequestSeq, setTablesRequestSeq] = createSignal(0);
  const [resultRequestSeq, setResultRequestSeq] = createSignal(0);

  const selectedDatabase = createMemo(() => {
    const name = selectedName();

    return name === null ? null : (databases()?.find((item) => item.name === name) ?? null);
  });

  const parsedRows = createMemo(() => {
    const result = queryResult();

    return result === null ? [] : parseQueryRows(result.rowsJson);
  });

  const loadTables = async (database: string): Promise<void> => {
    const requestId = tablesRequestSeq() + 1;
    setTablesRequestSeq(requestId);
    const isCurrent = (): boolean =>
      requestId === tablesRequestSeq() && selectedName() === database;
    setTables(null);
    setTablesError(null);
    setTablesLoading(true);
    try {
      const response = await props.clients.sqlite.listTables({ database });
      if (isCurrent()) {
        setTables(response.tables);
      }
    } catch (error_) {
      if (isCurrent()) {
        setTablesError(describeError(error_));
      }
    } finally {
      if (isCurrent()) {
        setTablesLoading(false);
      }
    }
  };

  const loadDatabases = async (): Promise<void> => {
    setLoading(true);
    try {
      const response = await props.clients.sqlite.listDatabases({});
      setDatabases(response.databases);
      setError(null);
      const current = selectedName();
      const stillExists =
        current !== null && response.databases.some((item) => item.name === current);
      const nextName = stillExists ? current : (response.databases[0]?.name ?? null);
      if (nextName !== current) {
        setResultRequestSeq((previous) => previous + 1);
        setBusy(null);
        setConfirmExec(null);
        setQueryResult(null);
        setExecResult(null);
        setResultKind(null);
        setResultError(null);
        setSql("");
        setNotice(null);
      }
      setSelectedName(nextName);
      if (nextName === null) {
        setTablesRequestSeq((previous) => previous + 1);
        setTables(null);
        setTablesError(null);
        setTablesLoading(false);
      } else {
        await loadTables(nextName);
      }
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setLoading(false);
    }
  };

  onSettled(() => {
    void loadDatabases();
  });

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
    void loadTables(database.name);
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
      await loadDatabases();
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
          <button
            type="button"
            class={shared["button"]}
            disabled={loading()}
            onClick={() => void loadDatabases()}
          >
            {loading() ? "更新中…" : "更新"}
          </button>
        </div>
      </header>

      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>
      <Show when={error() !== null && databases() !== null}>
        <Banner tone="error" onDismiss={() => setError(null)}>
          {error()}
        </Banner>
      </Show>

      <Show
        when={databases() !== null || (!loading() && error() === null)}
        fallback={
          <Show
            when={error() !== null && databases() === null}
            fallback={<LoadingState label="データベースを取得しています…" />}
          >
            <ErrorState message={error() ?? ""} onRetry={() => void loadDatabases()} />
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
                        <button
                          type="button"
                          class={[
                            styles["dbItem"],
                            selectedName() === database.name ? styles["dbItemSelected"] : undefined,
                          ]}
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
                        </button>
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
                      <button
                        type="button"
                        class={[shared["button"], shared["buttonDanger"]]}
                        title={
                          database().deletionProtection
                            ? "削除保護が有効なため削除できません"
                            : "データベースを削除"
                        }
                        disabled={database().deletionProtection}
                        onClick={() => openDelete(database())}
                      >
                        データベースを削除…
                      </button>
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
                    {(name) => (
                      <button
                        type="button"
                        class={[shared["button"], shared["buttonSmall"]]}
                        disabled={tablesLoading()}
                        onClick={() => void loadTables(name())}
                      >
                        再読み込み
                      </button>
                    )}
                  </Show>
                </div>
                <div class={shared["cardBody"]}>
                  <Show when={tablesError()}>
                    <ErrorState
                      message={tablesError() ?? ""}
                      onRetry={() => {
                        const name = selectedName();
                        if (name !== null) {
                          void loadTables(name);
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
                              <button
                                type="button"
                                class={styles["tableChip"]}
                                onClick={() => handleTableSelect(table)}
                              >
                                <span class={styles["tableChipName"]}>{table.name}</span>
                                <span class={styles["tableChipType"]}>{table.type || "table"}</span>
                              </button>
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
                    <button
                      type="button"
                      class={[shared["button"], shared["buttonPrimary"]]}
                      disabled={busy() !== null || selectedName() === null}
                      onClick={() => void runQuery()}
                    >
                      {busy() === "query" ? "実行中…" : "Query 実行"}
                    </button>
                    <button
                      type="button"
                      class={[shared["button"], shared["buttonDanger"]]}
                      disabled={busy() !== null || selectedName() === null}
                      onClick={() => handleExec()}
                    >
                      {busy() === "exec" ? "実行中…" : "Exec 実行"}
                    </button>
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
                                <tr>
                                  <For each={result().columns}>
                                    {(column) => <th scope="col">{column}</th>}
                                  </For>
                                </tr>
                              </thead>
                              <tbody>
                                <For each={parsedRows()}>
                                  {(row) => (
                                    <tr>
                                      <For each={result().columns}>
                                        {(_, index) => (
                                          <td class={styles["resultCell"]}>
                                            {row[index()] ?? "NULL"}
                                          </td>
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
                <button
                  type="button"
                  class={shared["button"]}
                  disabled={busy() !== null}
                  onClick={() => setConfirmExec(null)}
                >
                  キャンセル
                </button>
                <button
                  type="button"
                  class={[shared["button"], shared["buttonDanger"]]}
                  disabled={busy() !== null}
                  onClick={() => void executeWrite(confirm().database, confirm().sql)}
                >
                  {busy() === "exec" ? "実行中…" : "Exec を実行"}
                </button>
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
                <button
                  type="button"
                  class={shared["button"]}
                  disabled={deleteBusy()}
                  onClick={() => setDeleteTarget(null)}
                >
                  キャンセル
                </button>
                <button
                  type="button"
                  class={[shared["button"], shared["buttonDanger"]]}
                  disabled={deleteBusy() || target().deletionProtection}
                  onClick={() => void handleDeleteDatabase()}
                >
                  {deleteBusy() ? "削除中…" : "削除する"}
                </button>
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
