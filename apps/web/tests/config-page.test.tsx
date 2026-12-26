import { create } from "@bufbuild/protobuf";
import { EditorView } from "@codemirror/view";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  GetConfigResponseSchema,
  GetSchemaResponseSchema,
  DiffConfigResponseSchema,
  PushConfigResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { ConfigPage } from "../src/screens/config-page.js";
import { click, waitFor, findButton, setFieldValue, inputBySelector } from "./_dom.js";
import { fakeChange, createFakeClients, fakeConfigRevision } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

function editorOf(container: HTMLElement): EditorView {
  const editorElement = container.querySelector<HTMLElement>(".cm-editor");
  const view = editorElement === null ? null : EditorView.findFromDOM(editorElement);
  if (view === null) {
    throw new Error("エディターが見つかりません");
  }

  return view;
}

describe("ConfigPage", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  test("設定を読み込み、検証・差分・反映・スキーマ取得を実行する", async () => {
    // Arrange
    const clients = createFakeClients();
    const onRevision = vi.fn();
    const initial = fakeConfigRevision({
      yaml: "workloads: {}\n",
      revision: 3n,
    });
    const getConfig = vi.fn<typeof clients.config.getConfig>(async () =>
      create(GetConfigResponseSchema, { config: initial }),
    );
    clients.config.getConfig = getConfig;
    const diffConfig = vi
      .fn<typeof clients.config.diffConfig>()
      .mockResolvedValueOnce(
        create(DiffConfigResponseSchema, {
          diff: "--- a\n+++ b\n",
          valid: true,
          errors: [],
          changes: [
            fakeChange("change"),
            {
              ...fakeChange("add"),
              before: "",
              after: "added",
            },
            {
              ...fakeChange("remove"),
              before: "removed",
              after: "",
            },
          ],
        }),
      )
      .mockResolvedValueOnce(
        create(DiffConfigResponseSchema, {
          diff: "",
          valid: false,
          errors: ["bad yaml line 1"],
          changes: [],
        }),
      )
      .mockRejectedValueOnce(new ConnectError("diff timeout", Code.DeadlineExceeded));
    clients.config.diffConfig = diffConfig;
    let resolvePush!: (value: ReturnType<typeof createPushResponse>) => void;
    const pushConfig = vi.fn<typeof clients.config.pushConfig>(
      () =>
        new Promise((resolve) => {
          resolvePush = resolve;
        }),
    );
    clients.config.pushConfig = pushConfig;
    const getSchema = vi
      .fn<typeof clients.config.getSchema>()
      .mockResolvedValueOnce(create(GetSchemaResponseSchema, { schemaJson: '{"type":"object"}' }))
      .mockRejectedValueOnce(new ConnectError("schema failed", Code.Internal));
    clients.config.getSchema = getSchema;
    const createObjectUrl = vi.fn(() => "blob:schema");
    const revokeObjectUrl = vi.fn();
    Object.defineProperty(URL, "createObjectURL", {
      value: createObjectUrl,
      configurable: true,
    });
    Object.defineProperty(URL, "revokeObjectURL", {
      value: revokeObjectUrl,
      configurable: true,
    });
    const downloaded: string[] = [];
    const anchorClick = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
      this: HTMLAnchorElement,
    ) {
      downloaded.push(this.download);
    });
    const view = mountWithQueryClient(() => (
      <ConfigPage clients={clients} onRevision={onRevision} />
    ));

    // Act / Assert
    expect(view.container.textContent).toContain("設定を読み込んでいます…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("ベースリビジョン #3");
    });
    expect(onRevision).toHaveBeenCalledWith(initial);
    expect(view.container.textContent).toContain("リビジョン #3");
    expect(view.container.textContent).toContain("initial");
    expect(view.container.textContent).toContain("etag-0000000…");
    const editor = editorOf(view.container);
    editor.dispatch({
      changes: {
        to: 0,
        from: 0,
        insert: "# edited\n",
      },
    });
    await Promise.resolve();

    click(findButton(view.container, "検証・差分"));
    expect(findButton(view.container, "検証中…").disabled).toBe(true);
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定を検証しました。");
    });
    expect(diffConfig).toHaveBeenCalledWith({ yaml: "# edited\nworkloads: {}\n" });
    expect(view.container.textContent).toContain("検証結果と差分");
    expect(view.container.textContent).toContain("変更前");
    expect(view.container.textContent).toContain("変更後");
    expect(view.container.textContent).toContain("256Mi");
    expect(view.container.textContent).toContain("512Mi");
    expect(view.container.textContent).toContain("削除");
    expect(view.container.textContent).toContain("--- a");
    expect(view.container.textContent).toContain("有効");

    click(findButton(view.container, "検証・差分"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定の検証に失敗しました。");
    });
    expect(view.container.textContent).toContain("bad yaml line 1");
    expect(view.container.textContent).toContain("検証結果");
    expect(view.container.textContent).toContain("要修正");

    click(findButton(view.container, "検証・差分"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("応答がタイムアウトしました。 (diff timeout)");
    });

    setFieldValue(inputBySelector(view.container, "#config-message"), "update config");
    click(findButton(view.container, "反映"));
    expect(findButton(view.container, "反映中…").disabled).toBe(true);
    resolvePush(
      createPushResponse({
        yaml: "workloads: {}\n",
        changed: true,
        revision: 4n,
      }),
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定をリビジョン #4 として反映しました。");
    });
    expect(pushConfig).toHaveBeenCalledWith({
      yaml: "# edited\nworkloads: {}\n",
      force: false,
      message: "update config",
      baseRevision: 3n,
      artifactDigests: {},
    });
    expect(onRevision).toHaveBeenLastCalledWith(expect.objectContaining({ revision: 4n }));
    expect(inputBySelector(view.container, "#config-message").value).toBe("");
    await waitFor(() => {
      expect(view.container.textContent).toContain("ベースリビジョン #4");
    });

    click(findButton(view.container, "スキーマをダウンロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定スキーマをダウンロードしました。");
    });
    expect(getSchema).toHaveBeenCalledTimes(1);
    expect(anchorClick).toHaveBeenCalledTimes(1);
    expect(downloaded).toEqual(["motherbase-schema-r4.json"]);
    expect(createObjectUrl).toHaveBeenCalledTimes(1);
    expect(revokeObjectUrl).toHaveBeenCalledWith("blob:schema");

    click(findButton(view.container, "スキーマをダウンロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "サーバー内部エラーが発生しました。 (schema failed)",
      );
    });
  });

  test("変更なしの反映・競合・通常エラー・再読込を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const initial = fakeConfigRevision({
      yaml: "workloads: {}\n",
      revision: 5n,
    });
    const getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockResolvedValueOnce(create(GetConfigResponseSchema, { config: initial }))
      .mockResolvedValueOnce(
        create(GetConfigResponseSchema, {
          config: fakeConfigRevision({
            yaml: "workloads:\n  web: {}\n",
            revision: 6n,
          }),
        }),
      )
      .mockResolvedValueOnce(
        create(GetConfigResponseSchema, { config: fakeConfigRevision({ revision: 7n }) }),
      );
    clients.config.getConfig = getConfig;
    const pushConfig = vi
      .fn<typeof clients.config.pushConfig>()
      .mockResolvedValueOnce(
        create(PushConfigResponseSchema, {
          diff: "",
          config: fakeConfigRevision({ revision: 5n }),
          changed: false,
          changes: [],
        }),
      )
      .mockRejectedValueOnce(new ConnectError("conflict", Code.Aborted))
      .mockRejectedValueOnce(new ConnectError("invalid yaml", Code.InvalidArgument))
      .mockResolvedValueOnce(
        create(PushConfigResponseSchema, {
          diff: "",
          changed: true,
          changes: [],
        }),
      );
    clients.config.pushConfig = pushConfig;
    const onRevision = vi.fn();
    const view = mountWithQueryClient(() => (
      <ConfigPage clients={clients} onRevision={onRevision} />
    ));
    await waitFor(() => {
      expect(view.container.textContent).toContain("ベースリビジョン #5");
    });

    // Act / Assert
    click(findButton(view.container, "反映"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("変更はありませんでした。");
    });
    expect(view.container.textContent).toContain("ベースリビジョン #5");

    click(findButton(view.container, "反映"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定が競合しました。");
    });
    expect(view.container.textContent).toContain("(conflict)");
    click(findButton(view.container, "最新の設定を再読込"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("ベースリビジョン #6");
    });
    expect(getConfig).toHaveBeenCalledTimes(2);

    click(findButton(view.container, "反映"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("入力内容が正しくありません。 (invalid yaml)");
    });
    click(findButton(view.container, "反映"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定をリビジョン #7 として反映しました。");
    });
    expect(view.container.textContent).toContain("ベースリビジョン #7");
    expect(getConfig).toHaveBeenCalledTimes(3);
  });

  test("新規設定・読み込みエラー・再読込エラーを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockResolvedValueOnce(create(GetConfigResponseSchema, {}))
      .mockRejectedValueOnce(new ConnectError("reload failed", Code.Unavailable));
    clients.config.getConfig = getConfig;
    const pushConfig = vi.fn<typeof clients.config.pushConfig>().mockResolvedValueOnce(
      create(PushConfigResponseSchema, {
        diff: "",
        config: fakeConfigRevision({ revision: 2n }),
        changed: true,
        changes: [],
      }),
    );
    clients.config.pushConfig = pushConfig;
    const onRevision = vi.fn();
    const view = mountWithQueryClient(() => (
      <ConfigPage clients={clients} onRevision={onRevision} />
    ));

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("まだ設定がありません");
    });
    expect(view.container.textContent).toContain("新規 (ベースなし)");
    click(findButton(view.container, "反映"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定をリビジョン #2 として反映しました。");
    });
    expect(pushConfig).toHaveBeenCalledWith(expect.objectContaining({ baseRevision: 0n }));

    click(findButton(view.container, "再読込"));
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "サーバーに接続できません。起動状態を確認してください。 (reload failed)",
      );
    });
    expect(view.container.textContent).toContain("ベースリビジョン #2");

    const errorClients = createFakeClients();
    errorClients.config.getConfig = vi
      .fn<typeof errorClients.config.getConfig>()
      .mockRejectedValueOnce(new ConnectError("boot failed", Code.Internal))
      .mockResolvedValueOnce(
        create(GetConfigResponseSchema, { config: fakeConfigRevision({ revision: 8n }) }),
      );
    const errorView = mountWithQueryClient(() => <ConfigPage clients={errorClients} />);
    await waitFor(() => {
      expect(errorView.container.textContent).toContain("(boot failed)");
    });
    click(findButton(errorView.container, "再試行"));
    await waitFor(() => {
      expect(errorView.container.textContent).toContain("ベースリビジョン #8");
    });
  });

  test("反映中の編集を保持し、未保存の編集がある再読込は確認する", async () => {
    // Arrange
    const clients = createFakeClients();
    const initial = fakeConfigRevision({
      yaml: "workloads: {}\n",
      revision: 3n,
    });
    const reloaded = fakeConfigRevision({
      yaml: "fresh: true\n",
      revision: 5n,
    });
    const getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockResolvedValueOnce(create(GetConfigResponseSchema, { config: initial }))
      .mockResolvedValueOnce(create(GetConfigResponseSchema, { config: reloaded }));
    clients.config.getConfig = getConfig;
    let resolvePush!: (value: ReturnType<typeof createPushResponse>) => void;
    const pushConfig = vi.fn<typeof clients.config.pushConfig>(
      () =>
        new Promise((resolve) => {
          resolvePush = resolve;
        }),
    );
    clients.config.pushConfig = pushConfig;
    const view = mountWithQueryClient(() => <ConfigPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ベースリビジョン #3");
    });
    const editor = editorOf(view.container);
    editor.dispatch({
      changes: {
        to: 0,
        from: 0,
        insert: "# first edit\n",
      },
    });
    await Promise.resolve();

    // Act
    click(findButton(view.container, "反映"));
    await waitFor(() => {
      expect(editor.state.readOnly).toBe(true);
    });
    expect(editor.state.doc.toString()).toBe("# first edit\nworkloads: {}\n");
    editor.dispatch({
      changes: {
        to: 0,
        from: 0,
        insert: "# during push\n",
      },
    });
    resolvePush(
      createPushResponse({
        yaml: "server: normalized\n",
        changed: true,
        revision: 4n,
      }),
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain("反映中の編集内容を保持しています");
    });
    expect(editor.state.doc.toString()).toBe("# during push\n# first edit\nworkloads: {}\n");
    expect(editor.state.doc.toString()).not.toContain("server: normalized");
    expect(view.container.textContent).toContain("ベースリビジョン #4");

    click(findButton(view.container, "再読込"));
    expect(document.body.textContent).toContain("未保存の編集を破棄しますか？");
    expect(getConfig).toHaveBeenCalledTimes(1);
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(editor.state.doc.toString()).toBe("# during push\n# first edit\nworkloads: {}\n");

    click(findButton(view.container, "再読込"));
    click(findButton(document.body, "破棄して再読込"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("ベースリビジョン #5");
    });

    // Assert
    expect(getConfig).toHaveBeenCalledTimes(2);
    expect(editor.state.doc.toString()).toBe("fresh: true\n");
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });
});

function createPushResponse(options: { yaml: string; changed: boolean; revision: bigint }) {
  return create(PushConfigResponseSchema, {
    diff: "",
    config: fakeConfigRevision({
      yaml: options.yaml,
      revision: options.revision,
    }),
    changed: options.changed,
    changes: [],
  });
}
