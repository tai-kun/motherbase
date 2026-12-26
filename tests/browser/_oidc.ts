import { sign as signPayload, createHash, generateKeyPairSync } from "node:crypto";
import type { KeyObject } from "node:crypto";
import { createServer } from "node:http";
import type { Server, ServerResponse, IncomingMessage } from "node:http";

const AUTH_CODE = "render-auth-code";
const KEY_ID = "motherbase-e2e-rs256";
const HOST = "127.0.0.1";

interface PendingAuthorization {
  readonly clientId: string;
  readonly code: string;
  readonly codeChallenge: string;
  readonly nonce: string;
  readonly redirectUri: string;
}

export interface OidcClaims {
  readonly email?: string;
  readonly email_verified?: boolean;
  readonly name?: string;
  readonly preferred_username?: string;
  readonly sub?: string;
}

export interface FakeOidcOptions {
  readonly claims?: Readonly<OidcClaims>;
  readonly clientId?: string;
  readonly clientSecret?: string;
}

interface IdTokenPayload extends OidcClaims {
  readonly aud: string;
  readonly exp: number;
  readonly iat: number;
  readonly iss: string;
  readonly nonce: string;
}

interface BasicCredentials {
  readonly clientId: string;
  readonly clientSecret: string;
}

function sendJson(response: ServerResponse, status: number, payload: unknown): void {
  response.writeHead(status, {
    "content-type": "application/json",
    "cache-control": "no-store",
  });
  response.end(JSON.stringify(payload));
}

function sendText(response: ServerResponse, status: number, body: string): void {
  response.writeHead(status, {
    "content-type": "text/plain; charset=utf-8",
    "cache-control": "no-store",
  });
  response.end(body);
}

function escapeHtml(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

function encodeBase64Url(value: Buffer | string): string {
  return Buffer.from(value).toString("base64url");
}

function decodeFormComponent(value: string): string {
  try {
    return decodeURIComponent(value.replaceAll("+", " "));
  } catch {
    return value;
  }
}

function parseBasicAuthorization(header: string | undefined): BasicCredentials | null {
  if (header === undefined || !header.startsWith("Basic ")) {
    return null;
  }
  const decoded = Buffer.from(header.slice("Basic ".length).trim(), "base64").toString("utf8");
  const separator = decoded.indexOf(":");
  if (separator < 0) {
    return null;
  }
  return {
    clientId: decodeFormComponent(decoded.slice(0, separator)),
    clientSecret: decodeFormComponent(decoded.slice(separator + 1)),
  };
}

async function readRequestBody(request: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const chunk of request as AsyncIterable<Buffer | string>) {
    chunks.push(typeof chunk === "string" ? Buffer.from(chunk) : chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

async function listenServer(server: Server): Promise<number> {
  return await new Promise<number>((resolve, reject) => {
    const onError = (error: Error): void => {
      reject(error);
    };
    server.once("error", onError);
    server.listen(
      {
        host: HOST,
        port: 0,
        exclusive: true,
      },
      () => {
        server.off("error", onError);
        const address = server.address();
        if (address === null || typeof address === "string") {
          server.close();
          reject(new Error("failed to determine fake OIDC server port"));

          return;
        }
        resolve(address.port);
      },
    );
  });
}

export class FakeOidc {
  readonly authorizeRequests: URL[] = [];
  readonly tokenRequests: URLSearchParams[] = [];
  issuer = "";

  readonly #claims: OidcClaims;
  readonly #clientId: string;
  readonly #clientSecret: string;
  readonly #privateKey: KeyObject;
  readonly #publicExponent: string;
  readonly #publicModulus: string;
  readonly #server: Server;
  #closed = false;
  #pending: PendingAuthorization | null = null;

  constructor(
    options: FakeOidcOptions,
    privateKey: KeyObject,
    publicModulus: string,
    publicExponent: string,
  ) {
    this.#claims = {
      email: "oidc-admin@example.com",
      email_verified: true,
      name: "OIDC Admin",
      preferred_username: "oidc-admin",
      sub: "oidc-admin-sub",
      ...options.claims,
    };
    this.#clientId = options.clientId ?? "motherbase-e2e";
    this.#clientSecret = options.clientSecret ?? "motherbase-e2e-secret";
    this.#privateKey = privateKey;
    this.#publicModulus = publicModulus;
    this.#publicExponent = publicExponent;
    this.#server = createServer((request, response) => {
      void this.#handle(request, response).catch((error: unknown) => {
        if (!response.headersSent) {
          sendJson(response, 500, {
            error: "server_error",
            error_description: error instanceof Error ? error.message : String(error),
          });

          return;
        }
        response.end();
      });
    });
  }

  static async start(options: FakeOidcOptions = {}): Promise<FakeOidc> {
    const { publicKey, privateKey } = generateKeyPairSync("rsa", { modulusLength: 2048 });
    const exported = publicKey.export({ format: "jwk" }) as {
      readonly e?: unknown;
      readonly n?: unknown;
    };
    if (typeof exported.n !== "string" || typeof exported.e !== "string") {
      throw new Error("failed to export fake OIDC RSA public key");
    }
    const instance = new FakeOidc(options, privateKey, exported.n, exported.e);
    const port = await listenServer(instance.#server);
    instance.issuer = `http://${HOST}:${port}`;

    return instance;
  }

  setClaims(claims: Readonly<OidcClaims>): void {
    Object.assign(this.#claims, claims);
  }

  async close(): Promise<void> {
    if (this.#closed) {
      return;
    }
    this.#closed = true;
    this.#server.closeAllConnections();
    await new Promise<void>((resolve, reject) => {
      this.#server.close((error) => {
        if (error) {
          reject(error);

          return;
        }
        resolve();
      });
    });
  }

  async #handle(request: IncomingMessage, response: ServerResponse): Promise<void> {
    const requestUrl = new URL(request.url ?? "/", this.issuer);
    if (request.method === "GET" && requestUrl.pathname === "/.well-known/openid-configuration") {
      const base = this.issuer;
      sendJson(response, 200, {
        issuer: base,
        jwks_uri: `${base}/keys`,
        token_endpoint: `${base}/token`,
        claims_supported: ["sub", "email", "email_verified", "name", "preferred_username"],
        scopes_supported: ["openid", "profile", "email"],
        userinfo_endpoint: `${base}/userinfo`,
        authorization_endpoint: `${base}/authorize`,
        subject_types_supported: ["public"],
        response_types_supported: ["code"],
        code_challenge_methods_supported: ["S256"],
        id_token_signing_alg_values_supported: ["RS256"],
        token_endpoint_auth_methods_supported: ["client_secret_basic", "client_secret_post"],
      });

      return;
    }
    if (request.method === "GET" && requestUrl.pathname === "/keys") {
      sendJson(response, 200, {
        keys: [
          {
            e: this.#publicExponent,
            n: this.#publicModulus,
            alg: "RS256",
            kid: KEY_ID,
            kty: "RSA",
            use: "sig",
          },
        ],
      });

      return;
    }
    if (request.method === "GET" && requestUrl.pathname === "/authorize") {
      this.#handleAuthorize(requestUrl, response);

      return;
    }
    if (request.method === "POST" && requestUrl.pathname === "/token") {
      await this.#handleToken(request, response);

      return;
    }
    if (request.method === "GET" && requestUrl.pathname === "/userinfo") {
      this.#handleUserinfo(request, response);

      return;
    }
    sendText(response, 404, "not found");
  }

  #handleAuthorize(requestUrl: URL, response: ServerResponse): void {
    this.authorizeRequests.push(requestUrl);
    const params = requestUrl.searchParams;
    const clientId = params.get("client_id") ?? "";
    const redirectUri = params.get("redirect_uri") ?? "";
    const responseType = params.get("response_type") ?? "";
    const state = params.get("state") ?? "";
    const nonce = params.get("nonce") ?? "";
    const codeChallenge = params.get("code_challenge") ?? "";
    const challengeMethod = params.get("code_challenge_method") ?? "";
    const scopes = (params.get("scope") ?? "").split(/\s+/u).filter(Boolean);

    const requiredParameters: readonly (readonly [string, string])[] = [
      ["client_id", clientId],
      ["redirect_uri", redirectUri],
      ["response_type", responseType],
      ["state", state],
      ["nonce", nonce],
      ["code_challenge", codeChallenge],
      ["code_challenge_method", challengeMethod],
      ["scope", scopes.length > 0 ? "present" : ""],
    ];
    const missing: string[] = [];
    for (const [name, value] of requiredParameters) {
      if (value === "") {
        missing.push(name);
      }
    }
    if (missing.length > 0) {
      sendText(response, 400, `missing OIDC authorize parameters: ${missing.join(", ")}`);

      return;
    }
    if (clientId !== this.#clientId) {
      sendText(response, 400, `unknown OIDC client_id ${JSON.stringify(clientId)}`);

      return;
    }
    if (responseType !== "code") {
      sendText(response, 400, `unsupported OIDC response_type ${JSON.stringify(responseType)}`);

      return;
    }
    if (challengeMethod !== "S256") {
      sendText(response, 400, `unsupported OIDC PKCE method ${JSON.stringify(challengeMethod)}`);

      return;
    }
    if (!scopes.includes("openid")) {
      sendText(response, 400, "OIDC scope must include openid");

      return;
    }
    let redirect: URL;
    try {
      redirect = new URL(redirectUri);
    } catch {
      sendText(response, 400, `invalid redirect_uri ${JSON.stringify(redirectUri)}`);

      return;
    }
    if (redirect.protocol !== "http:" && redirect.protocol !== "https:") {
      sendText(response, 400, `invalid redirect_uri scheme ${JSON.stringify(redirect.protocol)}`);

      return;
    }

    this.#pending = {
      code: AUTH_CODE,
      nonce,
      clientId,
      redirectUri,
      codeChallenge,
    };
    redirect.searchParams.set("code", AUTH_CODE);
    redirect.searchParams.set("state", state);
    const callbackUrl = escapeHtml(redirect.href);
    response.writeHead(200, {
      "content-type": "text/html; charset=utf-8",
      "cache-control": "no-store",
    });
    response.end(
      `<!doctype html><html><head><meta charset="utf-8"><title>fake-idp-authorized</title></head><body><h1>fake-idp-authorized</h1><p><a id="oidc-continue" href="${callbackUrl}">Continue</a></p></body></html>`,
    );
  }

  async #handleToken(request: IncomingMessage, response: ServerResponse): Promise<void> {
    const body = await readRequestBody(request);
    const params = new URLSearchParams(body);
    this.tokenRequests.push(params);
    const basic = parseBasicAuthorization(request.headers.authorization);
    const clientId = basic?.clientId ?? params.get("client_id") ?? "";
    const clientSecret = basic?.clientSecret ?? params.get("client_secret") ?? "";
    if (clientId !== this.#clientId || clientSecret !== this.#clientSecret) {
      sendJson(response, 401, {
        error: "invalid_client",
        error_description: "client authentication failed",
      });

      return;
    }
    const grantType = params.get("grant_type") ?? "";
    const code = params.get("code") ?? "";
    const redirectUri = params.get("redirect_uri") ?? "";
    const codeVerifier = params.get("code_verifier") ?? "";
    const pending = this.#pending;
    let reason = "";
    if (grantType !== "authorization_code") {
      reason = `unsupported grant_type ${JSON.stringify(grantType)}`;
    } else if (pending === null || code !== pending.code) {
      reason = "unknown or missing authorization code";
    } else if (redirectUri !== pending.redirectUri) {
      reason = "redirect_uri does not match the authorization request";
    } else if (codeVerifier === "") {
      reason = "code_verifier is required";
    } else {
      const challenge = encodeBase64Url(createHash("sha256").update(codeVerifier).digest());
      if (challenge !== pending.codeChallenge) {
        reason = "PKCE code_verifier does not match code_challenge";
      }
    }
    if (reason !== "" || pending === null) {
      sendJson(response, 400, {
        error: "invalid_grant",
        error_description: reason === "" ? "invalid authorization code" : reason,
      });

      return;
    }
    this.#pending = null;
    const now = Math.floor(Date.now() / 1000);
    const payload: IdTokenPayload = {
      ...this.#claims,
      aud: pending.clientId,
      exp: now + 3600,
      iat: now,
      iss: this.issuer,
      nonce: pending.nonce,
    };
    const header = encodeBase64Url(
      JSON.stringify({
        alg: "RS256",
        kid: KEY_ID,
        typ: "JWT",
      }),
    );
    const encodedPayload = encodeBase64Url(JSON.stringify(payload));
    const signingInput = `${header}.${encodedPayload}`;
    const signature = encodeBase64Url(
      signPayload("RSA-SHA256", Buffer.from(signingInput), this.#privateKey),
    );
    sendJson(response, 200, {
      scope: "openid profile email",
      id_token: `${signingInput}.${signature}`,
      expires_in: 3600,
      token_type: "Bearer",
      access_token: "fake-access-token",
    });
  }

  #handleUserinfo(request: IncomingMessage, response: ServerResponse): void {
    if (request.headers.authorization !== "Bearer fake-access-token") {
      sendJson(response, 401, { error: "invalid_token" });

      return;
    }
    sendJson(response, 200, this.#claims);
  }
}
