import { createConnectTransport } from "@connectrpc/connect-web";
import { createMotherbaseClients } from "@motherbase/api";
import type { MotherbaseClients } from "@motherbase/api";

/** 同一オリジンの ConnectRPC クライアントを生成します。 */
function createClients(baseUrl: string): MotherbaseClients {
  const transport = createConnectTransport({
    fetch: (input, init) =>
      globalThis.fetch(input, {
        ...init,
        credentials: "same-origin",
      }),
    baseUrl,
  });

  return createMotherbaseClients(transport);
}

let sharedClients: MotherbaseClients | undefined;

/** アプリ全体で共有する ConnectRPC クライアントを取得します。 */
export function getClients(): MotherbaseClients {
  if (sharedClients === undefined) {
    sharedClients = createClients(window.location.origin);
  }

  return sharedClients;
}
