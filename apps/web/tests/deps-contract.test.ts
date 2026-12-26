import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { test, expect, describe } from "vite-plus/test";

const testsDir = import.meta.dirname;
const webDir = resolve(testsDir, "..");
const repoDir = resolve(webDir, "..", "..");

const appPackagePath = resolve(webDir, "package.json");
const appPackageText = readFileSync(appPackagePath, "utf8");
const workspaceYaml = readFileSync(resolve(repoDir, "pnpm-workspace.yaml"), "utf8");
const lockfile = readFileSync(resolve(repoDir, "pnpm-lock.yaml"), "utf8");

type DependencySpecs = Readonly<Record<string, string>>;

type JsonValue =
  | string
  | number
  | boolean
  | null
  | readonly JsonValue[]
  | { readonly [key: string]: JsonValue };

interface AppPackageManifest {
  readonly pnpmOverrides: DependencySpecs | undefined;
  readonly devDependencies: DependencySpecs | undefined;
  readonly dependencies: DependencySpecs | undefined;
}

const requiredDependencies = [
  "@tanstack/solid-router",
  "@tanstack/solid-query",
  "@tanstack/solid-table",
  "@tanstack/solid-virtual",
  "@tanstack/solid-form",
  "@tanstack/solid-store",
  "@tanstack/solid-db",
  "@tanstack/solid-hotkeys",
  "@tanstack/solid-pacer",
  "@tanstack/solid-devtools",
  "@ui-sdk/core",
  "@ui-sdk/solid",
  "@dschz/solid-uplot",
  "uplot",
] as const;

const spectrumTokenPackages = ["@spectrum-css/tokens", "@adobe/spectrum-tokens"] as const;

const solidJsPeerOutOfRangePackages = ["@tanstack/solid-virtual", "@tanstack/solid-db"] as const;

const m2ExcludedPackages = ["@dschz/solid-flow", "elkjs"] as const;

const spectrumTokenCssFiles = [
  "global-vars.css",
  "light-vars.css",
  "dark-vars.css",
  "medium-vars.css",
] as const;

const spectrumMappedVariables = [
  "color-bg",
  "color-surface",
  "color-text",
  "color-accent",
  "color-focus",
  "color-chart-line",
] as const;

function isRecord(value: unknown): value is { readonly [key: string]: JsonValue } {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isDependencySpecs(value: unknown): value is DependencySpecs {
  return isRecord(value) && Object.values(value).every((entry) => typeof entry === "string");
}

function optionalSpecs(value: unknown, path: string): DependencySpecs | undefined {
  if (value === undefined) {
    return undefined;
  }
  if (!isDependencySpecs(value)) {
    throw new Error(`apps/web/package.json ${path} の形式が不正です`);
  }

  return value;
}

function parseAppPackage(text: string): AppPackageManifest {
  const parsed: unknown = JSON.parse(text);
  if (!isRecord(parsed)) {
    throw new Error("apps/web/package.json の形式が不正です");
  }
  const pnpm = isRecord(parsed["pnpm"]) ? parsed["pnpm"] : undefined;

  return {
    dependencies: optionalSpecs(parsed["dependencies"], "dependencies"),
    pnpmOverrides: optionalSpecs(pnpm?.["overrides"], "pnpm.overrides"),
    devDependencies: optionalSpecs(parsed["devDependencies"], "devDependencies"),
  };
}

const appPackage = parseAppPackage(appPackageText);

function topLevelBlock(yaml: string, key: string): string {
  const start = yaml.search(new RegExp(`^${key}:\\s*$`, "m"));
  if (start < 0) {
    return "";
  }
  const rest = yaml.slice(start + key.length + 1);
  const end = rest.search(/^\S/m);

  return end < 0 ? rest : rest.slice(0, end);
}

function catalogVersions(): Map<string, string> {
  const versions = new Map<string, string>();
  for (const line of topLevelBlock(workspaceYaml, "catalog").split("\n")) {
    const match = /^ {2}"?([^"':\s]+)"?: (.+)$/.exec(line);
    if (match !== null) {
      versions.set(match[1] ?? "", (match[2] ?? "").trim());
    }
  }

  return versions;
}

function declaredSpec(name: string): string | undefined {
  const sections = [appPackage.dependencies, appPackage.devDependencies];
  for (const section of sections) {
    const value = section?.[name];
    if (typeof value === "string") {
      return value === "catalog:" ? (catalogVersions().get(name) ?? "") : value;
    }
  }

  return undefined;
}

function lockfileImporterBlock(importer: string): string {
  const escaped = importer.replaceAll("/", String.raw`\/`);
  const start = lockfile.search(new RegExp(`^  ${escaped}:\\s*$`, "m"));
  if (start < 0) {
    return "";
  }
  const rest = lockfile.slice(lockfile.indexOf("\n", start) + 1);
  const end = rest.search(/^ {2}\S|^packages:/m);

  return end < 0 ? rest : rest.slice(0, end);
}

function recordedOverridesText(): string {
  return [
    topLevelBlock(workspaceYaml, "overrides"),
    JSON.stringify(appPackage.pnpmOverrides ?? {}),
    topLevelBlock(lockfile, "overrides"),
  ].join("\n");
}

function cssCustomPropertyValues(css: string, name: string): string[] {
  const matches = [...css.matchAll(new RegExp(`--${name}:\\s*([^;]+);`, "g"))];

  return matches.map((match) => (match[1] ?? "").trim());
}

void describe("Stage 5a 依存契約", () => {
  test("指定スタックが apps/web または catalog に宣言されている", () => {
    const missing = requiredDependencies.filter((name) => declaredSpec(name) === undefined);

    expect(missing, `未導入の指定パッケージ: ${missing.join(", ")}`).toEqual([]);
  });

  test("uplot は承認版 ~1.6.32 で宣言されている", () => {
    const spec = declaredSpec("uplot");

    expect(spec, "uplot が宣言されていない").toBeDefined();
    expect(spec, `uplot の specifier が承認版 ~1.6.32 と不一致: ${String(spec)}`).toMatch(
      /^~?1\.6\.32$/,
    );
  });

  test("ui-sdk は承認版 0.1.0-beta.26 で宣言されている", () => {
    for (const name of ["@ui-sdk/core", "@ui-sdk/solid"]) {
      const spec = declaredSpec(name);

      expect(spec, `${name} が宣言されていない`).toBeDefined();
      expect(spec, `${name} の specifier が承認版 0.1.0-beta.26 と不一致: ${String(spec)}`).toMatch(
        /^~?\^?0\.1\.0-beta\.26$/,
      );
    }
  });

  test("Spectrum 2 トークンパッケージが宣言されている", () => {
    const declared = spectrumTokenPackages.filter((name) => declaredSpec(name) !== undefined);

    expect(
      declared,
      `Spectrum 2 トークン（${spectrumTokenPackages.join(" / ")}）がどちらも未導入`,
    ).toHaveLength(1);
  });

  test("M2 除外の @dschz/solid-flow / elkjs が導入されていない", () => {
    const declared = m2ExcludedPackages.filter((name) => declaredSpec(name) !== undefined);
    const inCatalog = m2ExcludedPackages.filter((name) => catalogVersions().has(name));
    const importer = lockfileImporterBlock("apps/web");
    const inImporters = m2ExcludedPackages.filter((name) => importer.includes(name));

    expect(
      declared,
      `M2 除外パッケージが apps/web/package.json に宣言されている: ${declared.join(", ")}`,
    ).toEqual([]);
    expect(
      inCatalog,
      `M2 除外パッケージが pnpm-workspace.yaml catalog に存在する: ${inCatalog.join(", ")}`,
    ).toEqual([]);
    expect(
      inImporters,
      `M2 除外パッケージが pnpm-lock.yaml の apps/web importer に存在する: ${inImporters.join(", ")}`,
    ).toEqual([]);
  });

  test("index.tsx が Spectrum 2 トークンの global/light/dark/medium CSS を読み込む", () => {
    const indexSource = readFileSync(resolve(webDir, "src", "index.tsx"), "utf8");
    const missing = spectrumTokenCssFiles.filter(
      (file) => !indexSource.includes(`@spectrum-css/tokens/dist/css/${file}`),
    );

    expect(
      missing,
      `index.tsx に Spectrum 2 トークン CSS の読み込みがない: ${missing.join(", ")}`,
    ).toEqual([]);
  });

  test("global.css が既存変数を Spectrum 2 トークンへマップしている", () => {
    const globalCss = readFileSync(resolve(webDir, "src", "global.css"), "utf8");
    const unmapped = spectrumMappedVariables.filter((name) => {
      const values = cssCustomPropertyValues(globalCss, name);

      return values.length === 0 || !values[0]?.startsWith("var(--spectrum-");
    });

    expect(
      unmapped,
      `Spectrum 2 トークンへマップされていない既存変数: ${unmapped.join(", ")}`,
    ).toEqual([]);
  });

  test("危険色は Spectrum トークンに委譲せず既存コントラスト値を維持している", () => {
    const globalCss = readFileSync(resolve(webDir, "src", "global.css"), "utf8");
    const dangerValues = cssCustomPropertyValues(globalCss, "color-danger");

    expect(
      dangerValues.length,
      "global.css の :root と prefers-color-scheme: dark の両方で --color-danger が定義されていること",
    ).toBeGreaterThanOrEqual(2);
    // 既存（Stage 5a 以前）のコントラスト検証済みカラーを維持する契約のため値を固定する
    expect(dangerValues[0], "ライトテーマの危険色が既存値と不一致").toBe("#c22b2f");
    expect(dangerValues[1], "ダークテーマの危険色が既存値と不一致").toBe("#ff8a8a");
    for (const value of dangerValues) {
      expect(
        value.startsWith("var(--spectrum-"),
        `危険色が Spectrum トークンへ委譲されている: ${value}`,
      ).toBe(false);
    }
  });

  test("宣言済み依存が pnpm-lock.yaml の apps/web importer に反映されている", () => {
    const block = lockfileImporterBlock("apps/web");
    const unresolved = requiredDependencies.filter(
      (name) => declaredSpec(name) !== undefined && !block.includes(name),
    );

    expect(
      unresolved,
      `lockfile に反映されていない依存（pnpm install --frozen-lockfile が失敗する状態）: ${unresolved.join(", ")}`,
    ).toEqual([]);
  });

  test("solid-js 2 peer 範囲外の依存は overrides で意図が記録されている", () => {
    const declaredOutOfRange = solidJsPeerOutOfRangePackages.filter(
      (name) => declaredSpec(name) !== undefined,
    );
    if (declaredOutOfRange.length === 0) {
      return;
    }

    const overrides = recordedOverridesText();

    expect(
      overrides,
      `${declaredOutOfRange.join(", ")} の solid-js peer 範囲外を黙って無視しないこと（overrides / peer ルールに意図を記録）`,
    ).toContain("solid-js");
  });
});
