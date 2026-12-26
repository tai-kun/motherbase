import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  ArtifactSchema,
  GetConfigResponseSchema,
  PushConfigResponseSchema,
  ListArtifactsResponseSchema,
  ListWorkloadsResponseSchema,
  UploadArtifactResponseSchema,
  RollbackWorkloadResponseSchema,
} from "@motherbase/api";
import { flush } from "solid-js";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { WorkloadsPage } from "../src/screens/workloads-page.js";
import {
  click,
  waitFor,
  findButton,
  setFieldValue,
  inputBySelector,
  selectBySelector,
} from "./_dom.js";
import {
  fakeArtifact,
  fakeWorkload,
  createFakeClients,
  fakeConfigRevision,
} from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

function setFileInput(input: HTMLInputElement, file: File): void {
  Object.defineProperty(input, "files", {
    value: [file],
    configurable: true,
  });
  input.dispatchEvent(new Event("change", { bubbles: true }));
  flush();
}

function createRollbackClients() {
  const clients = createFakeClients();
  clients.workloads.listWorkloads = vi.fn(async () =>
    create(ListWorkloadsResponseSchema, {
      workloads: [fakeWorkload({ activeGeneration: 2n })],
    }),
  );
  clients.artifacts.listArtifacts = vi.fn(async () =>
    create(ListArtifactsResponseSchema, {
      artifacts: [fakeArtifact({ generation: 1n }), fakeArtifact({ generation: 2n })],
    }),
  );
  return clients;
}

void describe("WorkloadsPage", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test("一覧・選択・詳細・成果物を表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [
          fakeWorkload({
            name: "web",
            status: "deployed",
            activeGeneration: 2n,
          }),
          fakeWorkload({
            name: "api",
            status: "pending",
            message: "",
            runtime: "",
            endpoint: "",
            visibility: "",
            readyReplicas: 0,
            desiredReplicas: 0,
            activeGeneration: 1n,
          }),
        ],
      }),
    );
    const listArtifacts = vi.fn<typeof clients.artifacts.listArtifacts>(async (request) =>
      create(ListArtifactsResponseSchema, {
        artifacts:
          request.workload === "web"
            ? [
                fakeArtifact({ generation: 1n }),
                fakeArtifact({ generation: 2n }),
                fakeArtifact({ generation: 0n }),
              ]
            : [],
      }),
    );
    clients.artifacts.listArtifacts = listArtifacts;
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);

    // Act / Assert
    expect(view.container.textContent).toContain("ワークロードを取得しています…");
    await waitFor(() => {
      expect(view.container.textContent).toContain("web-v2.wasm");
    });
    expect(view.container.textContent).toContain("Wasm");
    expect(view.container.textContent).toContain("公開");
    expect(view.container.textContent).toContain("稼働中");
    expect(view.container.textContent).toContain("保留中");
    expect(view.container.textContent).toContain("2 / 2");
    expect(view.container.textContent).toContain("sha256:abcde…");
    expect(view.container.textContent).toContain("有効");
    expect(view.container.textContent).toContain("web-v1.wasm");
    expect(view.container.textContent).toContain("1.0 KiB");
    expect(view.container.textContent).toContain("application/wasm");
    expect(listArtifacts).toHaveBeenCalledWith({ workload: "web" });

    const apiButton = findButton(view.container, "api");
    click(apiButton);
    await waitFor(() => {
      expect(listArtifacts).toHaveBeenLastCalledWith({ workload: "api" });
    });
    await waitFor(() => {
      expect(view.container.textContent).toContain("成果物がまだありません");
    });
    click(findButton(view.container, "api"));
    expect(listArtifacts).toHaveBeenCalledTimes(2);

    const rows = [...view.container.querySelectorAll<HTMLTableRowElement>("tbody tr")];
    const webRow = rows.find((row) => row.textContent?.includes("web") === true);
    click(webRow ?? document.body);
    await waitFor(() => {
      expect(listArtifacts).toHaveBeenLastCalledWith({ workload: "web" });
    });
    await waitFor(() => {
      expect(view.container.textContent).toContain("web-v2.wasm");
    });
  });

  test("空状態と初回エラー・再試行・更新エラーを処理する", async () => {
    // Arrange
    const emptyClients = createFakeClients();
    emptyClients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [] }),
    );
    const emptyView = mountWithQueryClient(() => <WorkloadsPage clients={emptyClients} />);
    await waitFor(() => {
      expect(emptyView.container.textContent).toContain("ワークロードがまだありません");
    });
    expect(emptyView.container.textContent).toContain("mb push");
    emptyView.unmount();

    const clients = createFakeClients();
    const listWorkloads = vi
      .fn<typeof clients.workloads.listWorkloads>()
      .mockRejectedValueOnce(new ConnectError("load failed", Code.Unavailable))
      .mockResolvedValueOnce(create(ListWorkloadsResponseSchema, { workloads: [fakeWorkload()] }))
      .mockRejectedValueOnce(new ConnectError("refresh failed", Code.Unavailable));
    clients.workloads.listWorkloads = listWorkloads;
    clients.artifacts.listArtifacts = vi.fn(async () =>
      create(ListArtifactsResponseSchema, { artifacts: [] }),
    );
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "サーバーに接続できません。起動状態を確認してください。 (load failed)",
      );
    });
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("有効世代");
    });
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(refresh failed)");
    });
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("(refresh failed)");
  });

  test("成果物取得エラーと再試行、選択されていない場合は空白を表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [fakeWorkload({ activeGeneration: 0n })],
      }),
    );
    const listArtifacts = vi
      .fn<typeof clients.artifacts.listArtifacts>()
      .mockRejectedValueOnce(new ConnectError("artifacts failed", Code.Unavailable))
      .mockResolvedValueOnce(
        create(ListArtifactsResponseSchema, { artifacts: [fakeArtifact({ generation: 1n })] }),
      );
    clients.artifacts.listArtifacts = listArtifacts;
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain("(artifacts failed)");
    });
    expect(view.container.textContent).toContain("再試行");
    const rollback = findButton(view.container, "ロールバック…");
    expect(rollback.disabled).toBe(true);
    click(findButton(view.container, "再試行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("web-v1.wasm");
    });
    expect(listArtifacts).toHaveBeenCalledTimes(2);
  });

  test("ロールバックの確認・対象世代選択・成功通知を処理する", async () => {
    // Arrange
    const clients = createRollbackClients();
    let resolveRollback!: (value: ReturnType<typeof createRollbackResponse>) => void;
    const rollbackWorkload = vi.fn<typeof clients.workloads.rollbackWorkload>(
      () =>
        new Promise((resolve) => {
          resolveRollback = resolve;
        }),
    );
    clients.workloads.rollbackWorkload = rollbackWorkload;
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ロールバック…");
    });

    // Act
    click(findButton(view.container, "ロールバック…"));
    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]');
    expect(dialog).not.toBeNull();
    const select = selectBySelector(document.body, "#rollback-generation");
    expect(select.options).toHaveLength(2);
    setFieldValue(select, "1");
    click(findButton(document.body, "ロールバックを実行"));
    expect(findButton(document.body, "実行中…").disabled).toBe(true);
    setFieldValue(select, "1");
    resolveRollback(
      create(RollbackWorkloadResponseSchema, {
        workload: fakeWorkload({ activeGeneration: 1n }),
      }),
    );

    // Assert
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "世代 #1へロールバックしました（現在の有効世代: #1）",
      );
    });
    expect(rollbackWorkload).toHaveBeenCalledWith({
      name: "web",
      generation: 1n,
    });
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    await waitFor(() => {
      expect(clients.workloads.listWorkloads).toHaveBeenCalledTimes(2);
    });
    click(findButton(view.container, "通知を閉じる"));
    expect(view.container.textContent).not.toContain("ロールバックしました");
  });

  test("成果物ファイルを読み込み、進捗を表示してアップロードし一覧を更新する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [
          fakeWorkload({
            name: "web",
            runtime: "wasm",
          }),
        ],
      }),
    );
    const listArtifacts = vi
      .fn<typeof clients.artifacts.listArtifacts>()
      .mockResolvedValueOnce(
        create(ListArtifactsResponseSchema, { artifacts: [fakeArtifact({ generation: 1n })] }),
      )
      .mockResolvedValueOnce(
        create(ListArtifactsResponseSchema, {
          artifacts: [fakeArtifact({ generation: 1n }), fakeArtifact({ generation: 2n })],
        }),
      );
    clients.artifacts.listArtifacts = listArtifacts;
    let resolveUpload!: (value: ReturnType<typeof createUploadResponse>) => void;
    const uploadArtifact = vi.fn<typeof clients.artifacts.uploadArtifact>(
      () =>
        new Promise((resolve) => {
          resolveUpload = resolve;
        }),
    );
    clients.artifacts.uploadArtifact = uploadArtifact;
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("web-v1.wasm");
    });
    const file = new File(["wasm-bytes"], "app.wasm", { type: "" });
    setFileInput(inputBySelector(view.container, "#artifact-upload-file"), file);
    expect(view.container.textContent).toContain("選択中: app.wasm（10 B）");

    // Act
    click(findButton(view.container, "成果物をアップロード"));
    await waitFor(() => {
      expect(uploadArtifact).toHaveBeenCalledTimes(1);
    });
    expect(findButton(view.container, "アップロード中…").disabled).toBe(true);
    expect(view.container.textContent).toContain("成果物をアップロード中…");
    resolveUpload(createUploadResponse());
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "成果物「app.wasm」をアップロードしました（世代 #2）",
      );
    });

    // Assert
    expect(uploadArtifact).toHaveBeenCalledWith({
      content: new TextEncoder().encode("wasm-bytes"),
      filename: "app.wasm",
      workload: "web",
      mediaType: "application/wasm",
    });
    expect(listArtifacts).toHaveBeenCalledTimes(2);
    expect(view.container.textContent).toContain("web-v2.wasm");
    expect(view.container.textContent).not.toContain("選択中:");
    expect(findButton(view.container, "成果物をアップロード").disabled).toBe(false);
  });

  test("成果物アップロードの検証と RPC エラーを処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [
          fakeWorkload({
            name: "web",
            runtime: "wasm",
          }),
        ],
      }),
    );
    const uploadArtifact = vi
      .fn<typeof clients.artifacts.uploadArtifact>()
      .mockRejectedValueOnce(new ConnectError("upload failed", Code.InvalidArgument));
    clients.artifacts.uploadArtifact = uploadArtifact;
    clients.artifacts.listArtifacts = vi.fn(async () =>
      create(ListArtifactsResponseSchema, { artifacts: [] }),
    );
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.querySelector("#artifact-upload-file")).not.toBeNull();
    });
    const fileInput = inputBySelector(view.container, "#artifact-upload-file");

    // Act / Assert
    setFileInput(fileInput, new File(["js"], "app.js", { type: "text/javascript" }));
    click(findButton(view.container, "成果物をアップロード"));
    expect(view.container.textContent).toContain(
      "Wasm ワークロードには .wasm ファイルを選択してください。",
    );
    expect(uploadArtifact).not.toHaveBeenCalled();

    setFileInput(fileInput, new File(["x"], "app.wasm", { type: "" }));
    click(findButton(view.container, "成果物をアップロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("入力内容が正しくありません。 (upload failed)");
    });
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
    expect(findButton(view.container, "成果物をアップロード").disabled).toBe(false);
  });

  test("アップロードした成果物を現在の設定へ有効化し、状態を再取得する", async () => {
    // Arrange
    const clients = createFakeClients();
    const targetDigest = "sha256:newdigest";
    const listWorkloads = vi
      .fn<typeof clients.workloads.listWorkloads>()
      .mockResolvedValueOnce(
        create(ListWorkloadsResponseSchema, {
          workloads: [
            fakeWorkload({
              name: "web",
              status: "pending",
              runtime: "wasm",
              activeDigest: "sha256:olddigest",
              activeGeneration: 1n,
            }),
          ],
        }),
      )
      .mockResolvedValue(
        create(ListWorkloadsResponseSchema, {
          workloads: [
            fakeWorkload({
              name: "web",
              status: "deployed",
              runtime: "wasm",
              activeDigest: targetDigest,
              activeGeneration: 2n,
            }),
          ],
        }),
      );
    clients.workloads.listWorkloads = listWorkloads;
    const listArtifacts = vi
      .fn<typeof clients.artifacts.listArtifacts>()
      .mockResolvedValueOnce(
        create(ListArtifactsResponseSchema, { artifacts: [fakeArtifact({ generation: 1n })] }),
      )
      .mockResolvedValue(
        create(ListArtifactsResponseSchema, {
          artifacts: [fakeArtifact({ generation: 1n }), fakeArtifact({ generation: 2n })],
        }),
      );
    clients.artifacts.listArtifacts = listArtifacts;
    clients.artifacts.uploadArtifact = vi.fn(async () =>
      create(UploadArtifactResponseSchema, {
        artifact: create(ArtifactSchema, {
          active: false,
          digest: targetDigest,
          filename: "app.wasm",
          workload: "web",
          createdAt: "2026-01-02T03:04:05Z",
          mediaType: "application/wasm",
          sizeBytes: 10n,
          generation: 2n,
        }),
      }),
    );
    const configYaml = "workloads:\n  web:\n    runtime: wasm-isolate\n";
    const getConfig = vi.fn<typeof clients.config.getConfig>(async () =>
      create(GetConfigResponseSchema, {
        config: fakeConfigRevision({
          yaml: configYaml,
          revision: 7n,
        }),
      }),
    );
    clients.config.getConfig = getConfig;
    let resolvePush!: (value: ReturnType<typeof createPushResponse>) => void;
    const pushConfig = vi.fn<typeof clients.config.pushConfig>(
      () =>
        new Promise((resolve) => {
          resolvePush = resolve;
        }),
    );
    clients.config.pushConfig = pushConfig;
    const onRevision = vi.fn();
    const view = mountWithQueryClient(() => (
      <WorkloadsPage clients={clients} onRevision={onRevision} />
    ));
    await waitFor(() => {
      expect(view.container.textContent).toContain("web-v1.wasm");
    });
    setFileInput(
      inputBySelector(view.container, "#artifact-upload-file"),
      new File(["wasm-bytes"], "app.wasm", { type: "" }),
    );
    click(findButton(view.container, "成果物をアップロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("まだ有効ではありません");
    });

    // Act
    click(findButton(view.container, "有効化"));
    await waitFor(() => {
      expect(pushConfig).toHaveBeenCalledTimes(1);
    });
    expect(getConfig).toHaveBeenCalledWith({});
    expect(pushConfig).toHaveBeenCalledWith({
      yaml: configYaml,
      force: false,
      message: "成果物「app.wasm」を有効化",
      baseRevision: 7n,
      artifactDigests: { web: targetDigest },
    });
    expect(findButton(view.container, "有効化中…").disabled).toBe(true);
    resolvePush(
      create(PushConfigResponseSchema, {
        diff: "",
        config: fakeConfigRevision({ revision: 8n }),
        changed: true,
        changes: [],
      }),
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain(
        "成果物「app.wasm」を有効化しました（リビジョン #8）。",
      );
    });

    // Assert
    expect(onRevision).toHaveBeenCalledWith(expect.objectContaining({ revision: 8n }));
    await waitFor(() => {
      expect(listWorkloads).toHaveBeenCalledTimes(2);
    });
    expect(listArtifacts).toHaveBeenCalledTimes(3);
    expect(view.container.textContent).toContain(targetDigest);
    expect(view.container.textContent).toContain("稼働中");
    expect(view.container.textContent).not.toContain("まだ有効ではありません");
    expect(
      [...view.container.querySelectorAll("button")].some(
        (button) => button.textContent === "有効化",
      ),
    ).toBe(false);
  });

  test("有効化の設定取得失敗・競合・変更なしを処理して再試行できる", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [
          fakeWorkload({
            name: "web",
            runtime: "wasm",
            activeDigest: "sha256:olddigest",
            activeGeneration: 1n,
          }),
        ],
      }),
    );
    clients.artifacts.listArtifacts = vi.fn(async () =>
      create(ListArtifactsResponseSchema, { artifacts: [fakeArtifact({ generation: 1n })] }),
    );
    clients.artifacts.uploadArtifact = vi.fn(async () => createUploadResponse());
    const configYaml = "workloads: {}\n";
    const getConfig = vi
      .fn<typeof clients.config.getConfig>()
      .mockRejectedValueOnce(new ConnectError("get failed", Code.Unavailable))
      .mockResolvedValue(
        create(GetConfigResponseSchema, {
          config: fakeConfigRevision({
            yaml: configYaml,
            revision: 7n,
          }),
        }),
      );
    clients.config.getConfig = getConfig;
    const pushConfig = vi
      .fn<typeof clients.config.pushConfig>()
      .mockRejectedValueOnce(new ConnectError("conflict", Code.Aborted))
      .mockResolvedValueOnce(
        create(PushConfigResponseSchema, {
          diff: "",
          config: fakeConfigRevision({ revision: 9n }),
          changed: false,
          changes: [],
        }),
      );
    clients.config.pushConfig = pushConfig;
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("web-v1.wasm");
    });
    setFileInput(
      inputBySelector(view.container, "#artifact-upload-file"),
      new File(["wasm-bytes"], "app.wasm", { type: "" }),
    );
    click(findButton(view.container, "成果物をアップロード"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("まだ有効ではありません");
    });

    // Act / Assert
    click(findButton(view.container, "有効化"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(get failed)");
    });
    expect(view.container.textContent).toContain("まだ有効ではありません");

    click(findButton(view.container, "有効化"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("設定が競合しました。");
    });
    expect(view.container.textContent).toContain("(conflict)");
    expect(view.container.textContent).toContain("まだ有効ではありません");

    click(findButton(view.container, "有効化"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("すでに有効です");
    });
    expect(pushConfig).toHaveBeenCalledTimes(2);
    expect(getConfig).toHaveBeenCalledTimes(3);
    expect(view.container.textContent).not.toContain("まだ有効ではありません");
  });

  test("直前の世代へのロールバックと失敗・キャンセルを処理する", async () => {
    // Arrange
    const clients = createRollbackClients();
    const rollbackWorkload = vi
      .fn<typeof clients.workloads.rollbackWorkload>()
      .mockResolvedValueOnce(create(RollbackWorkloadResponseSchema, {}))
      .mockRejectedValueOnce(new ConnectError("rollback failed", Code.FailedPrecondition));
    clients.workloads.rollbackWorkload = rollbackWorkload;
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ロールバック…");
    });

    // Act
    click(findButton(view.container, "ロールバック…"));
    click(findButton(document.body, "ロールバックを実行"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("web を直前の世代へロールバックしました。");
    });
    expect(rollbackWorkload).toHaveBeenLastCalledWith({
      name: "web",
      generation: 0n,
    });

    click(findButton(view.container, "ロールバック…"));
    click(findButton(document.body, "ロールバックを実行"));
    await waitFor(() => {
      expect(document.body.textContent).toContain("(rollback failed)");
    });
    click(findButton(document.body, "キャンセル"));

    // Assert
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });
});

function createRollbackResponse() {
  return create(RollbackWorkloadResponseSchema, {
    workload: fakeWorkload({ activeGeneration: 1n }),
  });
}

function createUploadResponse() {
  return create(UploadArtifactResponseSchema, {
    artifact: fakeArtifact({ generation: 2n }),
  });
}

function createPushResponse() {
  return create(PushConfigResponseSchema, {
    diff: "",
    config: fakeConfigRevision({ revision: 8n }),
    changed: true,
    changes: [],
  });
}
