import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import {
  LogEntrySchema,
  ListLogsResponseSchema,
  ListArtifactsResponseSchema,
  ListWorkloadsResponseSchema,
} from "@motherbase/api";
import type { LogEntry } from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { LogsPage } from "../src/screens/logs-page.js";
import { WorkloadsPage } from "../src/screens/workloads-page.js";
import { click, waitFor, findButton, setFieldValue } from "./_dom.js";
import { fakeArtifact, fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const screensDir = resolve(testsDir, "..", "src", "screens");

const screenSources = {
  kv: readFileSync(resolve(screensDir, "kv-page.tsx"), "utf8"),
  s3: readFileSync(resolve(screensDir, "s3-page.tsx"), "utf8"),
  logs: readFileSync(resolve(screensDir, "logs-page.tsx"), "utf8"),
  config: readFileSync(resolve(screensDir, "config-page.tsx"), "utf8"),
  sqlite: readFileSync(resolve(screensDir, "sqlite-page.tsx"), "utf8"),
  overview: readFileSync(resolve(screensDir, "overview-page.tsx"), "utf8"),
  workloads: readFileSync(resolve(screensDir, "workloads-page.tsx"), "utf8"),
} as const;

type ScreenName = keyof typeof screenSources;

const screens: ScreenName[] = ["config", "workloads", "sqlite", "s3", "kv", "logs", "overview"];

function sharedImports(source: string): Set<string> {
  const names = new Set<string>();
  const pattern =
    /import\s*\{([^}]+)\}\s*from\s*"\.\.\/components\/(?:ui|button|input|select)\.js"/g;
  for (const match of source.matchAll(pattern)) {
    for (const raw of (match[1] ?? "").split(",")) {
      const name = raw.trim();
      if (name !== "") {
        names.add(name);
      }
    }
  }

  return names;
}

void describe("Stage 5c-2: 残り 7 画面の共有プリミティブ置換（構造契約）", () => {
  test("7 画面とも素の <button> JSX を廃止している", () => {
    for (const name of screens) {
      expect(/<button[\s>]/u.test(screenSources[name]), `${name}: <button`).toBe(false);
    }
  });

  test("7 画面とも素の <input> JSX を廃止している", () => {
    for (const name of screens) {
      expect(/<input[\s>]/u.test(screenSources[name]), `${name}: <input`).toBe(false);
    }
  });

  test("7 画面とも素の <select> JSX を廃止している", () => {
    for (const name of screens) {
      expect(/<select[\s>]/u.test(screenSources[name]), `${name}: <select`).toBe(false);
    }
  });

  test('7 画面とも shared["button…"] 旧経路を廃止している', () => {
    for (const name of screens) {
      expect(screenSources[name].includes('shared["button'), `${name}: shared["button…"]`).toBe(
        false,
      );
    }
  });

  test('7 画面とも shared["input…"] / shared["select…"] 旧経路を廃止している', () => {
    for (const name of screens) {
      expect(screenSources[name].includes('shared["input'), `${name}: shared["input…"]`).toBe(
        false,
      );
      expect(screenSources[name].includes('shared["select'), `${name}: shared["select…"]`).toBe(
        false,
      );
    }
  });

  test("7 画面とも共有 Button を import している", () => {
    for (const name of screens) {
      expect(sharedImports(screenSources[name]).has("Button"), `${name}: Button`).toBe(true);
    }
  });

  test("Input を使う画面（config / workloads / s3 / kv / logs）は共有 Input を import している", () => {
    for (const name of ["config", "workloads", "s3", "kv", "logs"] as const) {
      expect(sharedImports(screenSources[name]).has("Input"), `${name}: Input`).toBe(true);
    }
  });

  test("Select を使う画面（workloads / logs）は共有 Select を import している", () => {
    for (const name of ["workloads", "logs"] as const) {
      expect(sharedImports(screenSources[name]).has("Select"), `${name}: Select`).toBe(true);
    }
  });
});

void describe("Stage 5c-2: id・ラベル契約の維持（workloads 画面の動作 smoke）", () => {
  test("共有プリミティブ経由でも #artifact-upload-file / #rollback-generation とラベルを維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [fakeWorkload({ name: "web" })],
      }),
    );
    clients.artifacts.listArtifacts = vi.fn(async () =>
      create(ListArtifactsResponseSchema, {
        artifacts: [fakeArtifact()],
      }),
    );
    const view = mountWithQueryClient(() => <WorkloadsPage clients={clients} />);
    await waitFor(() => {
      expect(view.container.textContent).toContain("ワークロードの詳細");
    });

    // Act
    click(findButton(view.container, "ロールバック…"));

    // Assert
    const dialog = document.body.querySelector<HTMLElement>('[role="dialog"]');
    expect(dialog).not.toBeNull();
    const rollbackSelect = dialog?.querySelector<HTMLSelectElement>("#rollback-generation");
    expect(rollbackSelect).not.toBeNull();
    expect(rollbackSelect?.tagName).toBe("SELECT");
    expect(dialog?.querySelector('label[for="rollback-generation"]')?.textContent).toContain(
      "ロールバック先",
    );
    click(findButton(document.body, "キャンセル"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    expect(
      view.container.querySelector('label[for="artifact-upload-file"]')?.textContent,
    ).toContain("ファイル");
    expect(
      view.container.querySelector('label[for="artifact-upload-media-type"]')?.textContent,
    ).toContain("メディアタイプ（任意）");
    const fileInput = view.container.querySelector<HTMLInputElement>("#artifact-upload-file");
    const mediaTypeInput = view.container.querySelector<HTMLInputElement>(
      "#artifact-upload-media-type",
    );
    expect(fileInput?.tagName).toBe("INPUT");
    expect(fileInput?.type).toBe("file");
    expect(mediaTypeInput?.tagName).toBe("INPUT");
  });
});

void describe("Stage 5c-2: id・ラベル契約の維持（logs 画面の動作 smoke）", () => {
  test("共有プリミティブ経由でも #log-workload / #log-level / #log-query でフィルターできる", async () => {
    // Arrange
    const clients = createFakeClients();
    const initialEntries = [
      logEntry(1n, "started service", { attrsJson: "{}" }),
      logEntry(2n, "failed request", {
        level: "error",
        source: "http",
        workload: "api",
      }),
    ];
    clients.logs.listLogs = vi.fn(async (request) =>
      create(ListLogsResponseSchema, {
        entries:
          request.query === "needle"
            ? [
                logEntry(3n, "needle line", {
                  level: "error",
                  workload: "web",
                }),
              ]
            : request.level === ""
              ? initialEntries
              : initialEntries.filter((entry) => entry.level === request.level),
      }),
    );
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, {
        workloads: [fakeWorkload({ name: "web" }), fakeWorkload({ name: "api" })],
      }),
    );
    const view = mountWithQueryClient(() => <LogsPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.querySelector("#log-workload")).not.toBeNull();
      expect(view.container.querySelector("#log-level")).not.toBeNull();
      expect(view.container.querySelector("#log-query")).not.toBeNull();
      expect(view.container.querySelector<HTMLSelectElement>("#log-workload")?.options.length).toBe(
        3,
      );
    });
    const workloadsSelect = view.container.querySelector<HTMLSelectElement>("#log-workload");
    expect(workloadsSelect?.tagName).toBe("SELECT");
    expect(view.container.querySelector('label[for="log-workload"]')?.textContent).toContain(
      "ワークロード",
    );
    expect(view.container.querySelector('label[for="log-level"]')?.textContent).toContain("レベル");
    expect(view.container.querySelector('label[for="log-query"]')?.textContent).toContain(
      "検索クエリ",
    );

    setFieldValue(workloadsSelect!, "web");
    setFieldValue(view.container.querySelector<HTMLSelectElement>("#log-level")!, "error");
    setFieldValue(view.container.querySelector<HTMLInputElement>("#log-query")!, "needle");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("needle line");
    });
    expect(view.container.textContent).not.toContain("failed request");

    setFieldValue(view.container.querySelector<HTMLInputElement>("#log-query")!, "");
    click(findButton(view.container, "履歴を取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("failed request");
    });
    expect(view.container.textContent).not.toContain("started service");
  });
});

function logEntry(id: bigint, message: string, options: EntryOptions = {}): LogEntry {
  return create(LogEntrySchema, {
    id,
    level: options.level ?? "info",
    source: options.source ?? "app",
    message,
    workload: options.workload ?? "web",
    attrsJson: options.attrsJson ?? "{}",
    timestamp: "2026-01-02T03:04:05Z",
  });
}

interface EntryOptions {
  readonly level?: string;
  readonly source?: string;
  readonly workload?: string;
  readonly attrsJson?: string;
}
