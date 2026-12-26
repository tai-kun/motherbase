import { mergeConfig, defineConfig } from "vite-plus";

import { nodeTestConfig } from "../../../.config/vite.pkg.configs.ts";

export default defineConfig(
  mergeConfig(nodeTestConfig(import.meta.dirname), {
    test: {
      include: ["tests/**/*.test.ts"],
      coverage: {
        exclude: ["src/index.ts", "src/gen/**"],
        include: ["src/**/*.ts"],
        reportsDirectory: "./coverage",
      },
    },
  }),
);
