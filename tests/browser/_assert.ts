import { expect } from "playwright/test";
import type { Page, Locator } from "playwright/test";

interface Rgba {
  readonly a: number;
  readonly b: number;
  readonly g: number;
  readonly r: number;
}

export interface ScreenshotOptions {
  readonly fullPage?: boolean;
  readonly mask?: readonly Locator[];
  readonly maxDiffPixelRatio?: number;
  readonly threshold?: number;
}

export type RouteId =
  | "config"
  | "kv"
  | "logs"
  | "overview"
  | "passkeys"
  | "s3"
  | "secrets"
  | "sqlite"
  | "tokens"
  | "workloads";

export const ROUTE_LABELS: Readonly<Record<RouteId, string>> = {
  kv: "KV",
  s3: "S3",
  logs: "ログ",
  config: "設定",
  sqlite: "SQLite",
  tokens: "API トークン",
  secrets: "シークレット",
  overview: "概要",
  passkeys: "パスキー",
  workloads: "ワークロード",
};

function parseColor(input: string): Rgba {
  const value = input.trim().toLowerCase();
  if (value === "transparent") {
    return {
      a: 0,
      b: 0,
      g: 0,
      r: 0,
    };
  }
  if (value.startsWith("#")) {
    const hex = value.slice(1);
    if (hex.length === 3 || hex.length === 4) {
      const channels = hex.split("").map((digit) => Number.parseInt(`${digit}${digit}`, 16));
      const [r = 0, g = 0, b = 0, a = 255] = channels;
      return {
        a: a / 255,
        b,
        g,
        r,
      };
    }
    if (hex.length === 6 || hex.length === 8) {
      const r = Number.parseInt(hex.slice(0, 2), 16);
      const g = Number.parseInt(hex.slice(2, 4), 16);
      const b = Number.parseInt(hex.slice(4, 6), 16);
      const a = hex.length === 8 ? Number.parseInt(hex.slice(6, 8), 16) / 255 : 1;
      return {
        a,
        b,
        g,
        r,
      };
    }
    throw new Error(`unsupported color ${JSON.stringify(input)}`);
  }
  const rgbMatch = /^rgba?\(([^)]+)\)$/u.exec(value);
  if (rgbMatch?.[1] !== undefined) {
    const parts = rgbMatch[1]
      .trim()
      .split(/[\s,/]+/u)
      .filter(Boolean);
    if (parts.length < 3) {
      throw new Error(`unsupported color ${JSON.stringify(input)}`);
    }
    const channel = (part: string): number => {
      const parsed = part.endsWith("%")
        ? (Number.parseFloat(part) / 100) * 255
        : Number.parseFloat(part);
      if (Number.isNaN(parsed)) {
        throw new Error(`unsupported color ${JSON.stringify(input)}`);
      }
      return Math.min(255, Math.max(0, parsed));
    };
    const alphaPart = parts[3];
    let alpha = 1;
    if (alphaPart !== undefined) {
      const parsed = alphaPart.endsWith("%")
        ? Number.parseFloat(alphaPart) / 100
        : Number.parseFloat(alphaPart);
      if (!Number.isNaN(parsed)) {
        alpha = Math.min(1, Math.max(0, parsed));
      }
    }
    return {
      a: alpha,
      b: channel(parts[2] ?? "0"),
      g: channel(parts[1] ?? "0"),
      r: channel(parts[0] ?? "0"),
    };
  }
  const srgbMatch = /^color\(srgb\s+([^)]+)\)$/u.exec(value);
  if (srgbMatch?.[1] !== undefined) {
    const [channelsPart, alphaPart] = srgbMatch[1].split("/");
    const parts = (channelsPart ?? "").trim().split(/\s+/u).filter(Boolean);
    if (parts.length < 3) {
      throw new Error(`unsupported color ${JSON.stringify(input)}`);
    }
    const channel = (part: string): number => {
      const parsed = Number.parseFloat(part);
      if (Number.isNaN(parsed)) {
        throw new Error(`unsupported color ${JSON.stringify(input)}`);
      }
      return Math.min(255, Math.max(0, parsed * 255));
    };
    const parsedAlpha = alphaPart === undefined ? 1 : Number.parseFloat(alphaPart.trim());

    return {
      a: Number.isNaN(parsedAlpha) ? 1 : Math.min(1, Math.max(0, parsedAlpha)),
      b: channel(parts[2] ?? "0"),
      g: channel(parts[1] ?? "0"),
      r: channel(parts[0] ?? "0"),
    };
  }
  throw new Error(`unsupported color ${JSON.stringify(input)}`);
}

function composite(top: Rgba, bottom: Rgba): Rgba {
  const alpha = top.a + bottom.a * (1 - top.a);
  if (alpha <= 0) {
    return {
      a: 0,
      b: 0,
      g: 0,
      r: 0,
    };
  }

  return {
    a: alpha,
    b: (top.b * top.a + bottom.b * bottom.a * (1 - top.a)) / alpha,
    g: (top.g * top.a + bottom.g * bottom.a * (1 - top.a)) / alpha,
    r: (top.r * top.a + bottom.r * bottom.a * (1 - top.a)) / alpha,
  };
}

function linearizeChannel(channel: number): number {
  const normalized = channel / 255;
  if (normalized <= 0.03928) {
    return normalized / 12.92;
  }

  return ((normalized + 0.055) / 1.055) ** 2.4;
}

function relativeLuminance(color: Rgba): number {
  return (
    0.2126 * linearizeChannel(color.r) +
    0.7152 * linearizeChannel(color.g) +
    0.0722 * linearizeChannel(color.b)
  );
}

function contrastFromColors(foreground: Rgba, background: Rgba): number {
  const opaqueBackground = composite(background, {
    a: 1,
    b: 255,
    g: 255,
    r: 255,
  });
  const opaqueForeground = composite(foreground, opaqueBackground);
  const foregroundLuminance = relativeLuminance(opaqueForeground);
  const backgroundLuminance = relativeLuminance(opaqueBackground);
  const lighter = Math.max(foregroundLuminance, backgroundLuminance);
  const darker = Math.min(foregroundLuminance, backgroundLuminance);

  return (lighter + 0.05) / (darker + 0.05);
}

function formatColor(color: Rgba): string {
  return `rgba(${Math.round(color.r)}, ${Math.round(color.g)}, ${Math.round(color.b)}, ${Number(color.a.toFixed(3))})`;
}

export function contrastRatio(foreground: string, background: string): number {
  return contrastFromColors(parseColor(foreground), parseColor(background));
}

export async function expectContrast(locator: Locator, min = 4.5): Promise<void> {
  await expect(locator).toBeVisible();
  const colors = await locator.evaluate((element) => {
    const backgrounds: string[] = [];
    let current: Element | null = element;
    while (current !== null) {
      backgrounds.push(getComputedStyle(current).backgroundColor);
      current = current.parentElement;
    }
    backgrounds.reverse();

    return {
      foreground: getComputedStyle(element).color,
      backgrounds,
    };
  });
  let background: Rgba = {
    a: 1,
    b: 255,
    g: 255,
    r: 255,
  };
  for (const layer of colors.backgrounds) {
    background = composite(parseColor(layer), background);
  }
  const foreground = parseColor(colors.foreground);
  const ratio = contrastFromColors(foreground, background);
  const text = ((await locator.textContent()) ?? "").trim().slice(0, 40);
  expect(
    ratio,
    `contrast ${ratio.toFixed(2)} (${colors.foreground} on ${formatColor(background)}) for ${JSON.stringify(text)} must be >= ${min}`,
  ).toBeGreaterThanOrEqual(min);
}

export async function expectNoHOverflow(page: Page): Promise<void> {
  const metrics = await page.evaluate(() => {
    const root = document.documentElement;

    return {
      bodyScrollWidth: document.body.scrollWidth,
      rootClientWidth: root.clientWidth,
      rootScrollWidth: root.scrollWidth,
    };
  });
  expect(
    metrics.rootScrollWidth,
    `document horizontal overflow: scrollWidth=${metrics.rootScrollWidth} clientWidth=${metrics.rootClientWidth}`,
  ).toBeLessThanOrEqual(metrics.rootClientWidth + 1);
  expect(
    metrics.bodyScrollWidth,
    `body horizontal overflow: scrollWidth=${metrics.bodyScrollWidth} viewport=${metrics.rootClientWidth}`,
  ).toBeLessThanOrEqual(metrics.rootClientWidth + 1);
}

export async function expectModuleClass(locator: Locator, pattern: RegExp): Promise<void> {
  const className = (await locator.getAttribute("class")) ?? "";
  expect(className).toMatch(pattern);
}

export async function expectScreenshot(
  page: Page,
  name: string,
  options: ScreenshotOptions = {},
): Promise<void> {
  if (page.context().browser()?.browserType().name() !== "chromium") {
    return;
  }
  const screenshotName = name.endsWith(".png") ? name : `${name}.png`;
  await expect(page).toHaveScreenshot(screenshotName, {
    mask: [...(options.mask ?? [])],
    caret: "hide",
    fullPage: options.fullPage ?? false,
    threshold: options.threshold ?? 0.2,
    animations: "disabled",
    maxDiffPixelRatio: options.maxDiffPixelRatio ?? 0.01,
  });
}

export async function expectHash(page: Page, hash: string): Promise<void> {
  await expect.poll(() => page.evaluate(() => window.location.hash)).toBe(hash);
}

export async function expectTitle(page: Page, title: string): Promise<void> {
  await expect(page).toHaveTitle(title);
}

export async function gotoRoute(page: Page, route: RouteId): Promise<void> {
  const link = page.locator(`#app-sidebar a[href="/#/${route}"]`);
  const menuButton = page.locator('button[aria-controls="app-sidebar"]');
  if (
    (await menuButton.isVisible()) &&
    (await menuButton.getAttribute("aria-expanded")) !== "true"
  ) {
    await menuButton.click();
    await expect(menuButton).toHaveAttribute("aria-expanded", "true");
    await expect(link).toBeVisible();
  }
  await link.click();
  await expect(
    page.getByRole("heading", {
      name: ROUTE_LABELS[route],
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
}

export async function expectRoute(page: Page, route: RouteId): Promise<void> {
  const label = ROUTE_LABELS[route];
  await expect(
    page.getByRole("heading", {
      name: label,
      exact: true,
      level: 1,
    }),
  ).toBeVisible();
  await expectTitle(page, `${label} - MotherBase`);
  await expectHash(page, `#/${route}`);
}

export async function expectOpenModal(page: Page, title: string): Promise<Locator> {
  const dialog = page.getByRole("dialog", {
    name: title,
    exact: true,
  });
  await expect(dialog).toBeVisible();
  await expect(dialog).toHaveAttribute("aria-modal", "true");
  await expect(dialog).toBeFocused();

  return dialog;
}

export async function expectModalFocusTrap(
  page: Page,
  dialog: Locator,
  presses = 3,
): Promise<void> {
  const focusedInside = async (): Promise<boolean> =>
    dialog.evaluate((element) => element.contains(document.activeElement));
  for (let index = 0; index < presses; index += 1) {
    await page.keyboard.press("Tab");
    expect(await focusedInside(), "Tab key escaped the modal focus trap").toBe(true);
  }
  for (let index = 0; index < presses; index += 1) {
    await page.keyboard.press("Shift+Tab");
    expect(await focusedInside(), "Shift+Tab key escaped the modal focus trap").toBe(true);
  }
}

export async function expectBackgroundInert(dialog: Locator): Promise<void> {
  const result = await dialog.evaluate((element) => {
    const backdrop = element.parentElement;
    if (backdrop === null || backdrop.parentElement !== document.body) {
      return {
        siblingsInert: false,
        backdropInBody: false,
      };
    }
    const siblings = [...document.body.children].filter((child) => child !== backdrop);

    return {
      siblingsInert: siblings.every((child) => child.hasAttribute("inert")),
      backdropInBody: true,
    };
  });
  expect(result.backdropInBody, "modal backdrop must be mounted directly under body").toBe(true);
  expect(result.siblingsInert, "content behind the modal must be inert").toBe(true);
}
