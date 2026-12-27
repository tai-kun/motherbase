#!/usr/bin/env node

import { spawn, spawnSync } from "node:child_process";
import { createHash, randomBytes } from "node:crypto";
import {
  rmSync,
  chmodSync,
  mkdirSync,
  existsSync,
  mkdtempSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createServer } from "node:net";
import { tmpdir, homedir } from "node:os";
import { join, resolve } from "node:path";

import { ROOT } from "./lib/project-paths.mjs";

const INIT_TIMEOUT_MS = 300_000;
const POLL_TIMEOUT_MS = 60_000;
const DEPLOY_TIMEOUT_MS = 180_000;
const POLL_INTERVAL_MS = 1000;
const KUBECTL_TIMEOUT_MS = 60_000;
const HOST = "127.0.0.1";
const ADMIN_HOST = "localhost";
const WORKLOAD_HOST = "mb.localhost";
const WORKLOAD_NAME = "e2e-js";
const WORKLOAD_ROUTE = "/e2e-js";
const POD_WORKLOAD_NAME = "e2e-pod";
const POD_WORKLOAD_ROUTE = "/e2e-pod";
const POD_WORKLOAD_B_NAME = "e2e-pod-b";
const POD_WORKLOAD_B_ROUTE = "/e2e-pod-b";
const CROSS_NAMESPACE_NAME = "motherbase-e2e-crossns";
const CROSS_NAMESPACE_PROBE_POD = "crossns-probe";
const INTERNAL_TLS_SERVICE_PORT = 443;
const ADMIN_PASSWORD_ENV = "MOTHERBASE_E2E_ADMIN_PASSWORD";
const DEFAULT_KUBECONFIG_PATH = join(homedir(), ".kube", "config");

const NAMESPACE = "motherbase";
const IMAGE = "motherbase:dev";
const DEFAULT_INOTIFY_PATH = "/proc/sys/fs/inotify/max_user_instances";
const MIN_INOTIFY_MAX_USER_INSTANCES = 1024;

let activeChild = null;
let cleanupStarted = false;

export function parseHostPort(raw) {
  if (raw === undefined) {
    return null;
  }
  const value = String(raw).trim();
  if (!/^\d+$/u.test(value)) {
    throw new Error(
      `MOTHERBASE_E2E_PORT must be an integer between 1 and 65535, got ${JSON.stringify(raw)}`,
    );
  }
  const port = Number(value);
  if (!Number.isSafeInteger(port) || port < 1 || port > 65_535) {
    throw new Error(
      `MOTHERBASE_E2E_PORT must be an integer between 1 and 65535, got ${JSON.stringify(raw)}`,
    );
  }
  return port;
}

export function clusterNameForPid(pid, suffix = randomBytes(4).toString("hex")) {
  const normalized = String(suffix).trim();
  if (!/^[a-z0-9]+$/u.test(normalized)) {
    throw new Error(`invalid cluster name suffix ${JSON.stringify(suffix)}`);
  }
  return `motherbase-e2e-${pid}-${normalized}`;
}

export function chooseUniqueClusterName(pid, exists) {
  const attempts = 5;
  for (let attempt = 0; attempt < attempts; attempt += 1) {
    const name = clusterNameForPid(pid);
    if (!exists(name)) {
      return name;
    }
  }
  throw new Error(
    `unable to find an unused k3d cluster name for PID ${pid} after ${attempts} attempts; delete stale motherbase-e2e-* clusters and retry`,
  );
}

export function readInotifyMaxUserInstances(
  path = process.env.MOTHERBASE_E2E_INOTIFY_PATH || DEFAULT_INOTIFY_PATH,
) {
  const raw = readFileSync(path, "utf8").trim();
  if (!/^\d+$/u.test(raw)) {
    throw new Error(
      `invalid fs.inotify.max_user_instances value ${JSON.stringify(raw)} in ${path}`,
    );
  }
  const value = Number(raw);
  if (!Number.isSafeInteger(value)) {
    throw new Error(
      `invalid fs.inotify.max_user_instances value ${JSON.stringify(raw)} in ${path}`,
    );
  }
  return value;
}

export function assertInotifyLimitAvailable(options = {}) {
  const path = options.path ?? process.env.MOTHERBASE_E2E_INOTIFY_PATH ?? DEFAULT_INOTIFY_PATH;
  const minimum = options.min ?? MIN_INOTIFY_MAX_USER_INSTANCES;
  let current;
  try {
    current = readInotifyMaxUserInstances(path);
  } catch (error) {
    throw new Error(
      `cannot read fs.inotify.max_user_instances from ${path}: ${error instanceof Error ? error.message : String(error)}`,
      { cause: error },
    );
  }
  if (current < minimum) {
    throw new Error(
      `fs.inotify.max_user_instances is ${current} (minimum ${minimum}) in ${path}; k3s needs more inotify instances. ` +
        `Temporary fix: /usr/sbin/sysctl -w fs.inotify.max_user_instances=1024. ` +
        `Persistent fix: add "fs.inotify.max_user_instances = 1024" to /etc/sysctl.d/99-motherbase.conf and run /usr/sbin/sysctl --system. ` +
        `This preflight is read-only and does not change host settings.`,
    );
  }
  return current;
}

export function isPortBindable(port, host = HOST) {
  return new Promise((resolvePromise, rejectPromise) => {
    const server = createServer();
    server.unref();
    server.once("error", (error) => {
      if (error.code === "EADDRINUSE" || error.code === "EACCES") {
        resolvePromise(false);
        return;
      }
      rejectPromise(error);
    });
    server.listen(
      {
        host,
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

export async function assertHostPortAvailable(port, host = HOST) {
  if (!(await isPortBindable(port, host))) {
    throw new Error(
      `host port ${port} on ${host} is already in use; set MOTHERBASE_E2E_PORT to an unused port or unset it to auto-select a free port`,
    );
  }
}

export function pickFreeHostPort(host = HOST) {
  return new Promise((resolvePromise, rejectPromise) => {
    const server = createServer();
    server.unref();
    server.once("error", rejectPromise);
    server.listen(
      {
        host,
        port: 0,
        exclusive: true,
      },
      () => {
        const address = server.address();
        if (!address || typeof address === "string") {
          server.close();
          rejectPromise(new Error(`failed to determine a free port on ${host}`));
          return;
        }
        const port = address.port;
        server.close((error) => {
          if (error) {
            rejectPromise(error);
            return;
          }
          resolvePromise(port);
        });
      },
    );
  });
}

export function parseBootstrapToken(output) {
  const match = String(output).match(/^Bootstrap token:\s*([^\s]+)/mu);
  if (!match || match[1] === "") {
    throw new Error("bootstrap token not found in mb init output");
  }
  return match[1];
}

export function parseTokenCreateOutput(output) {
  const match = String(output).match(/^token:\s*([^\s]+)\s*$/mu);
  if (!match || match[1] === "") {
    throw new Error("API token not found in mb token create output");
  }
  if (!match[1].startsWith("mb_")) {
    throw new Error("mb token create output did not contain an mb_ API token");
  }
  return match[1];
}

export function sanitizeOutput(value, secrets = []) {
  let text = String(value ?? "");
  for (const secret of secrets) {
    if (typeof secret === "string" && secret.length > 0) {
      text = text.split(secret).join("[REDACTED]");
    }
  }
  text = text.replaceAll(/^Bootstrap token:.*$/gmu, "Bootstrap token: [REDACTED]");
  text = text.replaceAll(/^token:\s*mb_\S+.*$/gmu, "token: [REDACTED]");
  text = text.replaceAll(/mbadmin_[A-Za-z0-9_-]+/gu, "[REDACTED]");
  text = text.replaceAll(/mb_[A-Za-z0-9]+_[A-Za-z0-9_-]+/gu, "[REDACTED]");
  return text;
}

function parseWebUiDocument(html) {
  const text = String(html);
  const titleMatch = text.match(/<title[^>]*>([^<]*)<\/title>/iu);
  const title = titleMatch ? titleMatch[1].trim() : "";
  const assetPaths = [];
  for (const match of text.matchAll(/(?:src|href)=["'](\/assets\/[^"']+)["']/gu)) {
    assetPaths.push(match[1]);
  }
  return {
    title,
    hasRoot: /id=["']root["']/u.test(text),
    assetPaths,
  };
}

function renderWorkerdWorkerScript(marker = "e2e-js-v1") {
  return `export default {
  async fetch() {
    return new Response(${JSON.stringify(marker)} + "\\n", {
      headers: { "content-type": "text/plain; charset=utf-8" },
    });
  },
};
`;
}

function renderJsPodScript(marker = "e2e-pod-v1") {
  return `const http = require("node:http");
const port = Number(process.env.PORT);
const server = http.createServer((request, response) => {
  response.writeHead(200, { "content-type": "text/plain; charset=utf-8" });
  response.end(${JSON.stringify(marker)} + "\\n");
});
server.listen(port, "127.0.0.1");
`;
}

export function renderE2EConfigYaml() {
  return `project:
  name: motherbase-e2e
  env: prod
auth:
  mode: builtin
  builtin:
    password_enabled: true
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
    extensions: [fts5, sqlite-vec]
kv:
  cache: {}
buckets:
  assets: {}
workloads:
  ${WORKLOAD_NAME}:
    runtime: js-isolate
    artifact: ${WORKLOAD_NAME}.js
    visibility: public
    replicas: 1
    egress: deny
    triggers:
      - type: http
        route: ${WORKLOAD_ROUTE}
        methods: [GET]
  ${POD_WORKLOAD_NAME}:
    runtime: js-pod
    artifact: ${POD_WORKLOAD_NAME}.js
    visibility: public
    replicas: 1
    egress: deny
    triggers:
      - type: http
        route: ${POD_WORKLOAD_ROUTE}
        methods: [GET]
  ${POD_WORKLOAD_B_NAME}:
    runtime: js-pod
    artifact: ${POD_WORKLOAD_B_NAME}.js
    visibility: public
    replicas: 1
    egress: deny
    triggers:
      - type: http
        route: ${POD_WORKLOAD_B_ROUTE}
        methods: [GET]
`;
}

export function writePrivateFile(path, content) {
  writeFileSync(path, content, { mode: 0o600 });
  chmodSync(path, 0o600);
  return path;
}

export function cleanupScratchDir(dir) {
  if (!dir) {
    return null;
  }
  try {
    rmSync(dir, {
      force: true,
      recursive: true,
    });
    if (existsSync(dir)) {
      return new Error(`scratch directory ${dir} still exists after cleanup`);
    }
    return null;
  } catch (error) {
    return error instanceof Error ? error : new Error(String(error));
  }
}

export function parseClusterListJson(raw) {
  let parsed;
  try {
    parsed = JSON.parse(String(raw || "[]"));
  } catch (error) {
    throw new Error(
      `failed to parse k3d cluster list JSON: ${error instanceof Error ? error.message : String(error)}`,
      { cause: error },
    );
  }
  if (!Array.isArray(parsed)) {
    throw new Error("k3d cluster list JSON must be an array");
  }
  return parsed.map((entry) => {
    const name = entry && typeof entry.name === "string" ? entry.name.trim() : "";
    if (name === "") {
      throw new Error("k3d cluster list JSON entry is missing a cluster name");
    }
    return name;
  });
}

export function analyzeClusterCleanup(previousNames, currentNames, createdClusterName) {
  const current = new Set(currentNames);
  return {
    leftoverCreated: current.has(createdClusterName),
    missingPreexisting: previousNames.filter(
      (name) => name !== createdClusterName && !current.has(name),
    ),
  };
}

export function assertKubeconfigUnchanged(before, after) {
  if (JSON.stringify(before) !== JSON.stringify(after)) {
    throw new Error(
      "default kubeconfig or current-context changed during the E2E run; kubeconfig isolation was violated",
    );
  }
  return true;
}

export function assertNoControlDataMount(podSpec) {
  if (!podSpec || typeof podSpec !== "object") {
    throw new Error("pod spec is required");
  }
  for (const volume of podSpec.volumes ?? []) {
    if (
      volume?.name === "motherbase-data" ||
      volume?.persistentVolumeClaim?.claimName === "motherbase-data"
    ) {
      throw new Error("pod spec mounts the shared motherbase-data PVC");
    }
  }
  for (const container of podSpec.containers ?? []) {
    for (const mount of container?.volumeMounts ?? []) {
      if (mount?.mountPath === "/var/lib/motherbase" || mount?.name === "motherbase-data") {
        throw new Error("pod container mounts the control data path");
      }
    }
  }
  return true;
}

export function assertRequiredNetworkPolicies(items, requiredNames) {
  const names = new Set(
    (Array.isArray(items) ? items : [])
      .map((item) => item?.metadata?.name)
      .filter((name) => typeof name === "string" && name !== ""),
  );
  const missing = requiredNames.filter((name) => !names.has(name));
  if (missing.length > 0) {
    throw new Error(`missing required NetworkPolicies: ${missing.join(", ")}`);
  }
  return names;
}

function commandAvailable(command, args, label) {
  const result = spawnSync(command, args, {
    cwd: ROOT,
    encoding: "utf8",
  });
  if (result.error) {
    throw new Error(`${label} is not available: ${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = (result.stderr || result.stdout || "").trim();
    throw new Error(
      `${label} is not available${detail ? `: ${detail}` : ` (exit code ${result.status})`}`,
    );
  }
}

function clusterExists(clusterName) {
  const result = spawnSync("k3d", ["cluster", "get", clusterName], {
    cwd: ROOT,
    encoding: "utf8",
  });
  if (result.error) {
    throw new Error(`failed to inspect k3d cluster ${clusterName}: ${result.error.message}`);
  }
  if (result.status === 0) {
    return true;
  }
  const detail = (result.stderr || result.stdout || "").trim();
  if (/no nodes found|not found|does not exist|no such cluster/iu.test(detail)) {
    return false;
  }
  throw new Error(
    `failed to inspect k3d cluster ${clusterName}${detail ? `: ${detail}` : ` (exit code ${result.status})`}`,
  );
}

function deleteCluster(clusterName) {
  const result = spawnSync("k3d", ["cluster", "delete", clusterName], {
    cwd: ROOT,
    encoding: "utf8",
  });
  if (result.error) {
    throw new Error(`failed to delete k3d cluster ${clusterName}: ${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = (result.stderr || result.stdout || "").trim();
    if (/no nodes found|not found|does not exist|no such cluster/iu.test(detail)) {
      return;
    }
    throw new Error(
      `failed to delete k3d cluster ${clusterName}${detail ? `: ${detail}` : ` (exit code ${result.status})`}`,
    );
  }
}

export function cleanupClusterIfExists(clusterName, dependencies = {}) {
  const exists = dependencies.exists ?? clusterExists;
  const remove = dependencies.remove ?? deleteCluster;
  const verifyRemoved = dependencies.verifyRemoved;
  try {
    if (!exists(clusterName)) {
      return null;
    }
    remove(clusterName);
    if (verifyRemoved) {
      verifyRemoved(clusterName);
    }
    return null;
  } catch (error) {
    return error instanceof Error ? error : new Error(String(error));
  }
}

function listK3dClusterNames() {
  const result = spawnSync("k3d", ["cluster", "list", "-o", "json"], {
    cwd: ROOT,
    encoding: "utf8",
    maxBuffer: 64 * 1024 * 1024,
  });
  if (result.error) {
    throw new Error(`failed to list k3d clusters: ${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = (result.stderr || result.stdout || "").trim();
    throw new Error(
      `failed to list k3d clusters${detail ? `: ${detail}` : ` (exit code ${result.status})`}`,
    );
  }
  return parseClusterListJson(result.stdout);
}

function snapshotDefaultKubeconfig() {
  let defaultKubeconfigHash = "missing";
  try {
    defaultKubeconfigHash = createHash("sha256")
      .update(readFileSync(DEFAULT_KUBECONFIG_PATH))
      .digest("hex");
  } catch (error) {
    if (error?.code !== "ENOENT") {
      defaultKubeconfigHash = `error:${error?.code ?? "unknown"}`;
    }
  }
  const result = spawnSync("kubectl", ["config", "current-context"], {
    cwd: ROOT,
    encoding: "utf8",
  });
  return {
    currentContext: result.error ? null : (result.stdout || "").trim(),
    currentContextDetail: result.error ? result.error.message : (result.stderr || "").trim(),
    currentContextStatus: result.error ? null : result.status,
    defaultKubeconfigHash,
  };
}

function makeScratchDir() {
  const preferred = "/tmp/opencode";
  const base =
    existsSync(preferred) && !process.env.MOTHERBASE_E2E_SCRATCH_DIR
      ? preferred
      : process.env.MOTHERBASE_E2E_SCRATCH_DIR || tmpdir();
  mkdirSync(base, { recursive: true });
  return mkdtempSync(join(base, "motherbase-e2e-"));
}

function verifyPrerequisites() {
  const requiredFiles = ["dist/mb", "dist/motherbase"];
  for (const relativePath of requiredFiles) {
    if (!existsSync(join(ROOT, relativePath))) {
      throw new Error(`missing ${relativePath}; run "mise run build" first`);
    }
  }
  commandAvailable("k3d", ["--version"], "k3d");
  commandAvailable("docker", ["info"], "docker (is the Docker daemon running?)");
  commandAvailable("kubectl", ["version", "--client"], "kubectl");
  assertInotifyLimitAvailable();
}

function runInit(clusterName, port) {
  return new Promise((resolvePromise, rejectPromise) => {
    const child = spawn(
      "./dist/mb",
      [
        "init",
        "--runtime",
        "k3d",
        "--name",
        clusterName,
        "--namespace",
        NAMESPACE,
        "--image",
        IMAGE,
        "--bind-address",
        HOST,
        "--host-port",
        String(port),
      ],
      {
        cwd: ROOT,
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    activeChild = child;
    let stdout = "";
    let stderr = "";
    let timedOut = false;
    let killTimer = null;
    child.stdout.setEncoding("utf8");
    child.stderr.setEncoding("utf8");
    child.stdout.on("data", (chunk) => {
      stdout += chunk;
    });
    child.stderr.on("data", (chunk) => {
      stderr += chunk;
    });
    const timer = setTimeout(() => {
      timedOut = true;
      child.kill("SIGTERM");
      killTimer = setTimeout(() => child.kill("SIGKILL"), 5000);
    }, INIT_TIMEOUT_MS);

    const finish = (error, result) => {
      clearTimeout(timer);
      if (killTimer !== null) {
        clearTimeout(killTimer);
      }
      if (activeChild === child) {
        activeChild = null;
      }
      if (error) {
        rejectPromise(error);
      } else {
        resolvePromise(result);
      }
    };

    child.on("error", (error) => finish(new Error(`failed to start ./dist/mb: ${error.message}`)));
    child.on("close", (code, signal) => {
      if (timedOut) {
        finish(new Error(`./dist/mb init timed out after ${INIT_TIMEOUT_MS / 1000}s`));
        return;
      }
      if (code === 0) {
        finish(null, {
          stderr,
          stdout,
        });
        return;
      }
      const sanitizedDetail = sanitizeOutput(`${stderr}\n${stdout}`).trim();
      const suffix = sanitizedDetail ? `\n${sanitizedDetail.slice(0, 4000)}` : "";
      if (signal) {
        finish(new Error(`./dist/mb init was terminated by signal ${signal}${suffix}`));
        return;
      }
      finish(new Error(`./dist/mb init failed with exit code ${code}${suffix}`));
    });
  });
}

function sleep(ms) {
  return new Promise((resolvePromise) => {
    setTimeout(resolvePromise, ms);
  });
}

async function fetchWithTimeout(url, options = {}) {
  const { timeoutMs = 5000, ...init } = options;
  return fetch(url, {
    ...init,
    signal: AbortSignal.timeout(timeoutMs),
  });
}

async function pollJsonStatus(port, path) {
  const url = `http://${ADMIN_HOST}:${port}${path}`;
  const deadline = Date.now() + POLL_TIMEOUT_MS;
  let lastFailure = "no response";

  while (Date.now() < deadline) {
    try {
      const response = await fetchWithTimeout(url);
      const body = await response.text();
      let status;
      try {
        status = JSON.parse(body)?.status;
      } catch {
        status = undefined;
      }
      if (response.status === 200 && status === "ok") {
        return;
      }
      lastFailure = `HTTP ${response.status}, body ${JSON.stringify(body.slice(0, 200))}`;
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `${path} check failed for ${url} within ${POLL_TIMEOUT_MS / 1000}s: ${lastFailure}`,
  );
}

async function pollWebUi(port) {
  const url = `http://${ADMIN_HOST}:${port}/`;
  const deadline = Date.now() + POLL_TIMEOUT_MS;
  let lastFailure = "no response";

  while (Date.now() < deadline) {
    try {
      const response = await fetchWithTimeout(url);
      const body = await response.text();
      if (response.status !== 200) {
        lastFailure = `HTTP ${response.status}, body ${JSON.stringify(body.slice(0, 200))}`;
      } else {
        const document = parseWebUiDocument(body);
        if (!document.title.includes("MotherBase") || !document.hasRoot) {
          lastFailure = `unexpected Web UI document: title=${JSON.stringify(document.title)} hasRoot=${document.hasRoot}`;
        } else if (document.assetPaths.length === 0) {
          lastFailure = "Web UI index does not reference built /assets/ files";
        } else {
          const scriptPath =
            document.assetPaths.find((assetPath) => assetPath.endsWith(".js")) ??
            document.assetPaths[0];
          const assetResponse = await fetchWithTimeout(
            `http://${ADMIN_HOST}:${port}${scriptPath}`,
            {
              timeoutMs: 7000,
            },
          );
          const assetBody = await assetResponse.text();
          const contentType = assetResponse.headers.get("content-type") || "";
          if (
            assetResponse.status === 200 &&
            assetBody.length > 0 &&
            assetBody.includes("MotherBase") &&
            !contentType.includes("text/html")
          ) {
            return;
          }
          lastFailure = `Web UI asset ${scriptPath} returned HTTP ${assetResponse.status}, content-type ${JSON.stringify(contentType)}, length ${assetBody.length}`;
        }
      }
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `web UI check failed for ${url} within ${POLL_TIMEOUT_MS / 1000}s: ${lastFailure}`,
  );
}

function runKubectl(args, kubeconfigPath, options = {}) {
  const result = spawnSync("kubectl", ["--kubeconfig", kubeconfigPath, ...args], {
    cwd: ROOT,
    input: options.input,
    timeout: options.timeout ?? KUBECTL_TIMEOUT_MS,
    encoding: "utf8",
    maxBuffer: 64 * 1024 * 1024,
  });
  if (result.error) {
    throw new Error(`kubectl ${args.join(" ")} failed: ${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = sanitizeOutput((result.stderr || result.stdout || "").trim()).slice(0, 2000);
    throw new Error(
      `kubectl ${args.join(" ")} failed${detail ? `: ${detail}` : ` (exit code ${result.status})`}`,
    );
  }
  return result.stdout || "";
}

function kubectlJson(args, kubeconfigPath, options = {}) {
  const stdout = runKubectl([...args, "-o", "json"], kubeconfigPath, options);
  try {
    return JSON.parse(stdout);
  } catch (error) {
    throw new Error(
      `failed to parse kubectl JSON for ${args.join(" ")}: ${error instanceof Error ? error.message : String(error)}`,
      { cause: error },
    );
  }
}

function fetchKubeconfig(clusterName, scratchDir) {
  const result = spawnSync("k3d", ["kubeconfig", "get", clusterName], {
    cwd: ROOT,
    timeout: KUBECTL_TIMEOUT_MS,
    encoding: "utf8",
    maxBuffer: 16 * 1024 * 1024,
  });
  if (result.error) {
    throw new Error(
      `failed to fetch kubeconfig for k3d cluster ${clusterName}: ${result.error.message}`,
    );
  }
  if (result.status !== 0) {
    const detail = sanitizeOutput((result.stderr || result.stdout || "").trim()).slice(0, 1000);
    throw new Error(
      `failed to fetch kubeconfig for k3d cluster ${clusterName}${detail ? `: ${detail}` : ` (exit code ${result.status})`}`,
    );
  }
  return writePrivateFile(join(scratchDir, "kubeconfig.yaml"), result.stdout);
}

function retrieveBootstrapTokenFromSecret(kubeconfigPath) {
  const secret = kubectlJson(
    ["-n", NAMESPACE, "get", "secret", "motherbase-secrets"],
    kubeconfigPath,
  );
  const encoded = secret?.data?.["bootstrap-token"];
  if (typeof encoded !== "string" || encoded === "") {
    throw new Error("installed Secret motherbase-secrets is missing bootstrap-token");
  }
  const token = Buffer.from(encoded, "base64").toString("utf8").trim();
  if (token === "") {
    throw new Error("installed Secret bootstrap-token is empty");
  }
  return token;
}

function deploymentReady(deployment) {
  const desired = deployment?.spec?.replicas ?? 1;
  const ready = deployment?.status?.readyReplicas ?? 0;
  const available = deployment?.status?.availableReplicas ?? 0;
  return desired > 0 && ready >= desired && available >= desired;
}

function podsRunningAndReady(pods) {
  const items = Array.isArray(pods?.items) ? pods.items : [];
  if (items.length === 0) {
    return false;
  }
  return items.every((pod) => {
    if (pod?.status?.phase !== "Running") {
      return false;
    }
    const statuses = pod.status.containerStatuses ?? [];
    return statuses.length > 0 && statuses.every((status) => status?.ready === true);
  });
}

async function pollInstallDeployments(kubeconfigPath) {
  const deadline = Date.now() + POLL_TIMEOUT_MS;
  const deployments = [
    {
      name: "motherbase-control",
      component: "control",
    },
    {
      name: "motherbase-isolate-runner",
      component: "isolate-runner",
    },
  ];
  let lastFailure = "no response";
  while (Date.now() < deadline) {
    try {
      let allReady = true;
      for (const deployment of deployments) {
        const deploymentDoc = kubectlJson(
          ["-n", NAMESPACE, "get", "deployment", deployment.name],
          kubeconfigPath,
        );
        const pods = kubectlJson(
          [
            "-n",
            NAMESPACE,
            "get",
            "pods",
            "-l",
            `app.kubernetes.io/component=${deployment.component}`,
          ],
          kubeconfigPath,
        );
        if (!deploymentReady(deploymentDoc) || !podsRunningAndReady(pods)) {
          allReady = false;
          lastFailure = `deployment ${deployment.name} is not ready`;
          break;
        }
      }
      if (allReady) {
        return;
      }
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `control/isolate pods did not become ready within ${POLL_TIMEOUT_MS / 1000}s: ${lastFailure}`,
  );
}

async function pollWorkloadStatus(apiUrl, token, options) {
  const deadline = Date.now() + DEPLOY_TIMEOUT_MS;
  const expectedGeneration = options.generation;
  const requireReadyReplicas = options.requireReadyReplicas ?? false;
  let lastFailure = "no status response";
  while (Date.now() < deadline) {
    try {
      const response = await connectJson(
        apiUrl,
        token,
        "/motherbase.v1.WorkloadService/ListWorkloads",
        {},
      );
      const workloads = Array.isArray(response.workloads) ? response.workloads : [];
      const workload = workloads.find((entry) => entry?.name === options.workload);
      if (!workload) {
        lastFailure = `workload ${options.workload} missing from status`;
      } else {
        const status = workload.status;
        const generation = Number(workload.activeGeneration ?? 0);
        const readyReplicas = Number(workload.readyReplicas ?? 0);
        if (status === "deployed" && generation === expectedGeneration) {
          if (!requireReadyReplicas || readyReplicas >= 1) {
            return workload;
          }
          lastFailure = `workload ${options.workload} has readyReplicas=${readyReplicas}`;
        } else {
          lastFailure = `workload ${options.workload} status=${JSON.stringify(status)} generation=${generation} message=${JSON.stringify(workload.message ?? "")}`;
        }
      }
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `workload ${options.workload} did not reach deployed generation ${expectedGeneration} within ${DEPLOY_TIMEOUT_MS / 1000}s: ${lastFailure}`,
  );
}

async function pollPublicResponse(port, path, expectedText) {
  const url = `http://${WORKLOAD_HOST}:${port}${path}`;
  const deadline = Date.now() + DEPLOY_TIMEOUT_MS;
  let lastFailure = "no response";
  while (Date.now() < deadline) {
    try {
      const response = await fetchWithTimeout(url);
      const body = await response.text();
      if (response.status === 200 && body.includes(expectedText)) {
        return body;
      }
      lastFailure = `HTTP ${response.status}, body ${JSON.stringify(body.slice(0, 200))}`;
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `public workload ${url} did not return ${JSON.stringify(expectedText)} within ${DEPLOY_TIMEOUT_MS / 1000}s: ${lastFailure}`,
  );
}

async function connectJson(apiUrl, token, path, payload) {
  const response = await fetch(`${apiUrl}${path}`, {
    body: JSON.stringify(payload ?? {}),
    method: "POST",
    signal: AbortSignal.timeout(20_000),
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
      "Connect-Protocol-Version": "1",
    },
  });
  const text = await response.text();
  let parsed;
  try {
    parsed = text === "" ? {} : JSON.parse(text);
  } catch {
    parsed = null;
  }
  if (!response.ok) {
    const detail =
      parsed && typeof parsed === "object"
        ? [parsed.code, parsed.message ?? parsed.error].filter(Boolean).join(": ")
        : text.slice(0, 300);
    throw new Error(`${path} failed with HTTP ${response.status}${detail ? `: ${detail}` : ""}`);
  }
  if (!parsed || typeof parsed !== "object") {
    throw new Error(`${path} returned a non-JSON response`);
  }
  return parsed;
}

function cliEnvironment(overrides = {}) {
  return {
    ...process.env,
    MOTHERBASE_API_URL: "",
    MOTHERBASE_URL: "",
    MOTHERBASE_TOKEN: "",
    MOTHERBASE_BOOTSTRAP_TOKEN: "",
    MOTHERBASE_BOOTSTRAP_TOKEN_FILE: "",
    MOTHERBASE_ADMIN_PASSWORD: "",
    [ADMIN_PASSWORD_ENV]: "",
    ...overrides,
  };
}

function requireCliSuccess(label, result, secrets = []) {
  if (result.error) {
    throw new Error(`${label} failed to start: ${result.error.message}`);
  }
  if (result.status !== 0) {
    const detail = sanitizeOutput(`${result.stderr || ""}\n${result.stdout || ""}`, secrets)
      .trim()
      .slice(0, 4000);
    throw new Error(
      `${label} failed with exit code ${result.status}${detail ? `: ${detail}` : ""}`,
    );
  }
  return result;
}

function createAdminToken(options) {
  const env = cliEnvironment({
    [ADMIN_PASSWORD_ENV]: options.adminPassword,
  });
  const result = spawnSync(
    "./dist/mb",
    [
      "--api-url",
      options.apiUrl,
      "token",
      "create",
      "e2e-admin",
      "--role",
      "admin",
      "--bootstrap-token-file",
      options.bootstrapTokenFile,
      "--admin-username",
      "admin",
      "--admin-password-env",
      ADMIN_PASSWORD_ENV,
    ],
    {
      cwd: ROOT,
      env,
      timeout: 60_000,
      encoding: "utf8",
      maxBuffer: 16 * 1024 * 1024,
    },
  );
  requireCliSuccess("mb token create", result, [options.adminPassword, options.bootstrapToken]);
  const token = parseTokenCreateOutput(result.stdout);
  writePrivateFile(options.apiTokenFile, `${token}\n`);
  return token;
}

function runCli(args, options = {}) {
  const result = spawnSync("./dist/mb", args, {
    cwd: ROOT,
    env: cliEnvironment({
      MOTHERBASE_TOKEN: options.token,
      MOTHERBASE_API_URL: options.apiUrl,
    }),
    input: options.input,
    timeout: options.timeout ?? 120_000,
    encoding: "utf8",
    maxBuffer: 64 * 1024 * 1024,
  });
  return requireCliSuccess(options.label ?? `mb ${args.join(" ")}`, result, options.secrets);
}

function assertNoControlDatabase(kubeconfigPath, target) {
  runKubectl(
    [
      "-n",
      NAMESPACE,
      "exec",
      target,
      "--",
      "/bin/sh",
      "-c",
      "test ! -e /var/lib/motherbase/control.db && test ! -e /var/lib/motherbase/master.key",
    ],
    kubeconfigPath,
    { timeout: 30_000 },
  );
}

function verifyDeploymentPodIsolation(kubeconfigPath, deploymentName) {
  const deployment = kubectlJson(
    ["-n", NAMESPACE, "get", "deployment", deploymentName],
    kubeconfigPath,
  );
  assertNoControlDataMount(deployment?.spec?.template?.spec);
  const selector = Object.entries(deployment?.spec?.selector?.matchLabels ?? {})
    .map(([key, value]) => `${key}=${value}`)
    .join(",");
  if (selector === "") {
    throw new Error(`deployment ${deploymentName} has no selector labels`);
  }
  const pods = kubectlJson(["-n", NAMESPACE, "get", "pods", "-l", selector], kubeconfigPath);
  const items = Array.isArray(pods.items) ? pods.items : [];
  if (items.length === 0) {
    throw new Error(`no pods found for deployment ${deploymentName}`);
  }
  for (const pod of items) {
    assertNoControlDataMount(pod?.spec);
  }
  assertNoControlDatabase(kubeconfigPath, `deployment/${deploymentName}`);
}

function verifyNetworkPolicies(kubeconfigPath, requiredNames) {
  const list = kubectlJson(["-n", NAMESPACE, "get", "networkpolicies"], kubeconfigPath);
  assertRequiredNetworkPolicies(list.items, requiredNames);
}

export function buildNodeProbeScript(probes) {
  return `const probes = ${JSON.stringify(probes)};
const { request } = require("node:http");
const { connect } = require("node:net");
const { connect: tlsConnect } = require("node:tls");
function runProbe(spec) {
  return new Promise((resolvePromise) => {
    let settled = false;
    let handle = null;
    const timer = setTimeout(() => finish({ outcome: "blocked", error: "timeout" }), spec.timeoutMs ?? 4000);
    const finish = (result) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (handle && !handle.destroyed) handle.destroy();
      resolvePromise({ name: spec.name, outcome: result.outcome, status: result.status, body: result.body, error: result.error });
    };
    if (spec.kind === "tcp" || spec.kind === "tls") {
      handle = spec.kind === "tcp"
        ? connect({ host: spec.host, port: spec.port })
        : tlsConnect({ host: spec.host, port: spec.port, rejectUnauthorized: false });
      handle.once("secureConnect", () => finish({ outcome: "connected" }));
      handle.once("connect", () => {
        if (spec.kind === "tcp") {
          finish({ outcome: "connected" });
        }
      });
      handle.once("error", (error) => finish({ outcome: "blocked", error: error.code || error.message }));
      return;
    }
    const req = request(
      {
        host: spec.host,
        port: spec.port,
        path: spec.path ?? "/",
        method: spec.method ?? "GET",
        headers: spec.headers ?? {},
      },
      (response) => {
        let body = "";
        response.setEncoding("utf8");
        response.on("data", (chunk) => { body += chunk; });
        response.on("end", () => finish({ outcome: "http", status: response.statusCode, body: body.slice(0, 120) }));
      },
    );
    handle = req;
    req.once("error", (error) => finish({ outcome: "blocked", error: error.code || error.message }));
    if (spec.body !== undefined) req.write(spec.body);
    req.end();
  });
}
(async () => {
  const results = [];
  for (const probe of probes) results.push(await runProbe(probe));
  console.log(JSON.stringify(results));
})();
`;
}

export function parseProbeResults(stdout, expectedCount) {
  const lines = String(stdout)
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line.startsWith("[") && line.endsWith("]"));
  for (let index = lines.length - 1; index >= 0; index -= 1) {
    let parsed;
    try {
      parsed = JSON.parse(lines[index]);
    } catch {
      parsed = null;
    }
    if (Array.isArray(parsed)) {
      if (
        parsed.length !== expectedCount ||
        parsed.some(
          (entry) => !entry || typeof entry.name !== "string" || typeof entry.outcome !== "string",
        )
      ) {
        throw new Error(
          `probe results did not match the ${expectedCount} requested probes: ${lines[index]}`,
        );
      }
      return parsed;
    }
  }
  throw new Error("probe run returned no JSON result");
}

function runNodeProbes(kubeconfigPath, namespace, execTarget, probes) {
  const stdout = runKubectl(
    ["-n", namespace, "exec", execTarget, "--", "node", "-e", buildNodeProbeScript(probes)],
    kubeconfigPath,
    { timeout: 60_000 + probes.length * 6000 },
  );
  return parseProbeResults(stdout, probes.length);
}

function verifyIsolateRunnerAccessRejected(kubeconfigPath) {
  const isolateProbes = [
    {
      host: "motherbase-isolate-runner",
      kind: "http",
      name: "GET motherbase-isolate-runner:8082",
      port: 8082,
      method: "GET",
    },
    {
      body: "unsigned-request",
      host: "motherbase-isolate-runner",
      kind: "http",
      name: "POST motherbase-isolate-runner:8082",
      port: 8082,
      method: "POST",
    },
  ];
  const fromControl = runNodeProbes(
    kubeconfigPath,
    NAMESPACE,
    "deployment/motherbase-control",
    isolateProbes,
  );
  for (const result of fromControl) {
    if (result.outcome !== "http" || result.status !== 401) {
      throw new Error(
        `unsigned ${result.name} from control pod to isolate-runner was not rejected with 401: ${JSON.stringify(result)}`,
      );
    }
  }
  const fromWorkload = runNodeProbes(
    kubeconfigPath,
    NAMESPACE,
    `deployment/mb-${POD_WORKLOAD_NAME}`,
    isolateProbes,
  );
  for (const result of fromWorkload) {
    if (result.outcome !== "blocked" && !(result.outcome === "http" && result.status === 401)) {
      throw new Error(
        `unsigned ${result.name} from workload pod to isolate-runner was not rejected: ${JSON.stringify(result)}`,
      );
    }
  }
}

export function renderCrossNamespaceProbeManifest(namespace = CROSS_NAMESPACE_NAME) {
  return `apiVersion: v1
kind: Namespace
metadata:
  name: ${namespace}
---
apiVersion: v1
kind: Pod
metadata:
  name: ${CROSS_NAMESPACE_PROBE_POD}
  namespace: ${namespace}
spec:
  restartPolicy: Never
  terminationGracePeriodSeconds: 1
  containers:
    - name: probe
      image: ${IMAGE}
      imagePullPolicy: IfNotPresent
      command:
        - node
        - -e
        - "setInterval(() => {}, 1 << 30)"
`;
}

function applyCrossNamespaceProbe(kubeconfigPath) {
  runKubectl(["apply", "-f", "-"], kubeconfigPath, {
    input: renderCrossNamespaceProbeManifest(),
    timeout: 60_000,
  });
}

async function pollCrossNamespaceProbePodReady(kubeconfigPath) {
  const deadline = Date.now() + POLL_TIMEOUT_MS;
  let lastFailure = "no status";
  while (Date.now() < deadline) {
    try {
      const pod = kubectlJson(
        ["-n", CROSS_NAMESPACE_NAME, "get", "pod", CROSS_NAMESPACE_PROBE_POD],
        kubeconfigPath,
      );
      const statuses = pod?.status?.containerStatuses ?? [];
      if (
        pod?.status?.phase === "Running" &&
        statuses.length > 0 &&
        statuses.every((status) => status?.ready === true)
      ) {
        return;
      }
      lastFailure = `phase=${JSON.stringify(pod?.status?.phase)}`;
    } catch (error) {
      lastFailure = error instanceof Error ? error.message : String(error);
    }
    await sleep(POLL_INTERVAL_MS);
  }
  throw new Error(
    `cross-namespace probe pod ${CROSS_NAMESPACE_NAME}/${CROSS_NAMESPACE_PROBE_POD} did not become ready within ${POLL_TIMEOUT_MS / 1000}s: ${lastFailure}`,
  );
}

function deleteCrossNamespace(kubeconfigPath) {
  runKubectl(
    [
      "-n",
      CROSS_NAMESPACE_NAME,
      "delete",
      "pod",
      CROSS_NAMESPACE_PROBE_POD,
      "--ignore-not-found",
      "--force",
      "--grace-period=0",
      "--timeout=20s",
    ],
    kubeconfigPath,
    { timeout: 30_000 },
  );
  runKubectl(
    [
      "delete",
      "namespace",
      CROSS_NAMESPACE_NAME,
      "--ignore-not-found",
      "--wait=true",
      "--timeout=60s",
    ],
    kubeconfigPath,
    { timeout: 75_000 },
  );
}

export function assertCrossNamespaceMeshDenied(results) {
  for (const result of results) {
    if (result.outcome !== "blocked") {
      throw new Error(
        `cross-namespace probe ${result.name} was not denied by the NetworkPolicy: ${JSON.stringify(result)}`,
      );
    }
  }
}

export function assertUnsignedAdminApiRejected(result) {
  if (!(result.outcome === "http" && (result.status === 401 || result.status === 403))) {
    throw new Error(
      `unsigned cross-namespace admin API call was not rejected (expected 401/403): ${JSON.stringify(result)}`,
    );
  }
}

export function assertGatewayPathServed(result, expectedText) {
  if (!(
    result.outcome === "http" &&
    result.status === 200 &&
    String(result.body ?? "").includes(expectedText)
  )) {
    throw new Error(`gateway did not serve the public workload route: ${JSON.stringify(result)}`);
  }
}

function verifyCrossNamespaceIsolation(kubeconfigPath, gatewayRoute, gatewayMarker) {
  const meshProbes = [
    {
      host: `motherbase-isolate-runner.${NAMESPACE}.svc.cluster.local`,
      kind: "http",
      name: "crossns->isolate-runner:8082 GET",
      port: 8082,
      method: "GET",
    },
    {
      body: "crossns-probe",
      host: `motherbase-isolate-runner.${NAMESPACE}.svc.cluster.local`,
      kind: "http",
      name: "crossns->isolate-runner:8082 POST",
      port: 8082,
      method: "POST",
    },
    {
      host: `motherbase-control.${NAMESPACE}.svc.cluster.local`,
      kind: "tcp",
      name: "crossns->control svc:443->internal-tls tcp",
      port: INTERNAL_TLS_SERVICE_PORT,
    },
  ];
  const meshResults = runNodeProbes(
    kubeconfigPath,
    CROSS_NAMESPACE_NAME,
    `pod/${CROSS_NAMESPACE_PROBE_POD}`,
    meshProbes,
  );
  assertCrossNamespaceMeshDenied(meshResults);
  console.log(`e2e: REQ-07 cross-namespace mesh denial observed: ${JSON.stringify(meshResults)}`);

  const adminProbe = runNodeProbes(
    kubeconfigPath,
    CROSS_NAMESPACE_NAME,
    `pod/${CROSS_NAMESPACE_PROBE_POD}`,
    [
      {
        body: "{}",
        host: `motherbase-control.${NAMESPACE}.svc.cluster.local`,
        kind: "http",
        name: "crossns->control svc:80 unsigned admin API",
        path: "/motherbase.v1.ConfigService/GetConfig",
        port: 80,
        method: "POST",
        headers: {
          host: "localhost",
          "content-type": "application/json",
          "connect-protocol-version": "1",
        },
      },
    ],
  );
  assertUnsignedAdminApiRejected(adminProbe[0]);
  console.log(
    `e2e: REQ-07 cross-namespace unsigned admin API rejected: ${JSON.stringify(adminProbe[0])}`,
  );

  const gatewayProbe = runNodeProbes(
    kubeconfigPath,
    CROSS_NAMESPACE_NAME,
    `pod/${CROSS_NAMESPACE_PROBE_POD}`,
    [
      {
        host: `motherbase-control.${NAMESPACE}.svc.cluster.local`,
        kind: "http",
        name: "crossns->control svc:80 gateway public route",
        path: gatewayRoute,
        port: 80,
        method: "GET",
        headers: { host: "mb.localhost" },
      },
    ],
  );
  assertGatewayPathServed(gatewayProbe[0], gatewayMarker);
  console.log(
    `e2e: REQ-07 gateway legitimate route still served through the public gateway port: ${JSON.stringify(gatewayProbe[0])}`,
  );
}

function verifyWorkloadToWorkloadDenied(kubeconfigPath) {
  const results = runNodeProbes(kubeconfigPath, NAMESPACE, `deployment/mb-${POD_WORKLOAD_NAME}`, [
    {
      host: `mb-${POD_WORKLOAD_B_NAME}.${NAMESPACE}.svc.cluster.local`,
      kind: "http",
      name: `e2e-pod->${POD_WORKLOAD_B_NAME}:80 GET`,
      port: 80,
      method: "GET",
    },
    {
      body: "cross-workload",
      host: `mb-${POD_WORKLOAD_B_NAME}.${NAMESPACE}.svc.cluster.local`,
      kind: "http",
      name: `e2e-pod->${POD_WORKLOAD_B_NAME}:80 POST`,
      port: 80,
      method: "POST",
    },
  ]);
  for (const result of results) {
    if (result.outcome !== "blocked") {
      throw new Error(
        `workload-to-workload probe ${result.name} was not denied without an explicit ACL: ${JSON.stringify(result)}`,
      );
    }
  }
  console.log(`e2e: REQ-07 workload-to-workload denial observed: ${JSON.stringify(results)}`);
}

export function assertNoHostProcEnv(deployment) {
  const containers = deployment?.spec?.template?.spec?.containers ?? [];
  for (const container of containers) {
    for (const env of container?.env ?? []) {
      if (env?.name === "MOTHERBASE_HOST_PROC_ROOT") {
        throw new Error(
          `control deployment still wires ${env.name}=${JSON.stringify(env.value)}; approved Option A removed the host /proc wiring`,
        );
      }
    }
  }
  return true;
}

export function readProcFromControl(kubeconfigPath) {
  const stdout = runKubectl(
    [
      "-n",
      NAMESPACE,
      "exec",
      "deployment/motherbase-control",
      "--",
      "/bin/sh",
      "-c",
      "awk '{print $1}' /proc/loadavg; awk '{print $1}' /proc/uptime; awk '/^MemTotal:/ {print $2}' /proc/meminfo; grep -c '^processor' /proc/cpuinfo",
    ],
    kubeconfigPath,
    { timeout: 30_000 },
  );
  const lines = stdout
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
  if (lines.length < 4) {
    throw new Error(
      `unexpected /proc output from control pod: ${JSON.stringify(stdout.slice(0, 200))}`,
    );
  }
  const load1 = Number(lines[0]);
  const uptimeSeconds = Number(lines[1]);
  const memTotalBytes = Number(lines[2]) * 1024;
  const cpuCount = Number(lines[3]);
  for (const [label, value] of [
    ["load1", load1],
    ["uptime", uptimeSeconds],
    ["MemTotal", memTotalBytes],
    ["cpu count", cpuCount],
  ]) {
    if (!Number.isFinite(value) || value < 0) {
      throw new Error(
        `could not parse ${label} from /proc output: ${JSON.stringify(stdout.slice(0, 200))}`,
      );
    }
  }
  return {
    load1,
    cpuCount,
    memTotalBytes,
    uptimeSeconds,
  };
}

export function assertHostMetricsMatchHostProc(metrics, proc) {
  if (Number(metrics?.cpuCount) !== proc.cpuCount) {
    throw new Error(
      `HostService cpuCount ${JSON.stringify(metrics?.cpuCount)} does not match /proc/cpuinfo count ${proc.cpuCount}`,
    );
  }
  if (Number(metrics?.memoryTotalBytes) !== proc.memTotalBytes) {
    throw new Error(
      `HostService memoryTotalBytes ${JSON.stringify(metrics?.memoryTotalBytes)} does not match /proc/meminfo MemTotal ${proc.memTotalBytes}`,
    );
  }
  const uptimeDelta = Math.abs(Number(metrics?.uptimeSeconds ?? -1) - proc.uptimeSeconds);
  if (!Number.isFinite(uptimeDelta) || uptimeDelta > 60) {
    throw new Error(
      `HostService uptimeSeconds ${JSON.stringify(metrics?.uptimeSeconds)} diverges from /proc/uptime ${proc.uptimeSeconds} by ${uptimeDelta}s`,
    );
  }
  const loadTolerance = Math.max(0.5, proc.load1 * 0.5);
  const loadDelta = Math.abs(Number(metrics?.load1 ?? -1) - proc.load1);
  if (!Number.isFinite(loadDelta) || loadDelta > loadTolerance) {
    throw new Error(
      `HostService load1 ${JSON.stringify(metrics?.load1)} diverges from /proc/loadavg ${proc.load1} by ${loadDelta}`,
    );
  }
  return true;
}

async function verifyHostMetrics(kubeconfigPath, apiUrl, token) {
  const controlDeployment = kubectlJson(
    ["-n", NAMESPACE, "get", "deployment", "motherbase-control"],
    kubeconfigPath,
  );
  assertNoHostProcEnv(controlDeployment);
  const proc = readProcFromControl(kubeconfigPath);
  const rawProbe = await fetch(`${apiUrl}/motherbase.v1.HostService/GetHostMetrics`, {
    body: "{}",
    method: "POST",
    signal: AbortSignal.timeout(20_000),
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
      "Connect-Protocol-Version": "1",
    },
  });
  const rawText = await rawProbe.text();
  console.log(
    `e2e: M1-03 GetHostMetrics HTTP ${rawProbe.status} content-type=${JSON.stringify(rawProbe.headers.get("content-type"))} body=${JSON.stringify(rawText.slice(0, 600))}`,
  );
  const response = await connectJson(
    apiUrl,
    token,
    "/motherbase.v1.HostService/GetHostMetrics",
    {},
  );
  assertHostMetricsMatchHostProc(response?.metrics, proc);
  console.log(
    `e2e: M1-03 host metrics match kernel /proc values (container scope per approved Option A): ${JSON.stringify(
      {
        proc,
        load1: response.metrics.load1,
        cpuCount: response.metrics.cpuCount,
        uptimeSeconds: response.metrics.uptimeSeconds,
        memoryTotalBytes: response.metrics.memoryTotalBytes,
      },
    )}`,
  );
}

function verifyInternalTlsServing(kubeconfigPath) {
  const results = runNodeProbes(kubeconfigPath, NAMESPACE, "deployment/motherbase-isolate-runner", [
    {
      host: "motherbase-control",
      kind: "tls",
      name: "isolate-runner->control svc:443->8443 tls",
      port: INTERNAL_TLS_SERVICE_PORT,
    },
  ]);
  if (results[0]?.outcome !== "connected") {
    throw new Error(
      `internal TLS port ${INTERNAL_TLS_SERVICE_PORT} on the control Service did not complete a TLS handshake from isolate-runner: ${JSON.stringify(results[0])}`,
    );
  }
  console.log(`e2e: M1-07 internal TLS serving observed: ${JSON.stringify(results[0])}`);
}

function verifySecretCli(apiUrl, token) {
  const secretName = "E2E_SECRET";
  const secretValue = `e2e-secret-${randomBytes(12).toString("hex")}`;
  const setResult = runCli(["--api-url", apiUrl, "secret", "set", secretName, "--stdin"], {
    input: secretValue,
    label: "mb secret set",
    token,
    secrets: [secretValue],
  });
  if (setResult.stdout.includes(secretValue) || setResult.stderr.includes(secretValue)) {
    throw new Error("mb secret set returned the secret value");
  }
  if (!setResult.stdout.includes(secretName)) {
    throw new Error("mb secret set output did not include secret metadata");
  }
  const listResult = runCli(["--api-url", apiUrl, "secret", "list"], {
    label: "mb secret list",
    token,
    secrets: [secretValue],
  });
  if (listResult.stdout.includes(secretValue) || listResult.stderr.includes(secretValue)) {
    throw new Error("mb secret list returned the secret value");
  }
  if (!listResult.stdout.includes(secretName)) {
    throw new Error("mb secret list output did not include E2E_SECRET");
  }
}

async function verifyDataPlane(apiUrl, token) {
  await connectJson(apiUrl, token, "/motherbase.v1.SQLiteService/Exec", {
    sql: "CREATE TABLE e2e_items (id INTEGER PRIMARY KEY, title TEXT)",
    database: "main",
  });
  const insert = await connectJson(apiUrl, token, "/motherbase.v1.SQLiteService/Exec", {
    sql: "INSERT INTO e2e_items (title) VALUES (?)",
    database: "main",
    paramsJson: JSON.stringify(["hello-e2e"]),
  });
  if (Number(insert.rowsAffected ?? 0) !== 1) {
    throw new Error(`SQLite INSERT rowsAffected = ${JSON.stringify(insert.rowsAffected)}`);
  }
  const query = await connectJson(apiUrl, token, "/motherbase.v1.SQLiteService/Query", {
    sql: "SELECT id, title FROM e2e_items ORDER BY id",
    maxRows: 10,
    database: "main",
  });
  const result = query.result ?? {};
  const rows = Array.isArray(result.rowsJson) ? result.rowsJson : [];
  if (
    Number(result.rowCount ?? 0) !== 1 ||
    rows.length !== 1 ||
    JSON.stringify(JSON.parse(rows[0])) !== JSON.stringify([1, "hello-e2e"])
  ) {
    throw new Error(`SQLite SELECT result = ${JSON.stringify(result)}`);
  }

  await connectJson(apiUrl, token, "/motherbase.v1.SQLiteService/Exec", {
    sql: "CREATE VIRTUAL TABLE e2e_fts USING fts5(title, body)",
    database: "main",
  });
  await connectJson(apiUrl, token, "/motherbase.v1.SQLiteService/Exec", {
    sql: "INSERT INTO e2e_fts(title, body) VALUES (?, ?)",
    database: "main",
    paramsJson: JSON.stringify(["hello", "world"]),
  });
  const fts = await connectJson(apiUrl, token, "/motherbase.v1.SQLiteService/Query", {
    sql: "SELECT title, body FROM e2e_fts WHERE e2e_fts MATCH ?",
    database: "main",
    paramsJson: JSON.stringify(["hello"]),
  });
  const ftsRows = Array.isArray(fts.result?.rowsJson) ? fts.result.rowsJson : [];
  if (
    Number(fts.result?.rowCount ?? 0) !== 1 ||
    JSON.stringify(JSON.parse(ftsRows[0])) !== JSON.stringify(["hello", "world"])
  ) {
    throw new Error(`SQLite FTS5 result = ${JSON.stringify(fts.result)}`);
  }

  const kvValue = Buffer.from("kv-e2e-value").toString("base64");
  await connectJson(apiUrl, token, "/motherbase.v1.KVService/Set", {
    key: "e2e-key",
    value: kvValue,
    namespace: "cache",
  });
  const kvGet = await connectJson(apiUrl, token, "/motherbase.v1.KVService/Get", {
    key: "e2e-key",
    namespace: "cache",
  });
  if (
    kvGet.found !== true ||
    Buffer.from(kvGet.value ?? "", "base64").toString("utf8") !== "kv-e2e-value"
  ) {
    throw new Error("KV Set/Get did not round-trip the value");
  }
  const lease = await connectJson(apiUrl, token, "/motherbase.v1.KVService/LeaseAcquire", {
    name: "e2e-lock",
    holder: "e2e-holder",
    namespace: "cache",
    ttlSeconds: 30,
  });
  if (
    lease.acquired !== true ||
    typeof lease.leaseId !== "string" ||
    lease.leaseId === "" ||
    Number(lease.fencingToken ?? 0) < 1
  ) {
    throw new Error(`KV lease acquire result = ${JSON.stringify(lease)}`);
  }
  const secondLease = await connectJson(apiUrl, token, "/motherbase.v1.KVService/LeaseAcquire", {
    name: "e2e-lock",
    holder: "other-holder",
    namespace: "cache",
    ttlSeconds: 30,
  });
  if (secondLease.acquired === true) {
    throw new Error("KV lease was acquired twice while still active");
  }
  const release = await connectJson(apiUrl, token, "/motherbase.v1.KVService/LeaseRelease", {
    name: "e2e-lock",
    leaseId: lease.leaseId,
    namespace: "cache",
  });
  if (release.released !== true) {
    throw new Error(`KV lease release result = ${JSON.stringify(release)}`);
  }

  const s3Content = "hello s3 e2e";
  await connectJson(apiUrl, token, "/motherbase.v1.S3Service/PutObject", {
    key: "e2e/hello.txt",
    bucket: "assets",
    content: Buffer.from(s3Content).toString("base64"),
    contentType: "text/plain",
  });
  const object = await connectJson(apiUrl, token, "/motherbase.v1.S3Service/GetObject", {
    key: "e2e/hello.txt",
    bucket: "assets",
  });
  if (
    Buffer.from(object.content ?? "", "base64").toString("utf8") !== s3Content ||
    object.object?.contentType !== "text/plain"
  ) {
    throw new Error("S3 PutObject/GetObject did not round-trip the object");
  }

  const logs = await connectJson(apiUrl, token, "/motherbase.v1.LogService/ListLogs", {
    limit: 50,
  });
  const entries = Array.isArray(logs.entries) ? logs.entries : [];
  if (entries.length === 0) {
    throw new Error("LogService ListLogs returned no entries");
  }
}

function cleanupCluster(clusterName) {
  if (cleanupStarted) {
    return null;
  }
  cleanupStarted = true;
  return cleanupClusterIfExists(clusterName, {
    verifyRemoved: (name) => {
      if (clusterExists(name)) {
        throw new Error(`k3d cluster ${name} still exists after deletion`);
      }
    },
  });
}

function installSignalHandlers(clusterName, scratchDir) {
  for (const signal of ["SIGINT", "SIGTERM"]) {
    process.on(signal, () => {
      if (activeChild) {
        activeChild.kill("SIGTERM");
      }
      const cleanupError = cleanupCluster(clusterName);
      if (cleanupError) {
        console.error(cleanupError.message);
      }
      const scratchError = cleanupScratchDir(scratchDir);
      if (scratchError) {
        console.error(scratchError.message);
      }
      process.exit(130);
    });
  }
}

function writeWorkloadFiles(configPath, artifactPath, podArtifactPath, podBArtifactPath) {
  writeFileSync(configPath, renderE2EConfigYaml(), { mode: 0o644 });
  writeFileSync(artifactPath, renderWorkerdWorkerScript("e2e-js-v1"), { mode: 0o644 });
  writeFileSync(podArtifactPath, renderJsPodScript("e2e-pod-v1"), { mode: 0o644 });
  writeFileSync(podBArtifactPath, renderJsPodScript("e2e-pod-b-v1"), { mode: 0o644 });
}

async function main() {
  const requestedPort = parseHostPort(process.env.MOTHERBASE_E2E_PORT);
  verifyPrerequisites();
  const preexistingClusterNames = listK3dClusterNames();
  const kubeconfigBefore = snapshotDefaultKubeconfig();
  const clusterName = chooseUniqueClusterName(process.pid, clusterExists);
  let port = requestedPort;
  if (port === null) {
    port = await pickFreeHostPort(HOST);
  } else {
    await assertHostPortAvailable(port, HOST);
  }
  const scratchDir = makeScratchDir();
  installSignalHandlers(clusterName, scratchDir);

  let primaryError = null;
  const cleanupErrors = [];
  let kubeconfigPath = null;
  let crossNamespaceApplied = false;
  try {
    const initResult = await runInit(clusterName, port);
    const initStdout = sanitizeOutput(initResult.stdout);
    if (initStdout.trim() !== "") {
      process.stdout.write(initStdout);
    }
    const initStderr = sanitizeOutput(initResult.stderr);
    if (initStderr.trim() !== "") {
      process.stderr.write(initStderr);
    }
    kubeconfigPath = fetchKubeconfig(clusterName, scratchDir);
    let bootstrapToken;
    try {
      bootstrapToken = parseBootstrapToken(initResult.stdout);
    } catch {
      bootstrapToken = retrieveBootstrapTokenFromSecret(kubeconfigPath);
    }
    const bootstrapTokenFile = writePrivateFile(
      join(scratchDir, "bootstrap-token"),
      `${bootstrapToken}\n`,
    );
    const apiUrl = `http://${ADMIN_HOST}:${port}`;

    await pollJsonStatus(port, "/healthz");
    await pollJsonStatus(port, "/readyz");
    await pollWebUi(port);
    await pollInstallDeployments(kubeconfigPath);
    verifyDeploymentPodIsolation(kubeconfigPath, "motherbase-isolate-runner");
    verifyNetworkPolicies(kubeconfigPath, ["motherbase-control", "motherbase-isolate-runner"]);
    console.log("e2e: install, healthz/readyz, Web UI, and base pods verified");

    const adminPassword = randomBytes(24).toString("base64url");
    const apiTokenFile = join(scratchDir, "api-token");
    const apiToken = createAdminToken({
      apiUrl,
      apiTokenFile,
      adminPassword,
      bootstrapToken,
      bootstrapTokenFile,
    });
    console.log("e2e: admin API token created and stored in a 0600 temp file");

    const configPath = join(scratchDir, "motherbase.yaml");
    const artifactPath = join(scratchDir, `${WORKLOAD_NAME}.js`);
    const podArtifactPath = join(scratchDir, `${POD_WORKLOAD_NAME}.js`);
    const podBArtifactPath = join(scratchDir, `${POD_WORKLOAD_B_NAME}.js`);
    writeWorkloadFiles(configPath, artifactPath, podArtifactPath, podBArtifactPath);

    const pushV1 = runCli(["--api-url", apiUrl, "push", "-f", configPath, "-m", "e2e-v1"], {
      label: "mb push v1",
      token: apiToken,
    });
    if (!pushV1.stdout.includes("revision: 1") || !pushV1.stdout.includes("changed: true")) {
      throw new Error(`mb push v1 output was not revision 1: ${pushV1.stdout}`);
    }
    await pollWorkloadStatus(apiUrl, apiToken, {
      workload: WORKLOAD_NAME,
      generation: 1,
    });
    await pollWorkloadStatus(apiUrl, apiToken, {
      workload: POD_WORKLOAD_NAME,
      generation: 1,
      requireReadyReplicas: true,
    });
    await pollWorkloadStatus(apiUrl, apiToken, {
      workload: POD_WORKLOAD_B_NAME,
      generation: 1,
      requireReadyReplicas: true,
    });
    verifyDeploymentPodIsolation(kubeconfigPath, `mb-${POD_WORKLOAD_NAME}`);
    verifyDeploymentPodIsolation(kubeconfigPath, `mb-${POD_WORKLOAD_B_NAME}`);
    verifyNetworkPolicies(kubeconfigPath, [
      "motherbase-control",
      "motherbase-isolate-runner",
      `mb-${POD_WORKLOAD_NAME}`,
      `mb-${POD_WORKLOAD_B_NAME}`,
    ]);
    verifyIsolateRunnerAccessRejected(kubeconfigPath);
    await pollPublicResponse(port, WORKLOAD_ROUTE, "e2e-js-v1");
    await pollPublicResponse(port, POD_WORKLOAD_ROUTE, "e2e-pod-v1");
    await pollPublicResponse(port, POD_WORKLOAD_B_ROUTE, "e2e-pod-b-v1");
    const uiOnWorkloadHost = await fetchWithTimeout(`http://${WORKLOAD_HOST}:${port}/`);
    if (uiOnWorkloadHost.status !== 404) {
      throw new Error(
        `admin UI on workload host returned HTTP ${uiOnWorkloadHost.status}, expected 404`,
      );
    }
    const apiOnWorkloadHost = await fetchWithTimeout(
      `http://${WORKLOAD_HOST}:${port}/motherbase.v1.ConfigService/GetConfig`,
      {
        body: "{}",
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Authorization: `Bearer ${apiToken}`,
          "Connect-Protocol-Version": "1",
        },
      },
    );
    if (apiOnWorkloadHost.status !== 404) {
      throw new Error(
        `management API on workload host returned HTTP ${apiOnWorkloadHost.status}, expected 404`,
      );
    }
    const workloadOnAdminHost = await fetchWithTimeout(
      `http://${ADMIN_HOST}:${port}${WORKLOAD_ROUTE}`,
    );
    if (workloadOnAdminHost.status !== 404) {
      throw new Error(
        `workload route on admin host returned HTTP ${workloadOnAdminHost.status}, expected 404`,
      );
    }
    console.log("e2e: isolate workerd and js-pod workloads deployed and isolated by host");

    console.log("e2e: REQ-07 cross-namespace CNI verification starting");
    applyCrossNamespaceProbe(kubeconfigPath);
    crossNamespaceApplied = true;
    await pollCrossNamespaceProbePodReady(kubeconfigPath);
    verifyCrossNamespaceIsolation(kubeconfigPath, POD_WORKLOAD_ROUTE, "e2e-pod-v1");
    verifyWorkloadToWorkloadDenied(kubeconfigPath);
    deleteCrossNamespace(kubeconfigPath);
    crossNamespaceApplied = false;
    console.log("e2e: REQ-07 cross-namespace isolation verified and temporary namespace removed");

    verifySecretCli(apiUrl, apiToken);
    await verifyDataPlane(apiUrl, apiToken);
    console.log("e2e: secrets, SQLite, KV/lease, S3, and logs verified");

    await verifyHostMetrics(kubeconfigPath, apiUrl, apiToken);
    verifyInternalTlsServing(kubeconfigPath);
    console.log("e2e: M1-14 CPU-limit enforcement is out of e2e:k3d scope (recorded as N/A)");

    writeFileSync(artifactPath, renderWorkerdWorkerScript("e2e-js-v2"), { mode: 0o644 });
    const pushV2 = runCli(["--api-url", apiUrl, "push", "-f", configPath, "-m", "e2e-v2"], {
      label: "mb push v2",
      token: apiToken,
    });
    if (!pushV2.stdout.includes("revision: 2") || !pushV2.stdout.includes("changed: true")) {
      throw new Error(`mb push v2 output was not revision 2: ${pushV2.stdout}`);
    }
    await pollWorkloadStatus(apiUrl, apiToken, {
      workload: WORKLOAD_NAME,
      generation: 2,
    });
    await pollPublicResponse(port, WORKLOAD_ROUTE, "e2e-js-v2");

    const rollback = runCli(["--api-url", apiUrl, "rollback", WORKLOAD_NAME, "--generation", "1"], {
      label: "mb rollback e2e-js",
      token: apiToken,
    });
    if (
      !rollback.stdout.includes("generation: 1") ||
      !rollback.stdout.includes("status: deployed")
    ) {
      throw new Error(`mb rollback output was unexpected: ${rollback.stdout}`);
    }
    await pollWorkloadStatus(apiUrl, apiToken, {
      workload: WORKLOAD_NAME,
      generation: 1,
    });
    await pollPublicResponse(port, WORKLOAD_ROUTE, "e2e-js-v1");
    console.log("e2e: generation 2 push and rollback to generation 1 verified");
  } catch (error) {
    primaryError = error;
  } finally {
    if (kubeconfigPath && crossNamespaceApplied) {
      try {
        deleteCrossNamespace(kubeconfigPath);
      } catch (error) {
        cleanupErrors.push(error instanceof Error ? error : new Error(String(error)));
      }
    }
    const cleanupError = cleanupCluster(clusterName);
    if (cleanupError) {
      cleanupErrors.push(cleanupError);
    }
    try {
      const remainingClusters = listK3dClusterNames();
      const delta = analyzeClusterCleanup(preexistingClusterNames, remainingClusters, clusterName);
      if (delta.leftoverCreated) {
        cleanupErrors.push(
          new Error(`temporary k3d cluster ${clusterName} still exists after cleanup`),
        );
      }
      if (delta.missingPreexisting.length > 0) {
        cleanupErrors.push(
          new Error(
            `pre-existing k3d clusters disappeared during E2E: ${delta.missingPreexisting.join(", ")}`,
          ),
        );
      }
    } catch (error) {
      cleanupErrors.push(error instanceof Error ? error : new Error(String(error)));
    }
    try {
      const kubeconfigAfter = snapshotDefaultKubeconfig();
      assertKubeconfigUnchanged(kubeconfigBefore, kubeconfigAfter);
    } catch (error) {
      cleanupErrors.push(error instanceof Error ? error : new Error(String(error)));
    }
    const scratchError = cleanupScratchDir(scratchDir);
    if (scratchError) {
      cleanupErrors.push(scratchError);
    }
    for (const cleanupFailure of cleanupErrors) {
      console.error(cleanupFailure.message);
    }
    if (!primaryError && cleanupErrors.length > 0) {
      primaryError = cleanupErrors[0];
    }
  }

  if (primaryError) {
    throw primaryError;
  }
  console.log(
    `e2e:k3d passed: install, auth, workerd/pod workloads, data plane, rollback, REQ-07 cross-namespace CNI denial on admin ${ADMIN_HOST}:${port} / workloads ${WORKLOAD_HOST}:${port}`,
  );
}

async function runCliMain() {
  try {
    await main();
  } catch (error) {
    console.error(`e2e:k3d failed: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
  process.on("unhandledRejection", (reason) => {
    console.error(
      `e2e:k3d warning: unhandled rejection after verification settled (keep-alive teardown): ${reason instanceof Error ? (reason.stack ?? reason.message) : String(reason)}`,
    );
  });
}

if (process.argv[1] && resolve(process.argv[1]) === import.meta.filename) {
  void runCliMain();
}
