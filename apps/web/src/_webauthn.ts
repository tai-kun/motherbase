import { base64UrlToBytes, bytesToBase64Url } from "./_base64.js";

interface RawUser {
  readonly id?: unknown;
  readonly name?: unknown;
  readonly displayName?: unknown;
}

interface RawRp {
  readonly name?: unknown;
  readonly id?: unknown;
}

interface RawPubKeyParam {
  readonly type?: unknown;
  readonly alg?: unknown;
}

interface RawDescriptor {
  readonly id?: unknown;
}

interface RawCreationOptions {
  readonly challenge?: unknown;
  readonly user?: unknown;
  readonly rp?: unknown;
  readonly pubKeyCredParams?: unknown;
  readonly timeout?: unknown;
  readonly excludeCredentials?: unknown;
}

interface RawRequestOptions {
  readonly challenge?: unknown;
  readonly timeout?: unknown;
  readonly rpId?: unknown;
  readonly allowCredentials?: unknown;
  readonly userVerification?: unknown;
}

function isObject(value: unknown): value is object {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isRawUser(value: unknown): value is RawUser {
  return isObject(value);
}

function isRawRp(value: unknown): value is RawRp {
  return isObject(value);
}

function isRawPubKeyParam(value: unknown): value is RawPubKeyParam {
  return isObject(value);
}

function isRawDescriptor(value: unknown): value is RawDescriptor {
  return isObject(value);
}

function isRawCreationOptions(value: unknown): value is RawCreationOptions {
  return isObject(value);
}

function isRawRequestOptions(value: unknown): value is RawRequestOptions {
  return isObject(value);
}

function isArrayBuffer(value: unknown): value is ArrayBuffer {
  return Object.prototype.toString.call(value) === "[object ArrayBuffer]";
}

function parseRaw<T>(raw: string, label: string, guard: (value: unknown) => value is T): T {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    throw new Error(`${label} の JSON を解析できませんでした。`);
  }
  if (!guard(parsed)) {
    throw new Error(`${label} が不正です。`);
  }

  return parsed;
}

function requireString(value: unknown, label: string): string {
  if (typeof value !== "string" || value === "") {
    throw new Error(`${label} が不正です。`);
  }

  return value;
}

function requireNumber(value: unknown, label: string): number {
  if (typeof value !== "number" || !Number.isFinite(value)) {
    throw new Error(`${label} が不正です。`);
  }

  return value;
}

function requireBase64Url(value: unknown, label: string): ArrayBuffer {
  const bytes = base64UrlToBytes(requireString(value, label));
  const buffer = new ArrayBuffer(bytes.length);
  new Uint8Array(buffer).set(bytes);

  return buffer;
}

function parseCredentialList(
  value: unknown,
  label: string,
): PublicKeyCredentialDescriptor[] | undefined {
  if (value === undefined) {
    return undefined;
  }
  if (!Array.isArray(value)) {
    throw new Error(`${label} が不正です。`);
  }

  return value.map((entry) => {
    if (!isRawDescriptor(entry)) {
      throw new Error(`${label}.id が不正です。`);
    }

    return {
      id: requireBase64Url(entry.id, `${label}.id`),
      type: "public-key" as const,
    };
  });
}

function optionalTimeout(value: unknown): number | undefined {
  if (typeof value === "number" && Number.isFinite(value) && value >= 0) {
    return value;
  }

  return undefined;
}

function bufferToBase64Url(value: unknown): string | undefined {
  if (isArrayBuffer(value)) {
    return bytesToBase64Url(new Uint8Array(value));
  }
  if (ArrayBuffer.isView(value)) {
    return bytesToBase64Url(new Uint8Array(value.buffer, value.byteOffset, value.byteLength));
  }

  return undefined;
}

/** サーバーの登録オプション JSON を WebAuthn の PublicKeyCredentialCreationOptions に変換します。 */
export function parseCreationOptions(optionsJson: string): PublicKeyCredentialCreationOptions {
  const raw = parseRaw(optionsJson, "パスキー登録オプション", isRawCreationOptions);
  if (!isRawRp(raw.rp)) {
    throw new Error("rp が不正です。");
  }
  if (!isRawUser(raw.user)) {
    throw new Error("user が不正です。");
  }
  if (!Array.isArray(raw.pubKeyCredParams) || raw.pubKeyCredParams.length === 0) {
    throw new Error("pubKeyCredParams が不正です。");
  }
  const rpName = requireString(raw.rp.name, "rp.name");
  const rp: PublicKeyCredentialRpEntity = { name: rpName };
  if (typeof raw.rp.id === "string" && raw.rp.id !== "") {
    rp.id = raw.rp.id;
  }
  const userName = requireString(raw.user.name, "user.name");
  const user: PublicKeyCredentialUserEntity = {
    id: requireBase64Url(raw.user.id, "user.id"),
    name: userName,
    displayName:
      typeof raw.user.displayName === "string" && raw.user.displayName !== ""
        ? raw.user.displayName
        : userName,
  };
  const pubKeyCredParams: PublicKeyCredentialParameters[] = raw.pubKeyCredParams.map((entry) => {
    if (!isRawPubKeyParam(entry)) {
      throw new Error("pubKeyCredParams が不正です。");
    }
    if (entry.type !== "public-key") {
      throw new Error("pubKeyCredParams.type が不正です。");
    }

    return {
      alg: requireNumber(entry.alg, "pubKeyCredParams.alg"),
      type: "public-key" as const,
    };
  });
  const challenge = requireBase64Url(raw.challenge, "challenge");
  const timeout = optionalTimeout(raw.timeout);
  const excludeCredentials = parseCredentialList(raw.excludeCredentials, "excludeCredentials");
  const options: PublicKeyCredentialCreationOptions = {
    rp,
    user,
    challenge,
    pubKeyCredParams,
  };
  if (timeout !== undefined) {
    options.timeout = timeout;
  }
  if (excludeCredentials !== undefined && excludeCredentials.length > 0) {
    options.excludeCredentials = excludeCredentials;
  }

  return options;
}

/** サーバーのログインオプション JSON を WebAuthn の PublicKeyCredentialRequestOptions に変換します。 */
export function parseRequestOptions(optionsJson: string): PublicKeyCredentialRequestOptions {
  const raw = parseRaw(optionsJson, "パスキーログインオプション", isRawRequestOptions);
  const challenge = requireBase64Url(raw.challenge, "challenge");
  const timeout = optionalTimeout(raw.timeout);
  const rpId = typeof raw.rpId === "string" && raw.rpId !== "" ? raw.rpId : undefined;
  const allowCredentials = parseCredentialList(raw.allowCredentials, "allowCredentials");
  const userVerification =
    raw.userVerification === "required" ||
    raw.userVerification === "preferred" ||
    raw.userVerification === "discouraged"
      ? raw.userVerification
      : undefined;
  const options: PublicKeyCredentialRequestOptions = { challenge };
  if (timeout !== undefined) {
    options.timeout = timeout;
  }
  if (rpId !== undefined) {
    options.rpId = rpId;
  }
  if (allowCredentials !== undefined && allowCredentials.length > 0) {
    options.allowCredentials = allowCredentials;
  }
  if (userVerification !== undefined) {
    options.userVerification = userVerification;
  }

  return options;
}

/** 登録したパスキーの資格情報をサーバー送信用 JSON に変換します。 */
export function serializeRegistrationCredential(credential: PublicKeyCredential): string {
  const response = credential.response;
  if (!("attestationObject" in response) || !("clientDataJSON" in response)) {
    throw new Error("パスキー登録応答が不正です。");
  }
  const payload = {
    id: credential.id,
    type: credential.type,
    rawId: bytesToBase64Url(new Uint8Array(credential.rawId)),
    response: {
      clientDataJSON: bufferToBase64Url(response.clientDataJSON),
      attestationObject: bufferToBase64Url(response.attestationObject),
    },
    clientExtensionResults: credential.getClientExtensionResults(),
  };

  return JSON.stringify(payload);
}

/** ログインしたパスキーの資格情報をサーバー送信用 JSON に変換します。 */
export function serializeAssertionCredential(credential: PublicKeyCredential): string {
  const response = credential.response;
  if (
    !("signature" in response) ||
    !("authenticatorData" in response) ||
    !("clientDataJSON" in response)
  ) {
    throw new Error("パスキーログイン応答が不正です。");
  }
  const userHandle = "userHandle" in response ? bufferToBase64Url(response.userHandle) : undefined;
  const payload = {
    id: credential.id,
    type: credential.type,
    rawId: bytesToBase64Url(new Uint8Array(credential.rawId)),
    response: {
      signature: bufferToBase64Url(response.signature),
      userHandle,
      clientDataJSON: bufferToBase64Url(response.clientDataJSON),
      authenticatorData: bufferToBase64Url(response.authenticatorData),
    },
    clientExtensionResults: credential.getClientExtensionResults(),
  };

  return JSON.stringify(payload);
}
