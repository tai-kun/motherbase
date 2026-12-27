import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { WhoAmIResponseSchema } from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { guardUnauthenticatedClients } from "../src/_client-guard.js";
import { fakeUser, createFakeClients } from "./_fake-clients.js";

void describe("guardUnauthenticatedClients", () => {
  test("成功応答をそのまま返し、通常エラーでは通知しない", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.whoAmI = vi.fn(async () =>
      create(WhoAmIResponseSchema, {
        user: fakeUser(),
        authKind: "session",
        authenticated: true,
      }),
    );
    clients.config.getConfig = vi.fn(async () => {
      throw new ConnectError("unavailable", Code.Unavailable);
    });
    const onUnauthenticated = vi.fn();
    const guarded = guardUnauthenticatedClients(clients, onUnauthenticated);

    // Act
    const response = await guarded.auth.whoAmI({});
    await expect(guarded.config.getConfig({})).rejects.toThrow("unavailable");

    // Assert
    expect(response.authenticated).toBe(true);
    expect(onUnauthenticated).not.toHaveBeenCalled();
  });

  test("Unary RPC の Unauthenticated を通知して再送出する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.getAuthStatus = vi.fn(async () => {
      throw new ConnectError("session expired", Code.Unauthenticated);
    });
    const onUnauthenticated = vi.fn();
    const guarded = guardUnauthenticatedClients(clients, onUnauthenticated);

    // Act / Assert
    await expect(guarded.auth.getAuthStatus({})).rejects.toThrow("session expired");
    expect(onUnauthenticated).toHaveBeenCalledTimes(1);
  });

  test("ストリーミング RPC の Unauthenticated も通知して再送出する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.logs.watchLogs = () => ({
      [Symbol.asyncIterator]: () => ({
        next: async () => {
          await Promise.resolve();
          throw new ConnectError("session expired", Code.Unauthenticated);
        },
      }),
    });
    const onUnauthenticated = vi.fn();
    const guarded = guardUnauthenticatedClients(clients, onUnauthenticated);
    const stream = guarded.logs.watchLogs(
      {
        level: "",
        afterId: 0n,
        workload: "",
      },
      {},
    );

    // Act / Assert
    await expect(
      (async () => {
        for await (const entry of stream) {
          void entry;
        }
      })(),
    ).rejects.toThrow("session expired");
    expect(onUnauthenticated).toHaveBeenCalledTimes(1);
  });
});
