import type { MotherbaseClients, PasskeyRegisterFinishResponse } from "@motherbase/api";

import { UserFacingError } from "./_errors.js";
import {
  parseRequestOptions,
  parseCreationOptions,
  serializeAssertionCredential,
  serializeRegistrationCredential,
} from "./_webauthn.js";

export interface PasskeyRegistrationOptions {
  readonly username?: string | undefined;
  readonly displayName?: string | undefined;
}

interface RawCreationOptions {
  readonly authenticatorSelection?: unknown;
}

interface RawAuthenticatorSelection {
  readonly authenticatorAttachment?: unknown;
  readonly requireResidentKey?: unknown;
  readonly residentKey?: unknown;
  readonly userVerification?: unknown;
}

function isPublicKeyCredential(value: Credential | null): value is PublicKeyCredential {
  return value !== null && value.type === "public-key" && "response" in value && "rawId" in value;
}

function isNotAllowedError(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    (error as { name?: unknown }).name === "NotAllowedError"
  );
}

function throwWebAuthnError(error: unknown): never {
  if (isNotAllowedError(error)) {
    throw new UserFacingError("パスキーの操作がキャンセルされました。");
  }

  throw error;
}

function ensureWebAuthnSupport(operation: "get" | "create"): void {
  if (
    typeof window === "undefined" ||
    typeof window.PublicKeyCredential !== "function" ||
    typeof navigator === "undefined" ||
    typeof navigator.credentials?.[operation] !== "function"
  ) {
    throw new UserFacingError("このブラウザーはパスキーに対応していません。");
  }
}

function isRawObject(value: unknown): value is object {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isRawCreationOptions(value: unknown): value is RawCreationOptions {
  return isRawObject(value);
}

function isRawAuthenticatorSelection(value: unknown): value is RawAuthenticatorSelection {
  return isRawObject(value);
}

function applyAuthenticatorSelection(
  publicKey: PublicKeyCredentialCreationOptions,
  optionsJson: string,
): void {
  let parsed: unknown;
  try {
    parsed = JSON.parse(optionsJson);
  } catch {
    return;
  }
  if (!isRawCreationOptions(parsed)) {
    return;
  }
  const selection = parsed.authenticatorSelection;
  if (!isRawAuthenticatorSelection(selection)) {
    return;
  }
  const criteria: AuthenticatorSelectionCriteria = {};
  if (
    selection.authenticatorAttachment === "platform" ||
    selection.authenticatorAttachment === "cross-platform"
  ) {
    criteria.authenticatorAttachment = selection.authenticatorAttachment;
  }
  if (typeof selection.requireResidentKey === "boolean") {
    criteria.requireResidentKey = selection.requireResidentKey;
  }
  if (
    selection.residentKey === "discouraged" ||
    selection.residentKey === "preferred" ||
    selection.residentKey === "required"
  ) {
    criteria.residentKey = selection.residentKey;
  }
  if (
    selection.userVerification === "required" ||
    selection.userVerification === "preferred" ||
    selection.userVerification === "discouraged"
  ) {
    criteria.userVerification = selection.userVerification;
  }
  if (Object.keys(criteria).length > 0) {
    publicKey.authenticatorSelection = criteria;
  }
}

/** ブラウザーの WebAuthn API でパスキーログインを実行します。 */
export async function loginWithPasskey(
  clients: MotherbaseClients,
  username: string,
): Promise<void> {
  ensureWebAuthnSupport("get");
  const begin = await clients.auth.passkeyLoginBegin({ username });
  const publicKey = parseRequestOptions(begin.optionsJson);
  let credential: Credential | null;
  try {
    credential = await navigator.credentials.get({ publicKey });
  } catch (error) {
    throwWebAuthnError(error);
  }
  if (!isPublicKeyCredential(credential)) {
    throw new UserFacingError("パスキーの認証情報を取得できませんでした。");
  }
  const credentialJson = serializeAssertionCredential(credential);

  await clients.auth.passkeyLoginFinish({
    challengeId: begin.challengeId,
    credentialJson,
  });
}

/** ブラウザーの WebAuthn API でパスキーを登録します。 */
export async function registerPasskey(
  clients: MotherbaseClients,
  options: PasskeyRegistrationOptions = {},
): Promise<PasskeyRegisterFinishResponse> {
  ensureWebAuthnSupport("create");
  const begin = await clients.auth.passkeyRegisterBegin({
    username: options.username?.trim() ?? "",
    displayName: options.displayName?.trim() ?? "",
  });
  const publicKey = parseCreationOptions(begin.optionsJson);
  applyAuthenticatorSelection(publicKey, begin.optionsJson);
  let credential: Credential | null;
  try {
    credential = await navigator.credentials.create({ publicKey });
  } catch (error) {
    throwWebAuthnError(error);
  }
  if (!isPublicKeyCredential(credential)) {
    throw new UserFacingError("パスキーの登録情報を取得できませんでした。");
  }
  const credentialJson = serializeRegistrationCredential(credential);

  return clients.auth.passkeyRegisterFinish({
    challengeId: begin.challengeId,
    credentialJson,
  });
}
