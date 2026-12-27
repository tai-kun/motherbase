import { spawn } from "node:child_process";
import type { ChildProcess } from "node:child_process";
import { randomBytes } from "node:crypto";
import { rmSync, mkdirSync, existsSync, mkdtempSync } from "node:fs";
import { createServer as createNetServer } from "node:net";
import { tmpdir, hostname as osHostname } from "node:os";
import { join, resolve } from "node:path";

import { test as base } from "playwright/test";

import { createDiagnostics, formatDiagnostics } from "./_diagnostics.ts";
import type { Diagnostics } from "./_diagnostics.ts";
import { FakeOidc } from "./_oidc.ts";
import { seedFull } from "./_seed.ts";
import type { SeedData } from "./_seed.ts";

const HOST = "127.0.0.1";
const ADMIN_HOST = "localhost";
const WORKLOAD_HOST = "mb.localhost";
const ROOT = resolve(import.meta.dirname, "..", "..");
const CONTROL_BINARY = join(ROOT, "dist", "motherbase");
const CLI_BINARY = join(ROOT, "dist", "mb");
const WORKERD_BINARY = join(ROOT, "node_modules", "workerd", "bin", "workerd");
const POLL_TIMEOUT_MS = 30_000;
const POLL_INTERVAL_MS = 250;
const PROCESS_SHUTDOWN_TIMEOUT_MS = 5000;
const LOG_RING_LIMIT = 400;

export const ADMIN_USERNAME = "admin";
export const OIDC_CLIENT_ID = "motherbase-e2e";

const CLEANED_ENV_KEYS = [
  "KUBECONFIG",
  "MOTHERBASE_KUBECONFIG",
  "KUBERNETES_SERVICE_HOST",
  "KUBERNETES_SERVICE_PORT",
  "MOTHERBASE_API_URL",
  "MOTHERBASE_URL",
  "MOTHERBASE_TOKEN",
  "MOTHERBASE_DATA_DIR",
  "MOTHERBASE_LISTEN",
  "MOTHERBASE_CONTROL_URL",
  "MOTHERBASE_PUBLIC_URL",
  "MOTHERBASE_ISOLATE_RUNNER_URL",
  "MOTHERBASE_PROBE_LISTEN",
  "MOTHERBASE_WORKERD_BIN",
  "MOTHERBASE_RUNTIME_DIR",
  "MOTHERBASE_INTERNAL_SECRET",
  "MOTHERBASE_BOOTSTRAP_TOKEN",
  "MOTHERBASE_BOOTSTRAP_TOKEN_FILE",
  "MOTHERBASE_ADMIN_PASSWORD",
  "MOTHERBASE_SECURE_COOKIES",
  "MOTHERBASE_NAMESPACE",
  "MOTHERBASE_IMAGE",
];

const secretsToRedact = new Set<string>();

interface RoleProcess {
  readonly child: ChildProcess;
  exitPromise: Promise<void>;
  readonly lines: string[];
  exited: boolean;
  exitCode: number | null;
  readonly name: string;
  signal: NodeJS.Signals | null;
  spawnError: Error | null;
}

export interface StartBackendOptions {
  readonly seed: "empty" | "full";
}

export interface BackendHandle {
  readonly adminPassword: string;
  readonly adminUsername: string;
  readonly baseUrl: string;
  readonly bootstrapToken: string;
  readonly hostname: string;
  readonly oidc: FakeOidc;
  readonly oidcClientSecret: string;
  readonly oidcIssuer: string;
  readonly runSuffix: string;
  readonly runnerUrl: string;
  readonly workloadUrl: string;
  readonly tempRoot: string;
  readonly workDir: string;
  apiToken: string;
  logs(maxLines?: number): string[];
  redact(value: string): string;
  registerSecret(value: string): string;
  seeded: SeedData | null;
  stop(): Promise<void>;
}

const liveHandles = new Set<BackendHandle>();
const liveSyncCleanups = new Set<() => void>();

process.once("exit", () => {
  for (const cleanup of liveSyncCleanups) {
    cleanup();
  }
});

function registerSecret(value: string): string {
  if (value !== "") {
    secretsToRedact.add(value);
  }

  return value;
}

function redactText(value: string): string {
  let text = value;
  const ordered = [...secretsToRedact].sort((left, right) => right.length - left.length);
  for (const secret of ordered) {
    text = text.split(secret).join("[redacted]");
  }

  return text;
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolvePromise) => {
    setTimeout(resolvePromise, ms);
  });
}

function buildCleanEnv(overrides: Readonly<Record<string, string>> = {}): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = { ...process.env };
  for (const key of CLEANED_ENV_KEYS) {
    delete env[key];
  }

  return {
    ...env,
    ...overrides,
  };
}

function ensurePrerequisites(): void {
  if (!existsSync(CONTROL_BINARY)) {
    throw new Error('missing dist/motherbase; run "mise run build" first');
  }
  if (!existsSync(CLI_BINARY)) {
    throw new Error('missing dist/mb; run "mise run build" first');
  }
  if (!existsSync(WORKERD_BINARY)) {
    throw new Error(
      'missing workerd binary at node_modules/workerd/bin/workerd; run "mise run setup" first',
    );
  }
}

function makeTempRoot(): string {
  const preferred = "/tmp/opencode";
  const base = existsSync(preferred) ? preferred : tmpdir();

  return mkdtempSync(join(base, `motherbase-browser-${process.pid}-`));
}

function isPortBindable(port: number): Promise<boolean> {
  return new Promise((resolvePromise, rejectPromise) => {
    const server = createNetServer();
    server.unref();
    server.once("error", (error: NodeJS.ErrnoException) => {
      if (error.code === "EADDRINUSE" || error.code === "EACCES") {
        resolvePromise(false);

        return;
      }
      rejectPromise(error);
    });
    server.listen(
      {
        host: HOST,
        port,
        exclusive: true,
      },
      () => {
        server.close((error) => {
          if (error) {
            rejectPromise(error);

            return;
          }
          resolvePromise(true);
        });
      },
    );
  });
}

async function pickFreePort(): Promise<number> {
  for (let attempt = 0; attempt < 5; attempt += 1) {
    const port = await new Promise<number>((resolvePromise, rejectPromise) => {
      const server = createNetServer();
      server.unref();
      server.once("error", rejectPromise);
      server.listen(
        {
          host: HOST,
          port: 0,
          exclusive: true,
        },
        () => {
          const address = server.address();
          if (address === null || typeof address === "string") {
            server.close();
            rejectPromise(new Error(`failed to determine a free port on ${HOST}`));

            return;
          }
          const selected = address.port;
          server.close((error) => {
            if (error) {
              rejectPromise(error);

              return;
            }
            resolvePromise(selected);
          });
        },
      );
    });
    if (await isPortBindable(port)) {
      return port;
    }
  }
  throw new Error(`unable to find a bindable free port on ${HOST}`);
}

function pushLogLine(role: RoleProcess, streamName: string, line: string): void {
  if (line === "") {
    return;
  }
  role.lines.push(`[${role.name}:${streamName}] ${line}`);
  if (role.lines.length > LOG_RING_LIMIT) {
    role.lines.splice(0, role.lines.length - LOG_RING_LIMIT);
  }
}

function startRoleProcess(
  roles: RoleProcess[],
  name: string,
  args: readonly string[],
  env: NodeJS.ProcessEnv,
): RoleProcess {
  const child = spawn(CONTROL_BINARY, [...args], {
    cwd: ROOT,
    env,
    stdio: ["ignore", "pipe", "pipe"],
    detached: true,
  });
  const role: RoleProcess = {
    name,
    child,
    lines: [],
    exited: false,
    signal: null,
    exitCode: null,
    spawnError: null,
    exitPromise: Promise.resolve(),
  };
  const buffers: Record<"stderr" | "stdout", string> = {
    stderr: "",
    stdout: "",
  };
  const consume =
    (streamName: "stderr" | "stdout") =>
    (chunk: Buffer): void => {
      buffers[streamName] += chunk.toString("utf8");
      let index = buffers[streamName].indexOf("\n");
      while (index >= 0) {
        const line = buffers[streamName].slice(0, index).replace(/\r$/u, "");
        buffers[streamName] = buffers[streamName].slice(index + 1);
        pushLogLine(role, streamName, line);
        index = buffers[streamName].indexOf("\n");
      }
    };
  child.stdout?.on("data", consume("stdout"));
  child.stderr?.on("data", consume("stderr"));
  const exitPromise = new Promise<void>((resolvePromise) => {
    let settled = false;
    const finish = (code: number | null, signal: NodeJS.Signals | null): void => {
      if (settled) {
        return;
      }
      settled = true;
      role.exited = true;
      role.exitCode = code;
      role.signal = signal;
      for (const streamName of ["stderr", "stdout"] as const) {
        const remainder = buffers[streamName].trim();
        if (remainder !== "") {
          pushLogLine(role, streamName, remainder);
        }
      }
      resolvePromise();
    };
    child.once("close", finish);
    child.once("error", (error) => {
      role.spawnError = error;
      pushLogLine(role, "error", error.message);
      if (child.pid === undefined) {
        finish(null, null);
      }
    });
  });
  role.exitPromise = exitPromise;
  roles.push(role);

  return role;
}

function roleExitLabel(role: RoleProcess): string {
  if (role.spawnError !== null) {
    return `spawn error ${role.spawnError.message}`;
  }
  if (role.signal !== null) {
    return `signal ${role.signal}`;
  }

  return `code ${role.exitCode ?? "unknown"}`;
}

async function waitForRoleExit(role: RoleProcess, timeoutMs: number): Promise<boolean> {
  if (role.exited) {
    return true;
  }
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<boolean>((resolvePromise) => {
    timer = setTimeout(() => {
      resolvePromise(false);
    }, timeoutMs);
  });
  try {
    await Promise.race([role.exitPromise.then(() => true), timeout]);

    return role.exited;
  } finally {
    if (timer !== undefined) {
      clearTimeout(timer);
    }
  }
}

function signalRole(role: RoleProcess, signal: NodeJS.Signals): void {
  if (role.exited || role.child.pid === undefined) {
    return;
  }
  try {
    process.kill(-role.child.pid, signal);
  } catch {
    try {
      role.child.kill(signal);
    } catch {
      // Process already exited.
    }
  }
}

async function stopRoleProcess(role: RoleProcess): Promise<void> {
  if (role.exited) {
    return;
  }
  signalRole(role, "SIGTERM");
  if (await waitForRoleExit(role, PROCESS_SHUTDOWN_TIMEOUT_MS)) {
    return;
  }
  signalRole(role, "SIGKILL");
  if (!(await waitForRoleExit(role, 2500))) {
    throw new Error(`${role.name} did not exit after SIGKILL`);
  }
}

function roleLogTail(role: RoleProcess, maxLines = 100): string {
  return redactText(role.lines.slice(-maxLines).join("\n"));
}

async function waitForEndpoint(
  role: RoleProcess,
  url: string,
  allowedStatuses: readonly string[],
  timeoutMs = POLL_TIMEOUT_MS,
): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  let lastFailure = "no response";
  while (Date.now() < deadline) {
    if (role.exited) {
      throw new Error(
        `${role.name} exited with ${roleExitLabel(role)} before ${url} became ready\n${roleLogTail(role)}`,
      );
    }
    try {
      const response = await fetch(url, { signal: AbortSignal.timeout(3000) });
      const text = await response.text();
      let payload: unknown = null;
      try {
        payload = JSON.parse(text);
      } catch {
        payload = null;
      }
      const status =
        typeof payload === "object" &&
        payload !== null &&
        "status" in payload &&
        typeof payload.status === "string"
          ? payload.status
          : "";
      if (response.status === 200 && allowedStatuses.includes(status)) {
        return;
      }
      lastFailure = `HTTP ${response.status}, body ${JSON.stringify(text.slice(0, 200))}`;
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `${url} did not report ${allowedStatuses.join("/")} within ${timeoutMs}ms: ${lastFailure}\n${roleLogTail(role)}`,
  );
}

export async function startBackend(options: StartBackendOptions): Promise<BackendHandle> {
  ensurePrerequisites();
  const tempRoot = makeTempRoot();
  const controlDataDir = join(tempRoot, "control-data");
  const runnerDataDir = join(tempRoot, "runner-data");
  const workDir = join(tempRoot, "work");
  mkdirSync(controlDataDir, { recursive: true });
  mkdirSync(runnerDataDir, { recursive: true });
  mkdirSync(workDir, { recursive: true });

  const controlPort = await pickFreePort();
  let runnerPort = await pickFreePort();
  while (runnerPort === controlPort) {
    runnerPort = await pickFreePort();
  }
  const baseUrl = `http://${ADMIN_HOST}:${controlPort}`;
  const internalControlUrl = `http://${HOST}:${controlPort}`;
  const workloadUrl = `http://${WORKLOAD_HOST}:${controlPort}`;
  const runnerUrl = `http://${HOST}:${runnerPort}`;
  const internalSecret = registerSecret(randomBytes(32).toString("base64url"));
  const bootstrapToken = registerSecret(`mbadmin_${randomBytes(32).toString("base64url")}`);
  const adminPassword = registerSecret(randomBytes(24).toString("base64url"));
  const oidcClientSecret = registerSecret(randomBytes(24).toString("base64url"));
  const runSuffix = randomBytes(3).toString("hex");
  const roles: RoleProcess[] = [];
  let oidc: FakeOidc | null = null;
  let stopPromise: Promise<void> | null = null;

  const syncCleanup = (): void => {
    for (const role of roles) {
      if (role.child.pid !== undefined) {
        try {
          process.kill(-role.child.pid, "SIGKILL");
        } catch {
          // Process already exited.
        }
      }
    }
    try {
      rmSync(tempRoot, {
        force: true,
        recursive: true,
      });
    } catch {
      // Best-effort process-exit cleanup.
    }
  };

  const stopAll = async (): Promise<void> => {
    if (stopPromise === null) {
      stopPromise = (async () => {
        const errors: string[] = [];
        for (const role of [...roles].reverse()) {
          try {
            await stopRoleProcess(role);
          } catch (error) {
            errors.push(
              `stop ${role.name}: ${error instanceof Error ? error.message : String(error)}`,
            );
          }
        }
        if (oidc !== null) {
          try {
            await oidc.close();
          } catch (error) {
            errors.push(
              `close fake OIDC server: ${error instanceof Error ? error.message : String(error)}`,
            );
          }
        }
        try {
          rmSync(tempRoot, {
            force: true,
            recursive: true,
          });
        } catch (error) {
          errors.push(`remove temp dir: ${error instanceof Error ? error.message : String(error)}`);
        }
        if (errors.length > 0) {
          throw new Error(redactText(`backend teardown failed:\n${errors.join("\n")}`));
        }
      })();
    }

    return stopPromise;
  };

  try {
    const oidcServer = await FakeOidc.start({
      clientId: OIDC_CLIENT_ID,
      clientSecret: oidcClientSecret,
    });
    oidc = oidcServer;

    const control = startRoleProcess(
      roles,
      "control",
      ["control"],
      buildCleanEnv({
        MOTHERBASE_LISTEN: `${HOST}:${controlPort}`,
        MOTHERBASE_DATA_DIR: controlDataDir,
        MOTHERBASE_PUBLIC_URL: baseUrl,
        MOTHERBASE_CONTROL_URL: internalControlUrl,
        MOTHERBASE_BOOTSTRAP_TOKEN: bootstrapToken,
        MOTHERBASE_INTERNAL_SECRET: internalSecret,
        MOTHERBASE_ISOLATE_RUNNER_URL: runnerUrl,
      }),
    );
    await waitForEndpoint(control, `${baseUrl}/healthz`, ["ok"]);
    await waitForEndpoint(control, `${baseUrl}/readyz`, ["ok"]);

    const runner = startRoleProcess(
      roles,
      "isolate-runner",
      ["isolate-runner"],
      buildCleanEnv({
        MOTHERBASE_LISTEN: `${HOST}:${runnerPort}`,
        MOTHERBASE_DATA_DIR: runnerDataDir,
        MOTHERBASE_CONTROL_URL: internalControlUrl,
        MOTHERBASE_WORKERD_BIN: WORKERD_BINARY,
        MOTHERBASE_PROBE_LISTEN: `${HOST}:0`,
        MOTHERBASE_INTERNAL_SECRET: internalSecret,
      }),
    );
    await waitForEndpoint(runner, `${runnerUrl}/healthz`, ["ok"]);
    await waitForEndpoint(runner, `${runnerUrl}/readyz`, ["ready"]);

    const handle: BackendHandle = {
      logs: (maxLines = 100): string[] => {
        const lines = roles.flatMap((role) => role.lines).map((line) => redactText(line));

        return maxLines <= 0 ? [] : lines.slice(-maxLines);
      },
      oidc: oidcServer,
      stop: async (): Promise<void> => {
        try {
          await stopAll();
        } finally {
          liveHandles.delete(handle);
          liveSyncCleanups.delete(syncCleanup);
        }
      },
      redact: redactText,
      seeded: null,
      baseUrl,
      workDir,
      apiToken: "",
      hostname: osHostname(),
      tempRoot,
      runnerUrl,
      runSuffix,
      oidcIssuer: oidcServer.issuer,
      workloadUrl,
      adminPassword,
      adminUsername: ADMIN_USERNAME,
      bootstrapToken,
      registerSecret,
      oidcClientSecret,
    };
    liveHandles.add(handle);
    liveSyncCleanups.add(syncCleanup);

    if (options.seed === "full") {
      try {
        handle.seeded = await seedFull(handle);
      } catch (error) {
        await handle.stop().catch(() => undefined);
        const message = error instanceof Error ? error.message : String(error);
        throw new Error(redactText(message), { cause: error });
      }
    }

    return handle;
  } catch (error) {
    await stopAll().catch(() => undefined);
    const message = error instanceof Error ? error.message : String(error);
    throw new Error(redactText(message), { cause: error });
  }
}

interface TestFixtures {
  readonly diagnostics: Diagnostics;
  readonly fresh: BackendHandle;
}

interface WorkerFixtures {
  readonly backend: BackendHandle;
}

export const test = base.extend<TestFixtures, WorkerFixtures>({
  // oxlint-disable-next-line no-empty-pattern -- Playwright fixture callbacks must use object destructuring.
  fresh: async ({}, provide, testInfo) => {
    const handle = await startBackend({ seed: "empty" });
    await provide(handle);
    if (testInfo.status !== testInfo.expectedStatus) {
      const logs = handle.logs(200);
      if (logs.length > 0) {
        await testInfo.attach("server-logs", {
          body: logs.join("\n"),
          contentType: "text/plain",
        });
      }
    }
    await handle.stop();
  },
  backend: [
    // oxlint-disable-next-line no-empty-pattern -- Playwright fixture callbacks must use object destructuring.
    async ({}, provide) => {
      const handle = await startBackend({ seed: "full" });
      await provide(handle);
      await handle.stop();
    },
    { scope: "worker" },
  ],
  diagnostics: [
    async ({ context }, provide, testInfo) => {
      const diagnostics = createDiagnostics();
      for (const page of context.pages()) {
        diagnostics.attachPage(page);
      }
      context.on("page", (page) => {
        diagnostics.attachPage(page);
      });
      await provide(diagnostics);
      const issues = diagnostics.issues();
      const failed = testInfo.status !== testInfo.expectedStatus;
      if (failed) {
        if (issues.length > 0) {
          await testInfo.attach("browser-diagnostics", {
            body: formatDiagnostics(issues),
            contentType: "text/plain",
          });
        }
        let index = 0;
        for (const handle of liveHandles) {
          index += 1;
          const logs = handle.logs(200);
          if (logs.length > 0) {
            await testInfo.attach(`server-logs-${index}`, {
              body: logs.join("\n"),
              contentType: "text/plain",
            });
          }
        }

        return;
      }
      diagnostics.assertClean();
    },
    { auto: true },
  ],
});

export { expect } from "playwright/test";
