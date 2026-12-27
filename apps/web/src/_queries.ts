import type {
  APIToken,
  Artifact,
  LogEntry,
  TableInfo,
  BucketInfo,
  ObjectInfo,
  HostMetrics,
  DatabaseInfo,
  ConfigRevision,
  SecretMetadata,
  WhoAmIResponse,
  WorkloadStatus,
  MotherbaseClients,
} from "@motherbase/api";
import { queryOptions } from "@tanstack/solid-query";
import type { Accessor } from "solid-js";
import { createMemo, createSignal } from "solid-js";

import { describeError, UserFacingError } from "./_errors.js";

export const LOGS_HISTORY_LIMIT = 200;

export const queryKeys = {
  config: ["config"] as const,
  tables: (database: string) => ["sqlite", database, "tables"] as const,
  tokens: ["auth", "tokens"] as const,
  whoAmI: ["auth", "whoAmI"] as const,
  secrets: ["secrets"] as const,
  artifacts: (workload: string) => ["workloads", workload, "artifacts"] as const,
  databases: ["sqlite", "databases"] as const,
  s3Buckets: ["s3", "buckets"] as const,
  s3Objects: (bucket: string, prefix: string) => ["s3", bucket, "objects", prefix] as const,
  workloads: ["workloads"] as const,
  hostMetrics: ["host", "metrics"] as const,
  logsHistory: (requestId: number, filters: LogsHistoryFilters) =>
    ["logs", "history", requestId, filters.workload, filters.level, filters.query] as const,
  configEditor: ["config", "editor"] as const,
};

export interface LogsHistoryFilters {
  readonly workload: string;
  readonly level: string;
  readonly query: string;
}

export interface LogsHistoryResult {
  readonly requestId: number;
  readonly filters: LogsHistoryFilters;
  readonly entries: LogEntry[];
}

export function whoAmIQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: (): Promise<WhoAmIResponse> => clients.auth.whoAmI({}),
    queryKey: queryKeys.whoAmI,
  });
}

export function configQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<ConfigRevision | null> => {
      const response = await clients.config.getConfig({});

      return response.config ?? null;
    },
    queryKey: queryKeys.config,
    staleTime: 30_000,
  });
}

export function configEditorQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<ConfigRevision | null> => {
      const response = await clients.config.getConfig({});

      return response.config ?? null;
    },
    queryKey: queryKeys.configEditor,
  });
}

export function hostMetricsQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<HostMetrics> => {
      const response = await clients.host.getHostMetrics({});
      if (response.metrics === undefined) {
        throw new UserFacingError("ホストメトリクスを取得できませんでした。");
      }

      return response.metrics;
    },
    queryKey: queryKeys.hostMetrics,
  });
}

export function workloadsQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    select: (response): WorkloadStatus[] => response.workloads,
    queryFn: () => clients.workloads.listWorkloads({}),
    queryKey: queryKeys.workloads,
    reconcile: "name",
  });
}

export function artifactsQueryOptions(clients: MotherbaseClients, workload: string) {
  return queryOptions({
    queryFn: async (): Promise<Artifact[]> => {
      const response = await clients.artifacts.listArtifacts({ workload });

      return response.artifacts;
    },
    queryKey: queryKeys.artifacts(workload),
    reconcile: "digest",
  });
}

export function databasesQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<DatabaseInfo[]> => {
      const response = await clients.sqlite.listDatabases({});

      return response.databases;
    },
    queryKey: queryKeys.databases,
    reconcile: "name",
  });
}

export function tablesQueryOptions(clients: MotherbaseClients, database: string) {
  return queryOptions({
    queryFn: async (): Promise<TableInfo[]> => {
      const response = await clients.sqlite.listTables({ database });

      return response.tables;
    },
    queryKey: queryKeys.tables(database),
    reconcile: "name",
  });
}

export function secretsQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<SecretMetadata[]> => {
      const response = await clients.secrets.listSecrets({});

      return response.secrets;
    },
    queryKey: queryKeys.secrets,
    reconcile: "name",
  });
}

export function logsHistoryQueryOptions(
  clients: MotherbaseClients,
  requestId: number,
  filters: LogsHistoryFilters,
) {
  return queryOptions({
    select: (response): LogsHistoryResult => ({
      entries: response.entries,
      filters,
      requestId,
    }),
    queryFn: () =>
      clients.logs.listLogs({
        level: filters.level,
        limit: LOGS_HISTORY_LIMIT,
        query: filters.query,
        afterId: 0n,
        beforeId: 0n,
        workload: filters.workload,
      }),
    queryKey: queryKeys.logsHistory(requestId, filters),
  });
}

export function tokensQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<APIToken[]> => {
      const response = await clients.auth.listAPITokens({});

      return response.tokens;
    },
    queryKey: queryKeys.tokens,
  });
}

export function s3BucketsQueryOptions(clients: MotherbaseClients) {
  return queryOptions({
    queryFn: async (): Promise<BucketInfo[]> => {
      const response = await clients.s3.listBuckets({});

      return response.buckets;
    },
    queryKey: queryKeys.s3Buckets,
    reconcile: "name",
  });
}

export function s3ObjectsQueryOptions(clients: MotherbaseClients, bucket: string, prefix: string) {
  return queryOptions({
    queryFn: async (): Promise<ObjectInfo[]> => {
      const response = await clients.s3.listObjects({
        bucket,
        prefix,
      });

      return response.objects;
    },
    queryKey: queryKeys.s3Objects(bucket, prefix),
    reconcile: "key",
  });
}

export interface QueryErrorSource {
  readonly isError: boolean;
  readonly error: unknown;
  readonly errorUpdatedAt: number;
}

export function createQueryError(source: QueryErrorSource): {
  readonly dismiss: () => void;
  readonly message: Accessor<string | null>;
} {
  const [dismissedAt, setDismissedAt] = createSignal(-1);
  const message = createMemo(() => {
    if (!source.isError) {
      return null;
    }
    if (source.errorUpdatedAt === dismissedAt()) {
      return null;
    }

    return describeError(source.error);
  });

  return {
    dismiss: () => {
      setDismissedAt(source.errorUpdatedAt);
    },
    message,
  };
}

export interface QueryDataState<TData> {
  readonly isSuccess: boolean;
  readonly isError: boolean;
  readonly dataUpdatedAt: number;
  readonly data: TData;
}

export function queryDataOrNull<TData>(query: QueryDataState<TData>): TData | null {
  if (query.isSuccess) {
    return query.data;
  }
  if (query.isError && query.dataUpdatedAt > 0) {
    return query.data;
  }

  return null;
}
