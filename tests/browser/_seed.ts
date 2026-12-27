import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

import type { BackendHandle } from "./_server.ts";

const ROOT = resolve(import.meta.dirname, "..", "..");
const CLI_BINARY = join(ROOT, "dist", "mb");
const POLL_TIMEOUT_MS = 30_000;
const POLL_INTERVAL_MS = 250;
const ADMIN_PASSWORD_ENV = "MOTHERBASE_E2E_ADMIN_PASSWORD";

const CLEANED_CLI_ENV_KEYS = [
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

export const GATEWAY_MARKER = "render-e2e-ok\n";
export const WORKLOAD_NAME = "ui-demo";
export const WORKLOAD_ROUTE = "/ui-demo";

export interface CliOptions {
  readonly env?: Readonly<Record<string, string>>;
  readonly input?: string;
  readonly timeoutMs?: number;
  readonly token?: string | null;
}

export interface CliResult {
  readonly stderr: string;
  readonly stdout: string;
}

export interface PushResult extends CliResult {
  readonly revision: number;
}

export interface SeedData {
  readonly artifactPath: string;
  readonly configPath: string;
  readonly configRevision: number;
  readonly digest1: string;
  readonly marker: string;
  readonly runSuffix: string;
  readonly workloadName: string;
  readonly workloadRoute: string;
}

export interface SeedOptions {
  readonly apiToken?: string;
}

export interface WorkloadStatus {
  readonly activeDigest: string;
  readonly activeGeneration: number;
  readonly endpoint: string;
  readonly message: string;
  readonly name: string;
  readonly status: string;
}

export type JsonValue =
  | boolean
  | null
  | number
  | string
  | readonly JsonValue[]
  | { readonly [key: string]: JsonValue };
export type JsonObject = { readonly [key: string]: JsonValue };

function isRecord(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function readString(record: JsonObject, key: string): string {
  const value = record[key];

  return typeof value === "string" ? value : "";
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolvePromise) => {
    setTimeout(resolvePromise, ms);
  });
}

function buildCliEnv(overrides: Readonly<Record<string, string>> = {}): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = { ...process.env };
  for (const key of CLEANED_CLI_ENV_KEYS) {
    delete env[key];
  }

  return {
    ...env,
    ...overrides,
  };
}

function parseTokenCreateOutput(output: string): string {
  const match = /^token:\s*(mb_\S+)\s*$/mu.exec(output);
  const token = match?.[1]?.trim() ?? "";
  if (token === "") {
    throw new Error("mb token create output did not contain an mb_ API token");
  }

  return token;
}

export function cliMb(
  handle: BackendHandle,
  args: readonly string[],
  options: CliOptions = {},
): CliResult {
  const token = options.token === undefined ? handle.apiToken : options.token;
  const commandArgs = ["--api-url", handle.baseUrl];
  if (token !== null && token !== "") {
    commandArgs.push("--token", token);
  }
  commandArgs.push(...args);
  const result = spawnSync(CLI_BINARY, commandArgs, {
    cwd: handle.workDir,
    encoding: "utf8",
    env: buildCliEnv(options.env),
    maxBuffer: 16 * 1024 * 1024,
    timeout: options.timeoutMs ?? 60_000,
    ...(options.input !== undefined ? { input: options.input } : null),
  });
  const stdout = String(result.stdout ?? "");
  const stderr = String(result.stderr ?? "");
  const label = `mb ${args[0] ?? ""}`.trim();
  if (result.error !== undefined) {
    throw new Error(handle.redact(`${label} failed to start: ${result.error.message}`));
  }
  if (result.status !== 0) {
    const detail = handle.redact(`${stderr}\n${stdout}`).trim().slice(0, 4000);
    throw new Error(
      `${label} exited with code ${result.status ?? "null"}${detail === "" ? "" : `:\n${detail}`}`,
    );
  }

  return {
    stderr,
    stdout,
  };
}

export function createAdminTokenViaCli(
  handle: BackendHandle,
  options: { readonly name?: string; readonly role?: string } = {},
): string {
  const bootstrapFile = join(handle.workDir, "bootstrap-token");
  writeFileSync(bootstrapFile, `${handle.bootstrapToken}\n`, { mode: 0o600 });
  chmodSync(bootstrapFile, 0o600);
  const result = cliMb(
    handle,
    [
      "token",
      "create",
      options.name ?? "e2e-admin",
      "--role",
      options.role ?? "admin",
      "--bootstrap-token-file",
      bootstrapFile,
      "--admin-username",
      handle.adminUsername,
      "--admin-password-env",
      ADMIN_PASSWORD_ENV,
    ],
    {
      env: { [ADMIN_PASSWORD_ENV]: handle.adminPassword },
      token: null,
    },
  );
  const token = parseTokenCreateOutput(result.stdout);
  handle.apiToken = handle.registerSecret(token);

  return handle.apiToken;
}

export async function connectJson(
  handle: BackendHandle,
  path: string,
  body: JsonObject = {},
  token?: string,
): Promise<JsonObject> {
  const bearer = token ?? handle.apiToken;
  if (bearer === "") {
    throw new Error(`Connect call ${path} requires an API token`);
  }
  const response = await fetch(`${handle.baseUrl}${path}`, {
    body: JSON.stringify(body),
    method: "POST",
    signal: AbortSignal.timeout(20_000),
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${bearer}`,
      "Connect-Protocol-Version": "1",
    },
  });
  const text = await response.text();
  let parsed: unknown;
  try {
    parsed = text === "" ? {} : JSON.parse(text);
  } catch {
    parsed = null;
  }
  if (!response.ok) {
    const detail = isRecord(parsed)
      ? [parsed["code"], parsed["message"] ?? parsed["error"]]
          .filter((value): value is string => typeof value === "string" && value !== "")
          .join(": ")
      : text.slice(0, 300);
    throw new Error(
      handle.redact(
        `${path} failed with HTTP ${response.status}${detail === "" ? "" : `: ${detail}`}`,
      ),
    );
  }
  if (!isRecord(parsed)) {
    throw new Error(`${path} returned a non-JSON response`);
  }

  return parsed;
}

export function pushConfigCli(
  handle: BackendHandle,
  yamlFile: string,
  message: string,
): PushResult {
  const result = cliMb(handle, ["push", "-f", yamlFile, "-m", message]);
  const revisionMatch = /revision:\s*(\d+)/u.exec(result.stdout);
  const revision = Number(revisionMatch?.[1] ?? "0");
  if (!/changed:\s*true/u.test(result.stdout) || revision < 1) {
    throw new Error(
      handle.redact(`mb push output was unexpected:\n${result.stdout}\n${result.stderr}`),
    );
  }

  return {
    ...result,
    revision,
  };
}

export async function waitWorkload(
  handle: BackendHandle,
  name: string,
  expectedStatus: string,
  generation: number,
  timeoutMs = POLL_TIMEOUT_MS,
): Promise<WorkloadStatus> {
  const deadline = Date.now() + timeoutMs;
  let lastFailure = "no workload status returned";
  while (Date.now() < deadline) {
    try {
      const response = await connectJson(
        handle,
        "/motherbase.v1.WorkloadService/ListWorkloads",
        {},
      );
      const rawWorkloads: unknown = response["workloads"];
      const workloads: readonly unknown[] = Array.isArray(rawWorkloads) ? rawWorkloads : [];
      let workload: WorkloadStatus | null = null;
      for (const entry of workloads) {
        if (!isRecord(entry) || readString(entry, "name") !== name) {
          continue;
        }
        workload = {
          name: readString(entry, "name"),
          status: readString(entry, "status"),
          message: readString(entry, "message"),
          endpoint: readString(entry, "endpoint"),
          activeDigest: readString(entry, "activeDigest"),
          activeGeneration: Number(entry["activeGeneration"] ?? 0),
        };
        break;
      }
      if (workload === null) {
        lastFailure = `workload ${name} missing from list`;
      } else if (workload.status === expectedStatus && workload.activeGeneration === generation) {
        return workload;
      } else {
        lastFailure = `workload ${name} status=${JSON.stringify(workload.status)} generation=${workload.activeGeneration} message=${JSON.stringify(workload.message)}`;
        if (
          workload.status !== expectedStatus &&
          ["error", "missing_artifact", "unsupported"].includes(workload.status)
        ) {
          throw new Error(
            `workload ${name} reached terminal status ${workload.status}: ${workload.message}`,
          );
        }
      }
    } catch (error) {
      if (
        error instanceof Error &&
        (error.message.startsWith(`workload ${name} reached terminal status`) ||
          error.message.includes("failed with HTTP"))
      ) {
        throw error;
      }
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    handle.redact(
      `workload ${name} did not reach ${expectedStatus} generation ${generation} within ${timeoutMs}ms: ${lastFailure}`,
    ),
  );
}

export function renderWorkloadScript(marker = GATEWAY_MARKER): string {
  return `export default {
  async fetch() {
    return new Response(${JSON.stringify(marker)}, {
      headers: { "content-type": "text/plain; charset=utf-8" },
    });
  },
};
`;
}

export function renderConfigYaml(handle: BackendHandle): string {
  return `project:
  name: motherbase-e2e
  env: prod
auth:
  mode: builtin
  builtin:
    password_enabled: true
    passkey:
      enabled: true
      rp_id: "localhost"
      rp_name: "MotherBase E2E"
      origins:
        - "${handle.baseUrl}"
        - "${handle.baseUrl.replace("127.0.0.1", "localhost")}"
    oidc:
      enabled: true
      issuer_url: "${handle.oidcIssuer}"
      client_id: motherbase-e2e
      client_secret_ref: OIDC_CLIENT_SECRET
      redirect_url: "${handle.baseUrl}/auth/oidc/callback"
      allowed_emails:
        - oidc-admin@example.com
        - oidc-viewer@example.com
      role_mappings:
        - email: oidc-admin@example.com
          role: admin
        - email: oidc-viewer@example.com
          role: viewer
      require_email_verified: true
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
    deletion_protection: true
  aux:
    type: sqlite
  empty:
    type: sqlite
kv:
  cache: {}
  jobs: {}
buckets:
  assets: {}
  photos: {}
workloads:
  ui-demo:
    runtime: js-isolate
    artifact: ui-demo.js
    visibility: public
    triggers:
      - type: http
        route: /ui-demo
        methods: [GET]
`;
}

export function writeSeedFiles(handle: BackendHandle): {
  readonly configPath: string;
  readonly artifactPath: string;
} {
  mkdirSync(handle.workDir, { recursive: true });
  const artifactPath = join(handle.workDir, "ui-demo.js");
  const configPath = join(handle.workDir, "motherbase.yaml");
  writeFileSync(artifactPath, renderWorkloadScript(), { mode: 0o644 });
  writeFileSync(configPath, renderConfigYaml(handle), { mode: 0o644 });

  return {
    configPath,
    artifactPath,
  };
}

export async function fetchGatewayMarker(
  handle: BackendHandle,
  expectedBody = GATEWAY_MARKER,
): Promise<{ readonly body: string; readonly status: number; readonly contentType: string }> {
  const response = await fetch(`${handle.workloadUrl}${WORKLOAD_ROUTE}`, {
    signal: AbortSignal.timeout(5000),
  });
  const body = await response.text();
  const contentType = response.headers.get("content-type") ?? "";
  if (response.status !== 200 || body !== expectedBody || !contentType.includes("text/plain")) {
    throw new Error(
      handle.redact(
        `GET ${WORKLOAD_ROUTE} returned HTTP ${response.status} content-type ${JSON.stringify(contentType)} body ${JSON.stringify(body.slice(0, 200))}`,
      ),
    );
  }

  return {
    body,
    status: response.status,
    contentType,
  };
}

export async function waitForGatewayMarker(
  handle: BackendHandle,
  expectedBody = GATEWAY_MARKER,
  timeoutMs = POLL_TIMEOUT_MS,
): Promise<{ readonly body: string; readonly status: number; readonly contentType: string }> {
  const deadline = Date.now() + timeoutMs;
  let lastFailure = "no gateway response";
  while (Date.now() < deadline) {
    try {
      return await fetchGatewayMarker(handle, expectedBody);
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    handle.redact(
      `GET ${WORKLOAD_ROUTE} did not return ${JSON.stringify(expectedBody)} within ${timeoutMs}ms: ${lastFailure}`,
    ),
  );
}

async function execSql(
  handle: BackendHandle,
  database: string,
  sql: string,
  params?: readonly unknown[],
  expectedRowsAffected?: number,
): Promise<void> {
  const response = await connectJson(handle, "/motherbase.v1.SQLiteService/Exec", {
    database,
    ...(params === undefined ? null : { paramsJson: JSON.stringify(params) }),
    sql,
  });
  const rowsAffected = Number(response["rowsAffected"] ?? 0);
  if (expectedRowsAffected !== undefined && rowsAffected !== expectedRowsAffected) {
    throw new Error(
      `SQLite Exec on ${database} affected ${rowsAffected} rows, expected ${expectedRowsAffected}: ${sql}`,
    );
  }
}

async function setKv(
  handle: BackendHandle,
  namespace: string,
  key: string,
  value: string | Buffer,
): Promise<void> {
  const bytes = typeof value === "string" ? Buffer.from(value) : value;
  await connectJson(handle, "/motherbase.v1.KVService/Set", {
    key,
    value: bytes.toString("base64"),
    namespace,
  });
}

async function putObject(
  handle: BackendHandle,
  bucket: string,
  key: string,
  content: string,
): Promise<void> {
  const response = await connectJson(handle, "/motherbase.v1.S3Service/PutObject", {
    key,
    bucket,
    content: Buffer.from(content).toString("base64"),
    contentType: "text/plain",
  });
  if (!isRecord(response["object"]) || readString(response["object"], "key") !== key) {
    throw new Error(`S3 PutObject response was unexpected for ${bucket}/${key}`);
  }
}

export async function seedFull(
  handle: BackendHandle,
  options: SeedOptions = {},
): Promise<SeedData> {
  if (handle.seeded !== null) {
    return handle.seeded;
  }
  if (options.apiToken !== undefined && options.apiToken.trim() !== "") {
    handle.apiToken = handle.registerSecret(options.apiToken.trim());
  } else if (handle.apiToken === "") {
    createAdminTokenViaCli(handle);
  }

  const { configPath, artifactPath } = writeSeedFiles(handle);
  const artifactContent = readFileSync(artifactPath);
  const digest1 = createHash("sha256").update(artifactContent).digest("hex");

  const oidcSecretResult = cliMb(handle, ["secret", "set", "OIDC_CLIENT_SECRET", "--stdin"], {
    input: handle.oidcClientSecret,
  });
  if (!oidcSecretResult.stdout.includes("name: OIDC_CLIENT_SECRET")) {
    throw new Error("mb secret set OIDC_CLIENT_SECRET output did not include metadata");
  }
  if (
    oidcSecretResult.stdout.includes(handle.oidcClientSecret) ||
    oidcSecretResult.stderr.includes(handle.oidcClientSecret)
  ) {
    throw new Error("mb secret set echoed the OIDC client secret");
  }

  const push = pushConfigCli(handle, configPath, "render seed");
  await waitWorkload(handle, WORKLOAD_NAME, "deployed", 1);
  await waitForGatewayMarker(handle);

  await execSql(
    handle,
    "main",
    "CREATE TABLE render_items (id INTEGER PRIMARY KEY, title TEXT, note TEXT)",
  );
  await execSql(handle, "main", "INSERT INTO render_items (id, title, note) VALUES (?, ?, ?)", [
    1,
    "hello-render",
    "first note",
  ]);
  await execSql(handle, "main", "INSERT INTO render_items (id, title, note) VALUES (?, ?, ?)", [
    2,
    "second-render",
    null,
  ]);
  await execSql(handle, "aux", "CREATE TABLE aux_items (id INTEGER PRIMARY KEY, label TEXT)");
  await execSql(handle, "aux", "INSERT INTO aux_items (id, label) VALUES (?, ?)", [1, "aux-label"]);

  await setKv(handle, "cache", "render-key", "render-value");
  await setKv(handle, "cache", "render-bin", Buffer.from([0xff, 0x00, 0x41]));
  await setKv(handle, "jobs", "render-job", "render-job-value");

  await putObject(handle, "assets", "render/hello.txt", "hello render s3\n");
  await putObject(handle, "photos", "cat-note.txt", "meow render\n");

  const seedSecret = handle.registerSecret("render-seed-secret-value");
  const secretResult = cliMb(handle, ["secret", "set", "RENDER_SEED_SECRET", "--stdin"], {
    input: seedSecret,
  });
  if (!secretResult.stdout.includes("name: RENDER_SEED_SECRET")) {
    throw new Error("mb secret set RENDER_SEED_SECRET output did not include metadata");
  }
  if (secretResult.stdout.includes(seedSecret) || secretResult.stderr.includes(seedSecret)) {
    throw new Error("mb secret set echoed the RENDER_SEED_SECRET value");
  }

  const seeded: SeedData = {
    marker: GATEWAY_MARKER,
    digest1,
    runSuffix: handle.runSuffix,
    configPath,
    artifactPath,
    workloadName: WORKLOAD_NAME,
    workloadRoute: WORKLOAD_ROUTE,
    configRevision: push.revision,
  };
  handle.seeded = seeded;

  return seeded;
}
