import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { getClients } from "../src/client.client.js";

void describe("ConnectRPC クライアント", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  test("現在のオリジンのクライアントで RPC を実行する", async () => {
    // Arrange
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => {
      return new Response(
        JSON.stringify({
          mode: "builtin",
          authenticated: true,
        }),
        {
          status: 200,
          headers: { "Content-Type": "application/json" },
        },
      );
    });
    vi.stubGlobal("fetch", fetchMock);
    const clients = getClients();

    // Act
    const response = await clients.auth.getAuthStatus({});

    // Assert
    expect(response.authenticated).toBe(true);
    expect(response.mode).toBe("builtin");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] ?? [];
    expect(String(url)).toBe(`${window.location.origin}/motherbase.v1.AuthService/GetAuthStatus`);
    expect(init?.credentials).toBe("same-origin");
  });
});
