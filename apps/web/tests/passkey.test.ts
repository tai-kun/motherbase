import { create } from "@bufbuild/protobuf";
import {
  PasskeyLoginBeginResponseSchema,
  PasskeyLoginFinishResponseSchema,
  PasskeyRegisterBeginResponseSchema,
  PasskeyRegisterFinishResponseSchema,
} from "@motherbase/api";
import type { MotherbaseClients } from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { describeError, UserFacingError } from "../src/_errors.js";
import { registerPasskey, loginWithPasskey } from "../src/_passkey.client.js";
import { fakeUser, createFakeClients } from "./_fake-clients.js";

function setCredentialGetter(getter: (() => Promise<Credential | null>) | undefined): void {
  const credentials = getter === undefined ? undefined : { get: getter };
  vi.stubGlobal("navigator", { credentials });
}

function fakeAssertionCredential() {
  return {
    id: "cred-1",
    type: "public-key",
    rawId: new Uint8Array([1, 2, 3]).buffer,
    toJSON: () => ({}),
    response: {
      signature: new Uint8Array([6]).buffer,
      userHandle: null,
      clientDataJSON: new Uint8Array([4]).buffer,
      authenticatorData: new Uint8Array([5]).buffer,
    },
    authenticatorAttachment: null,
    getClientExtensionResults: () => ({}),
  };
}

function validOptions(): string {
  return JSON.stringify({
    rpId: "example.com",
    challenge: "AQID",
    allowCredentials: [
      {
        id: "BAUG",
        type: "public-key",
      },
    ],
  });
}

async function expectUserFacingError(promise: Promise<unknown>, message: string): Promise<void> {
  const error: unknown = await promise.then(
    () => undefined,
    (error_: unknown) => error_,
  );
  expect(error).toBeInstanceOf(UserFacingError);
  expect(describeError(error)).toBe(message);
}

describe("loginWithPasskey", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  test("WebAuthn 未対応のブラウザーではエラーを返す", async () => {
    // Arrange
    const clients = createFakeClients();
    vi.stubGlobal("PublicKeyCredential", undefined);

    // Act / Assert
    await expectUserFacingError(
      loginWithPasskey(clients, "alice"),
      "このブラウザーはパスキーに対応していません。",
    );

    vi.stubGlobal("PublicKeyCredential", class {});
    setCredentialGetter(undefined);
    await expectUserFacingError(
      loginWithPasskey(clients, "alice"),
      "このブラウザーはパスキーに対応していません。",
    );

    vi.stubGlobal("PublicKeyCredential", undefined);
    await expectUserFacingError(
      registerPasskey(clients),
      "このブラウザーはパスキーに対応していません。",
    );
  });

  test("WebAuthn の資格情報を取得して passkeyLoginFinish に送る", async () => {
    // Arrange
    const clients: MotherbaseClients = createFakeClients();
    const begin = vi.fn(async () =>
      create(PasskeyLoginBeginResponseSchema, {
        challengeId: "challenge-1",
        optionsJson: validOptions(),
      }),
    );
    const finish = vi.fn(async () => create(PasskeyLoginFinishResponseSchema, {}));
    clients.auth.passkeyLoginBegin = begin;
    clients.auth.passkeyLoginFinish = finish;
    vi.stubGlobal("PublicKeyCredential", class {});
    const get = vi.fn(async () => fakeAssertionCredential());
    setCredentialGetter(get);

    // Act
    await loginWithPasskey(clients, "alice");

    // Assert
    expect(begin).toHaveBeenCalledWith({ username: "alice" });
    expect(get).toHaveBeenCalledWith({
      publicKey: expect.objectContaining({
        rpId: "example.com",
      }),
    });
    expect(finish).toHaveBeenCalledWith({
      challengeId: "challenge-1",
      credentialJson: expect.stringContaining('"rawId":"AQID"'),
    });
  });

  test("資格情報が取得できない場合はエラーを返す", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.passkeyLoginBegin = async () =>
      create(PasskeyLoginBeginResponseSchema, {
        challengeId: "challenge-1",
        optionsJson: validOptions(),
      });
    vi.stubGlobal("PublicKeyCredential", class {});
    setCredentialGetter(vi.fn(async () => null));

    // Act / Assert
    await expectUserFacingError(
      loginWithPasskey(clients, "alice"),
      "パスキーの認証情報を取得できませんでした。",
    );
  });

  test("null でない別物の資格情報も拒否する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.passkeyLoginBegin = async () =>
      create(PasskeyLoginBeginResponseSchema, {
        challengeId: "challenge-1",
        optionsJson: validOptions(),
      });
    vi.stubGlobal("PublicKeyCredential", class {});
    setCredentialGetter(
      vi.fn(async () => ({
        ...fakeAssertionCredential(),
        type: "password",
      })),
    );

    // Act / Assert
    await expectUserFacingError(
      loginWithPasskey(clients, "alice"),
      "パスキーの認証情報を取得できませんでした。",
    );
  });

  test("WebAuthn のユーザーキャンセルを日本語メッセージに変換する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.passkeyLoginBegin = async () =>
      create(PasskeyLoginBeginResponseSchema, {
        challengeId: "challenge-1",
        optionsJson: validOptions(),
      });
    vi.stubGlobal("PublicKeyCredential", class {});
    setCredentialGetter(
      vi.fn(async () => {
        throw Object.assign(new Error("cancelled"), { name: "NotAllowedError" });
      }),
    );

    // Act / Assert
    await expectUserFacingError(
      loginWithPasskey(clients, "alice"),
      "パスキーの操作がキャンセルされました。",
    );
  });

  test("registerPasskey は登録オプションで作成した資格情報を finish に送る", async () => {
    // Arrange
    const clients: MotherbaseClients = createFakeClients();
    const begin = vi.fn(async () =>
      create(PasskeyRegisterBeginResponseSchema, {
        challengeId: "reg-1",
        optionsJson: JSON.stringify({
          rp: { name: "MotherBase" },
          user: {
            id: "AQID",
            name: "alice",
          },
          challenge: "AQID",
          pubKeyCredParams: [
            {
              alg: -7,
              type: "public-key",
            },
          ],
          authenticatorSelection: {
            residentKey: "required",
            userVerification: "preferred",
            requireResidentKey: true,
          },
        }),
      }),
    );
    const finish = vi.fn(async () =>
      create(PasskeyRegisterFinishResponseSchema, { user: fakeUser() }),
    );
    clients.auth.passkeyRegisterBegin = begin;
    clients.auth.passkeyRegisterFinish = finish;
    vi.stubGlobal("PublicKeyCredential", class {});
    const createCredential = vi.fn(async () => ({
      id: "cred-1",
      type: "public-key",
      rawId: new Uint8Array([1, 2, 3]).buffer,
      response: {
        clientDataJSON: new Uint8Array([4]).buffer,
        attestationObject: new Uint8Array([5]).buffer,
      },
      getClientExtensionResults: () => ({}),
    }));
    vi.stubGlobal("navigator", { credentials: { create: createCredential } });

    // Act
    const response = await registerPasskey(clients, {
      username: " alice ",
      displayName: " Alice ",
    });

    // Assert
    expect(begin).toHaveBeenCalledWith({
      username: "alice",
      displayName: "Alice",
    });
    expect(createCredential).toHaveBeenCalledWith({
      publicKey: expect.objectContaining({
        challenge: expect.anything(),
        authenticatorSelection: {
          residentKey: "required",
          userVerification: "preferred",
          requireResidentKey: true,
        },
      }),
    });
    expect(finish).toHaveBeenCalledWith({
      challengeId: "reg-1",
      credentialJson: expect.stringContaining('"attestationObject":"BQ"'),
    });
    expect(response.user?.username).toBe("admin");
  });

  test("registerPasskey は登録情報が取得できない場合に利用者向けエラーを返す", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.passkeyRegisterBegin = async () =>
      create(PasskeyRegisterBeginResponseSchema, {
        challengeId: "reg-1",
        optionsJson: JSON.stringify({
          rp: { name: "MotherBase" },
          user: {
            id: "AQID",
            name: "alice",
          },
          challenge: "AQID",
          pubKeyCredParams: [
            {
              alg: -7,
              type: "public-key",
            },
          ],
        }),
      });
    vi.stubGlobal("PublicKeyCredential", class {});
    vi.stubGlobal("navigator", { credentials: { create: vi.fn(async () => null) } });

    // Act / Assert
    await expectUserFacingError(
      registerPasskey(clients),
      "パスキーの登録情報を取得できませんでした。",
    );
  });
});
