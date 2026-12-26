import { create } from "@bufbuild/protobuf";
import {
  UserSchema,
  ArtifactSchema,
  TableInfoSchema,
  BucketInfoSchema,
  ObjectInfoSchema,
  ConfigChangeSchema,
  DatabaseInfoSchema,
  ConfigRevisionSchema,
  WorkloadStatusSchema,
} from "@motherbase/api";
import type { MotherbaseClients } from "@motherbase/api";

export function fakeUser() {
  return create(UserSchema, {
    id: "user-1",
    role: 1,
    email: "",
    username: "admin",
    createdAt: "2026-01-01T00:00:00Z",
  });
}

export function fakeConfigRevision(overrides: { yaml?: string; revision?: bigint } = {}) {
  return create(ConfigRevisionSchema, {
    etag: "etag-000000000001",
    yaml: overrides.yaml ?? "workloads: {}\n",
    message: "initial",
    revision: overrides.revision ?? 1n,
    updatedAt: "2026-01-02T03:04:05Z",
  });
}

function notStubbed(service: string, method: string): () => Promise<never> {
  return async () => {
    throw new Error(`fake clients: ${service}.${method} not stubbed`);
  };
}

function throwingKvClient(): MotherbaseClients["kv"] {
  return {
    get: notStubbed("kv", "get"),
    set: notStubbed("kv", "set"),
    delete: notStubbed("kv", "delete"),
    leaseRenew: notStubbed("kv", "leaseRenew"),
    leaseAcquire: notStubbed("kv", "leaseAcquire"),
    leaseRelease: notStubbed("kv", "leaseRelease"),
  };
}

function throwingS3Client(): MotherbaseClients["s3"] {
  return {
    getObject: notStubbed("s3", "getObject"),
    putObject: notStubbed("s3", "putObject"),
    listBuckets: notStubbed("s3", "listBuckets"),
    listObjects: notStubbed("s3", "listObjects"),
    deleteObject: notStubbed("s3", "deleteObject"),
    createSignedURL: notStubbed("s3", "createSignedURL"),
  };
}

function throwingAuthClient(): MotherbaseClients["auth"] {
  return {
    logout: notStubbed("auth", "logout"),
    whoAmI: notStubbed("auth", "whoAmI"),
    setupAdmin: notStubbed("auth", "setupAdmin"),
    oIDCLoginURL: notStubbed("auth", "oIDCLoginURL"),
    getAuthStatus: notStubbed("auth", "getAuthStatus"),
    listAPITokens: notStubbed("auth", "listAPITokens"),
    passwordLogin: notStubbed("auth", "passwordLogin"),
    createAPIToken: notStubbed("auth", "createAPIToken"),
    revokeAPIToken: notStubbed("auth", "revokeAPIToken"),
    passkeyLoginBegin: notStubbed("auth", "passkeyLoginBegin"),
    passkeyLoginFinish: notStubbed("auth", "passkeyLoginFinish"),
    passkeyRegisterBegin: notStubbed("auth", "passkeyRegisterBegin"),
    passkeyRegisterFinish: notStubbed("auth", "passkeyRegisterFinish"),
  };
}

function throwingHostClient(): MotherbaseClients["host"] {
  return {
    getHostMetrics: notStubbed("host", "getHostMetrics"),
  };
}

function throwingLogsClient(): MotherbaseClients["logs"] {
  return {
    listLogs: notStubbed("logs", "listLogs"),
    watchLogs: () => ({
      [Symbol.asyncIterator]: () => ({
        next: async () => {
          throw new Error("fake clients: logs.watchLogs not stubbed");
        },
      }),
    }),
  };
}

function throwingConfigClient(): MotherbaseClients["config"] {
  return {
    getConfig: notStubbed("config", "getConfig"),
    getSchema: notStubbed("config", "getSchema"),
    diffConfig: notStubbed("config", "diffConfig"),
    pushConfig: notStubbed("config", "pushConfig"),
  };
}

function throwingSqliteClient(): MotherbaseClients["sqlite"] {
  return {
    exec: notStubbed("sqlite", "exec"),
    query: notStubbed("sqlite", "query"),
    listTables: notStubbed("sqlite", "listTables"),
    listDatabases: notStubbed("sqlite", "listDatabases"),
    deleteDatabase: notStubbed("sqlite", "deleteDatabase"),
  };
}

function throwingSecretsClient(): MotherbaseClients["secrets"] {
  return {
    setSecret: notStubbed("secrets", "setSecret"),
    listSecrets: notStubbed("secrets", "listSecrets"),
    deleteSecret: notStubbed("secrets", "deleteSecret"),
  };
}

function throwingArtifactsClient(): MotherbaseClients["artifacts"] {
  return {
    listArtifacts: notStubbed("artifacts", "listArtifacts"),
    uploadArtifact: notStubbed("artifacts", "uploadArtifact"),
  };
}

function throwingWorkloadsClient(): MotherbaseClients["workloads"] {
  return {
    getWorkload: notStubbed("workloads", "getWorkload"),
    listWorkloads: notStubbed("workloads", "listWorkloads"),
    rollbackWorkload: notStubbed("workloads", "rollbackWorkload"),
  };
}

type FakeClientsOverrides = {
  readonly [Service in keyof MotherbaseClients]?: Partial<MotherbaseClients[Service]>;
};

export function createFakeClients(overrides: FakeClientsOverrides = {}): MotherbaseClients {
  return {
    kv: {
      ...throwingKvClient(),
      ...overrides.kv,
    },
    s3: {
      ...throwingS3Client(),
      ...overrides.s3,
    },
    auth: {
      ...throwingAuthClient(),
      ...overrides.auth,
    },
    host: {
      ...throwingHostClient(),
      ...overrides.host,
    },
    logs: {
      ...throwingLogsClient(),
      ...overrides.logs,
    },
    config: {
      ...throwingConfigClient(),
      ...overrides.config,
    },
    sqlite: {
      ...throwingSqliteClient(),
      ...overrides.sqlite,
    },
    secrets: {
      ...throwingSecretsClient(),
      ...overrides.secrets,
    },
    artifacts: {
      ...throwingArtifactsClient(),
      ...overrides.artifacts,
    },
    workloads: {
      ...throwingWorkloadsClient(),
      ...overrides.workloads,
    },
  };
}

export interface FakeWorkloadOverrides {
  readonly name?: string;
  readonly runtime?: string;
  readonly visibility?: string;
  readonly artifactPath?: string;
  readonly activeDigest?: string;
  readonly activeGeneration?: bigint;
  readonly status?: string;
  readonly endpoint?: string;
  readonly message?: string;
  readonly updatedAt?: string;
  readonly desiredReplicas?: number;
  readonly readyReplicas?: number;
}

export function fakeWorkload(overrides: FakeWorkloadOverrides = {}) {
  return create(WorkloadStatusSchema, {
    name: "web",
    runtime: "wasm",
    visibility: "public",
    artifactPath: "/data/artifacts/web",
    activeDigest: "sha256:abcdef0123456789",
    activeGeneration: 2n,
    status: "deployed",
    endpoint: "/web",
    message: "running",
    updatedAt: "2026-01-02T03:04:05Z",
    desiredReplicas: 2,
    readyReplicas: 2,
    ...overrides,
  });
}

export function fakeArtifact(overrides: { active?: boolean; generation?: bigint } = {}) {
  const generation = overrides.generation ?? 2n;

  return create(ArtifactSchema, {
    active: overrides.active ?? generation === 2n,
    digest: `sha256:${generation.toString().padStart(64, "0")}`,
    filename: `web-v${generation.toString()}.wasm`,
    workload: "web",
    createdAt: "2026-01-02T03:04:05Z",
    mediaType: "application/wasm",
    sizeBytes: 1024n,
    generation,
  });
}

export function fakeDatabase(overrides: { name?: string; deletionProtection?: boolean } = {}) {
  return create(DatabaseInfoSchema, {
    name: overrides.name ?? "main",
    path: "/data/main.db",
    pitr: true,
    sizeBytes: 2048n,
    updatedAt: "2026-01-02T03:04:05Z",
    extensions: ["json1"],
    deletionProtection: overrides.deletionProtection ?? false,
  });
}

export function fakeTable(name = "users") {
  return create(TableInfoSchema, {
    sql: `CREATE TABLE ${name} (id)`,
    name,
    type: "table",
  });
}

export function fakeChange(kind = "change") {
  return create(ConfigChangeSchema, {
    kind,
    path: "workloads.web.memory",
    after: "512Mi",
    before: "256Mi",
    summary: "メモリを変更",
  });
}

export function fakeBucket(name = "assets") {
  return create(BucketInfoSchema, {
    name,
    sizeBytes: 1024n,
    objectCount: 2n,
  });
}

export function fakeObject(key = "hello.txt") {
  return create(ObjectInfoSchema, {
    key,
    etag: "etag",
    bucket: "assets",
    sizeBytes: 5n,
    contentType: "text/plain",
    lastModified: "2026-01-02T03:04:05Z",
  });
}
