import { availableParallelism } from "node:os";

import { defineConfig } from "playwright/test";

const DEFAULT_MAX_WORKERS = 6;

function resolveWorkers(): number {
  const raw = process.env["PW_WORKERS"];
  if (raw === undefined || raw.trim() === "") {
    return Math.min(DEFAULT_MAX_WORKERS, availableParallelism());
  }
  const parsed = Number.parseInt(raw, 10);
  if (!Number.isInteger(parsed) || parsed < 1) {
    throw new Error(`PW_WORKERS must be a positive integer, got ${JSON.stringify(raw)}`);
  }

  return parsed;
}

export default defineConfig({
  use: {
    trace: "retain-on-failure",
    video: "off",
    locale: "ja-JP",
    screenshot: "only-on-failure",
    timezoneId: "Asia/Tokyo",
    colorScheme: "light",
    reducedMotion: "reduce",
    deviceScaleFactor: 1,
  },
  expect: {
    timeout: 15_000,
  },
  retries: process.env["CI"] ? 1 : 0,
  testDir: ".",
  timeout: 120_000,
  workers: resolveWorkers(),
  projects: [
    {
      use: {
        viewport: {
          width: 1440,
          height: 900,
        },
        browserName: "chromium",
        launchOptions: {
          args: ["--no-proxy-server"],
        },
      },
      name: "chromium-desktop",
    },
    {
      use: {
        hasTouch: true,
        isMobile: true,
        viewport: {
          width: 390,
          height: 844,
        },
        browserName: "chromium",
        colorScheme: "dark",
        launchOptions: {
          args: ["--no-proxy-server"],
        },
      },
      name: "chromium-mobile-dark",
    },
    {
      use: {
        viewport: {
          width: 1280,
          height: 800,
        },
        browserName: "firefox",
      },
      name: "firefox-desktop",
    },
    {
      use: {
        viewport: {
          width: 1280,
          height: 800,
        },
        browserName: "webkit",
      },
      name: "webkit-desktop",
    },
  ],
  reporter: [["list"], ["line"]],
  outputDir: "./test-results",
  testMatch: /.*\.spec\.ts$/u,
  fullyParallel: false,
  snapshotPathTemplate: "{testDir}/{testFileName}-snapshots/{arg}-{projectName}{ext}",
});
