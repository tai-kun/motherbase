import assert from "node:assert/strict";
import { rmSync, statSync, existsSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test, describe } from "node:test";

import {
  parseHostPort,
  isPortBindable,
  sanitizeOutput,
  pickFreeHostPort,
  writePrivateFile,
  cleanupScratchDir,
  clusterNameForPid,
  parseProbeResults,
  assertNoHostProcEnv,
  parseBootstrapToken,
  renderE2EConfigYaml,
  buildNodeProbeScript,
  parseClusterListJson,
  analyzeClusterCleanup,
  cleanupClusterIfExists,
  parseTokenCreateOutput,
  assertGatewayPathServed,
  assertHostPortAvailable,
  chooseUniqueClusterName,
  assertNoControlDataMount,
  assertKubeconfigUnchanged,
  assertInotifyLimitAvailable,
  readInotifyMaxUserInstances,
  assertRequiredNetworkPolicies,
  assertCrossNamespaceMeshDenied,
  assertHostMetricsMatchHostProc,
  assertUnsignedAdminApiRejected,
  renderCrossNamespaceProbeManifest,
} from "../e2e-k3d.mjs";

void describe("parseHostPort", () => {
  void test("未指定なら自動選択を表す null を返す", () => {
    assert.equal(parseHostPort(undefined), null);
  });

  void test("有効なポートを数値で返す", () => {
    assert.equal(parseHostPort("8080"), 8080);
    assert.equal(parseHostPort(" 1 "), 1);
    assert.equal(parseHostPort("65535"), 65_535);
  });

  void test("範囲外や不正な値を拒否する", () => {
    for (const value of ["", "0", "65536", "-1", "80.5", "abc", "8080x", null]) {
      assert.throws(() => parseHostPort(value), /MOTHERBASE_E2E_PORT/u);
    }
  });
});

void describe("clusterNameForPid", () => {
  void test("PID とランダムサフィックスを含む一意なクラスタ名を返す", () => {
    assert.equal(clusterNameForPid(12_345, "abc123"), "motherbase-e2e-12345-abc123");
    const generated = clusterNameForPid(12_345);
    assert.match(generated, /^motherbase-e2e-12345-[a-f0-9]{8}$/u);
    assert.throws(() => clusterNameForPid(1, "bad_name"), /suffix/u);
  });
});

void describe("chooseUniqueClusterName", () => {
  void test("衝突した名前を避けて一意な名前を返す", () => {
    const seen = [];
    const name = chooseUniqueClusterName(42, (candidate) => {
      seen.push(candidate);
      return seen.length === 1;
    });
    assert.match(name, /^motherbase-e2e-42-[a-f0-9]{8}$/u);
    assert.notEqual(name, seen[0]);
  });

  void test("すべて衝突した場合は明示的に失敗する", () => {
    assert.throws(
      () => chooseUniqueClusterName(42, () => true),
      /unable to find an unused k3d cluster name/u,
    );
  });
});

void describe("inotify preflight", () => {
  void test("上限が不足している場合は対処方法を含むエラーで失敗する", () => {
    const dir = mkdtempSync(join(tmpdir(), "motherbase-e2e-inotify-"));
    try {
      const path = join(dir, "max_user_instances");
      writeFileSync(path, "128\n");
      assert.equal(readInotifyMaxUserInstances(path), 128);
      assert.throws(
        () =>
          assertInotifyLimitAvailable({
            min: 1024,
            path,
          }),
        (error) => {
          assert.match(error.message, /fs\.inotify\.max_user_instances is 128/u);
          assert.match(
            error.message,
            /\/usr\/sbin\/sysctl -w fs\.inotify\.max_user_instances=1024/u,
          );
          assert.match(error.message, /\/etc\/sysctl\.d\/99-motherbase\.conf/u);
          return true;
        },
      );
    } finally {
      rmSync(dir, {
        force: true,
        recursive: true,
      });
    }
  });

  void test("上限が十分なら値を返す", () => {
    const dir = mkdtempSync(join(tmpdir(), "motherbase-e2e-inotify-"));
    try {
      const path = join(dir, "max_user_instances");
      writeFileSync(path, "1024\n");
      assert.equal(
        assertInotifyLimitAvailable({
          min: 1024,
          path,
        }),
        1024,
      );
    } finally {
      rmSync(dir, {
        force: true,
        recursive: true,
      });
    }
  });
});

void describe("host port preflight", () => {
  void test("占有されているポートを拒否し、空きポートは範囲内かつ bindable な値を返す", async () => {
    // Arrange
    const server = createServer();
    await new Promise((resolvePromise, rejectPromise) => {
      server.once("error", rejectPromise);
      server.listen(
        {
          host: "127.0.0.1",
          port: 0,
          exclusive: true,
        },
        resolvePromise,
      );
    });
    const address = server.address();
    assert.ok(address && typeof address !== "string");

    try {
      // Act & Assert
      assert.equal(await isPortBindable(address.port, "127.0.0.1"), false);
      await assert.rejects(assertHostPortAvailable(address.port, "127.0.0.1"), /already in use/u);
    } finally {
      await new Promise((resolvePromise, rejectPromise) => {
        server.close((error) => {
          if (error) {
            rejectPromise(error);
            return;
          }
          resolvePromise();
        });
      });
    }

    const port = await pickFreeHostPort("127.0.0.1");
    assert.ok(Number.isInteger(port) && port > 0 && port <= 65_535);
    assert.equal(await isPortBindable(port, "127.0.0.1"), true);
  });
});

void describe("cleanupClusterIfExists", () => {
  void test("未作成クラスタでは削除も残留確認も呼ばずエラーも返さない", () => {
    // Arrange
    let removeCalled = false;
    let verifyCalled = false;

    // Act
    const error = cleanupClusterIfExists("motherbase-e2e-test", {
      exists: () => false,
      remove: () => {
        removeCalled = true;
        throw new Error("must not delete");
      },
      verifyRemoved: () => {
        verifyCalled = true;
      },
    });

    // Assert
    assert.equal(error, null);
    assert.equal(removeCalled, false);
    assert.equal(verifyCalled, false);
  });

  void test("存在するクラスタは削除する", () => {
    // Arrange
    let removed = null;

    // Act
    const error = cleanupClusterIfExists("motherbase-e2e-test", {
      exists: () => true,
      remove: (name) => {
        removed = name;
      },
    });

    // Assert
    assert.equal(error, null);
    assert.equal(removed, "motherbase-e2e-test");
  });

  void test("削除失敗はエラーとして返す", () => {
    // Act
    const error = cleanupClusterIfExists("motherbase-e2e-test", {
      exists: () => true,
      remove: () => {
        throw new Error("delete failed");
      },
    });

    // Assert
    assert.match(error?.message ?? "", /delete failed/u);
  });

  void test("削除後の残留確認を実行し失敗を返す", () => {
    // Arrange
    const verified = [];

    // Act
    const error = cleanupClusterIfExists("motherbase-e2e-test", {
      exists: () => true,
      remove: () => {},
      verifyRemoved: (name) => {
        verified.push(name);
        throw new Error("cluster still exists");
      },
    });

    // Assert
    assert.deepEqual(verified, ["motherbase-e2e-test"]);
    assert.match(error?.message ?? "", /cluster still exists/u);
  });
});

void describe("bootstrap token parsing and redaction", () => {
  void test("mb init 出力から Bootstrap token を抽出する", () => {
    // Arrange
    const output = [
      "k3d cluster created",
      "MotherBase installed.",
      "URL: http://localhost:18080",
      "Bootstrap token: mbadmin_abc123 (shown once; store it securely)",
      "",
    ].join("\n");

    // Act
    const token = parseBootstrapToken(output);

    // Assert
    assert.equal(token, "mbadmin_abc123");
  });

  void test("Bootstrap token が無い init 出力を拒否する", () => {
    assert.throws(() => parseBootstrapToken("Installed without token\n"), /bootstrap token/u);
  });

  void test("mb token create 出力から API トークンを抽出する", () => {
    // Arrange
    const output = [
      "id: tok-1",
      "name: e2e-admin",
      "role: admin",
      "token: mb_0123456789abcdef_secret-value",
      "",
    ].join("\n");

    // Act
    const token = parseTokenCreateOutput(output);

    // Assert
    assert.equal(token, "mb_0123456789abcdef_secret-value");
  });

  void test("mb_ 形式でない token create 出力を拒否する", () => {
    assert.throws(
      () => parseTokenCreateOutput("token: not-a-motherbase-token\n"),
      /mb_ API token/u,
    );
    assert.throws(() => parseTokenCreateOutput("id: tok-1\n"), /API token/u);
  });

  void test("ログ用サニタイズで秘密値とトークンを伏せる", () => {
    // Arrange
    const secrets = ["admin-password-123", "mbadmin_bootstrap-secret"];
    const output = [
      "Bootstrap token: mbadmin_bootstrap-secret (shown once; store it securely)",
      "token: mb_0123456789abcdef_secret-value",
      "password admin-password-123",
      "other mbadmin_other-secret",
    ].join("\n");

    // Act
    const sanitized = sanitizeOutput(output, secrets);

    // Assert
    for (const secret of [...secrets, "mb_0123456789abcdef_secret-value", "mbadmin_other-secret"]) {
      assert.equal(sanitized.includes(secret), false);
    }
    assert.match(sanitized, /Bootstrap token: \[REDACTED\]/u);
    assert.match(sanitized, /token: \[REDACTED\]/u);
  });
});

void describe("E2E config and workload generation", () => {
  void test("motherbase.yaml は isolate/pod ワークロードとデータ基盤を含む", () => {
    // Act
    const yaml = renderE2EConfigYaml();

    // Assert
    assert.match(yaml, /name: motherbase-e2e/u);
    assert.match(yaml, /databases:\n {2}main:\n {4}type: sqlite/u);
    assert.match(yaml, /extensions: \[fts5, sqlite-vec\]/u);
    assert.match(yaml, /kv:\n {2}cache: \{\}/u);
    assert.match(yaml, /buckets:\n {2}assets: \{\}/u);
    assert.match(yaml, /rate_limit:\n {4}enabled: false/u);
    assert.match(yaml, /e2e-js:\n {4}runtime: js-isolate\n {4}artifact: e2e-js\.js/u);
    assert.match(yaml, /route: \/e2e-js/u);
    assert.match(yaml, /e2e-pod:\n {4}runtime: js-pod\n {4}artifact: e2e-pod\.js/u);
    assert.match(yaml, /route: \/e2e-pod\n/u);
    assert.match(yaml, /e2e-pod-b:\n {4}runtime: js-pod\n {4}artifact: e2e-pod-b\.js/u);
    assert.match(yaml, /route: \/e2e-pod-b/u);
  });
});

void describe("cross-namespace probe manifest", () => {
  test("一時 Namespace と probe Pod をレンダリングする", () => {
    // Act
    const manifest = renderCrossNamespaceProbeManifest("motherbase-e2e-crossns");

    // Assert
    assert.match(manifest, /^kind: Namespace$/mu);
    assert.match(manifest, /name: motherbase-e2e-crossns/u);
    assert.match(manifest, /^kind: Pod$/mu);
    assert.match(manifest, /name: crossns-probe/u);
    assert.match(manifest, /namespace: motherbase-e2e-crossns/u);
    assert.match(manifest, /image: motherbase:dev/u);
    assert.match(manifest, /setInterval/u);
  });
});

void describe("node probe engine", () => {
  test("probe 仕様を JSON としてスクリプトに埋め込む", () => {
    // Act
    const script = buildNodeProbeScript([
      {
        body: "x",
        host: "svc.local",
        kind: "http",
        name: "http-a",
        port: 8082,
        method: "POST",
      },
      {
        host: "svc.local",
        kind: "tcp",
        name: "tcp-a",
        port: 8443,
      },
      {
        host: "svc.local",
        kind: "tls",
        name: "tls-a",
        port: 8443,
      },
    ]);

    // Assert
    assert.match(script, /require\("node:http"\)/u);
    assert.match(script, /require\("node:net"\)/u);
    assert.match(script, /require\("node:tls"\)/u);
    assert.match(script, /"name":"http-a"/u);
    assert.match(script, /"port":8082/u);
    assert.match(script, /"kind":"tcp"/u);
    assert.match(script, /"kind":"tls"/u);
  });

  test("parseProbeResults は最後の JSON 配列を検証して返す", () => {
    // Act
    const results = parseProbeResults(
      'noise\n[{"name":"a","outcome":"blocked"}]\n[{"name":"a","outcome":"blocked"},{"name":"b","outcome":"http","status":401}]',
      2,
    );

    // Assert
    assert.equal(results.length, 2);
    assert.equal(results[1].status, 401);
    assert.throws(
      () => parseProbeResults('[{"name":"a","outcome":"blocked"}]', 2),
      /did not match/u,
    );
    assert.throws(() => parseProbeResults("no json here", 1), /no JSON result/u);
    assert.throws(
      () => parseProbeResults('[{"name":"a"},{"name":"b","outcome":"blocked"}]', 2),
      /did not match/u,
    );
  });
});

void describe("REQ-07 cross-namespace contract assertions", () => {
  test("assertCrossNamespaceMeshDenied は blocked のみを許容する", () => {
    // Act & Assert
    assert.equal(
      assertCrossNamespaceMeshDenied([
        {
          name: "a",
          error: "timeout",
          outcome: "blocked",
        },
        {
          name: "b",
          error: "ECONNREFUSED",
          outcome: "blocked",
        },
      ]),
      undefined,
    );
    assert.throws(
      () =>
        assertCrossNamespaceMeshDenied([
          {
            name: "a",
            status: 401,
            outcome: "http",
          },
        ]),
      /cross-namespace probe a was not denied/u,
    );
    assert.throws(
      () =>
        assertCrossNamespaceMeshDenied([
          {
            name: "a",
            outcome: "connected",
          },
        ]),
      /was not denied/u,
    );
  });

  test("assertUnsignedAdminApiRejected は 401/403 のみを許容する", () => {
    assert.equal(
      assertUnsignedAdminApiRejected({
        status: 401,
        outcome: "http",
      }),
      undefined,
    );
    assert.equal(
      assertUnsignedAdminApiRejected({
        status: 403,
        outcome: "http",
      }),
      undefined,
    );
    assert.throws(
      () =>
        assertUnsignedAdminApiRejected({
          status: 200,
          outcome: "http",
        }),
      /was not rejected \(expected 401\/403\)/u,
    );
    assert.throws(
      () =>
        assertUnsignedAdminApiRejected({
          error: "timeout",
          outcome: "blocked",
        }),
      /was not rejected/u,
    );
  });

  test("assertGatewayPathServed は 200 かつ期待本文のみを許容する", () => {
    assert.equal(
      assertGatewayPathServed(
        {
          body: "e2e-pod-v1\n",
          status: 200,
          outcome: "http",
        },
        "e2e-pod-v1",
      ),
      undefined,
    );
    assert.throws(
      () =>
        assertGatewayPathServed(
          {
            body: "",
            status: 404,
            outcome: "http",
          },
          "e2e-pod-v1",
        ),
      /did not serve/u,
    );
    assert.throws(
      () =>
        assertGatewayPathServed(
          {
            body: "other",
            status: 200,
            outcome: "http",
          },
          "e2e-pod-v1",
        ),
      /did not serve/u,
    );
  });
});

void describe("M1-03 host metrics contract", () => {
  const proc = {
    load1: 0.5,
    cpuCount: 8,
    memTotalBytes: 16 * 1024 ** 3,
    uptimeSeconds: 100_000,
  };

  test("control Pod が MOTHERBASE_HOST_PROC_ROOT を配線していないことを検証する", () => {
    // Arrange
    const deployment = {
      spec: {
        template: {
          spec: {
            containers: [
              {
                env: [],
                name: "control",
              },
            ],
          },
        },
      },
    };

    // Act & Assert
    assert.equal(assertNoHostProcEnv(deployment), true);
    assert.throws(
      () =>
        assertNoHostProcEnv({
          spec: {
            template: {
              spec: {
                containers: [
                  {
                    env: [
                      {
                        name: "MOTHERBASE_HOST_PROC_ROOT",
                        value: "/host/proc",
                      },
                    ],
                    name: "control",
                  },
                ],
              },
            },
          },
        }),
      /removed the host \/proc wiring/u,
    );
    assert.throws(
      () =>
        assertNoHostProcEnv({
          spec: {
            template: {
              spec: {
                containers: [
                  {
                    env: [
                      {
                        name: "MOTHERBASE_HOST_PROC_ROOT",
                        value: "/proc",
                      },
                    ],
                    name: "control",
                  },
                ],
              },
            },
          },
        }),
      /MOTHERBASE_HOST_PROC_ROOT/u,
    );
  });

  test("メトリクスが /proc の値と一致する場合のみ成功する", () => {
    // Act & Assert
    assert.equal(
      assertHostMetricsMatchHostProc(
        {
          load1: 0.6,
          cpu_count: 8,
          uptime_seconds: 100_002,
          memory_total_bytes: proc.memTotalBytes,
        },
        proc,
      ),
      true,
    );
    assert.throws(
      () =>
        assertHostMetricsMatchHostProc(
          {
            cpu_count: 8,
            memory_total_bytes: 1,
          },
          proc,
        ),
      /memory_total_bytes/u,
    );
    assert.throws(
      () =>
        assertHostMetricsMatchHostProc(
          {
            load1: 0.5,
            cpu_count: 8,
            uptime_seconds: 100_500,
            memory_total_bytes: proc.memTotalBytes,
          },
          proc,
        ),
      /uptime_seconds/u,
    );
    assert.throws(
      () =>
        assertHostMetricsMatchHostProc(
          {
            load1: 9,
            cpu_count: 8,
            uptime_seconds: 100_000,
            memory_total_bytes: proc.memTotalBytes,
          },
          proc,
        ),
      /load1/u,
    );
  });
});

void describe("temporary files and cleanup", () => {
  void test("writePrivateFile は 0600 で書き込む", () => {
    // Arrange
    const dir = mkdtempSync(join(tmpdir(), "motherbase-e2e-secret-"));
    const path = join(dir, "token");

    try {
      // Act
      writePrivateFile(path, "secret-value\n");

      // Assert
      assert.equal(readFileSync(path, "utf8"), "secret-value\n");
      assert.equal(statSync(path).mode & 0o777, 0o600);
    } finally {
      rmSync(dir, {
        force: true,
        recursive: true,
      });
    }
  });

  void test("cleanupScratchDir は一時ディレクトリを削除し残留を検出しない", () => {
    // Arrange
    const dir = mkdtempSync(join(tmpdir(), "motherbase-e2e-scratch-"));
    writeFileSync(join(dir, "kubeconfig.yaml"), "apiVersion: v1\n");

    // Act
    const error = cleanupScratchDir(dir);

    // Assert
    assert.equal(error, null);
    assert.equal(existsSync(dir), false);
    assert.equal(cleanupScratchDir(dir), null);
  });

  void test("parseClusterListJson はクラスタ名を抽出する", () => {
    // Act
    const names = parseClusterListJson(JSON.stringify([{ name: "arc" }, { name: "cutius-dev" }]));

    // Assert
    assert.deepEqual(names, ["arc", "cutius-dev"]);
    assert.deepEqual(parseClusterListJson("[]"), []);
    assert.throws(() => parseClusterListJson("not-json"), /cluster list JSON/u);
    assert.throws(() => parseClusterListJson(JSON.stringify([{}])), /cluster name/u);
  });

  void test("analyzeClusterCleanup は残留・既存クラスタ消失を検出する", () => {
    // Arrange
    const before = ["arc", "cutius-dev"];
    const created = "motherbase-e2e-1-abcd";

    // Act & Assert
    assert.deepEqual(analyzeClusterCleanup(before, before, created), {
      leftoverCreated: false,
      missingPreexisting: [],
    });
    assert.deepEqual(analyzeClusterCleanup(before, [...before, created], created), {
      leftoverCreated: true,
      missingPreexisting: [],
    });
    assert.deepEqual(analyzeClusterCleanup(before, ["arc"], created), {
      leftoverCreated: false,
      missingPreexisting: ["cutius-dev"],
    });
  });

  void test("assertKubeconfigUnchanged は current-context の変化を拒否する", () => {
    // Arrange
    const before = {
      currentContext: "k3d-old",
      currentContextDetail: "",
      currentContextStatus: 0,
      defaultKubeconfigHash: "abc",
    };

    // Act & Assert
    assert.equal(assertKubeconfigUnchanged(before, { ...before }), true);
    assert.throws(
      () =>
        assertKubeconfigUnchanged(before, {
          ...before,
          currentContext: "k3d-new",
        }),
      /kubeconfig/u,
    );
  });
});

void describe("pod and network isolation helpers", () => {
  void test("control のデータ PVC をマウントしない Pod spec を許可する", () => {
    // Arrange
    const podSpec = {
      volumes: [
        {
          name: "artifact-tmp",
          emptyDir: { sizeLimit: "128Mi" },
        },
      ],
      containers: [
        {
          name: "app",
          volumeMounts: [
            {
              name: "artifact-tmp",
              mountPath: "/tmp",
            },
          ],
        },
      ],
    };

    // Act & Assert
    assert.equal(assertNoControlDataMount(podSpec), true);
  });

  void test("motherbase-data PVC や /var/lib/motherbase マウントを拒否する", () => {
    assert.throws(
      () =>
        assertNoControlDataMount({
          volumes: [
            {
              name: "motherbase-data",
              persistentVolumeClaim: { claimName: "motherbase-data" },
            },
          ],
          containers: [
            {
              name: "app",
              volumeMounts: [],
            },
          ],
        }),
      /motherbase-data PVC/u,
    );
    assert.throws(
      () =>
        assertNoControlDataMount({
          volumes: [
            {
              name: "other",
              emptyDir: {},
            },
          ],
          containers: [
            {
              name: "app",
              volumeMounts: [
                {
                  name: "other",
                  mountPath: "/var/lib/motherbase",
                },
              ],
            },
          ],
        }),
      /control data path/u,
    );
  });

  void test("NetworkPolicy 一覧から必須ポリシーを検証する", () => {
    // Arrange
    const items = [
      { metadata: { name: "motherbase-control" } },
      { metadata: { name: "motherbase-isolate-runner" } },
      { metadata: { name: "mb-e2e-pod" } },
    ];

    // Act
    const names = assertRequiredNetworkPolicies(items, [
      "motherbase-control",
      "motherbase-isolate-runner",
      "mb-e2e-pod",
    ]);

    // Assert
    assert.equal(names.size, 3);
    assert.throws(
      () => assertRequiredNetworkPolicies(items, ["mb-e2e-pod", "mb-missing"]),
      /missing required NetworkPolicies: mb-missing/u,
    );
  });
});
