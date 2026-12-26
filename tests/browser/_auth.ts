import { expect } from "playwright/test";
import type { Page } from "playwright/test";

import { expectRoute } from "./_assert.ts";
import type { RouteId } from "./_assert.ts";
import type { BackendHandle } from "./_server.ts";

export interface LoginViaUiOptions {
  readonly password?: string;
  readonly username?: string;
}

export interface OidcLoginOptions {
  readonly expectedRoute?: RouteId;
  readonly expectedUsername?: string | null;
  readonly continueToCallback?: boolean;
}

/** 初期管理者セットアップ画面から管理者を作成し、シェル（概要）へ遷移します。 */
export async function setupAdminViaUi(page: Page, handle: BackendHandle): Promise<void> {
  await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  const tokenInput = page.locator("#setup-token");
  await expect(tokenInput).toBeVisible();
  await expect(tokenInput).toHaveAttribute("type", "password");
  await tokenInput.fill(handle.bootstrapToken);
  await page.locator("#setup-username").fill(handle.adminUsername);
  await page.locator("#setup-password").fill(handle.adminPassword);
  await page
    .getByRole("button", {
      name: "管理者を作成",
      exact: true,
    })
    .click();
  await expectRoute(page, "overview");
}

/** 未認証のサインイン画面からパスワードでサインインし、シェルの描画を待ちます。 */
export async function loginViaUi(
  page: Page,
  handle: BackendHandle,
  options: LoginViaUiOptions = {},
): Promise<void> {
  const loginInput = page.locator("#login-username");
  if (!(await loginInput.isVisible())) {
    await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  }
  await expect(page.locator("#login-username, #setup-token, #app-sidebar")).not.toHaveCount(0);
  if ((await page.locator("#setup-token").count()) > 0) {
    throw new Error("setup screen is displayed; call setupAdminViaUi before loginViaUi");
  }
  if ((await page.locator("#app-sidebar").count()) > 0) {
    throw new Error("already authenticated; call logoutViaUi before loginViaUi");
  }
  const passwordInput = page.locator("#login-password");
  await expect(loginInput).toBeVisible();
  await expect(passwordInput).toHaveAttribute("type", "password");
  await loginInput.fill(options.username ?? handle.adminUsername);
  await passwordInput.fill(options.password ?? handle.adminPassword);
  await page
    .getByRole("button", {
      name: "サインイン",
      exact: true,
    })
    .click();
  await expect(page.locator("#login-username")).toHaveCount(0);
  await expect(page.locator("#app-sidebar")).toBeAttached();
  await expect(page.locator("#main-content")).toBeVisible();
  await expect(page.locator("#main-content h1").first()).toBeVisible();
}

/** ユーザーメニューからログアウトし、サインイン画面を待ちます。 */
export async function logoutViaUi(page: Page): Promise<void> {
  const summary = page.locator('summary[aria-label="ユーザーメニュー"]');
  const logoutButton = page.getByRole("button", {
    name: "ログアウト",
    exact: true,
  });
  if (!(await logoutButton.isVisible())) {
    await summary.click();
  }
  await expect(logoutButton).toBeVisible();
  await logoutButton.click();
  await expect(page.locator("#login-username")).toBeVisible();
  await expect(page.locator("#app-sidebar")).toHaveCount(0);
}

/** OIDC サインインボタンから偽 IdP へ遷移し、必要なら continue を押してコールバック後のシェルを待ちます。 */
export async function loginOidcViaUi(
  page: Page,
  handle: BackendHandle,
  options: OidcLoginOptions = {},
): Promise<void> {
  const oidcButton = page.getByRole("button", {
    name: "OIDC でサインイン",
    exact: true,
  });
  if (!(await oidcButton.isVisible())) {
    await page.goto(handle.baseUrl, { waitUntil: "domcontentloaded" });
  }
  await expect(page.locator("#login-username, #setup-token, #app-sidebar")).not.toHaveCount(0);
  if ((await page.locator("#setup-token").count()) > 0) {
    throw new Error("setup screen is displayed; complete setup before loginOidcViaUi");
  }
  if ((await page.locator("#app-sidebar").count()) > 0) {
    throw new Error("already authenticated; call logoutViaUi before loginOidcViaUi");
  }
  await expect(oidcButton).toBeVisible();
  await Promise.all([
    page.waitForURL((url) => url.origin === handle.oidcIssuer && url.pathname === "/authorize"),
    oidcButton.click(),
  ]);
  if (!(options.continueToCallback ?? true)) {
    return;
  }
  const continueControl = page.locator("#oidc-continue");
  if ((await continueControl.count()) > 0) {
    const baseOrigin = new URL(handle.baseUrl).origin;
    await Promise.all([
      page.waitForURL((url) => url.origin === baseOrigin),
      continueControl.click(),
    ]);
  }
  await expect(page.locator("#login-username")).toHaveCount(0);
  await expect(page.locator("#app-sidebar")).toBeAttached();
  await expect(page.locator("#main-content")).toBeVisible();
  await expect(page.locator("#main-content h1").first()).toBeVisible();
  if (options.expectedRoute !== undefined) {
    await expectRoute(page, options.expectedRoute);
  }
  const expectedUsername =
    options.expectedUsername === undefined ? "oidc-admin" : options.expectedUsername;
  if (expectedUsername !== null) {
    await expect(page.locator('summary[aria-label="ユーザーメニュー"]')).toContainText(
      expectedUsername,
    );
  }
}
