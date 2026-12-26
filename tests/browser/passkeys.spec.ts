import { expect } from "playwright/test";

import {
  gotoRoute,
  expectRoute,
  expectContrast,
  expectScreenshot,
  expectModuleClass,
  expectNoHOverflow,
} from "./_assert.ts";
import { loginViaUi, logoutViaUi, setupAdminViaUi } from "./_auth.ts";
import { seedFull } from "./_seed.ts";
import { test } from "./_server.ts";

test("seeded passkey config renders registration form and WebAuthn guidance", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await loginViaUi(page, handle);
  await gotoRoute(page, "passkeys");

  // Assert
  await expectRoute(page, "passkeys");
  await expect(
    page.getByRole("heading", {
      name: "パスキー",
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
  await expect(
    page.getByText("ブラウザーの WebAuthn を使ってパスキーを登録します。", { exact: false }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", {
      name: "パスキーを登録",
      exact: true,
      level: 2,
    }),
  ).toBeVisible();

  const usernameInput = page.locator("#passkey-username");
  const displayNameInput = page.locator("#passkey-display-name");
  await expect(page.locator('label[for="passkey-username"]')).toHaveText("対象ユーザー名（任意）");
  await expect(usernameInput).toBeVisible();
  await expect(usernameInput).toHaveAttribute("placeholder", "空欄なら現在のユーザー（admin）");
  await expect(usernameInput).toHaveValue("");
  await expect(page.locator('label[for="passkey-display-name"]')).toHaveText("表示名（任意）");
  await expect(displayNameInput).toBeVisible();
  await expect(displayNameInput).toHaveAttribute("placeholder", "例: Admin の MacBook");
  await expect(displayNameInput).toHaveValue("");

  const registerButton = page.getByRole("button", {
    name: "パスキーを登録",
    exact: true,
  });
  await expect(registerButton).toBeVisible();
  await expect(registerButton).toBeEnabled();
  await expectModuleClass(registerButton, /buttonPrimary/u);
  await expectContrast(registerButton, 4.5);

  const infoBanner = page.locator('[role="status"]');
  await expect(infoBanner).toHaveCount(1);
  await expect(infoBanner).toHaveText(
    "登録にはこのブラウザーと端末の WebAuthn（パスキー / セキュリティキー）対応が必要です。登録済みのパスキーはサインイン画面の「パスキーでサインイン」で利用できます。",
  );
  await expect(
    page.getByText(
      "ブラウザーが WebAuthn に対応していない場合や操作をキャンセルした場合は、エラー内容をこの画面に表示します。",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(page.locator('[role="alert"]')).toHaveCount(0);
  await expectNoHOverflow(page);

  await expectScreenshot(page, "passkeys-form", {
    mask: [page.locator('span[title="現在の設定リビジョン"]')],
  });
});

test("unsupported browser shows WebAuthn support error without starting registration (simulated)", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  await page.addInitScript(() => {
    try {
      Object.defineProperty(navigator, "credentials", {
        value: undefined,
        configurable: true,
      });
    } catch {
      Object.defineProperty(Navigator.prototype, "credentials", {
        value: undefined,
        configurable: true,
      });
    }
  });
  await loginViaUi(page, handle);
  await gotoRoute(page, "passkeys");
  expect(await page.evaluate(() => typeof navigator.credentials)).toBe("undefined");
  let passkeyRequests = 0;
  page.on("request", (request) => {
    if (request.url().includes("/motherbase.v1.AuthService/Passkey")) {
      passkeyRequests += 1;
    }
  });

  // Act
  await page
    .getByRole("button", {
      name: "パスキーを登録",
      exact: true,
    })
    .click();

  // Assert
  const errorAlert = page.getByRole("alert");
  await expect(errorAlert).toHaveCount(1);
  await expect(errorAlert.locator("div").first()).toHaveText(
    "このブラウザーはパスキーに対応していません。",
  );
  expect(passkeyRequests).toBe(0);
  await expect(
    page.getByRole("button", {
      name: "パスキーを登録",
      exact: true,
    }),
  ).toBeEnabled();
});

test("WebAuthn NotAllowedError cancellation shows exact cancel error (simulated)", async ({
  page,
  fresh: handle,
}) => {
  // Arrange
  await seedFull(handle);
  const localhostBase = handle.baseUrl.replace("127.0.0.1", "localhost");
  await page.addInitScript(() => {
    // oxlint-disable-next-line unicorn/consistent-function-scoping -- Browser init script is serialized and cannot reference module scope.
    const rejectNotAllowed = (): Promise<never> =>
      Promise.reject(
        Object.assign(new Error("simulated user cancellation"), {
          name: "NotAllowedError",
        }),
      );
    const container = navigator.credentials;
    if (container === undefined || container === null) {
      Object.defineProperty(navigator, "credentials", {
        value: {
          get: rejectNotAllowed,
          create: rejectNotAllowed,
        },
        configurable: true,
      });

      return;
    }
    Object.defineProperty(container, "create", {
      value: rejectNotAllowed,
      configurable: true,
    });
  });
  await page.goto(localhostBase, { waitUntil: "domcontentloaded" });
  await expect(page.locator("#login-username")).toBeVisible();
  await loginViaUi(page, handle);
  await gotoRoute(page, "passkeys");

  // Act
  await page
    .getByRole("button", {
      name: "パスキーを登録",
      exact: true,
    })
    .click();

  // Assert
  const errorAlert = page.getByRole("alert");
  await expect(errorAlert).toHaveCount(1);
  await expect(errorAlert.locator("div").first()).toHaveText(
    "パスキーの操作がキャンセルされました。",
  );
  await expect(
    page.getByRole("button", {
      name: "パスキーを登録",
      exact: true,
    }),
  ).toBeEnabled();
  await expect(page.getByText("パスキーを登録しました", { exact: false })).toHaveCount(0);
});

test("passkey registration reports server error when passkey config is disabled", async ({
  page,
  fresh: handle,
  diagnostics,
}) => {
  diagnostics.allow(/Failed to load resource: the server responded with a status of 400/u);

  // Arrange
  await page.addInitScript(() => {
    if (typeof navigator.credentials?.create === "function") {
      return;
    }
    // oxlint-disable-next-line unicorn/consistent-function-scoping -- Browser init script is serialized and cannot reference module scope.
    const unusedStub = (): Promise<never> =>
      Promise.reject(
        new Error("WebAuthn stub must not be invoked when passkey config is disabled"),
      );
    Object.defineProperty(navigator, "credentials", {
      value: {
        get: unusedStub,
        create: unusedStub,
      },
      configurable: true,
    });
  });
  await setupAdminViaUi(page, handle);
  await gotoRoute(page, "passkeys");
  await expect(page.locator("#passkey-username")).toHaveAttribute(
    "placeholder",
    "空欄なら現在のユーザー（admin）",
  );

  // Act
  await page
    .getByRole("button", {
      name: "パスキーを登録",
      exact: true,
    })
    .click();

  // Assert
  const errorAlert = page.getByRole("alert");
  await expect(errorAlert).toHaveCount(1);
  await expect(errorAlert.locator("div").first()).toHaveText(
    "操作の前提条件を満たしていません。 (passkey authentication is disabled)",
  );
  await expect(
    page.getByRole("button", {
      name: "パスキーを登録",
      exact: true,
    }),
  ).toBeEnabled();
  await expect(page.getByText("パスキーを登録しました", { exact: false })).toHaveCount(0);
});

test.describe("Chromium virtual authenticator passkey flow", () => {
  test.skip(
    ({ browserName }) => browserName !== "chromium",
    "CDP WebAuthn virtual authenticator is only available in Chromium",
  );

  test("registers a discoverable passkey and signs in with the passkey button", async ({
    page,
    fresh: handle,
    context,
  }) => {
    // Arrange
    await seedFull(handle);
    const localhostBase = handle.baseUrl.replace("127.0.0.1", "localhost");
    await page.goto(localhostBase, { waitUntil: "domcontentloaded" });
    await expect(page.locator("#login-username")).toBeVisible();
    await loginViaUi(page, handle);

    const cdp = await context.newCDPSession(page);
    await cdp.send("WebAuthn.enable");
    const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
      options: {
        protocol: "ctap2",
        transport: "internal",
        hasResidentKey: true,
        isUserVerified: true,
        hasUserVerification: true,
        automaticPresenceSimulation: true,
      },
    });

    try {
      await gotoRoute(page, "passkeys");
      await page.locator("#passkey-display-name").fill("Admin Virtual Key");

      // Act: register
      await page
        .getByRole("button", {
          name: "パスキーを登録",
          exact: true,
        })
        .click();

      // Assert: registration
      await expect(
        page.getByText("パスキーを登録しました（admin）。次回からパスキーでサインインできます。", {
          exact: true,
        }),
      ).toBeVisible();
      await expect(
        page.getByRole("button", {
          name: "パスキーを登録",
          exact: true,
        }),
      ).toBeEnabled();
      const stored = (await cdp.send("WebAuthn.getCredentials", {
        authenticatorId,
      })) as {
        credentials?: readonly {
          readonly isResidentCredential?: boolean;
        }[];
      };
      expect(stored.credentials).toHaveLength(1);
      expect(stored.credentials?.[0]?.isResidentCredential).toBe(true);

      // Act: logout and sign in with an empty username (discoverable credential)
      await logoutViaUi(page);
      await expect(
        page.getByRole("button", {
          name: "パスキーでサインイン",
          exact: true,
        }),
      ).toBeVisible();
      await expect(page.locator("#login-username")).toHaveValue("");
      await page
        .getByRole("button", {
          name: "パスキーでサインイン",
          exact: true,
        })
        .click();

      // Assert: signed-in shell
      await expect(page.locator("#app-sidebar")).toBeAttached();
      await expectRoute(page, "passkeys");
      await expect(page.locator('summary[aria-label="ユーザーメニュー"]')).toContainText("admin");
      await expect(page.locator('[role="alert"]')).toHaveCount(0);
    } finally {
      await cdp
        .send("WebAuthn.removeVirtualAuthenticator", {
          authenticatorId,
        })
        .catch(() => undefined);
    }
  });
});
