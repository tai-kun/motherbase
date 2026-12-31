import { test, expect, describe } from "vite-plus/test";

import {
  ROUTES,
  isRouteId,
  parseHash,
  routeMeta,
  ROUTE_META,
  isRouteHash,
  routeToHash,
  DEFAULT_ROUTE,
  relativeRedirectTarget,
} from "../src/_routing.js";

void describe("ハッシュルーティング", () => {
  test("すべてのルート ID を判定できる", () => {
    // Assert
    expect([...ROUTES]).toEqual([
      "overview",
      "config",
      "workloads",
      "sqlite",
      "secrets",
      "logs",
      "kv",
      "s3",
      "tokens",
      "passkeys",
    ]);
    expect(ROUTE_META.map((meta) => meta.id)).toEqual([...ROUTES]);
    for (const route of ROUTES) {
      expect(isRouteId(route)).toBe(true);
      expect(routeToHash(route)).toBe(`#/${route}`);
      expect(routeMeta(route).id).toBe(route);
    }
    expect(isRouteId("unknown")).toBe(false);
  });

  test.for([
    {
      hash: "",
      expected: DEFAULT_ROUTE,
    },
    {
      hash: "#/overview",
      expected: "overview",
    },
    {
      hash: "#/config",
      expected: "config",
    },
    {
      hash: "workloads",
      expected: "workloads",
    },
    {
      hash: "#/sqlite?tab=tables",
      expected: "sqlite",
    },
    {
      hash: "#/secrets/extra",
      expected: "secrets",
    },
    {
      hash: "#/logs",
      expected: "logs",
    },
    {
      hash: "#/unknown",
      expected: "overview",
    },
    {
      hash: "   ",
      expected: "overview",
    },
  ])("parseHash($hash) -> $expected", ({ hash, expected }) => {
    // Act / Assert
    expect(parseHash(hash)).toBe(expected);
  });

  test("isRouteHash は既知のルートハッシュだけを許可する", () => {
    // Assert
    expect(isRouteHash("#/logs")).toBe(true);
    expect(isRouteHash("#/logs?x=1")).toBe(true);
    expect(isRouteHash("#/unknown")).toBe(false);
    expect(isRouteHash("")).toBe(false);
    expect(isRouteHash("#")).toBe(false);
    expect(isRouteHash("logs")).toBe(false);
  });

  test("relativeRedirectTarget はパス・クエリ・ハッシュだけの相対パスを返す", () => {
    // Assert
    expect(
      relativeRedirectTarget({
        hash: "#/overview",
        search: "?tab=1",
        pathname: "/console",
      }),
    ).toBe("/console?tab=1#/overview");
    expect(
      relativeRedirectTarget({
        hash: "",
        search: "",
        pathname: "",
      }),
    ).toBe("/");
    expect(
      relativeRedirectTarget({
        hash: "#/config",
        search: "?a=b",
        pathname: "app",
      }),
    ).toBe("/app?a=b#/config");
  });

  test.for([
    {
      hash: "",
      search: "",
      expected: "/",
      pathname: "//evil.example/path",
    },
    {
      hash: "#/x",
      search: "?a=1",
      expected: "/?a=1#/x",
      pathname: "//evil.example/path",
    },
    {
      hash: "",
      search: "",
      expected: "/",
      pathname: String.raw`/\evil.example`,
    },
    {
      hash: "#/y",
      search: "?b=2",
      expected: "/?b=2#/y",
      pathname: String.raw`/\evil.example/path`,
    },
  ])(
    "relativeRedirectTarget($pathname) は外部誘導パターンを / にフォールバックする",
    ({ hash, search, expected, pathname }) => {
      // Act / Assert
      expect(
        relativeRedirectTarget({
          hash,
          search,
          pathname,
        }),
      ).toBe(expected);
    },
  );
});
