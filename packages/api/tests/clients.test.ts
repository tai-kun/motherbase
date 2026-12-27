import { create } from "@bufbuild/protobuf";
import type { Transport } from "@connectrpc/connect";
import { test, expect, describe } from "vite-plus/test";

import { createMotherbaseClients } from "../src/index.js";

void describe("createMotherbaseClients", () => {
  test("transport 経由で RPC を実行する", async () => {
    // Arrange
    const unaryCalls: string[] = [];
    const transport: Transport = {
      unary: async (method) => {
        unaryCalls.push(method.name);

        return {
          header: new Headers(),
          method,
          stream: false,
          message: create(method.output),
          service: method.parent,
          trailer: new Headers(),
        };
      },
      stream: () => {
        throw new Error("stream は使用されません。");
      },
    };

    // Act
    const clients = createMotherbaseClients(transport);
    await clients.auth.whoAmI({});

    // Assert
    expect(unaryCalls).toEqual(["WhoAmI"]);
  });
});
