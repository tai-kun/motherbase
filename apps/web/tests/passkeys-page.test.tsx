import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  PasskeyRegisterBeginResponseSchema,
  PasskeyRegisterFinishResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe, afterEach } from "vite-plus/test";

import { PasskeysPage } from "../src/screens/passkeys-page.js";
import { click, waitFor, findButton, setFieldValue, inputBySelector } from "./_dom.js";
import { fakeUser, createFakeClients } from "./_fake-clients.js";
import { mount } from "./_render.js";

function validCreationOptions(): string {
  return JSON.stringify({
    rp: {
      id: "example.com",
      name: "MotherBase",
    },
    user: {
      id: "AQID",
      name: "admin",
      displayName: "admin",
    },
    challenge: "AQID",
    pubKeyCredParams: [
      {
        alg: -7,
        type: "public-key",
      },
    ],
  });
}

function fakeRegistrationCredential() {
  return {
    id: "cred-1",
    type: "public-key",
    rawId: new Uint8Array([1, 2, 3]).buffer,
    toJSON: () => ({}),
    response: {
      clientDataJSON: new Uint8Array([4]).buffer,
      attestationObject: new Uint8Array([5, 6]).buffer,
    },
    authenticatorAttachment: null,
    getClientExtensionResults: () => ({}),
  };
}

void describe("PasskeysPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  test("WebAuthn 非対応のブラウザーでは明確なエラーを表示し RPC を呼ばない", async () => {
    // Arrange
    const clients = createFakeClients();
    const begin = vi.fn<typeof clients.auth.passkeyRegisterBegin>();
    clients.auth.passkeyRegisterBegin = begin;
    vi.stubGlobal("PublicKeyCredential", undefined);
    vi.stubGlobal("navigator", { credentials: undefined });
    const view = mount(() => <PasskeysPage clients={clients} currentUsername="admin" />);

    // Act
    click(findButton(view.container, "パスキーを登録"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("このブラウザーはパスキーに対応していません。");
    });

    // Assert
    expect(begin).not.toHaveBeenCalled();
    expect(inputBySelector(view.container, "#passkey-username").placeholder).toContain("admin");
  });

  test("WebAuthn で作成した資格情報を begin/finish RPC へ渡し登録状態を表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    const begin = vi.fn<typeof clients.auth.passkeyRegisterBegin>(async () =>
      create(PasskeyRegisterBeginResponseSchema, {
        challengeId: "reg-challenge",
        optionsJson: validCreationOptions(),
      }),
    );
    let resolveFinish!: (value: ReturnType<typeof createRegisterFinish>) => void;
    const finish = vi.fn<typeof clients.auth.passkeyRegisterFinish>(
      () =>
        new Promise((resolve) => {
          resolveFinish = resolve;
        }),
    );
    clients.auth.passkeyRegisterBegin = begin;
    clients.auth.passkeyRegisterFinish = finish;
    vi.stubGlobal("PublicKeyCredential", class {});
    const createCredential = vi.fn(async () => fakeRegistrationCredential());
    vi.stubGlobal("navigator", { credentials: { create: createCredential } });
    const view = mount(() => <PasskeysPage clients={clients} currentUsername="admin" />);
    setFieldValue(inputBySelector(view.container, "#passkey-display-name"), "Admin Key");

    // Act
    click(findButton(view.container, "パスキーを登録"));
    await waitFor(() => {
      expect(finish).toHaveBeenCalledTimes(1);
    });

    // Assert
    expect(begin).toHaveBeenCalledWith({
      username: "",
      displayName: "Admin Key",
    });
    expect(createCredential).toHaveBeenCalledWith({
      publicKey: expect.objectContaining({
        rp: {
          id: "example.com",
          name: "MotherBase",
        },
        user: expect.objectContaining({
          name: "admin",
          displayName: "admin",
        }),
      }),
    });
    expect(finish).toHaveBeenCalledWith({
      challengeId: "reg-challenge",
      credentialJson: expect.stringContaining('"rawId":"AQID"'),
    });
    expect(finish.mock.calls[0]?.[0].credentialJson).toContain('"attestationObject":"BQY"');
    const busyButton = findButton(view.container, "パスキーを登録中…");
    expect(busyButton.disabled).toBe(true);

    resolveFinish(
      create(PasskeyRegisterFinishResponseSchema, {
        user: fakeUser(),
      }),
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain("パスキーを登録しました（admin）");
    });
    expect(findButton(view.container, "パスキーを登録").disabled).toBe(false);
    expect(inputBySelector(view.container, "#passkey-display-name").value).toBe("");
  });

  test("登録開始エラーとユーザーキャンセルを表示する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.passkeyRegisterBegin = vi
      .fn<typeof clients.auth.passkeyRegisterBegin>()
      .mockRejectedValueOnce(new ConnectError("admin role required", Code.PermissionDenied))
      .mockResolvedValue(
        create(PasskeyRegisterBeginResponseSchema, {
          challengeId: "reg-challenge",
          optionsJson: validCreationOptions(),
        }),
      );
    clients.auth.passkeyRegisterFinish = vi.fn(async () =>
      create(PasskeyRegisterFinishResponseSchema, { user: fakeUser() }),
    );
    vi.stubGlobal("PublicKeyCredential", class {});
    const createCredential = vi
      .fn()
      .mockRejectedValueOnce(Object.assign(new Error("cancelled"), { name: "NotAllowedError" }))
      .mockResolvedValueOnce(fakeRegistrationCredential());
    vi.stubGlobal("navigator", { credentials: { create: createCredential } });
    const view = mount(() => <PasskeysPage clients={clients} />);

    // Act / Assert
    click(findButton(view.container, "パスキーを登録"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("この操作を行う権限がありません。");
    });
    click(findButton(view.container, "パスキーを登録"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("パスキーの操作がキャンセルされました。");
    });
    click(findButton(view.container, "パスキーを登録"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("パスキーを登録しました（admin）");
    });
    expect(createCredential).toHaveBeenCalledTimes(2);
  });
});

function createRegisterFinish() {
  return create(PasskeyRegisterFinishResponseSchema, { user: fakeUser() });
}
