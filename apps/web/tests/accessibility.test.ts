import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { test, expect, describe } from "vite-plus/test";

const pageCss = readFileSync(resolve(process.cwd(), "src/components/page.module.css"), "utf8");
const globalCss = readFileSync(resolve(process.cwd(), "src/global.css"), "utf8");

function extractColor(css: string, variable: string): string {
  const match = new RegExp(`${variable}:\\s*(#[0-9a-fA-F]{6})`, "u").exec(css);
  if (match?.[1] === undefined) {
    throw new Error(`色トークンが見つかりません: ${variable}`);
  }

  return match[1];
}

function channelLuminance(hex: string, start: number): number {
  const value = Number.parseInt(hex.slice(start, start + 2), 16) / 255;

  return value <= 0.03928 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
}

function relativeLuminance(hex: string): number {
  const red = channelLuminance(hex, 1);
  const green = channelLuminance(hex, 3);
  const blue = channelLuminance(hex, 5);

  return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
}

function contrastRatio(foreground: string, background: string): number {
  const lighter = Math.max(relativeLuminance(foreground), relativeLuminance(background));
  const darker = Math.min(relativeLuminance(foreground), relativeLuminance(background));

  return (lighter + 0.05) / (darker + 0.05);
}

void describe("アクセシビリティ用スタイルトークン", () => {
  test("ダークテーマの危険ボタンは WCAG AA のコントラストを満たす", () => {
    // Arrange
    const darkStart = globalCss.indexOf("@media (prefers-color-scheme: dark)");
    const darkCss = darkStart >= 0 ? globalCss.slice(darkStart) : "";
    const onDanger = extractColor(darkCss, "--color-on-danger");
    const danger = extractColor(darkCss, "--color-danger");
    const dangerHover = extractColor(darkCss, "--color-danger-hover");

    // Act
    const normalContrast = contrastRatio(onDanger, danger);
    const hoverContrast = contrastRatio(onDanger, dangerHover);

    // Assert
    expect(normalContrast).toBeGreaterThanOrEqual(4.5);
    expect(hoverContrast).toBeGreaterThanOrEqual(4.5);
    expect(onDanger).not.toBe("#ffffff");
    expect(pageCss).toContain("color: var(--color-on-danger)");
    expect(extractColor(globalCss, "--color-on-danger")).toBe("#ffffff");
  });
});
