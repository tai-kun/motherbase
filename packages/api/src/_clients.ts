import { createClient } from "@connectrpc/connect";
import type { Client, Transport } from "@connectrpc/connect";

import { AuthService } from "./gen/motherbase/v1/auth-pb.js";
import { ConfigService } from "./gen/motherbase/v1/config-pb.js";
import { HostService } from "./gen/motherbase/v1/host-pb.js";
import { KVService } from "./gen/motherbase/v1/kv-pb.js";
import { LogService } from "./gen/motherbase/v1/logs-pb.js";
import { S3Service } from "./gen/motherbase/v1/s3-pb.js";
import { SecretService } from "./gen/motherbase/v1/secrets-pb.js";
import { SQLiteService } from "./gen/motherbase/v1/sqlite-pb.js";
import { ArtifactService, WorkloadService } from "./gen/motherbase/v1/workload-pb.js";

/** ConnectRPC clients for every MotherBase service. */
export interface MotherbaseClients {
  auth: Client<typeof AuthService>;
  config: Client<typeof ConfigService>;
  workloads: Client<typeof WorkloadService>;
  artifacts: Client<typeof ArtifactService>;
  secrets: Client<typeof SecretService>;
  host: Client<typeof HostService>;
  logs: Client<typeof LogService>;
  sqlite: Client<typeof SQLiteService>;
  kv: Client<typeof KVService>;
  s3: Client<typeof S3Service>;
}

/** Create ConnectRPC clients for every MotherBase service using the given transport. */
export function createMotherbaseClients(transport: Transport): MotherbaseClients {
  return {
    kv: createClient(KVService, transport),
    s3: createClient(S3Service, transport),
    auth: createClient(AuthService, transport),
    host: createClient(HostService, transport),
    logs: createClient(LogService, transport),
    config: createClient(ConfigService, transport),
    sqlite: createClient(SQLiteService, transport),
    secrets: createClient(SecretService, transport),
    artifacts: createClient(ArtifactService, transport),
    workloads: createClient(WorkloadService, transport),
  };
}
