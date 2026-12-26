// oxlint-disable quality/no-reflect-apply, quality/no-reflect-get, typescript/no-unsafe-assignment -- Proxy wrappers preserve the heterogeneous ConnectRPC client method signatures at the public boundary
import type { MotherbaseClients } from "@motherbase/api";

import { isUnauthenticatedError } from "./_errors.js";

function isPromiseLike(value: unknown): value is PromiseLike<unknown> {
  if (typeof value !== "object" || value === null) {
    return false;
  }
  const then = Reflect.get(value, "then");

  return typeof then === "function";
}

function isAsyncIterable(value: unknown): value is AsyncIterable<unknown> {
  if (typeof value !== "object" || value === null) {
    return false;
  }
  const iterator = Reflect.get(value, Symbol.asyncIterator);

  return typeof iterator === "function";
}

function handleFailure(error: unknown, onUnauthenticated: () => void): never {
  if (isUnauthenticatedError(error)) {
    onUnauthenticated();
  }

  throw error;
}

function guardAsyncIterable<T>(
  iterable: AsyncIterable<T>,
  onUnauthenticated: () => void,
): AsyncIterable<T> {
  async function* guarded(): AsyncGenerator<T> {
    try {
      yield* iterable;
    } catch (error) {
      handleFailure(error, onUnauthenticated);
    }
  }

  return {
    [Symbol.asyncIterator]: () => guarded(),
  };
}

function guardService<T extends object>(service: T, onUnauthenticated: () => void): T {
  return new Proxy(service, {
    get(target, property, receiver) {
      const value: unknown = Reflect.get(target, property, receiver);
      if (typeof value !== "function") {
        return value;
      }

      return (...args: never[]) => {
        const output: unknown = Reflect.apply(value, target, args);
        if (isPromiseLike(output)) {
          return Promise.resolve(output).catch((error: unknown) =>
            handleFailure(error, onUnauthenticated),
          );
        }
        if (isAsyncIterable(output)) {
          return guardAsyncIterable(output, onUnauthenticated);
        }

        return output;
      };
    },
  });
}

/** 同時多発する Unauthenticated 通知を単一の処理に集約します。 */
export class UnauthenticatedGate {
  private pending = false;
  private readonly listener: () => Promise<void>;

  constructor(listener: () => Promise<void>) {
    this.listener = listener;
  }

  notify(): void {
    if (this.pending) {
      return;
    }
    this.pending = true;
    void this.listener()
      .catch(() => undefined)
      .finally(() => {
        this.pending = false;
      });
  }
}

/** すべての RPC の Unauthenticated を通知するクライアント群を生成します。 */
export function guardUnauthenticatedClients(
  clients: MotherbaseClients,
  onUnauthenticated: () => void,
): MotherbaseClients {
  return {
    kv: guardService(clients.kv, onUnauthenticated),
    s3: guardService(clients.s3, onUnauthenticated),
    auth: guardService(clients.auth, onUnauthenticated),
    host: guardService(clients.host, onUnauthenticated),
    logs: guardService(clients.logs, onUnauthenticated),
    config: guardService(clients.config, onUnauthenticated),
    sqlite: guardService(clients.sqlite, onUnauthenticated),
    secrets: guardService(clients.secrets, onUnauthenticated),
    artifacts: guardService(clients.artifacts, onUnauthenticated),
    workloads: guardService(clients.workloads, onUnauthenticated),
  };
}
