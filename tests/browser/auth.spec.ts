import type { Page, TestInfo } from "playwright/test";

import {
  gotoRoute,
  expectHash,
  expectRoute,
  expectTitle,
  expectContrast,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import { loginViaUi, logoutViaUi, loginOidcViaUi, setupAdminViaUi } from "./_auth.ts";
import { seedFull, connectJson, createAdminTokenViaCli } from "./_seed.ts";
import type { JsonValue, JsonObject } from "./_seed.ts";
import { test, expect } from "./_server.ts";
import type { BackendHandle } from "./_server.ts";

test.afterEach(async ({ page }, testInfo) => {
  if (testInfo.status === testInfo.expectedStatus) {
    await page.close();
  }
});

function isChromiumProject(testInfo: TestInfo, name: string): boolean {
  return testInfo.project.name === name;
}

function isJsonObject(value: JsonValue | undefined): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function requireJsonObject(value: JsonValue | undefined, label: string): JsonObject {
  if (!isJsonObject(value)) {
    throw new Error(`${label} is not an object`);
  }

  return value;
}

async function openOidcAuthorizePage(page: Page, handle: BackendHandle): Promise<URL> {
  const oidcButton = page.getByRole("button", {
    name: "OIDC でサインイン",
    exact: true,
  });
  await expect(oidcButton).toBeVisible();
  await Promise.all([
    page.waitForURL((url) => url.origin === handle.oidcIssuer && url.pathname === "/authorize"),
    oidcButton.click(),
  ]);

  return new URL(page.url());
}

test("setup screen renders brand, fields, features, and validation errors", async ({
  page,
  fresh: handle,
  diagnostics,
}, testInfo) => {
  diagnostics.allow(
    /Failed to load resource: the server responded with a status of 403 \(Forbidden\)/u,
  );
  diagnostics.allow(
    /Failed to load resource: the server responded with a status of 400 \(Bad Request\)/u,
  );

  // Arrange
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });

  // Act / Assert
  const brandPanel = page.getByRole("region", {
    name: "MotherBase",
    exact: true,
  });
  await expect(brandPanel).toBeVisible();
  await expect(
    page.getByRole("heading", {
      name: "MotherBase",
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
  await expect(brandPanel).toContainText("単一バイナリー・ホスト基盤");
  await expect(brandPanel).toContainText("YAML 設定の検証と世代管理");
  await expect(brandPanel).toContainText("成果物のロールバックと状態確認");
  await expect(brandPanel).toContainText("SQLite・シークレット・ログの運用");
  await expect(page.getByText("セットアップ", { exact: true })).toBeVisible();
  await expect(page.locator("#setup-token")).toHaveAttribute("type", "password");
  await expect(page.getByLabel("ブートストラップトークン", { exact: true })).toBeVisible();
  await expect(page.getByLabel("管理者ユーザー名", { exact: true })).toBeVisible();
  await expect(page.getByLabel("パスワード", { exact: true })).toHaveAttribute("type", "password");
  await expect(page.locator("footer")).toContainText("MotherBase M1");
  await expect(page.locator("footer")).toContainText("組み込み認証");
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  const submit = page.getByRole("button", {
    name: "管理者を作成",
    exact: true,
  });
  await expectModuleClass(submit, /buttonPrimary/u);
  await expectContrast(submit, 4.5);

  if (isChromiumProject(testInfo, "chromium-desktop")) {
    await expectScreenshot(page, "setup-light");
  }
  if (isChromiumProject(testInfo, "chromium-mobile-dark")) {
    await expectScreenshot(page, "setup-mobile-dark");
  }

  let setupRequests = 0;
  page.on("request", (request) => {
    if (request.url().includes("/motherbase.v1.AuthService/SetupAdmin")) {
      setupRequests += 1;
    }
  });

  await submit.click();
  expect(
    await page.locator("#setup-token").evaluate((element) => element.matches(":invalid")),
  ).toBe(true);
  await expect(page.locator("#setup-token")).toBeVisible();
  expect(setupRequests).toBe(0);

  await page.locator("#setup-token").fill("   ");
  await page.locator("#setup-username").fill("   ");
  await page.locator("#setup-password").fill("valid-password-123");
  await submit.click();
  await expect(page.getByRole("alert")).toHaveText(
    "ブートストラップトークン、ユーザー名、パスワードをすべて入力してください。",
  );
  expect(setupRequests).toBe(0);

  await page.locator("#setup-token").fill("wrong-bootstrap-token");
  await page.locator("#setup-username").fill(handle.adminUsername);
  await page.locator("#setup-password").fill(handle.adminPassword);
  await submit.click();
  await expect(page.getByRole("alert")).toContainText("この操作を行う権限がありません。");
  await expect(page.locator("#setup-token")).toBeVisible();
  await expect(page.locator("#app-sidebar")).toHaveCount(0);
  await expect(submit).toBeEnabled();

  await page.locator("#setup-token").fill(handle.bootstrapToken);
  await page.locator("#setup-password").fill("short");
  await submit.click();
  await expect(page.getByRole("alert")).toContainText("入力内容が正しくありません。");
  await expect(page.locator("#setup-token")).toBeVisible();
  await expect(page.locator("#app-sidebar")).toHaveCount(0);
});

test("setup completes into shell with authenticated session", async ({ page, fresh: handle }) => {
  // Act
  await setupAdminViaUi(page, handle);

  // Assert
  await expectRoute(page, "overview");
  const sidebar = page.locator("#app-sidebar");
  await expect(sidebar).toBeAttached();
  await expect(sidebar.locator('a[href^="#/"]')).toHaveCount(10);
  await expect(sidebar).toContainText(handle.adminUsername);
  await expect(sidebar).toContainText("管理者");
  await expect(sidebar).toContainText("MotherBase M1");
  await expect(page.locator('summary[aria-label="ユーザーメニュー"]')).toContainText(
    handle.adminUsername,
  );
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expectRoute(page, "overview");
  await expect(page.locator("#app-sidebar")).toBeAttached();
});

test("login validates input, rejects wrong password, signs in, and logout blocks Back", async ({
  page,
  fresh: handle,
  diagnostics,
}, testInfo) => {
  diagnostics.allow(
    /Failed to load resource: the server responded with a status of 401 \(Unauthorized\)/u,
  );

  // Arrange
  createAdminTokenViaCli(handle);
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(page.locator("#login-password")).toHaveAttribute("type", "password");
  await expect(page.locator("#setup-token")).toHaveCount(0);
  await expect(page.getByText("セットアップ", { exact: true })).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "パスキーでサインイン",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "OIDC でサインイン",
      exact: true,
    }),
  ).toHaveCount(0);
  await expectNoHOverflow(page);

  if (isChromiumProject(testInfo, "chromium-mobile-dark")) {
    await expectScreenshot(page, "login-mobile-dark");
  }

  const submit = page.getByRole("button", {
    name: "サインイン",
    exact: true,
  });

  // Act / Assert
  await submit.click();
  await expect(page.getByRole("alert")).toHaveText("ユーザー名とパスワードを入力してください。");
  await expect(page.locator("#login-username")).toBeVisible();

  await page.locator("#login-username").fill(handle.adminUsername);
  await page.locator("#login-password").fill("wrong-password-123");
  await submit.click();
  await expect(page.getByRole("alert")).toContainText("認証が必要です。ログインしてください。");
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(page.locator("#app-sidebar")).toHaveCount(0);

  await page.locator("#login-username").fill(handle.adminUsername);
  await page.locator("#login-password").fill(handle.adminPassword);
  await submit.click();
  await expect(page.locator("#login-username")).toHaveCount(0);
  await expectRoute(page, "overview");
  await expect(page.locator('summary[aria-label="ユーザーメニュー"]')).toContainText(
    handle.adminUsername,
  );

  await gotoRoute(page, "tokens");
  await expectRoute(page, "tokens");

  await logoutViaUi(page);
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(
    page.getByText("セッションの有効期限が切れました。再度サインインしてください。"),
  ).toHaveCount(0);

  await page.evaluate(() => {
    window.history.back();
  });
  await expectHash(page, "#/overview");
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(page.locator("#app-sidebar")).toHaveCount(0);

  await page.reload({ waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
});

test("revoked server-side session returns to login with expiry notice", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(
    /Failed to load resource: the server responded with a status of 401 \(Unauthorized\)/u,
  );

  // Arrange
  createAdminTokenViaCli(handle);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
  await expect(
    page.locator('section[aria-labelledby="host-heading"]').getByText("3 秒ごとに更新"),
  ).toBeVisible();

  // Act
  const logoutStatus = await page.evaluate(async () => {
    const response = await fetch("/motherbase.v1.AuthService/Logout", {
      body: "{}",
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "Connect-Protocol-Version": "1",
      },
      credentials: "same-origin",
    });

    return response.status;
  });
  expect(logoutStatus).toBe(200);

  await page
    .getByRole("button", {
      name: "すべて更新",
      exact: true,
    })
    .click();

  // Assert
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(page.locator("#app-sidebar")).toHaveCount(0);
  await expect(
    page.getByText("セッションの有効期限が切れました。再度サインインしてください。"),
  ).toBeVisible();

  await loginViaUi(page, handle);
  await expectRoute(page, "overview");
  await expect(
    page.getByText("セッションの有効期限が切れました。再度サインインしてください。"),
  ).toHaveCount(0);
});

test("cleared session cookies reload returns to login without boot error", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  createAdminTokenViaCli(handle);
  await loginViaUi(page, handle);
  await expectRoute(page, "overview");

  // Act
  await page.context().clearCookies();
  await page.reload({ waitUntil: "domcontentloaded" });

  // Assert
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(page.locator("#login-password")).toHaveAttribute("type", "password");
  await expect(page.locator("#app-sidebar")).toHaveCount(0);
  await expect(page.getByText("サーバーとの通信に失敗しました。")).toHaveCount(0);
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);
});

test("login alternative buttons follow configured auth methods", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "パスキーでサインイン",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "OIDC でサインイン",
      exact: true,
    }),
  ).toBeVisible();

  // Act
  const response = await connectJson(handle, "/motherbase.v1.ConfigService/GetConfig", {});
  const config = requireJsonObject(response["config"], "config");
  const yaml = String(config["yaml"] ?? "");
  const nextYaml = yaml.replace(
    "    oidc:\n      enabled: true",
    "    oidc:\n      enabled: false",
  );
  expect(nextYaml).not.toBe(yaml);
  const pushed = await connectJson(handle, "/motherbase.v1.ConfigService/PushConfig", {
    yaml: nextYaml,
    force: false,
    message: "disable oidc for auth render test",
    baseRevision: Number(config["revision"] ?? 0),
  });
  expect(pushed["changed"]).toBe(true);
  await page.reload({ waitUntil: "domcontentloaded" });

  // Assert
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "OIDC でサインイン",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "パスキーでサインイン",
      exact: true,
    }),
  ).toBeVisible();
});

test("OIDC login completes as admin and restores requested route", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(/Layout was forced before the page was fully loaded/u);

  // Arrange
  await seedFull(handle);
  await page.goto(`${handle.baseUrl}/#/tokens`, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "パスキーでサインイン",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "OIDC でサインイン",
      exact: true,
    }),
  ).toBeVisible();

  // Act
  await loginOidcViaUi(page, handle, {
    expectedRoute: "tokens",
    expectedUsername: "oidc-admin",
  });

  // Assert
  await expectRoute(page, "tokens");
  const authorize = handle.oidc.authorizeRequests.at(-1);
  if (authorize === undefined) {
    throw new Error("OIDC authorize request was not recorded");
  }
  const params = authorize.searchParams;
  expect(params.get("client_id")).toBe("motherbase-e2e");
  expect(params.get("redirect_uri")).toBe(`${handle.baseUrl}/auth/oidc/callback`);
  expect(params.get("response_type")).toBe("code");
  expect(params.get("state")).not.toBeNull();
  expect((params.get("state") ?? "").length).toBeGreaterThan(0);
  expect((params.get("nonce") ?? "").length).toBeGreaterThan(0);
  expect((params.get("code_challenge") ?? "").length).toBeGreaterThan(0);
  expect(params.get("code_challenge_method")).toBe("S256");
  const scopes = (params.get("scope") ?? "").split(/\s+/u).filter(Boolean);
  expect(scopes).toEqual(expect.arrayContaining(["openid", "profile", "email"]));
  expect(handle.oidc.tokenRequests.length).toBeGreaterThanOrEqual(1);
  const tokenRequest = handle.oidc.tokenRequests.at(-1);
  expect(tokenRequest?.get("grant_type")).toBe("authorization_code");
  expect(tokenRequest?.get("code")).toBe("render-auth-code");
  expect((tokenRequest?.get("code_verifier") ?? "").length).toBeGreaterThan(0);

  const summary = page.locator('summary[aria-label="ユーザーメニュー"]');
  await expect(summary).toContainText("oidc-admin");
  await summary.click();
  const panel = summary.locator("..");
  await expect(panel).toContainText("管理者");
  await expect(panel).toContainText("認証方式");
  await expect(panel).toContainText("セッション");
  await expect(panel).toContainText("認証モード");
  await expect(panel).toContainText("組み込み認証");
});

test("OIDC denied claims returns 401 without shell", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(
    /Failed to load resource: the server responded with a status of 401 \(Unauthorized\)/u,
  );

  // Arrange
  await seedFull(handle);
  handle.oidc.setClaims({
    sub: "oidc-denied-sub",
    email: "denied@example.com",
    preferred_username: "oidc-denied",
  });
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();

  // Act
  const authorizeUrl = await openOidcAuthorizePage(page, handle);
  expect(authorizeUrl.origin).toBe(handle.oidcIssuer);
  await expect(page.locator("#oidc-continue")).toBeVisible();
  const callbackResponsePromise = page.waitForResponse(
    (response) =>
      response.url().startsWith(`${handle.baseUrl}/auth/oidc/callback`) &&
      response.request().method() === "GET",
  );
  await page.locator("#oidc-continue").click();
  const callbackResponse = await callbackResponsePromise;

  // Assert
  expect(callbackResponse.status()).toBe(401);
  await expect(page.locator("body")).toContainText("oidc authentication failed");
  await expect(page.locator("#app-sidebar")).toHaveCount(0);
  await expect(page.locator("#main-content")).toHaveCount(0);
});

test("OIDC viewer claims provision distinct viewer session", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(/Layout was forced before the page was fully loaded/u);

  // Arrange
  await seedFull(handle);
  handle.oidc.setClaims({
    sub: "oidc-viewer-sub",
    name: "OIDC Viewer",
    email: "oidc-viewer@example.com",
    preferred_username: "oidc-viewer",
  });
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();

  // Act
  await loginOidcViaUi(page, handle, {
    expectedRoute: "overview",
    expectedUsername: "oidc-viewer",
  });

  // Assert
  const summary = page.locator('summary[aria-label="ユーザーメニュー"]');
  await expect(summary).toContainText("oidc-viewer");
  await summary.click();
  const panel = summary.locator("..");
  await expect(panel).toContainText("oidc-viewer");
  await expect(panel).toContainText("閲覧者");
  await expect(panel).toContainText("セッション");
  await expect(panel).toContainText("組み込み認証");
  await expect(page.locator("#app-sidebar")).toContainText("oidc-viewer");
  await expect(page.locator("#app-sidebar")).toContainText("閲覧者");
  await expectTitle(page, "概要 - MotherBase");
});
