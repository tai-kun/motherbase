import solidPlugin from "@solidjs/vite-plugin";
import { mergeConfig, defineConfig } from "vite-plus";
import type { PluginOption } from "vite-plus";

import { nodeTestConfig } from "../../../.config/vite.pkg.configs.ts";

const apiURL = process.env["MOTHERBASE_API_URL"] || "http://127.0.0.1:8080";

export default defineConfig(
  mergeConfig(nodeTestConfig(import.meta.dirname), {
    test: {
      include: ["tests/**/*.test.ts", "tests/**/*.test.tsx"],
      coverage: {
        exclude: ["src/index.tsx"],
        include: ["src/**/*.ts", "src/**/*.tsx"],
        reportsDirectory: "./coverage",
      },
      setupFiles: ["./tests/_setup.ts"],
      environment: "happy-dom",
    },
    build: {
      outDir: "../../internal/webui/dist",
      emptyOutDir: false,
    },
    server: {
      proxy: {
        "/auth": {
          target: apiURL,
          changeOrigin: true,
        },
        "/motherbase.v1": {
          target: apiURL,
          changeOrigin: true,
        },
      },
    },
    plugins: solidPlugin() as PluginOption[],
    optimizeDeps: {
      exclude: ["@ui-sdk/core"],
    },
  }),
);
