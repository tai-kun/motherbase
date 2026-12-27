import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { create } from "@bufbuild/protobuf";
import { ListAPITokensResponseSchema } from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { TokensPage } from "../src/screens/tokens-page.js";
import { waitFor } from "./_dom.js";
import { createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";

const testsDir = import.meta.dirname;
const screensDir = resolve(testsDir, "..", "src", "screens");

const screenSources = {
  auth: readFileSync(resolve(screensDir, "auth-screen.tsx"), "utf8"),
  shell: readFileSync(resolve(screensDir, "shell.tsx"), "utf8"),
  tokens: readFileSync(resolve(screensDir, "tokens-page.tsx"), "utf8"),
  passkeys: readFileSync(resolve(screensDir, "passkeys-page.tsx"), "utf8"),
} as const;

function sharedImports(source: string): Set<string> {
  const names = new Set<string>();
  const pattern = /import\s*\{([^}]+)\}\s*from\s*"\.\.\/components\/ui\.js"/g;
  for (const match of source.matchAll(pattern)) {
    for (const raw of (match[1] ?? "").split(",")) {
      const name = raw.trim();
      if (name !== "") {
        names.add(name);
      }
    }
  }

  return names;
}

void describe("移行対象画面の構造契約", () => {
  test("4 画面とも共有モジュールから Button を使い、素の shared button クラスを廃止している", () => {
    for (const name of ["shell", "tokens", "passkeys", "auth"] as const) {
      const source = screenSources[name];
      expect(sharedImports(source).has("Button"), `${name}: Button`).toBe(true);
      expect(source.includes('shared["button'), `${name}: shared["button…"]`).toBe(false);
    }
  });

  test("tokens 画面は共有 Input / Select を使い、素の input / select JSX を廃止している", () => {
    const source = screenSources.tokens;
    const names = sharedImports(source);
    expect(names.has("Input")).toBe(true);
    expect(names.has("Select")).toBe(true);
    expect(source.includes('shared["input')).toBe(false);
    expect(source.includes('shared["select')).toBe(false);
    expect(/<input\b/u.test(source)).toBe(false);
    expect(/<select\b/u.test(source)).toBe(false);
  });

  test("passkeys / auth 画面は共有 Input を使い、素の input JSX を廃止している", () => {
    for (const name of ["passkeys", "auth"] as const) {
      const source = screenSources[name];
      expect(sharedImports(source).has("Input"), `${name}: Input`).toBe(true);
      expect(source.includes('shared["input'), `${name}: shared["input…"]`).toBe(false);
      expect(/<input\b/u.test(source), `${name}: <input`).toBe(false);
    }
  });
});

void describe("移行後の画面動作（id・ラベル契約の維持）", () => {
  test("tokens 画面は共有プリミティブ経由でも #token-name / #token-role とラベルを維持する", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.auth.listAPITokens = vi.fn(async () =>
      create(ListAPITokensResponseSchema, { tokens: [] }),
    );
    const view = mountWithQueryClient(() => <TokensPage clients={clients} />);

    // Act / Assert
    await waitFor(() => {
      expect(view.container.querySelector("#token-name")).not.toBeNull();
      expect(view.container.querySelector("#token-role")).not.toBeNull();
    });
    const nameInput = view.container.querySelector<HTMLInputElement>("#token-name");
    const roleSelect = view.container.querySelector<HTMLSelectElement>("#token-role");
    expect(nameInput?.tagName).toBe("INPUT");
    expect(roleSelect?.tagName).toBe("SELECT");
    expect(view.container.querySelector('label[for="token-name"]')?.textContent).toContain(
      "トークン名",
    );
    expect(view.container.querySelector('label[for="token-role"]')?.textContent).toContain(
      "ロール",
    );
  });
});
