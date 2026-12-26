import { test, expect, describe } from "vite-plus/test";

import {
  parseRequestOptions,
  parseCreationOptions,
  serializeAssertionCredential,
  serializeRegistrationCredential,
} from "../src/_webauthn.js";

function toBuffer(bytes: readonly number[]): ArrayBuffer {
  return new Uint8Array(bytes).buffer;
}

function viewBytes(value: BufferSource): number[] {
  if (ArrayBuffer.isView(value)) {
    return [...new Uint8Array(value.buffer, value.byteOffset, value.byteLength)];
  }

  return [...new Uint8Array(value)];
}

function fakeCredential(response: AuthenticatorResponse): PublicKeyCredential {
  return {
    id: "cred-1",
    type: "public-key",
    rawId: toBuffer([1, 2, 3]),
    toJSON: () => ({
      id: "cred-1",
      type: "public-key",
      rawId: "AQID",
      response: {
        signature: "Aw",
        clientDataJSON: "AQ",
        authenticatorData: "Ag",
      },
      clientExtensionResults: {},
    }),
    response,
    authenticatorAttachment: null,
    getClientExtensionResults: () => ({}),
  };
}

void describe("parseRequestOptions", () => {
  test("base64url の challenge と allowCredentials を ArrayBuffer に変換する", () => {
    // Arrange
    const raw = JSON.stringify({
      rpId: "example.com",
      ignored: true,
      timeout: 60_000,
      challenge: "AQIDBA",
      allowCredentials: [
        {
          id: "_-8",
          type: "public-key",
        },
      ],
      userVerification: "preferred",
    });

    // Act
    const options = parseRequestOptions(raw);

    // Assert
    expect(viewBytes(options.challenge)).toEqual([1, 2, 3, 4]);
    expect(options.timeout).toBe(60_000);
    expect(options.rpId).toBe("example.com");
    expect(options.userVerification).toBe("preferred");
    expect(options.allowCredentials?.[0]).toMatchObject({ type: "public-key" });
    expect(viewBytes(options.allowCredentials?.[0]?.id ?? new ArrayBuffer(0))).toEqual([255, 239]);
  });

  test("任意項目が不正・未指定なら省略する", () => {
    // Arrange
    const raw = JSON.stringify({
      rpId: "",
      timeout: -1,
      challenge: "AQ",
      allowCredentials: [],
      userVerification: "invalid",
    });

    // Act
    const options = parseRequestOptions(raw);

    // Assert
    expect(options).toEqual({ challenge: expect.any(ArrayBuffer) });
  });

  test("allowCredentials が配列でない場合はエラー", () => {
    // Arrange
    const raw = JSON.stringify({
      challenge: "AQ",
      allowCredentials: "bad",
    });

    // Act / Assert
    expect(() => parseRequestOptions(raw)).toThrow("allowCredentials が不正です。");
  });

  test("allowCredentials の要素が不正な場合はエラー", () => {
    // Arrange
    const raw = JSON.stringify({
      challenge: "AQ",
      allowCredentials: [1],
    });

    // Act / Assert
    expect(() => parseRequestOptions(raw)).toThrow("allowCredentials.id が不正です。");
  });

  test("allowCredentials の id が不正な場合はエラー", () => {
    // Arrange
    const raw = JSON.stringify({
      challenge: "AQ",
      allowCredentials: [{ id: 5 }],
    });

    // Act / Assert
    expect(() => parseRequestOptions(raw)).toThrow("allowCredentials.id が不正です。");
  });

  test("JSON 不正・オブジェクト以外・challenge 不正を拒否する", () => {
    // Assert
    expect(() => parseRequestOptions("{")).toThrow(
      "パスキーログインオプション の JSON を解析できませんでした。",
    );
    expect(() => parseRequestOptions("[]")).toThrow("パスキーログインオプション が不正です。");
    expect(() => parseRequestOptions("{}")).toThrow("challenge が不正です。");
    expect(() => parseRequestOptions(JSON.stringify({ challenge: "" }))).toThrow(
      "challenge が不正です。",
    );
    expect(() => parseRequestOptions(JSON.stringify({ challenge: 1 }))).toThrow(
      "challenge が不正です。",
    );
  });
});

void describe("parseCreationOptions", () => {
  test("登録オプションを変換する", () => {
    // Arrange
    const raw = JSON.stringify({
      rp: {
        id: "example.com",
        name: "MotherBase",
      },
      user: {
        id: "BAUG",
        name: "alice",
        displayName: "Alice",
      },
      timeout: 30_000,
      challenge: "AQID",
      pubKeyCredParams: [
        {
          alg: -7,
          type: "public-key",
        },
      ],
      excludeCredentials: [
        {
          id: "BwgJ",
          type: "public-key",
        },
      ],
    });

    // Act
    const options = parseCreationOptions(raw);

    // Assert
    expect(viewBytes(options.challenge)).toEqual([1, 2, 3]);
    expect(options.rp).toEqual({
      id: "example.com",
      name: "MotherBase",
    });
    expect(viewBytes(options.user.id)).toEqual([4, 5, 6]);
    expect(options.user.name).toBe("alice");
    expect(options.user.displayName).toBe("Alice");
    expect(options.pubKeyCredParams).toEqual([
      {
        alg: -7,
        type: "public-key",
      },
    ]);
    expect(options.timeout).toBe(30_000);
    expect(viewBytes(options.excludeCredentials?.[0]?.id ?? new ArrayBuffer(0))).toEqual([7, 8, 9]);
  });

  test("任意項目と displayName を省略できる", () => {
    // Arrange
    const raw = JSON.stringify({
      rp: { name: "MotherBase" },
      user: {
        id: "AQ",
        name: "alice",
      },
      challenge: "AQ",
      pubKeyCredParams: [
        {
          alg: -257,
          type: "public-key",
        },
      ],
      excludeCredentials: [],
    });

    // Act
    const options = parseCreationOptions(raw);

    // Assert
    expect(options.rp).toEqual({ name: "MotherBase" });
    expect(options.user.displayName).toBe("alice");
    expect(options.timeout).toBeUndefined();
    expect(options.excludeCredentials).toBeUndefined();
  });

  test("不正な登録オプションを拒否する", () => {
    // Assert
    expect(() => parseCreationOptions("{")).toThrow(
      "パスキー登録オプション の JSON を解析できませんでした。",
    );
    expect(() => parseCreationOptions("null")).toThrow("パスキー登録オプション が不正です。");
    expect(() => parseCreationOptions("{}")).toThrow("rp が不正です。");
    expect(() => parseCreationOptions(JSON.stringify({ rp: {} }))).toThrow("user が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: {},
          user: {},
          pubKeyCredParams: [],
        }),
      ),
    ).toThrow("pubKeyCredParams が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: {},
          pubKeyCredParams: [{}],
        }),
      ),
    ).toThrow("user.name が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: { name: "a" },
          pubKeyCredParams: [{}],
        }),
      ),
    ).toThrow("user.id が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: 1 },
          user: { name: "a" },
          pubKeyCredParams: [{}],
        }),
      ),
    ).toThrow("rp.name が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: {
            id: "AQ",
            name: "a",
          },
          pubKeyCredParams: [1],
        }),
      ),
    ).toThrow("pubKeyCredParams が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: {
            id: "AQ",
            name: "a",
          },
          pubKeyCredParams: [{ type: "other" }],
        }),
      ),
    ).toThrow("pubKeyCredParams.type が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: {
            id: "AQ",
            name: "a",
          },
          pubKeyCredParams: [
            {
              alg: "bad",
              type: "public-key",
            },
          ],
        }),
      ),
    ).toThrow("pubKeyCredParams.alg が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: {
            id: "AQ",
            name: "a",
          },
          pubKeyCredParams: [
            {
              alg: -7,
              type: "public-key",
            },
          ],
        }),
      ),
    ).toThrow("challenge が不正です。");
    expect(() =>
      parseCreationOptions(
        JSON.stringify({
          rp: { name: "X" },
          user: {
            id: "AQ",
            name: "a",
          },
          challenge: "AQ",
          pubKeyCredParams: [
            {
              alg: -7,
              type: "public-key",
            },
          ],
          excludeCredentials: "bad",
        }),
      ),
    ).toThrow("excludeCredentials が不正です。");
  });
});

void describe("資格情報のシリアライズ", () => {
  test("登録資格情報を base64url の JSON に変換する", () => {
    // Arrange
    const credential = fakeCredential({
      clientDataJSON: toBuffer([1, 2]),
      attestationObject: new Uint8Array([3, 4, 5]),
    } as AuthenticatorResponse);

    // Act
    const parsed: unknown = JSON.parse(serializeRegistrationCredential(credential));

    // Assert
    expect(parsed).toEqual({
      id: "cred-1",
      type: "public-key",
      rawId: "AQID",
      response: {
        clientDataJSON: "AQI",
        attestationObject: "AwQF",
      },
      clientExtensionResults: {},
    });
  });

  test("ログイン資格情報を base64url の JSON に変換する", () => {
    // Arrange
    const credential = fakeCredential({
      signature: new Uint8Array([4, 5]),
      userHandle: toBuffer([6]),
      clientDataJSON: toBuffer([1]),
      authenticatorData: toBuffer([2, 3]),
    } as AuthenticatorResponse);

    // Act
    const parsed: unknown = JSON.parse(serializeAssertionCredential(credential));

    // Assert
    expect(parsed).toEqual({
      id: "cred-1",
      type: "public-key",
      rawId: "AQID",
      response: {
        signature: "BAU",
        userHandle: "Bg",
        clientDataJSON: "AQ",
        authenticatorData: "AgM",
      },
      clientExtensionResults: {},
    });
  });

  test("userHandle が null の場合は省略する", () => {
    // Arrange
    const response: AuthenticatorAssertionResponse = {
      signature: toBuffer([3]),
      userHandle: null,
      clientDataJSON: toBuffer([1]),
      authenticatorData: toBuffer([2]),
    };
    const credential = fakeCredential(response);

    // Act
    const serialized = serializeAssertionCredential(credential);
    const parsed: unknown = JSON.parse(serialized);

    // Assert
    expect(parsed).toMatchObject({ response: { signature: "Aw" } });
    expect(serialized).not.toContain("userHandle");
  });

  test("応答の種類が一致しない場合はエラー", () => {
    // Arrange
    const base = fakeCredential({ clientDataJSON: toBuffer([1]) });

    // Act / Assert
    expect(() => serializeRegistrationCredential(base)).toThrow("パスキー登録応答が不正です。");
    expect(() => serializeAssertionCredential(base)).toThrow("パスキーログイン応答が不正です。");
  });
});
